package workspace

import (
	"context"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Version is a content that a file has, or had. It is read as a file found by
// File.
type Version struct {
	Entry
	Commit, Author, Message string
}

// View reads the current state of a workspace as its approved policy describes
// it, whatever the committed manifest says.
func (m *Manager) View(ctx context.Context, policy *manifest.Manifest) (*Space, error) {
	s, err := m.Open(ctx, policy.Workspace)
	if err != nil {
		return nil, err
	}
	s.Manifest, s.Problem = policy, nil
	return s, nil
}

// History lists the versions of an existing file, the current one first. more
// is true if there are older ones than those that limit commits hold.
func (s *Space) History(ctx context.Context, p string, limit int) (out []Version, more bool, err error) {
	e, err := s.File(ctx, p)
	if err != nil {
		return nil, false, err
	}
	pl, err := s.place(ctx, p)
	if err != nil {
		return nil, false, err
	}
	list, more, err := pl.repo.History(ctx, pl.tree.Commit, pl.rel, limit)
	if err != nil {
		return nil, false, err
	}
	if len(list) == 0 || list[0].Blob != e.Blob { // The file exists: it has a version.
		out = append(out, Version{Entry: *e})
	}
	for _, v := range list {
		at := Version{Entry: *e, Commit: v.Commit, Author: v.Author, Message: v.Message}
		at.Blob, at.Size, at.Modified = v.Blob, v.Size, v.Time
		out = append(out, at)
	}
	return out, more, nil
}
