package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/jobs"
)

// Views of read_result.
const (
	ViewGroups  = "groups"
	ViewMatches = "matches"
	ViewErrors  = "errors"
	ViewSources = "sources"
	ViewItems   = "items"
)

// JobRequest designates a job.
type JobRequest struct {
	JobID string `json:"job_id" jsonschema:"identifiant renvoyé par start_job"`
}

// Coverage tells what a result is based on.
type Coverage struct {
	IndexAsOf       string `json:"index_as_of,omitempty"`
	IndexGeneration int64  `json:"index_generation,omitempty"`
	Selected        int    `json:"selected_files"`
	Processed       int    `json:"processed_files"`
	Failed          int    `json:"failed_files"`
	Skipped         int    `json:"skipped_files,omitempty" jsonschema:"move, copy, rename et delete : éléments laissés tels quels"`
	Withdrawn       int    `json:"withdrawn_files" jsonschema:"documents devenus inaccessibles depuis la sélection, exclus du résultat"`
	Remaining       int    `json:"remaining_files"`
}

// JobWarning signals a limit of a result.
type JobWarning struct {
	Code    string `json:"code"`
	Files   int    `json:"files,omitempty"`
	Message string `json:"message"`
}

// JobStatus is the output of get_job and cancel_job.
type JobStatus struct {
	JobID     string       `json:"job_id"`
	Operation string       `json:"operation"`
	Status    string       `json:"status" jsonschema:"queued, running, paused, completed, partial, failed ou cancelled"`
	Reason    string       `json:"reason,omitempty"`
	Coverage  Coverage     `json:"coverage"`
	CreatedAt string       `json:"created_at"`
	UpdatedAt string       `json:"updated_at"`
	ExpiresAt string       `json:"expires_at"`
	PollAfter int          `json:"poll_after_seconds,omitempty" jsonschema:"délai conseillé avant le prochain get_job ; absent si le lot est terminé"`
	Warnings  []JobWarning `json:"warnings"`
}

// ResultRequest is the input of read_result.
type ResultRequest struct {
	JobID   string `json:"job_id"`
	View    string `json:"view,omitempty" jsonschema:"groups (inventory, par défaut), matches (find_terms, par défaut), items (move, copy, rename et delete, par défaut : chaque élément, dans l'ordre de la demande), errors (documents ou éléments non traités et motifs) ou sources (documents pris en compte)"`
	GroupID string `json:"group_id,omitempty" jsonschema:"inventory, vue sources : documents de ce groupe"`
	Cursor  string `json:"cursor,omitempty"`
	Limit   int    `json:"limit,omitempty" jsonschema:"20 par défaut, 100 au maximum"`
}

// ResultGroup is a line of an inventory.
type ResultGroup struct {
	ID            string  `json:"group_id"`
	Extension     *string `json:"extension,omitempty"`
	ModifiedMonth *string `json:"modified_month,omitempty"`
	Provider      *string `json:"provider,omitempty"`
	Files         int     `json:"files"`
	KnownBytes    int64   `json:"known_bytes"`
	UnknownSizes  int     `json:"unknown_sizes"`
}

// TermHits gives the occurrences of an expression in a document.
type TermHits struct {
	Term        string    `json:"term"`
	Occurrences int       `json:"occurrences"`
	Passages    []Locator `json:"passages,omitempty" jsonschema:"premières positions, à lire avec fetch"`
	Truncated   bool      `json:"passages_truncated,omitempty" jsonschema:"d'autres occurrences existent dans ce document"`
}

// ResultDocument is a document of a result.
type ResultDocument struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	Path        string     `json:"path"`
	URL         string     `json:"url"`
	Version     string     `json:"version" jsonschema:"version examinée"`
	Outdated    bool       `json:"outdated,omitempty" jsonschema:"le document a changé depuis : les positions peuvent être fausses"`
	Reason      string     `json:"reason,omitempty"`
	Occurrences int        `json:"occurrences,omitempty"`
	Terms       []TermHits `json:"terms,omitempty"`
}

// Matches sums up a find_terms job.
type Matches struct {
	Examined    int `json:"documents_examined"`
	Matched     int `json:"documents_matched"`
	Occurrences int `json:"occurrences" jsonschema:"dans les documents retenus"`
}

// Result is the output of read_result.
type Result struct {
	JobID      string           `json:"job_id"`
	Status     string           `json:"status"`
	View       string           `json:"view"`
	Complete   bool             `json:"complete" jsonschema:"vrai si toute la sélection a été traitée"`
	Coverage   Coverage         `json:"coverage"`
	Matches    *Matches         `json:"matches,omitempty"`
	Groups     []ResultGroup    `json:"groups,omitempty"`
	Documents  []ResultDocument `json:"documents,omitempty"`
	Items      []ItemResult     `json:"items,omitempty"`
	Warnings   []JobWarning     `json:"warnings"`
	NextCursor *string          `json:"next_cursor"`
}

var errExpired = fail(CodeResultExpired, "résultat expiré, relancer le traitement avec une nouvelle sélection")

// openJob returns a view of a job of the connection, after withdrawing what it
// may no longer see. unverified accepts that a source cannot confirm the
// access now: only the state of the job may then be shown.
func (s *Service) openJob(ctx context.Context, ss *session, id string, unverified bool) (*jobs.Snapshot, error) {
	store := s.jobs(ss.conn.Workspace)
	job, err := store.Get(ctx, ss.conn.ID, id)
	if errors.Is(err, control.ErrNotFound) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if !s.now().Before(job.Expires) {
		return nil, errExpired
	}
	// What was done to an item stays true, whether it can still be seen or not.
	if !writes(job.Operation) {
		if err := s.refresh(ctx, ss, job); err != nil {
			var known *Error
			if !unverified || !errors.As(err, &known) || known.Code != CodeSourceUnavailable {
				return nil, err
			}
		}
	}
	snap, err := store.Snapshot(ctx, ss.conn.ID, id)
	if err == nil && snap.State == jobs.Expired {
		snap.Close()
		return nil, errExpired
	}
	return snap, err
}

func summarize(ctx context.Context, v *jobs.Snapshot) (c Coverage, t jobs.Totals, warnings []JobWarning, err error) {
	if t, err = v.Totals(ctx); err != nil {
		return c, t, nil, err
	}
	c = Coverage{Selected: t.Selected, Processed: t.Done, Failed: t.Failed, Skipped: t.Skipped, Withdrawn: t.Withdrawn,
		Remaining: t.Selected - t.Done - t.Failed - t.Skipped - t.Withdrawn}
	warnings = []JobWarning{}
	writing := writes(v.Operation)
	if v.Selected && !writing {
		c.IndexAsOf, c.IndexGeneration = v.AsOf.UTC().Format(time.RFC3339), v.Generation
	}
	switch {
	case v.Active():
		warnings = append(warnings, JobWarning{Code: "NOT_FINISHED", Files: c.Remaining, Message: "lot en cours : résultat provisoire et incomplet"})
	case v.State == jobs.Cancelled || v.State == jobs.Failed:
		warnings = append(warnings, JobWarning{Code: "INTERRUPTED", Files: c.Remaining, Message: "lot interrompu : résultat incomplet, à des fins de diagnostic"})
	}
	if t.Withdrawn > 0 {
		warnings = append(warnings, JobWarning{Code: "WITHDRAWN", Files: t.Withdrawn, Message: "documents devenus inaccessibles, exclus du résultat"})
	}
	message := "documents non traités, voir la vue errors"
	if writing {
		message = "éléments non traités, voir la vue errors ; une fois la cause corrigée, start_job avec retry_of ne reprend qu’eux"
	}
	reasons, err := v.Reasons(ctx)
	for _, r := range reasons {
		warnings = append(warnings, JobWarning{Code: r.Code, Files: r.Files, Message: message})
	}
	if t.Skipped > 0 {
		warnings = append(warnings, JobWarning{Code: "SKIPPED", Files: t.Skipped, Message: "éléments laissés tels quels, voir la vue errors"})
	}
	if v.Unsynced {
		warnings = append(warnings, JobWarning{Code: CodeIndexIncomplete, Message: notIndexed.Message})
	}
	return c, t, warnings, err
}

// Job implements get_job.
func (s *Service) Job(ctx context.Context, conn *control.Connection, req JobRequest) (*JobStatus, error) {
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	v, err := s.openJob(ctx, ss, req.JobID, true)
	if err != nil {
		return nil, err
	}
	defer v.Close()
	out := &JobStatus{JobID: v.ID, Operation: v.Operation, Status: v.State, Reason: v.Reason,
		CreatedAt: v.Created.UTC().Format(time.RFC3339), UpdatedAt: v.Updated.UTC().Format(time.RFC3339),
		ExpiresAt: v.Expires.UTC().Format(time.RFC3339)}
	if out.Coverage, _, out.Warnings, err = summarize(ctx, v); err != nil {
		return nil, err
	}
	switch {
	case writes(v.Operation) && v.State == jobs.Paused:
		out.PollAfter = max(5, int(v.Resume.Sub(s.now())/time.Second)+1)
	case writes(v.Operation) && v.Active():
		out.PollAfter = 2 + out.Coverage.Remaining/10
	case v.State == jobs.Paused:
		out.PollAfter = 60
	case v.Active():
		out.PollAfter = 2 + min(out.Coverage.Remaining/2000, 28)
	}
	return out, nil
}

// Cancel implements cancel_job. Cancelling a finished job changes nothing.
func (s *Service) Cancel(ctx context.Context, conn *control.Connection, req JobRequest) (*JobStatus, error) {
	store := s.jobs(conn.Workspace)
	if store == nil {
		return nil, errNotFound
	}
	// Stopping must work even while a source prevents reading the results.
	job, err := store.Get(ctx, conn.ID, req.JobID)
	if errors.Is(err, control.ErrNotFound) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := store.Stop(ctx, job.ID, jobs.Cancelled, ReasonByClient); err != nil && !errors.Is(err, jobs.ErrNotActive) {
		return nil, err
	}
	return s.Job(ctx, conn, req)
}

// Result implements read_result.
func (s *Service) Result(ctx context.Context, conn *control.Connection, req ResultRequest) (*Result, error) {
	limit, err := checkLimit(req.Limit, DefaultItems, MaxItems, "limit")
	if err != nil {
		return nil, err
	}
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	v, err := s.openJob(ctx, ss, req.JobID, false)
	if err != nil {
		return nil, err
	}
	defer v.Close()
	var start StartRequest
	if err := json.Unmarshal(v.Request, &start); err != nil {
		return nil, err
	}
	op := start.Operation

	view := req.View
	if view == "" {
		switch view = ViewGroups; {
		case op.Type == OpFindTerms:
			view = ViewMatches
		case writes(op.Type):
			view = ViewItems
		}
	}
	switch {
	case view == ViewErrors || view == ViewSources && !writes(op.Type):
	case view == ViewItems && writes(op.Type):
	case view == ViewGroups && op.Type == OpInventory:
	case view == ViewMatches && op.Type == OpFindTerms:
	default:
		return nil, fail(CodeInvalidArgument, "vue inconnue pour l’opération %s", op.Type)
	}
	if req.GroupID != "" && (view != ViewSources || op.Type != OpInventory) {
		return nil, fail(CodeInvalidArgument, "group_id s’emploie avec la vue sources d’un inventaire")
	}
	// The results are frozen: a cursor outlives a change of the index, but not
	// a change of the results.
	fp := ss.fingerprint("read_result", []any{v.ID, view, req.GroupID})
	off, err := s.offset(v.Revision, fp, req.Cursor)
	if err != nil {
		return nil, err
	}
	out := &Result{JobID: v.ID, Status: v.State, View: view, Complete: v.State == jobs.Completed}
	var totals jobs.Totals
	if out.Coverage, totals, out.Warnings, err = summarize(ctx, v); err != nil {
		return nil, err
	}
	if op.Type == OpFindTerms {
		out.Matches = &Matches{Examined: totals.Done, Matched: totals.Matched, Occurrences: totals.Occurrences}
	}

	var groups []jobs.Group
	if view == ViewGroups || req.GroupID != "" {
		if groups, err = v.Groups(ctx, op.GroupBy); err != nil {
			return nil, err
		}
	}
	more := false
	if writes(op.Type) {
		items, err := v.Items(ctx, view == ViewErrors, limit+1, off)
		if err != nil {
			return nil, err
		}
		more = len(items) > limit
		for _, it := range items[:min(limit, len(items))] {
			r, err := ss.itemResult(ctx, it)
			if err != nil {
				return nil, err
			}
			out.Items = append(out.Items, *r)
		}
	} else if view == ViewGroups {
		groups = groups[min(off, len(groups)):]
		more = len(groups) > limit
		for _, g := range groups[:min(limit, len(groups))] {
			out.Groups = append(out.Groups, resultGroup(op.GroupBy, g))
		}
	} else {
		f := jobs.Filter{State: jobs.DocDone, Matched: view == ViewMatches}
		if view == ViewErrors {
			f.State = jobs.DocFailed
		}
		if req.GroupID != "" {
			i := slices.IndexFunc(groups, func(g jobs.Group) bool { return groupID(op.GroupBy, g.Values) == req.GroupID })
			if i < 0 {
				return nil, errNotFound
			}
			f.By, f.Values = op.GroupBy, groups[i].Values
		}
		docs, err := v.Documents(ctx, f, limit+1, off)
		if err != nil {
			return nil, err
		}
		more = len(docs) > limit
		for _, d := range docs[:min(limit, len(docs))] {
			r, err := ss.resultDocument(ctx, d, op.Terms)
			if err != nil {
				return nil, err
			}
			out.Documents = append(out.Documents, *r)
		}
	}
	for {
		n := len(out.Groups) + len(out.Documents) + len(out.Items)
		out.NextCursor = nil
		if more {
			out.NextCursor = s.nextCursor(v.Revision, fp, off+n)
		}
		if fits(out) {
			return out, nil
		}
		if n <= 1 {
			return nil, fail(CodeInternal, "résultat trop volumineux")
		}
		out.Groups, out.Documents, more = out.Groups[:len(out.Groups)*3/4], out.Documents[:len(out.Documents)*3/4], true
		out.Items = out.Items[:len(out.Items)*3/4]
	}
}

// itemResult completes the outcome of an item with its current location, which
// the job does not store.
func (ss *session) itemResult(ctx context.Context, it jobs.Item) (*ItemResult, error) {
	out := &ItemResult{ID: it.ID, Kind: kindOf(it.ID), Version: it.Version, Status: it.State, Reason: it.Reason, NewID: it.NewID}
	id := it.ID
	if it.State == jobs.ItemDone && it.NewID != "" {
		id = it.NewID
	}
	var p, root string
	err := ss.tx.QueryRowContext(ctx, `SELECT path, root FROM documents WHERE id = ?1 UNION ALL SELECT path, root FROM folders WHERE id = ?1`, id).Scan(&p, &root)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if r, ok := ss.roots[root]; ok && r.NamesVisible() && ss.available(r) == nil {
		out.Path = p
	}
	return out, nil
}

func groupID(by, values []string) string {
	b, _ := json.Marshal([]any{by, values})
	sum := sha256.Sum256(b)
	return "grp_" + hex.EncodeToString(sum[:8])
}

func resultGroup(by []string, g jobs.Group) ResultGroup {
	out := ResultGroup{ID: groupID(by, g.Values), Files: g.Files, KnownBytes: g.KnownBytes, UnknownSizes: g.UnknownSizes}
	for i, name := range by {
		switch name {
		case jobs.ByExtension:
			out.Extension = &g.Values[i]
		case jobs.ByMonth:
			out.ModifiedMonth = &g.Values[i]
		case jobs.ByProvider:
			out.Provider = &g.Values[i]
		}
	}
	return out
}

// resultDocument completes a contribution with the current name and location,
// which the job does not store.
func (ss *session) resultDocument(ctx context.Context, d jobs.Document, terms []string) (*ResultDocument, error) {
	out := &ResultDocument{ID: d.ID, Version: d.Version, Reason: d.Reason, Occurrences: d.Occurrences}
	var current string
	err := ss.tx.QueryRowContext(ctx, `SELECT name, path, version, url FROM documents WHERE id = ?`, d.ID).
		Scan(&out.Title, &out.Path, &current, &out.URL)
	if errors.Is(err, sql.ErrNoRows) {
		// Another call saw a newer index than this one.
		return nil, &Error{Code: CodeIndexIncomplete, Message: "index modifié pendant la lecture, réessayer", Retryable: true, RetryAfter: 1}
	}
	if err != nil {
		return nil, err
	}
	out.Outdated = current != d.Version
	if out.URL == "" {
		out.URL = documentURL(ss.conn.Workspace, out.Path, d.Version)
	}
	if d.Detail == "" {
		return out, nil
	}
	var found []termResult
	if err := json.Unmarshal([]byte(d.Detail), &found); err != nil {
		return nil, err
	}
	for i, r := range found {
		if r.Count > 0 && i < len(terms) {
			out.Terms = append(out.Terms, TermHits{terms[i], r.Count, r.Passages, r.Count > len(r.Passages)})
		}
	}
	return out, nil
}
