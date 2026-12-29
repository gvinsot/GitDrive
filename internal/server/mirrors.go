package server

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// mirrorTime bounds one update, so that a slow host does not stop the others.
const mirrorTime = 10 * time.Minute

// runMirrors updates the copies of remote repositories until the context ends.
// The index then follows them as it does for local commits.
func (s *Server) runMirrors(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.updateMirrors(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Logger.Error("repository update failed", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(s.cfg.CloudInterval):
		}
	}
}

// updateMirrors updates the repositories of the approved policies once.
func (s *Server) updateMirrors(ctx context.Context) error {
	names, err := s.control.Workspaces(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, ws := range names {
		policy, err := s.control.Policy(ctx, ws)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		repo := gitrepo.Repo{Dir: filepath.Join(s.cfg.ReposDir, ws)}
		for _, r := range policy.Roots() {
			if r.Provider != manifest.ProviderRepository || r.Mount().URL == "" {
				continue
			}
			step, cancel := context.WithTimeout(ctx, mirrorTime)
			err := repo.Sub(r.Mount().Repository).Mirror(step, r.Mount().URL)
			cancel()
			if err != nil && ctx.Err() == nil {
				s.cfg.Logger.Warn("repository not updated", "workspace", ws, "root", r.Path, "error", err)
			}
		}
	}
	return errors.Join(errs...)
}
