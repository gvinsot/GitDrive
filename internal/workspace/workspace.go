// Package workspace administers the workspaces for the owner: creation,
// edition of the versioned manifest and approval of the active policy.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"go.yaml.in/yaml/v4"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

const maxManifest = 1 << 20

// ErrChanged means that what the owner reviewed is no longer current.
var ErrChanged = errors.New("le manifeste a changé depuis son affichage, le relire avant de l'approuver")

// Manager gives access to the workspaces of a directory.
type Manager struct {
	dir   string
	store *control.Store
	mu    sync.Mutex // Serializes the edits of this process.
	trees treeCache
}

// New creates a Manager. dir holds one repository per workspace.
func New(dir string, store *control.Store) *Manager { return &Manager{dir: dir, store: store} }

// Repo returns the repository of a workspace.
func (m *Manager) Repo(name string) (gitrepo.Repo, error) {
	if !manifest.ValidName(name) {
		return gitrepo.Repo{}, fmt.Errorf("nom d'espace invalide %q (minuscules, chiffres et tirets)", name)
	}
	return gitrepo.Repo{Dir: filepath.Join(m.dir, name)}, nil
}

// Init creates a workspace open as a whole to its future connections, and
// approves its manifest. Nobody has access to it before a connection is made.
func (m *Manager) Init(ctx context.Context, name string) error {
	repo, err := m.Repo(name)
	if err != nil {
		return err
	}
	raw := fmt.Sprintf(`version: 1
workspace: %s
# Droits des connexions MCP sur tout l'espace. Un montage peut fixer les siens.
share:
  index: fulltext
  mcp: excerpts # excerpts : noms et textes, metadata : noms seulement
  write: true # pour les connexions qui ont la portée content.write
mounts: []
outputs: []
`, name)
	if _, err := gitrepo.Init(ctx, repo.Dir, map[string]string{
		manifest.FileName:     raw,
		"Documents/README.md": "# Documents\n\nDéposer ici les fichiers de l'espace, puis les commiter.\n",
	}); err != nil {
		return err
	}
	_, err = m.store.Approve(ctx, []byte(raw))
	return err
}

// Committed returns the manifest of the current commit.
func (m *Manager) Committed(ctx context.Context, name string) ([]byte, *manifest.Manifest, error) {
	repo, err := m.Repo(name)
	if err != nil {
		return nil, nil, err
	}
	head, err := repo.Head(ctx)
	if err != nil {
		return nil, nil, err
	}
	raw, err := repo.ReadFile(ctx, head, manifest.FileName, maxManifest)
	if err != nil {
		return nil, nil, err
	}
	parsed, err := parse(name, raw)
	return raw, parsed, err
}

func parse(name string, raw []byte) (*manifest.Manifest, error) {
	parsed, err := manifest.Parse(raw)
	if err == nil && parsed.Workspace != name {
		err = fmt.Errorf("le manifeste désigne l'espace %q", parsed.Workspace)
	}
	return parsed, err
}

// Target returns the manifest offered to the approval of the owner, which edits
// start from: the committed one, with the whole workspace open. Only manifests
// that share folders one by one, as all did before Share existed, differ from
// their committed version. Reading it changes nothing.
func (m *Manager) Target(ctx context.Context, name string) (*manifest.Manifest, error) {
	raw, parsed, err := m.Committed(ctx, name)
	if err != nil || parsed.Share != nil {
		return parsed, err
	}
	_, parsed, err = rewrite(name, raw, parsed, nil)
	return parsed, err
}

// Approve activates a manifest. Without hash, it is the committed one, as is.
// Else, it is the one having this hash, the committed manifest or its Target,
// then committed: only what was reviewed can be approved.
func (m *Manager) Approve(ctx context.Context, name, hash string) (*manifest.Manifest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, parsed, err := m.Committed(ctx, name)
	if err != nil {
		return nil, err
	}
	if hash != "" && hash != parsed.Hash() {
		if parsed.Share != nil {
			return nil, ErrChanged
		}
		opened, target, err := rewrite(name, raw, parsed, nil)
		if err != nil {
			return nil, err
		}
		if hash != target.Hash() {
			return nil, ErrChanged
		}
		if err := m.commit(ctx, name, raw, opened, "Ouvre tout l'espace"); err != nil {
			return nil, err
		}
		raw = opened
	}
	return m.store.Approve(ctx, raw)
}

// AddMount commits a manifest with one more mount. It is not approved.
func (m *Manager) AddMount(ctx context.Context, name string, mt manifest.Mount) error {
	return m.edit(ctx, name, "Monte "+mt.Path, func(doc *yaml.Node) error {
		var item yaml.Node
		if err := item.Encode(struct {
			Path     string            `yaml:"path"`
			Provider string            `yaml:"provider"`
			Account  string            `yaml:"account,omitempty"`
			DriveID  string            `yaml:"drive_id,omitempty"`
			FolderID string            `yaml:"folder_id,omitempty"`
			Repo     string            `yaml:"repository,omitempty"`
			URL      string            `yaml:"url,omitempty"`
			Index    string            `yaml:"index,omitempty"`
			MCP      string            `yaml:"mcp,omitempty"`
			Write    *bool             `yaml:"write,omitempty"`
			Exclude  []string          `yaml:"exclude,omitempty"`
			Folders  []manifest.Folder `yaml:"exclude_folders,omitempty"`
		}{mt.Path, mt.Provider, mt.Account, mt.DriveID, mt.FolderID, mt.Repository, mt.URL, mt.Index, mt.MCP, mt.Write, mt.Exclude, mt.ExcludeFolders}); err != nil {
			return err
		}
		list := field(doc, "mounts")
		switch {
		case list == nil:
			list = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			setField(doc, "mounts", list)
		case list.Kind != yaml.SequenceNode: // "mounts:" without value.
			*list = yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		case len(list.Content) == 0: // "mounts: []"
			list.Style = 0
		}
		list.Content = append(list.Content, &item)
		return nil
	})
}

// UpdateRoot commits other modes for a mount or an output, and other
// exclusions and right to write for a mount. The new manifest is not approved.
func (m *Manager) UpdateRoot(ctx context.Context, name, path, index, mcp string, write bool, exclude []string) error {
	return m.edit(ctx, name, "Modifie "+path, func(doc *yaml.Node) error {
		key, list, i := find(doc, path)
		if list == nil {
			return fmt.Errorf("dossier %q absent du manifeste commité", path)
		}
		values := map[string]any{"index": index, "mcp": mcp}
		if key == "mounts" {
			values["exclude"], values["write"] = exclude, write
		}
		for _, k := range []string{"index", "mcp", "write", "exclude"} {
			v, ok := values[k]
			if !ok {
				continue
			}
			var n yaml.Node
			if err := n.Encode(v); err != nil {
				return err
			}
			if k == "exclude" && len(exclude) == 0 {
				removeField(list.Content[i], k)
				continue
			}
			setField(list.Content[i], k, &n)
		}
		return nil
	})
}

// ExcludeFolders commits another list of the folders left out of the mount of a
// drive. The new manifest is not approved.
func (m *Manager) ExcludeFolders(ctx context.Context, name, path string, folders []manifest.Folder) error {
	return m.edit(ctx, name, "Modifie les dossiers exclus de "+path, func(doc *yaml.Node) error {
		_, list, i := find(doc, path)
		if list == nil {
			return fmt.Errorf("dossier %q absent du manifeste commité", path)
		}
		if len(folders) == 0 {
			removeField(list.Content[i], "exclude_folders")
			return nil
		}
		var n yaml.Node
		if err := n.Encode(folders); err != nil {
			return err
		}
		setField(list.Content[i], "exclude_folders", &n)
		return nil
	})
}

// RenameMount commits another path for the mount of a drive, whose content does
// not change. The new manifest is not approved.
func (m *Manager) RenameMount(ctx context.Context, name, from, to string) error {
	if !strings.EqualFold(from, to) { // Else only this mount may have this name.
		if err := m.Free(ctx, name, to); err != nil {
			return err
		}
	}
	return m.edit(ctx, name, "Renomme "+from+" en "+to, func(doc *yaml.Node) error {
		key, list, i := find(doc, from)
		if key != "mounts" {
			return fmt.Errorf("dossier %q absent du manifeste commité", from)
		}
		var n yaml.Node
		if err := n.Encode(to); err != nil {
			return err
		}
		setField(list.Content[i], "path", &n)
		return nil
	})
}

// ShareSpace commits the same rights for the whole workspace: mounts and
// outputs lose their own, not their exclusions. The new manifest is not approved.
func (m *Manager) ShareSpace(ctx context.Context, name string, share manifest.Share) error {
	return m.edit(ctx, name, "Partage tout l'espace", func(doc *yaml.Node) error {
		return setShare(doc, share, "index", "mcp", "write")
	})
}

// setShare gives rights on the whole workspace. Mounts and outputs lose the
// given keys, hence follow it.
func setShare(doc *yaml.Node, share manifest.Share, inherited ...string) error {
	var n yaml.Node
	if err := n.Encode(share); err != nil {
		return err
	}
	setField(doc, "share", &n)
	for _, key := range []string{"mounts", "outputs"} {
		list := field(doc, key)
		if list == nil {
			continue
		}
		for _, item := range list.Content {
			for _, k := range inherited {
				removeField(item, k)
			}
		}
	}
	return nil
}

// RemoveRoot commits a manifest without a mount or an output. No file is
// deleted. The new manifest is not approved.
func (m *Manager) RemoveRoot(ctx context.Context, name, path string) error {
	return m.edit(ctx, name, "Retire "+path, func(doc *yaml.Node) error { return dropRoot(doc, path) })
}

func dropRoot(doc *yaml.Node, path string) error {
	_, list, i := find(doc, path)
	if list == nil {
		return fmt.Errorf("dossier %q absent du manifeste commité", path)
	}
	list.Content = append(list.Content[:i], list.Content[i+1:]...)
	if len(list.Content) == 0 {
		list.Style = yaml.FlowStyle
	}
	return nil
}

// edit changes the committed manifest, keeping its comments, and commits it.
func (m *Manager) edit(ctx context.Context, name, message string, change func(doc *yaml.Node) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, parsed, err := m.Committed(ctx, name)
	if err != nil {
		return err
	}
	updated, _, err := rewrite(name, raw, parsed, change)
	if err != nil {
		return err
	}
	return m.commit(ctx, name, raw, updated, message)
}

// rewrite opens the whole workspace if the manifest does not, then applies a
// change, if any. Assistants see everything the same way, but do not get the
// right to write where they did not have it.
func rewrite(name string, raw []byte, parsed *manifest.Manifest, change func(doc *yaml.Node) error) ([]byte, *manifest.Manifest, error) {
	var file yaml.Node
	if err := yaml.Load(raw, &file); err != nil {
		return nil, nil, err
	}
	if file.Kind != yaml.DocumentNode || len(file.Content) != 1 || file.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errors.New("structure du manifeste inattendue")
	}
	doc := file.Content[0]
	if parsed.Share == nil {
		if err := setShare(doc, manifest.Share{Index: manifest.IndexFulltext, MCP: manifest.MCPExcerpts}, "index", "mcp"); err != nil {
			return nil, nil, err
		}
	}
	if change != nil {
		if err := change(doc); err != nil {
			return nil, nil, err
		}
	}
	updated, err := yaml.Dump(&file)
	if err != nil {
		return nil, nil, err
	}
	parsed, err = parse(name, updated)
	return updated, parsed, err
}

func (m *Manager) commit(ctx context.Context, name string, raw, updated []byte, message string) error {
	repo, err := m.Repo(name)
	if err != nil {
		return err
	}
	return repo.CommitFile(ctx, manifest.FileName, raw, updated, message)
}

// find locates a mount or an output by its path.
func find(doc *yaml.Node, path string) (key string, list *yaml.Node, i int) {
	for _, key := range []string{"mounts", "outputs"} {
		list := field(doc, key)
		if list == nil {
			continue
		}
		for i, item := range list.Content {
			if p := field(item, "path"); p != nil && p.Value == path {
				return key, list, i
			}
		}
	}
	return "", nil, 0
}

func field(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func setField(n *yaml.Node, key string, value *yaml.Node) {
	if old := field(n, key); old != nil {
		value.LineComment, value.HeadComment, value.FootComment = old.LineComment, old.HeadComment, old.FootComment
		*old = *value
		return
	}
	n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

func removeField(n *yaml.Node, key string) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content = append(n.Content[:i], n.Content[i+2:]...)
			return
		}
	}
}
