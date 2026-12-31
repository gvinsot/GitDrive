package server

import (
	"context"
	"errors"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// worker follows one cloud root under one version of the policy.
type worker struct {
	policy string
	cancel context.CancelFunc
}

// superviseCloud keeps exactly one worker per active cloud root, so a slow
// source delays neither the others nor the local repositories.
func (s *Server) superviseCloud(ctx context.Context) error {
	names, err := s.control.Workspaces(ctx)
	if err != nil {
		return err
	}
	wanted := map[string]bool{}
	for _, ws := range names {
		policy, err := s.control.Policy(ctx, ws)
		if err != nil {
			return err
		}
		for _, r := range cloudRoots(policy) {
			key := ws + "\x00" + r.Path
			wanted[key] = true
			if w, ok := s.workers[key]; ok {
				if w.policy == policy.Hash() {
					continue
				}
				w.cancel()
			}
			wctx, cancel := context.WithCancel(ctx)
			s.workers[key] = worker{policy.Hash(), cancel}
			s.running.Go(func() {
				for {
					wait := s.cloudStep(wctx, ws, policy, r)
					select {
					case <-wctx.Done():
						return
					case <-time.After(wait):
					}
				}
			})
		}
	}
	for key, w := range s.workers {
		if !wanted[key] {
			w.cancel()
			delete(s.workers, key)
		}
	}
	return nil
}

func cloudRoots(policy *manifest.Manifest) []manifest.Root {
	var out []manifest.Root
	for _, r := range policy.Roots() {
		if r.Remote() && r.NamesVisible() {
			out = append(out, r)
		}
	}
	return out
}

// Accounts returns the connected accounts, shared with the console so that
// rotated tokens have a single user. The key is loaded on first use: it may be
// created while running, by this call if create is set.
func (s *Server) Accounts(ctx context.Context, create bool) (*cloud.Accounts, error) {
	s.accountsMu.Lock()
	defer s.accountsMu.Unlock()
	if s.accounts == nil {
		accounts, _, err := cloud.LoadAccounts(ctx, s.control, s.cfg.KeyFile, create)
		if err != nil {
			return nil, err
		}
		s.accounts = accounts
	}
	return s.accounts, nil
}

func (s *Server) openAccount(ctx context.Context, m *manifest.Mount) (cloud.Connector, error) {
	// Before the key: without any account, there may be none.
	if _, err := s.control.Account(ctx, m.Account); err != nil {
		return nil, err
	}
	accounts, err := s.Accounts(ctx, false)
	if err != nil {
		return nil, err
	}
	return accounts.Open(ctx, m.Provider, m.Account, m.DriveID)
}

// volume opens a mounted folder for a change.
func (s *Server) volume(ctx context.Context, m *manifest.Mount) (*cloud.Volume, error) {
	accounts, err := s.Accounts(ctx, false)
	if err != nil {
		return nil, err
	}
	return accounts.Volume(ctx, m)
}

// copySource opens a mounted folder to copy from it.
func (s *Server) copySource(ctx context.Context, m *manifest.Mount) (*cloud.Volume, error) {
	accounts, err := s.Accounts(ctx, false)
	if err != nil {
		return nil, err
	}
	return accounts.Source(ctx, m)
}

// cloudStep polls a root, then reads pending contents until the next poll is
// due. It returns the time to wait before the next step.
func (s *Server) cloudStep(ctx context.Context, ws string, policy *manifest.Manifest, root manifest.Root) time.Duration {
	s.mu.RLock()
	x := s.indexes[ws]
	s.mu.RUnlock()
	if x == nil {
		return s.cfg.SyncInterval
	}
	r := &index.Remote{Index: x, Root: root, PolicyHash: policy.Hash(), Now: time.Now}
	next := time.Now().Add(s.cfg.CloudInterval)
	conn, err := s.openAccount(ctx, root.Mount())
	if err == nil {
		err = r.Poll(ctx, conn)
	}
	if err == nil {
		_, err = r.Extract(ctx, conn, next)
		if err == nil {
			return max(0, time.Until(next))
		}
		// The access itself was just confirmed: only a revocation blocks.
		if !errors.Is(err, cloud.ErrRevoked) {
			return s.cloudRetry(ctx, ws, root, err, next)
		}
	}
	if ctx.Err() != nil || errors.Is(err, index.ErrPolicyChanged) {
		return s.cfg.SyncInterval
	}
	reason := index.SourceFailing
	switch {
	case errors.Is(err, control.ErrNotFound):
		reason = index.SourceNotConnected
	case errors.Is(err, index.ErrGone):
		reason = index.SourceGone
	case errors.Is(err, cloud.ErrRevoked):
		reason = index.SourceRevoked
	}
	if ferr := r.Fail(ctx, reason); ferr != nil && !errors.Is(ferr, index.ErrPolicyChanged) {
		err = errors.Join(err, ferr)
	}
	return s.cloudRetry(ctx, ws, root, err, next)
}

func (s *Server) cloudRetry(ctx context.Context, ws string, root manifest.Root, err error, next time.Time) time.Duration {
	if ctx.Err() == nil && !errors.Is(err, index.ErrPolicyChanged) {
		s.cfg.Logger.Warn("cloud source failed", "workspace", ws, "root", root.Path, "error", err)
	}
	wait := max(time.Until(next), s.cfg.SyncInterval)
	var limited *cloud.RateLimitError
	if errors.As(err, &limited) {
		wait = max(wait, limited.After)
	}
	return wait
}
