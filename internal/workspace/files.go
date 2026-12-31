package workspace

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Keep is the file that makes Git remember an empty folder.
const Keep = ".gitkeep"

// Errors of the explorer.
var (
	ErrNotFound = errors.New("élément introuvable")
	ErrReadOnly = errors.New("ce dossier est en lecture seule")
	ErrMounted  = errors.New("ce dossier est partagé ou monté, ou en contient un qui l'est : recharger la page pour voir ce qui serait retiré avec lui")
)

// Tree is the content of one commit.
type Tree struct {
	Commit   string
	files    map[string]gitrepo.File
	times    map[string]time.Time
	children map[string]map[string]bool // Folder to names; true for a folder.
}

func newTree(commit string, files []gitrepo.File, times map[string]time.Time) *Tree {
	t := &Tree{Commit: commit, files: make(map[string]gitrepo.File, len(files)), times: times,
		children: map[string]map[string]bool{"": {}}}
	for _, f := range files {
		t.files[f.Path] = f
		folder := false
		for p := f.Path; p != ""; {
			dir, name := "", p
			if i := strings.LastIndexByte(p, '/'); i >= 0 {
				dir, name = p[:i], p[i+1:]
			}
			known := t.children[dir] != nil
			if !known {
				t.children[dir] = map[string]bool{}
			}
			t.children[dir][name] = folder
			if known && dir != "" {
				break // Its ancestors are recorded too.
			}
			p, folder = dir, true
		}
	}
	return t
}

// treeCache keeps the last commit read of each repository.
type treeCache struct {
	sync.Mutex
	byDir map[string]*Tree
}

const maxTrees = 32

// Tree returns the current commit of a repository.
func (m *Manager) Tree(ctx context.Context, repo gitrepo.Repo) (*Tree, error) {
	head, err := repo.Head(ctx)
	if err != nil {
		return nil, err
	}
	m.trees.Lock()
	t := m.trees.byDir[repo.Dir]
	m.trees.Unlock()
	if t != nil && t.Commit == head {
		return t, nil
	}
	files, err := repo.Files(ctx, head)
	if err != nil {
		return nil, err
	}
	times, err := repo.ModTimes(ctx, head)
	if err != nil {
		return nil, err
	}
	t = newTree(head, files, times)
	m.trees.Lock()
	defer m.trees.Unlock()
	if m.trees.byDir == nil || len(m.trees.byDir) >= maxTrees {
		m.trees.byDir = map[string]*Tree{}
	}
	m.trees.byDir[repo.Dir] = t
	return t, nil
}

// Space is what the owner sees of a workspace: the committed files, and the
// mounts of the Target manifest, approved or not. Virtual paths start with a
// slash, the root is "".
type Space struct {
	Name     string
	Manifest *manifest.Manifest // Nil if Problem is set.
	Problem  error              // The committed manifest is not readable.
	repo     gitrepo.Repo
	tree     *Tree
	m        *Manager
	author   string // Ends the messages of the commits, if set.
}

// Open reads the current state of a workspace.
func (m *Manager) Open(ctx context.Context, name string) (*Space, error) {
	repo, err := m.Repo(name)
	if err != nil {
		return nil, err
	}
	s := &Space{Name: name, repo: repo, m: m}
	if s.tree, err = m.Tree(ctx, repo); err != nil {
		return nil, err
	}
	s.Manifest, s.Problem = m.Target(ctx, name)
	return s, ctx.Err()
}

// Roots lists the mounts and outputs.
func (s *Space) Roots() []manifest.Root {
	if s.Manifest == nil {
		return nil
	}
	return s.Manifest.Roots()
}

// Root returns the mount or output holding a path, or the whole space if it is
// shared.
func (s *Space) Root(p string) (manifest.Root, bool) {
	return manifest.Find(s.Roots(), p)
}

// place is where the files of a virtual path are.
type place struct {
	repo     gitrepo.Repo
	tree     *Tree
	rel      string
	readOnly bool
}

func (s *Space) place(ctx context.Context, p string) (place, error) {
	r, ok := s.Root(p)
	switch {
	case ok && r.Remote():
		return place{}, ErrNotFound
	case ok && r.Provider == manifest.ProviderRepository:
		repo := s.repo.Sub(r.Mount().Repository)
		tree, err := s.m.Tree(ctx, repo)
		if err != nil && ctx.Err() == nil {
			err = ErrNotFound
		}
		return place{repo, tree, strings.TrimPrefix(strings.TrimPrefix(p, r.Path), "/"), r.Mount().URL != ""}, err
	}
	return place{s.repo, s.tree, strings.TrimPrefix(p, "/"), false}, nil
}

// ReadOnly reports whether the files below a path cannot be edited here.
func (s *Space) ReadOnly(p string) bool {
	r, ok := s.Root(p)
	return ok && (r.Remote() || r.Provider == manifest.ProviderRepository && r.Mount().URL != "")
}

// Entry is an item of a folder.
type Entry struct {
	Name, Path string
	Folder     bool
	Size       int64
	Modified   time.Time
	Blob       string
	Items      int            // Children of a folder.
	Mount      *manifest.Root // Set if the folder is a mount or an output.
}

// List returns the items of a folder, folders first. Drives are not read: a
// mounted one only appears as a folder of its parent.
func (s *Space) List(ctx context.Context, dir string) ([]Entry, error) {
	pl, err := s.place(ctx, dir)
	if err != nil {
		return nil, err
	}
	names, exists := pl.tree.children[pl.rel]
	byName := map[string]Entry{}
	for name, folder := range names {
		if name == Keep {
			continue
		}
		rel := path.Join(pl.rel, name)
		e := Entry{Name: name, Path: dir + "/" + name, Folder: folder}
		if folder {
			e.Items = len(pl.tree.children[rel])
			if _, ok := pl.tree.files[rel+"/"+Keep]; ok {
				e.Items--
			}
		} else {
			f := pl.tree.files[rel]
			e.Size, e.Blob, e.Modified = f.Size, f.Blob, pl.tree.times[rel]
		}
		byName[name] = e
	}
	for _, r := range s.Roots() {
		below, ok := strings.CutPrefix(r.Path, dir+"/")
		if !ok || r.Space {
			continue
		}
		exists = true
		name, deeper, nested := strings.Cut(below, "/")
		e, known := byName[name]
		if !known || !e.Folder {
			e = Entry{Name: name, Path: dir + "/" + name, Folder: true}
		}
		if !nested {
			e.Mount = &r
		} else if first, _, _ := strings.Cut(deeper, "/"); !pl.tree.children[path.Join(pl.rel, name)][first] {
			e.Items++
		}
		byName[name] = e
	}
	if !exists {
		if r, _ := s.Root(dir); r.Path != dir { // The root of the space has neither.
			return nil, ErrNotFound
		}
	}
	out := make([]Entry, 0, len(byName))
	for _, e := range byName {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Entry) int {
		if a.Folder != b.Folder {
			if a.Folder {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Name, b.Name))
	})
	return out, nil
}

// Shows reports whether the explorer has a page for a path, without reading
// anything: a sub-repository is trusted to hold it. In a drive, only the mounted
// folder is known by its path.
func (s *Space) Shows(p string) bool {
	if r, ok := s.Root(p); ok && r.Path == p {
		return true
	} else if ok && r.Provider != manifest.ProviderGit {
		return !r.Remote()
	}
	rel := strings.TrimPrefix(p, "/")
	_, file := s.tree.files[rel]
	return file || s.tree.children[rel] != nil
}

// File returns a file, or ErrNotFound if the path is not one.
func (s *Space) File(ctx context.Context, p string) (*Entry, error) {
	pl, err := s.place(ctx, p)
	if err != nil {
		return nil, err
	}
	f, ok := pl.tree.files[pl.rel]
	if !ok {
		return nil, ErrNotFound
	}
	return &Entry{Name: path.Base(p), Path: p, Size: f.Size, Blob: f.Blob, Modified: pl.tree.times[pl.rel]}, nil
}

// Read returns the content of a file found by File.
func (s *Space) Read(ctx context.Context, e *Entry) ([]byte, error) {
	pl, err := s.place(ctx, e.Path)
	if err != nil {
		return nil, err
	}
	blobs, err := pl.repo.Blobs(ctx)
	if err != nil {
		return nil, err
	}
	defer blobs.Close()
	return blobs.Read(e.Blob)
}

// Stream returns the content of a file found by File, from an offset. The
// caller must close it.
func (s *Space) Stream(ctx context.Context, e *Entry, offset int64) (io.ReadCloser, error) {
	pl, err := s.place(ctx, e.Path)
	if err != nil {
		return nil, err
	}
	return pl.repo.Stream(ctx, e.Blob, offset)
}

// Find lists the files and folders whose name holds a text, ignoring case.
// Drives are not covered. more is true if the limit was reached.
func (s *Space) Find(ctx context.Context, text string, limit int) (out []Entry, more bool, err error) {
	text = strings.ToLower(text)
	queue := []string{""}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		if r, ok := s.Root(dir); ok && r.Remote() {
			continue
		}
		entries, err := s.List(ctx, dir)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		for _, e := range entries {
			if e.Folder {
				queue = append(queue, e.Path)
			}
			if strings.Contains(strings.ToLower(e.Name), text) {
				if len(out) == limit {
					return out, true, nil
				}
				out = append(out, e)
			}
		}
	}
	return out, false, nil
}

// free checks that nothing has this path, and that its parent is an editable
// folder.
func (s *Space) free(ctx context.Context, p string) error {
	if err := manifest.ValidatePath(p); err != nil {
		return err
	}
	dir := path.Dir(p)
	if dir == "/" {
		dir = ""
	}
	if s.ReadOnly(dir) {
		return ErrReadOnly
	}
	siblings, err := s.List(ctx, dir)
	if err != nil {
		return err
	}
	// Ignoring case: such names would collide on some systems.
	if slices.ContainsFunc(siblings, func(e Entry) bool { return strings.EqualFold(e.Name, path.Base(p)) }) {
		return gitrepo.ErrExists
	}
	return nil
}

// apply commits edits in the repository holding them. All are in dir.
func (s *Space) apply(ctx context.Context, dir, message string, edits ...gitrepo.Edit) error {
	pl, err := s.place(ctx, dir)
	if err != nil {
		return err
	}
	if pl.readOnly {
		return ErrReadOnly
	}
	for i := range edits {
		if edits[i].Path, err = relative(pl, dir, edits[i].Path); err != nil {
			return err
		}
	}
	if s.author != "" {
		message += "\n\n" + s.author
	}
	if err := pl.repo.Apply(ctx, message, edits...); err != nil {
		return err
	}
	if pl.repo == s.repo { // Trees of the other repositories are read when needed.
		if tree, err := s.m.Tree(ctx, s.repo); err == nil {
			s.tree = tree
		}
	}
	return nil
}

func relative(pl place, dir, p string) (string, error) {
	below, ok := strings.CutPrefix(p, dir+"/")
	if !ok {
		return "", fmt.Errorf("%w: unexpected location", ErrNotFound)
	}
	return path.Join(pl.rel, below), nil
}

func parentOf(p string) string { return p[:strings.LastIndexByte(p, '/')] }

// CreateFile commits a new file.
func (m *Manager) CreateFile(ctx context.Context, name, p string, content []byte) error {
	return m.change(ctx, name, func(s *Space) error { return s.CreateFile(ctx, p, content) })
}

// CreateFolder commits a new folder.
func (m *Manager) CreateFolder(ctx context.Context, name, p string) error {
	return m.change(ctx, name, func(s *Space) error { return s.CreateFolder(ctx, p) })
}

// SaveFile commits a new version of a file. blob is the edited version.
func (m *Manager) SaveFile(ctx context.Context, name, p, blob string, content []byte, message string) error {
	return m.change(ctx, name, func(s *Space) error { return s.SaveFile(ctx, p, blob, content, message) })
}

// Delete commits the removal of a file, or of a folder with all its files. They
// remain in the history. The mounts and outputs that the folder is or holds
// leave the manifest in the same commit, which is not approved; nothing is
// deleted in a drive or a separate repository. The owner must have agreed to
// lose them: if held is not the list of their paths, it returns ErrMounted.
func (m *Manager) Delete(ctx context.Context, name, p string, held ...string) error {
	return m.change(ctx, name, func(s *Space) error {
		roots := s.Held(p)
		if !slices.EqualFunc(roots, held, func(r manifest.Root, p string) bool { return r.Path == p }) {
			return ErrMounted
		}
		if len(roots) == 0 {
			return s.Delete(ctx, p)
		}
		// Mounts do not overlap: these are in the repository of the workspace.
		edits, err := s.removal(ctx, p)
		if err != nil && !errors.Is(err, ErrNotFound) { // It may only lead to a mount.
			return err
		}
		raw, parsed, err := m.Committed(ctx, name)
		if err != nil {
			return err
		}
		updated, _, err := rewrite(name, raw, parsed, func(doc *yaml.Node) error {
			for _, r := range roots {
				if err := dropRoot(doc, r.Path); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		for i := range edits {
			edits[i].Path = strings.TrimPrefix(edits[i].Path, "/")
		}
		return s.repo.Apply(ctx, "Supprime "+path.Base(p), append(edits, gitrepo.Edit{Path: manifest.FileName,
			Blob: s.tree.files[manifest.FileName].Blob, Content: updated, Manifest: true})...)
	})
}

// Edit changes the files of a workspace as its approved policy describes it,
// whatever the committed manifest says. author ends the commit messages.
func (m *Manager) Edit(ctx context.Context, policy *manifest.Manifest, author string, do func(*Space) error) error {
	return m.change(ctx, policy.Workspace, func(s *Space) error {
		s.Manifest, s.Problem, s.author = policy, nil, author
		return do(s)
	})
}

func (m *Manager) change(ctx context.Context, name string, do func(*Space) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Open(ctx, name)
	if err != nil {
		return err
	}
	return do(s)
}

// CreateFile commits a new file. As the other changes of a Space, it must be
// called from Edit.
func (s *Space) CreateFile(ctx context.Context, p string, content []byte) error {
	if err := s.free(ctx, p); err != nil {
		return err
	}
	return s.apply(ctx, parentOf(p), "Crée "+path.Base(p), gitrepo.Edit{Path: p, Content: content})
}

// CreateFolder commits a new folder.
func (s *Space) CreateFolder(ctx context.Context, p string) error {
	if err := s.free(ctx, p); err != nil {
		return err
	}
	return s.apply(ctx, parentOf(p), "Crée le dossier "+path.Base(p), gitrepo.Edit{Path: p + "/" + Keep})
}

// SaveFile commits a new version of a file. blob is the edited version.
func (s *Space) SaveFile(ctx context.Context, p, blob string, content []byte, message string) error {
	if err := manifest.ValidatePath(p); err != nil { // Among others, the manifest.
		return ErrReadOnly
	}
	if _, err := s.File(ctx, p); err != nil {
		return err
	}
	if blob == "" {
		return gitrepo.ErrConflict
	}
	return s.apply(ctx, parentOf(p), cmp.Or(message, "Modifie "+path.Base(p)), gitrepo.Edit{Path: p, Blob: blob, Content: content})
}

// Below lists the paths of all the files of a folder, hidden ones included.
// Mounts are not read.
func (s *Space) Below(ctx context.Context, dir string) ([]string, error) {
	pl, err := s.place(ctx, dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range pl.tree.files {
		if below, ok := strings.CutPrefix(f.Path, pl.rel+"/"); ok {
			out = append(out, dir+"/"+below)
		}
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}

// Held lists the mounts and outputs that a folder is or holds, sorted by path.
func (s *Space) Held(p string) []manifest.Root {
	out := slices.DeleteFunc(s.Roots(), func(r manifest.Root) bool { return r.Space || !manifest.Within(p, r.Path) })
	slices.SortFunc(out, func(a, b manifest.Root) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// Delete commits the removal of a file or folder. A folder that is or holds a
// mount or an output is refused.
func (s *Space) Delete(ctx context.Context, p string) error {
	if len(s.Held(p)) > 0 {
		return ErrMounted
	}
	edits, err := s.removal(ctx, p)
	if err != nil {
		return err
	}
	return s.apply(ctx, parentOf(p), "Supprime "+path.Base(p), edits...)
}

// DeleteAll commits the removal of files and folders of one repository together.
// None may be inside another one.
func (s *Space) DeleteAll(ctx context.Context, paths []string) error {
	pl, err := s.place(ctx, paths[0])
	if err != nil {
		return err
	}
	root := strings.TrimSuffix(paths[0], "/"+pl.rel)
	var edits []gitrepo.Edit
	gone := map[string]int{}
	for _, p := range paths {
		if len(s.Held(p)) > 0 {
			return ErrMounted
		}
		list, err := s.removal(ctx, p)
		if err != nil {
			return err
		}
		for _, e := range list {
			if e.Delete { // Which folders must be kept depends on all the paths.
				edits = append(edits, e)
			}
		}
		gone[parentOf(p)]++
	}
	for dir, count := range gone {
		if dir != root && len(pl.tree.children[strings.TrimPrefix(dir, root+"/")]) == count {
			edits = append(edits, gitrepo.Edit{Path: dir + "/" + Keep})
		}
	}
	message := "Supprime " + path.Base(paths[0])
	if len(paths) > 1 {
		message = fmt.Sprintf("Supprime %d éléments par lot", len(paths))
	}
	return s.apply(ctx, root, message, edits...)
}

// removal lists the edits that remove a file or folder, by virtual paths.
func (s *Space) removal(ctx context.Context, p string) ([]gitrepo.Edit, error) {
	if err := manifest.ValidatePath(p); err != nil {
		return nil, ErrReadOnly
	}
	if s.Problem != nil { // What the folder is used for is unknown.
		return nil, s.Problem
	}
	pl, err := s.place(ctx, p)
	if err != nil {
		return nil, err
	}
	dir := parentOf(p)
	var edits []gitrepo.Edit
	alone := dir != ""
	for _, f := range pl.tree.files {
		if f.Path == pl.rel || strings.HasPrefix(f.Path, pl.rel+"/") {
			edits = append(edits, gitrepo.Edit{Path: dir + "/" + path.Base(p) + strings.TrimPrefix(f.Path, pl.rel), Blob: f.Blob, Delete: true})
		} else if parent := path.Dir(pl.rel); strings.HasPrefix(f.Path, parent+"/") || parent == "." {
			alone = false
		}
	}
	if len(edits) == 0 {
		return nil, ErrNotFound
	}
	if alone { // The parent folder must not vanish.
		edits = append(edits, gitrepo.Edit{Path: dir + "/" + Keep})
	}
	return edits, nil
}

// Free checks that a mount can be created at a path.
func (m *Manager) Free(ctx context.Context, name, p string) error {
	s, err := m.Open(ctx, name)
	if err != nil {
		return err
	}
	if r, ok := s.Root(p); ok && !r.Space && r.Path != p {
		return fmt.Errorf("%s est déjà partagé ou monté comme un tout : créer ce dossier ailleurs, ou retirer d'abord %s du partage", r.Path, r.Path)
	}
	return s.free(ctx, p)
}

// AddRepository commits a manifest with a separate repository mounted at
// mt.Path: a copy of mt.URL, or a new one if it is empty. It is not approved.
func (m *Manager) AddRepository(ctx context.Context, name string, mt manifest.Mount) error {
	if err := m.Free(ctx, name, mt.Path); err != nil {
		return err
	}
	mt.Provider, mt.Repository = manifest.ProviderRepository, strings.ToLower(rand.Text())
	if _, err := manifest.MountRoot(mt); err != nil {
		return err
	}
	repo, err := m.Repo(name)
	if err != nil {
		return err
	}
	sub := repo.Sub(mt.Repository)
	if mt.URL != "" {
		err = sub.Mirror(ctx, mt.URL)
	} else {
		_, err = gitrepo.Init(ctx, sub.Dir, map[string]string{"README.md": "# " + path.Base(mt.Path) + "\n"})
	}
	if err == nil {
		err = m.AddMount(ctx, name, mt)
	}
	if err != nil { // Nothing refers to it yet.
		return errors.Join(err, os.RemoveAll(sub.Dir))
	}
	return nil
}

// Refresh updates the copy of a mounted repository from its address.
func (m *Manager) Refresh(ctx context.Context, name string, mt *manifest.Mount) error {
	repo, err := m.Repo(name)
	if err != nil {
		return err
	}
	return repo.Sub(mt.Repository).Mirror(ctx, mt.URL)
}
