// Package manifest parses and validates .gitdrive.yaml, the versioned
// description of what a workspace contains and may expose over MCP.
package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v4"
	"golang.org/x/text/unicode/norm"
)

// FileName is the manifest location, relative to the workspace repository root.
const FileName = ".gitdrive.yaml"

// Providers.
const (
	ProviderGit         = "git"
	ProviderGoogleDrive = "google_drive"
	ProviderOneDrive    = "onedrive"
	// ProviderRepository is a separate repository kept next to the one of the
	// workspace, created empty or copied from an https address.
	ProviderRepository = "git_repository"
)

// Index modes.
const (
	IndexMetadata = "metadata"
	IndexFulltext = "fulltext"
)

// MCP exposure modes. They are not a scale: see Mount.NamesVisible.
const (
	MCPOff        = "off"
	MCPMetadata   = "metadata"
	MCPAggregates = "aggregates"
	MCPExcerpts   = "excerpts"
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidName reports whether s may name a workspace. Names become file names,
// so the accepted alphabet is deliberately narrow.
func ValidName(s string) bool { return nameRE.MatchString(s) }

var aliasRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ValidAlias reports whether s may name a cloud account.
func ValidAlias(s string) bool { return aliasRE.MatchString(s) }

var repositoryRE = regexp.MustCompile(`^[a-z0-9]{8,64}$`)

// ValidRepository reports whether s may identify a separate repository.
func ValidRepository(s string) bool { return repositoryRE.MatchString(s) }

// Manifest is the content of .gitdrive.yaml.
type Manifest struct {
	Version   int      `yaml:"version"`
	Workspace string   `yaml:"workspace"`
	Mounts    []Mount  `yaml:"mounts"`
	Outputs   []Output `yaml:"outputs"`
	// Share opens the whole workspace to its connections, if set.
	Share *Share `yaml:"share"`

	hash string
}

// Share holds the rights on all the files of a workspace. A mount or an output
// may set its own, key by key.
type Share struct {
	Index string `yaml:"index"`
	MCP   string `yaml:"mcp"`
	Write bool   `yaml:"write"`
}

func (s *Share) validate() error {
	if s.Index == "" {
		s.Index = IndexFulltext
	}
	if err := validateModes(&s.Index, &s.MCP); err != nil {
		return err
	}
	if s.MCP != MCPMetadata && s.MCP != MCPExcerpts {
		return errors.New("mcp must be metadata or excerpts")
	}
	return nil
}

// inherit completes the modes that a mount or an output leaves out.
func (s *Share) inherit(index, mcp *string) {
	if s == nil {
		return
	}
	if *index == "" {
		*index = s.Index
	}
	if *mcp == "" {
		*mcp = s.MCP
	}
}

// Mount maps a virtual path to a source.
type Mount struct {
	Path     string `yaml:"path"`
	Provider string `yaml:"provider"`
	Account  string `yaml:"account"`
	DriveID  string `yaml:"drive_id"`
	FolderID string `yaml:"folder_id"`
	// Repository identifies the local copy of a git_repository mount. URL is
	// where it is updated from, empty if it only exists here.
	Repository string   `yaml:"repository"`
	URL        string   `yaml:"url"`
	Index      string   `yaml:"index"`
	MCP        string   `yaml:"mcp"`
	Exclude    []string `yaml:"exclude"`
	// ExcludeFolders are folders of a drive that are not mounted at all: not
	// even the owner sees them in the workspace.
	ExcludeFolders []Folder `yaml:"exclude_folders"`
	// Write lets assistants create, replace and delete files. If absent, the
	// share of the workspace decides.
	Write *bool `yaml:"write"`
	write bool

	excludeREs []*regexp.Regexp
}

// Folder designates a folder of a drive by its identifier: unlike a pattern, it
// still applies once the folder is renamed or moved. Path only tells the owner
// where the folder was, from the mount, when it was chosen.
type Folder struct {
	ID   string `yaml:"id"`
	Path string `yaml:"path"`
}

// Output is a repository folder that receives approved deliverables.
type Output struct {
	Path     string   `yaml:"path"`
	Formats  []string `yaml:"formats"`
	Approval string   `yaml:"approval"`
	Index    string   `yaml:"index"`
	MCP      string   `yaml:"mcp"`
}

// Parse decodes and validates a manifest. Unknown keys are rejected so that a
// misspelt restriction can never be silently ignored.
func Parse(data []byte) (*Manifest, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("manifest: exactly one YAML document is expected")
	}
	if err := m.validate(); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	sum := sha256.Sum256(data)
	m.hash = hex.EncodeToString(sum[:])
	return &m, nil
}

// Hash identifies the exact bytes the manifest was parsed from.
func (m *Manifest) Hash() string { return m.hash }

func (m *Manifest) validate() error {
	if m.Version != 1 {
		return fmt.Errorf("unsupported version %d", m.Version)
	}
	if !ValidName(m.Workspace) {
		return fmt.Errorf("invalid workspace name %q", m.Workspace)
	}
	if m.Share != nil {
		if err := m.Share.validate(); err != nil {
			return fmt.Errorf("share: %w", err)
		}
	}
	var paths []string
	for i := range m.Mounts {
		mt := &m.Mounts[i]
		if err := mt.validate(m.Share); err != nil {
			return fmt.Errorf("mount %q: %w", mt.Path, err)
		}
		paths = append(paths, mt.Path)
	}
	for i := range m.Outputs {
		o := &m.Outputs[i]
		if err := o.validate(m.Share); err != nil {
			return fmt.Errorf("output %q: %w", o.Path, err)
		}
		paths = append(paths, o.Path)
	}
	for i, a := range paths {
		for _, b := range paths[i+1:] {
			// Case-folded: two paths differing only by case are ambiguous.
			la, lb := strings.ToLower(a), strings.ToLower(b)
			if Within(la, lb) || Within(lb, la) {
				return fmt.Errorf("paths %q and %q overlap", a, b)
			}
		}
	}
	return nil
}

func (mt *Mount) validate(share *Share) error {
	if err := validatePath(mt.Path); err != nil {
		return err
	}
	if mt.Provider != ProviderRepository && (mt.Repository != "" || mt.URL != "") {
		return errors.New("only a git_repository mount takes a repository or a url")
	}
	switch mt.Provider {
	case ProviderRepository:
		if mt.Account != "" || mt.DriveID != "" || mt.FolderID != "" {
			return errors.New("a git_repository mount takes no account, drive_id or folder_id")
		}
		if !ValidRepository(mt.Repository) {
			return fmt.Errorf("invalid repository identifier %q", mt.Repository)
		}
		if mt.URL != "" {
			if err := ValidateURL(mt.URL); err != nil {
				return err
			}
		}
	case ProviderGit:
		if mt.Account != "" || mt.DriveID != "" || mt.FolderID != "" {
			return errors.New("a git mount takes no account, drive_id or folder_id")
		}
	case ProviderGoogleDrive:
		if mt.Account == "" || mt.FolderID == "" {
			return errors.New("account and folder_id are required")
		}
	case ProviderOneDrive:
		if mt.Account == "" || mt.DriveID == "" || mt.FolderID == "" {
			return errors.New("account, drive_id and folder_id are required")
		}
	default:
		return fmt.Errorf("unknown provider %q", mt.Provider)
	}
	if (mt.Provider == ProviderGoogleDrive || mt.Provider == ProviderOneDrive) && !ValidAlias(mt.Account) {
		return fmt.Errorf("invalid account alias %q", mt.Account)
	}
	share.inherit(&mt.Index, &mt.MCP)
	if err := validateModes(&mt.Index, &mt.MCP); err != nil {
		return err
	}
	visible := mt.MCP == MCPMetadata || mt.MCP == MCPExcerpts
	if mt.Write != nil && *mt.Write {
		if !visible {
			return errors.New("write requires mcp: metadata or mcp: excerpts")
		}
		if mt.URL != "" {
			return errors.New("write is impossible on the copy of a url")
		}
	}
	mt.write = visible && mt.URL == "" && (mt.Write != nil && *mt.Write || mt.Write == nil && share != nil && share.Write)
	for _, g := range mt.Exclude {
		re, err := compileGlob(g)
		if err != nil {
			return err
		}
		mt.excludeREs = append(mt.excludeREs, re)
	}
	return mt.validateFolders()
}

func (mt *Mount) validateFolders() error {
	if len(mt.ExcludeFolders) > 0 && mt.Provider != ProviderGoogleDrive && mt.Provider != ProviderOneDrive {
		return errors.New("only a drive takes exclude_folders")
	}
	seen := map[string]bool{strings.ToLower(mt.FolderID): true}
	for _, f := range mt.ExcludeFolders {
		id := strings.ToLower(f.ID)
		if f.ID == "" || strings.ContainsFunc(f.ID+f.Path, unicode.IsControl) {
			return errors.New("exclude_folders: each folder needs an id, and a path without control characters")
		}
		if seen[id] {
			return fmt.Errorf("exclude_folders: %q is listed twice or is the mounted folder", f.ID)
		}
		seen[id] = true
	}
	return nil
}

// Skips reports whether an item of the drive is a folder left out of the
// mount. Case is ignored: at worst, too much is left out.
func (mt *Mount) Skips(id string) bool {
	return slices.ContainsFunc(mt.ExcludeFolders, func(f Folder) bool { return strings.EqualFold(f.ID, id) })
}

// SameFolder reports whether both mounts show the same folder of a drive,
// whatever their paths and their rights.
func (mt *Mount) SameFolder(o *Mount) bool {
	return mt.FolderID != "" && mt.Provider == o.Provider && mt.Account == o.Account && mt.DriveID == o.DriveID && mt.FolderID == o.FolderID
}

func (o *Output) validate(share *Share) error {
	if err := validatePath(o.Path); err != nil {
		return err
	}
	if o.Approval == "" {
		o.Approval = "required"
	}
	if o.Approval != "required" {
		return fmt.Errorf("approval must be \"required\", got %q", o.Approval)
	}
	if len(o.Formats) == 0 {
		return errors.New("formats is required")
	}
	for _, f := range o.Formats {
		switch f {
		case "md", "csv", "json", "txt":
		default:
			return fmt.Errorf("unsupported format %q", f)
		}
	}
	share.inherit(&o.Index, &o.MCP)
	return validateModes(&o.Index, &o.MCP)
}

// validateModes applies the defaults, which expose nothing over MCP.
func validateModes(index, mcp *string) error {
	if *index == "" {
		*index = IndexMetadata
	}
	if *mcp == "" {
		*mcp = MCPOff
	}
	if *index != IndexMetadata && *index != IndexFulltext {
		return fmt.Errorf("unknown index mode %q", *index)
	}
	switch *mcp {
	case MCPOff, MCPMetadata, MCPAggregates, MCPExcerpts:
	default:
		return fmt.Errorf("unknown mcp mode %q", *mcp)
	}
	if *mcp == MCPExcerpts && *index != IndexFulltext {
		return errors.New("mcp: excerpts requires index: fulltext")
	}
	return nil
}

// ValidateURL checks the address of a repository. It is written in the
// manifest, hence it must not hold any credentials.
func ValidateURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsFunc(address, unicode.IsControl) {
		return errors.New("url must look like https://host/path, without user, password or parameters")
	}
	return nil
}

// ValidatePath checks a path of the virtual tree. It refuses the locations
// reserved to git and to VDrive.
func ValidatePath(p string) error { return validatePath(p) }

func validatePath(p string) error {
	if !strings.HasPrefix(p, "/") || p == "/" || path.Clean(p) != p {
		return errors.New("path must be absolute, normalized and different from /")
	}
	if strings.ContainsRune(p, '\\') || strings.ContainsFunc(p, unicode.IsControl) {
		return errors.New("path contains a forbidden character")
	}
	for seg := range strings.SplitSeq(p[1:], "/") {
		l := strings.ToLower(seg)
		if l == ".git" || strings.HasPrefix(l, ".gitdrive") {
			return fmt.Errorf("path segment %q is reserved", seg)
		}
	}
	return nil
}

// SpacePath is the root of a workspace shared as a whole.
const SpacePath = "/"

// Within reports whether p is root or one of its descendants.
func Within(root, p string) bool {
	return root == SpacePath || p == root || strings.HasPrefix(p, root+"/")
}

// Join returns the path of an item of a folder.
func Join(folder, name string) string { return strings.TrimSuffix(folder, "/") + "/" + name }

// Below returns the bounds, excluded, of the paths of the descendants of a
// folder: "0" follows "/".
func Below(folder string) (from, to string) {
	folder = strings.TrimSuffix(folder, "/")
	return folder + "/", folder + "0"
}

// Excluded reports whether the virtual path p, located inside the mount, is
// hidden by one of its exclusion patterns. Accents are compared whatever their
// encoding: names coming from a Mac look the same, but often have another one.
func (mt *Mount) Excluded(p string) bool {
	rel := norm.NFC.String(strings.TrimPrefix(p, mt.Path))
	for _, re := range mt.excludeREs {
		if re.MatchString(rel) {
			return true
		}
	}
	return false
}

// compileGlob translates a pattern anchored at the mount root. "*" stays in a
// path segment and "**" spans any number of them. A leading "/" is optional.
func compileGlob(g string) (*regexp.Regexp, error) {
	if strings.Trim(g, "/") == "" || strings.ContainsAny(g, "\\\x00") {
		return nil, fmt.Errorf("invalid exclusion %q", g)
	}
	if strings.ContainsAny(g, "?[]{}!") {
		return nil, fmt.Errorf("exclusion %q: only * and ** are supported", g)
	}
	g = norm.NFC.String(strings.TrimPrefix(g, "/"))
	var b strings.Builder
	b.WriteString("(?s)^/")
	for i := 0; i < len(g); {
		switch {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 3
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i += 2
		case g[i] == '*':
			b.WriteString("[^/]*")
			i++
		default:
			j := i
			for j < len(g) && g[j] != '*' {
				j++
			}
			b.WriteString(regexp.QuoteMeta(g[i:j]))
			i = j
		}
	}
	// Excluding a folder excludes everything below it.
	b.WriteString("(?:/.*)?$")
	return regexp.Compile(b.String())
}

// Root is a mount or an output seen as an exposed folder.
type Root struct {
	Path     string
	Provider string
	Index    string
	MCP      string
	Output   bool
	// Space marks the root of a workspace shared as a whole. It holds the files
	// of its repository that no other root holds.
	Space bool
	mount *Mount
}

// Excluded reports whether p is hidden by the exclusions of the root.
func (r Root) Excluded(p string) bool { return r.mount != nil && r.mount.Excluded(p) }

// Writable reports whether assistants may change the files. Outputs require an
// approval, which these changes do not have.
func (r Root) Writable() bool { return r.mount != nil && r.mount.write }

// Mount returns the mount behind the root, nil for an output.
func (r Root) Mount() *Mount { return r.mount }

// Remote reports whether the files come from a cloud account.
func (r Root) Remote() bool {
	return r.Provider == ProviderGoogleDrive || r.Provider == ProviderOneDrive
}

// NamesVisible reports whether file names may leave through MCP.
func (r Root) NamesVisible() bool { return r.MCP == MCPMetadata || r.MCP == MCPExcerpts }

// TextVisible reports whether raw text may leave through MCP.
func (r Root) TextVisible() bool { return r.MCP == MCPExcerpts }

// Roots lists mounts then outputs, in manifest order, then the whole workspace
// if it is shared.
func (m *Manifest) Roots() []Root {
	var out []Root
	for i := range m.Mounts {
		mt := &m.Mounts[i]
		out = append(out, Root{Path: mt.Path, Provider: mt.Provider, Index: mt.Index, MCP: mt.MCP, mount: mt})
	}
	for _, o := range m.Outputs {
		out = append(out, Root{Path: o.Path, Provider: ProviderGit, Index: o.Index, MCP: o.MCP, Output: true})
	}
	if s := m.Share; s != nil {
		out = append(out, Root{Path: SpacePath, Provider: ProviderGit, Index: s.Index, MCP: s.MCP, Space: true,
			mount: &Mount{Path: SpacePath, Provider: ProviderGit, Index: s.Index, MCP: s.MCP, write: s.Write}})
	}
	return out
}

// Find returns the root holding a path: the whole workspace only holds what
// the others do not.
func Find(roots []Root, p string) (Root, bool) {
	space := -1
	for i, r := range roots {
		if r.Space {
			space = i
		} else if Within(r.Path, p) {
			return r, true
		}
	}
	if space < 0 {
		return Root{}, false
	}
	return roots[space], true
}

// MountRoot validates a mount outside of any manifest and returns its root.
func MountRoot(mt Mount) (Root, error) {
	if err := mt.validate(nil); err != nil {
		return Root{}, err
	}
	return Root{Path: mt.Path, Provider: mt.Provider, Index: mt.Index, MCP: mt.MCP, mount: &mt}, nil
}
