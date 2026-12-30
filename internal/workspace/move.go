package workspace

import (
	"context"
	"path"
	"strings"

	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// MoveSource is a committed tree and a shared cat-file process for a batch.
// All paths are relative to the repository's virtual root.
type MoveSource struct {
	root     string
	tree     *Tree
	repo     gitrepo.Repo
	selected []string
	expected map[string]string
	*gitrepo.BlobReader
}

// MoveSource opens the repository containing p under the approved policy.
func (s *Space) MoveSource(ctx context.Context, p string) (*MoveSource, error) {
	pl, err := s.place(ctx, p)
	if err != nil {
		return nil, err
	}
	if pl.readOnly {
		return nil, ErrReadOnly
	}
	blobs, err := pl.repo.Blobs(ctx)
	if err != nil {
		return nil, err
	}
	return &MoveSource{root: strings.TrimSuffix(p, "/"+pl.rel), tree: pl.tree, repo: pl.repo, expected: map[string]string{}, BlobReader: blobs}, nil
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
	return m.repo.CheckMove(ctx, m.selected, m.expected)
}

// ApplyMoves commits all edits for one repository together. Preserve parents
// whose last children are all moved by this batch.
func (s *Space) ApplyMoves(ctx context.Context, edits []gitrepo.Edit, removed []string) error {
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
		if err := pl.repo.CheckMove(ctx, selected, expected); err != nil {
			return err
		}
	}
	return s.apply(ctx, root, "Déplace des éléments par lot", edits...)
}
