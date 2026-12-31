package workspace

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// MoveSource is a committed tree and a shared cat-file process for a batch.
// All paths are relative to the repository's virtual root.
type MoveSource struct {
	copying  bool
	root     string
	tree     *Tree
	repo     gitrepo.Repo
	selected []string
	expected map[string]string
	*gitrepo.BlobReader
}

// MoveSource opens the repository containing p under the approved policy, to
// move files from it or, if copying is set, to leave them there.
func (s *Space) MoveSource(ctx context.Context, p string, copying bool) (*MoveSource, error) {
	pl, err := s.place(ctx, p)
	if err != nil {
		return nil, err
	}
	if pl.readOnly && !copying {
		return nil, ErrReadOnly
	}
	blobs, err := pl.repo.Blobs(ctx)
	if err != nil {
		return nil, err
	}
	return &MoveSource{copying: copying, root: strings.TrimSuffix(p, "/"+pl.rel), tree: pl.tree, repo: pl.repo, expected: map[string]string{}, BlobReader: blobs}, nil
}

// Walk visits only selected paths, including hidden files and placeholders.
// Unlike List, it neither sorts nor merges in mounts.
func (m *MoveSource) Walk(p string, folder bool, visit func(Entry) error) error {
	rel, ok := strings.CutPrefix(p, m.root+"/")
	if !ok || rel == "" {
		return ErrNotFound
	}
	m.selected = append(m.selected, rel)
	var walk func(string, bool) error
	walk = func(at string, dir bool) error {
		f, file := m.tree.files[at]
		children, exists := m.tree.children[at]
		if dir && !exists || !dir && !file {
			return ErrNotFound
		}
		if file {
			m.expected[at] = f.Blob
		}
		if err := visit(Entry{Name: path.Base(at), Path: m.root + "/" + at, Folder: dir, Blob: f.Blob, Size: f.Size}); err != nil {
			return err
		}
		for name, isDir := range children {
			if err := walk(at+"/"+name, isDir); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(rel, folder)
}

// Check rejects a dirty or incomplete selection before any upload.
func (m *MoveSource) Check(ctx context.Context) error {
	return m.repo.CheckMove(ctx, m.selected, m.expected, !m.copying)
}

// ApplyMoves commits all edits for one repository together. Preserve parents
// whose last children are all moved by this batch. Nothing is removed by a copy.
func (s *Space) ApplyMoves(ctx context.Context, message string, edits []gitrepo.Edit, removed []string) error {
	pl, err := s.place(ctx, edits[0].Path)
	if err != nil {
		return err
	}
	root := strings.TrimSuffix(edits[0].Path, "/"+pl.rel)
	var selected []string
	expected := map[string]string{}
	removedCount := map[string]int{}
	for _, p := range removed {
		removedCount[parentOf(p)]++
		selected = append(selected, strings.TrimPrefix(p, root+"/"))
	}
	for dir, count := range removedCount {
		if dir == root {
			continue
		}
		rel := strings.TrimPrefix(dir, root+"/")
		if len(pl.tree.children[rel]) == count {
			edits = append(edits, gitrepo.Edit{Path: dir + "/" + Keep})
		}
	}
	for _, e := range edits {
		if e.Delete {
			expected[strings.TrimPrefix(e.Path, root+"/")] = e.Blob
		}
		r, ok := s.Root(e.Path)
		if !ok || !r.Writable() || r.Remote() || (r.Provider == manifest.ProviderRepository && r.Path != root) ||
			(r.Provider == manifest.ProviderGit && root != "") {
			return ErrReadOnly
		}
	}
	if len(selected) > 0 {
		if err := pl.repo.CheckMove(ctx, selected, expected, true); err != nil {
			return err
		}
	}
	return s.apply(ctx, root, message, edits...)
}

// Renaming gives another name to a file or a folder, which stays in its folder.
type Renaming struct{ Path, Name string }

// Target is the new path.
func (r Renaming) Target() string { return manifest.Join(parentOf(r.Path), r.Name) }

// RenameAll commits renamings in one repository together. None may be inside
// another one, nor take a name that another one leaves.
func (s *Space) RenameAll(ctx context.Context, list []Renaming) error {
	pl, err := s.place(ctx, list[0].Path)
	if err != nil {
		return err
	}
	root := strings.TrimSuffix(list[0].Path, "/"+pl.rel)
	var edits []gitrepo.Edit
	var selected []string
	expected := map[string]string{}
	for _, r := range list {
		if len(s.Held(r.Path)) > 0 {
			return ErrMounted
		}
		former, err := s.removal(ctx, r.Path)
		if err != nil {
			return err
		}
		for _, e := range slices.DeleteFunc(former, func(e gitrepo.Edit) bool { return !e.Delete }) {
			edits = append(edits, e, gitrepo.Edit{Path: r.Target() + strings.TrimPrefix(e.Path, r.Path), Source: e.Blob})
			expected[strings.TrimPrefix(e.Path, root+"/")] = e.Blob
		}
		selected = append(selected, strings.TrimPrefix(r.Path, root+"/"))
	}
	if err := pl.repo.CheckMove(ctx, selected, expected, true); err != nil {
		return err
	}
	message := "Renomme " + path.Base(list[0].Path)
	if len(list) > 1 {
		message = fmt.Sprintf("Renomme %d éléments par lot", len(list))
	}
	return s.apply(ctx, root, message, edits...)
}
