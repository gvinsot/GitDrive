package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"iter"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/jobs"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Operations of a job. The last four change files, see batch.go.
const (
	OpInventory = "inventory"
	OpFindTerms = "find_terms"
	OpMove      = "move"
	OpCopy      = "copy"
	OpRename    = "rename"
	OpDelete    = "delete"
)

// Limits of jobs.
const (
	MaxJobFiles   = 200_000
	MaxActiveJobs = 10
	maxTerms      = 20
	maxTermRunes  = 200
	maxKeyRunes   = 128
	// maxPassages is the number of positions kept for a term in a document.
	maxPassages = 5
)

// Reasons why a document could not be examined by a job, besides those of the
// extractors.
const (
	ReasonVersionChanged = "VERSION_CHANGED"
	ReasonNotRead        = "TEXT_NOT_READ_YET"
)

// Reasons why a job stopped.
const (
	ReasonConnectionClosed = "CONNECTION_CLOSED"
	ReasonByClient         = "CANCELLED_BY_CLIENT"
)

// Selection designates the documents of a job.
type Selection struct {
	FolderIDs   []string `json:"folder_ids,omitempty" jsonschema:"dossiers, avec tous leurs descendants"`
	Filters     *Filters `json:"filters,omitempty" jsonschema:"seulement avec folder_ids"`
	DocumentIDs []string `json:"document_ids,omitempty" jsonschema:"documents précis, à la place de folder_ids"`
}

// Operation is what a job computes.
type Operation struct {
	Type          string   `json:"type" jsonschema:"inventory (compter les fichiers), find_terms (chercher des expressions dans chaque texte), move (déplacer), copy (copier), rename (renommer sur place) ou delete (supprimer) ; les quatre derniers exigent content.write"`
	GroupBy       []string `json:"group_by,omitempty" jsonschema:"inventory : une ou plusieurs dimensions parmi extension, modified_month et provider"`
	Terms         []string `json:"terms,omitempty" jsonschema:"find_terms : 1 à 20 expressions littérales, cherchées aussi à l'intérieur des mots ; les accents comptent"`
	CaseSensitive bool     `json:"case_sensitive,omitempty" jsonschema:"find_terms : distinguer majuscules et minuscules, faux par défaut"`
	Match         string   `json:"match,omitempty" jsonschema:"find_terms : any (au moins une expression, par défaut) ou all (toutes)"`

	DestinationFolderID string `json:"destination_folder_id,omitempty" jsonschema:"move et copy : dossier de destination, obligatoire"`
	Conflict            string `json:"conflict,omitempty" jsonschema:"move, copy et rename, si le nom est déjà pris : error (l'élément échoue, par défaut) ou skip (il est ignoré) ; rien n'est jamais écrasé"`
}

// writes reports whether a job changes files.
func writes(operation string) bool {
	return operation == OpMove || operation == OpCopy || operation == OpRename || operation == OpDelete
}

// JobItem is a file or a folder that a job changes.
type JobItem struct {
	ID      string `json:"id" jsonschema:"identifiant du fichier ou du dossier, qui est traité avec tout son contenu"`
	Version string `json:"version,omitempty" jsonschema:"version attendue, facultative en simulation seulement : donnée par list_files pour un fichier, et par la simulation pour un fichier ou un dossier"`
	Kind    string `json:"kind,omitempty" jsonschema:"file ou folder ; vérifié s'il est donné"`
	NewName string `json:"new_name,omitempty" jsonschema:"rename seulement, obligatoire : nouveau nom, avec son extension et sans dossier"`
}

// StartRequest is the input of start_job.
type StartRequest struct {
	Selection      Selection `json:"selection,omitzero" jsonschema:"inventory et find_terms ; move et copy acceptent document_ids, dans leur version indexée au lancement"`
	Items          []JobItem `json:"items,omitempty" jsonschema:"move, copy, rename et delete : 1 à 100 éléments, à la place de selection ; obligatoire pour renommer ou supprimer"`
	Operation      Operation `json:"operation,omitzero" jsonschema:"obligatoire, sauf avec retry_of"`
	RetryOf        string    `json:"retry_of,omitempty" jsonschema:"lot move, copy, rename ou delete terminé dont il faut reprendre les seuls éléments non traités, à la place de selection, items et operation"`
	Confirm        bool      `json:"confirm,omitempty" jsonschema:"true obligatoire pour supprimer, après accord explicite de l'utilisateur sur la liste"`
	IdempotencyKey string    `json:"idempotency_key,omitempty" jsonschema:"obligatoire sauf simulation ; rejouer la même demande avec la même clé renvoie le même lot"`
	DryRun         bool      `json:"dry_run,omitempty" jsonschema:"estimer ou simuler, sans créer de lot ni rien modifier"`
}

// Estimate is the answer of a simulation.
type Estimate struct {
	Candidates   int   `json:"candidate_files"`
	KnownBytes   int64 `json:"known_bytes"`
	UnknownSizes int   `json:"unknown_sizes"`
	WithoutText  int   `json:"files_without_text" jsonschema:"format incompatible ou texte indisponible"`
	NotRead      int   `json:"files_not_read_yet" jsonschema:"texte pas encore lu sur le drive"`
	WithinLimit  bool  `json:"within_limit"`
}

// StartResult is the output of start_job.
type StartResult struct {
	DryRun    bool      `json:"dry_run"`
	Estimate  *Estimate `json:"estimate,omitempty"`
	Plan      *Plan     `json:"plan,omitempty" jsonschema:"simulation d'un lot move, copy, rename ou delete"`
	JobID     string    `json:"job_id,omitempty"`
	Status    string    `json:"status,omitempty"`
	Existing  bool      `json:"existing,omitempty" jsonschema:"lot déjà créé par la même demande"`
	ExpiresAt string    `json:"expires_at,omitempty"`
}

// normalize checks a request and gives it a canonical form, so that equivalent
// requests are recognized.
func (req *StartRequest) normalize() error {
	if req.RetryOf != "" || writes(req.Operation.Type) {
		return req.normalizeWrite()
	}
	sel, op := &req.Selection, &req.Operation
	if len(req.Items) > 0 || req.Confirm || op.DestinationFolderID != "" || op.Conflict != "" {
		return fail(CodeInvalidArgument, "items, confirm, destination_folder_id et conflict ne s’emploient qu’avec move, copy, rename ou delete")
	}
	if (len(sel.FolderIDs) == 0) == (len(sel.DocumentIDs) == 0) {
		return fail(CodeInvalidArgument, "indiquer soit folder_ids, soit document_ids")
	}
	if len(sel.FolderIDs) > MaxItems || len(sel.DocumentIDs) > MaxItems {
		return fail(CodeInvalidArgument, "la sélection est limitée à %d identifiants ; utiliser un dossier parent", MaxItems)
	}
	if sel.Filters != nil && *sel.Filters == (Filters{}) {
		sel.Filters = nil
	}
	if sel.Filters != nil && len(sel.DocumentIDs) > 0 {
		return fail(CodeInvalidArgument, "filters s’emploie avec folder_ids seulement")
	}
	if _, _, err := sel.Filters.where(); err != nil {
		return err
	}
	sel.FolderIDs = slices.Compact(slices.Sorted(slices.Values(sel.FolderIDs)))
	sel.DocumentIDs = slices.Compact(slices.Sorted(slices.Values(sel.DocumentIDs)))

	switch op.Type {
	case OpInventory:
		if len(op.Terms) > 0 || op.CaseSensitive || op.Match != "" {
			return fail(CodeInvalidArgument, "inventory n’accepte que group_by")
		}
		seen := map[string]bool{}
		for _, d := range op.GroupBy {
			if !jobs.ValidDimension(d) || seen[d] {
				return fail(CodeInvalidArgument, "group_by accepte, une fois chacune, les dimensions extension, modified_month et provider")
			}
			seen[d] = true
		}
		if len(seen) == 0 {
			return fail(CodeInvalidArgument, "group_by est obligatoire : extension, modified_month ou provider")
		}
	case OpFindTerms:
		if len(op.GroupBy) > 0 {
			return fail(CodeInvalidArgument, "find_terms n’accepte pas group_by")
		}
		if len(op.Terms) == 0 || len(op.Terms) > maxTerms {
			return fail(CodeInvalidArgument, "terms doit contenir de 1 à %d expressions", maxTerms)
		}
		seen := map[string]bool{}
		for _, t := range op.Terms {
			n := normalizeTerm(t, op.CaseSensitive)
			if n == "" || utf8.RuneCountInString(t) > maxTermRunes {
				return fail(CodeInvalidArgument, "une expression doit compter de 1 à %d caractères", maxTermRunes)
			}
			if seen[n] {
				return fail(CodeInvalidArgument, "deux expressions sont équivalentes")
			}
			seen[n] = true
		}
		if op.Match = cmp.Or(op.Match, "any"); op.Match != "any" && op.Match != "all" {
			return fail(CodeInvalidArgument, "match doit valoir any ou all")
		}
	default:
		return fail(CodeInvalidArgument, "type d’opération inconnu : inventory, find_terms, move, copy, rename ou delete")
	}
	return nil
}

// permits reports whether an operation may use the documents of a root.
func (ss *session) permits(op string, r manifest.Root) bool {
	switch op {
	case OpInventory:
		return r.NamesVisible() && ss.conn.Has(control.ScopeCatalog)
	case OpFindTerms:
		return ss.textAllowed(r)
	}
	return false
}

func (ss *session) checkRoot(op string, r manifest.Root) error {
	if !ss.permits(op, r) {
		return fail(CodePolicyDenied, "%s n’est pas permis sur %s avec les droits de cette connexion ; sélectionner les autres dossiers un par un", op, r.Path)
	}
	return ss.available(r)
}

// selected resolves a selection into a condition on the alias d, after
// checking the rights on all that it designates.
func (ss *session) selected(ctx context.Context, req *StartRequest) (cond string, args []any, roots map[string]bool, err error) {
	var parts []string
	roots = map[string]bool{}
	for _, id := range req.Selection.FolderIDs {
		p, r, err := ss.folder(ctx, id)
		if err != nil {
			return "", nil, nil, err
		}
		for _, in := range ss.covered(p, r) {
			if err := ss.checkRoot(req.Operation.Type, in); err != nil {
				return "", nil, nil, err
			}
			roots[in.Path] = true
		}
		from, to := manifest.Below(p)
		parts = append(parts, "(d.path > ? AND d.path < ?)")
		args = append(args, from, to)
	}
	for _, id := range req.Selection.DocumentIDs {
		var p, root string
		err := ss.tx.QueryRowContext(ctx, `SELECT path, root FROM documents WHERE id = ?`, id).Scan(&p, &root)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", nil, nil, err
		}
		if err == nil {
			touch(ctx, p)
		}
		r, ok := ss.roots[root]
		if err != nil || !ok || !r.NamesVisible() {
			return "", nil, nil, errNotFound
		}
		if err := ss.checkRoot(req.Operation.Type, r); err != nil {
			return "", nil, nil, err
		}
		roots[root] = true
		parts = append(parts, "d.id = ?")
		args = append(args, id)
	}
	where, whereArgs, err := req.Selection.Filters.where()
	return "(" + strings.Join(parts, " OR ") + ")" + where, append(args, whereArgs...), roots, err
}

// Start implements start_job.
func (s *Service) Start(ctx context.Context, conn *control.Connection, req StartRequest) (*StartResult, error) {
	if err := req.normalize(); err != nil {
		return nil, err
	}
	if req.DryRun {
		traceOf(ctx).Detail = "simulation"
	}
	key := req.IdempotencyKey
	if !req.DryRun && (strings.TrimSpace(key) == "" || utf8.RuneCountInString(key) > maxKeyRunes) {
		return nil, fail(CodeInvalidArgument, "idempotency_key est obligatoire, sur %d caractères au plus", maxKeyRunes)
	}
	if req.RetryOf != "" || writes(req.Operation.Type) {
		return s.startWrite(ctx, conn, req)
	}
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	cond, args, _, err := ss.selected(ctx, &req)
	if err != nil {
		return nil, err
	}
	if req.DryRun {
		var e Estimate
		if err := ss.tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(size) FILTER (WHERE size >= 0), 0),
count(*) FILTER (WHERE size < 0), count(*) FILTER (WHERE status = 'unavailable'), count(*) FILTER (WHERE status = 'pending')
FROM documents d WHERE `+cond, args...).Scan(&e.Candidates, &e.KnownBytes, &e.UnknownSizes, &e.WithoutText, &e.NotRead); err != nil {
			return nil, err
		}
		e.WithinLimit = e.Candidates <= MaxJobFiles
		return &StartResult{DryRun: true, Estimate: &e}, nil
	}
	body, hash, err := req.body()
	if err != nil {
		return nil, err
	}
	return s.started(s.jobs(conn.Workspace).Create(ctx, conn.ID, key, hash, req.Operation.Type, body, MaxActiveJobs))
}

// body gives the canonical form of a normalized request, and its hash. The key
// is not part of it: it only designates it.
func (req StartRequest) body() (body []byte, hash string, err error) {
	req.IdempotencyKey = ""
	body, err = json.Marshal(req)
	sum := sha256.Sum256(body)
	return body, hex.EncodeToString(sum[:]), err
}

// started answers with the job of a request, once recorded.
func (s *Service) started(job *jobs.Job, created bool, err error) (*StartResult, error) {
	switch {
	case errors.Is(err, jobs.ErrConflict):
		return nil, fail(CodeIdempotency, "cette clé désigne déjà une autre demande, en choisir une nouvelle")
	case errors.Is(err, jobs.ErrTooMany):
		e := fail(CodeLimitExceeded, "%d lots sont déjà en cours dans cet espace, attendre la fin de l’un d’eux", MaxActiveJobs)
		e.Retryable, e.RetryAfter = true, 60
		return nil, e
	case err != nil:
		return nil, err
	}
	wake := s.wake
	if writes(job.Operation) {
		wake = s.wakeWrites
	}
	select {
	case wake <- struct{}{}:
	default:
	}
	return &StartResult{JobID: job.ID, Status: job.State, Existing: !created, ExpiresAt: job.Expires.UTC().Format(time.RFC3339)}, nil
}

// Wake receives a value when a job that only reads was created.
func (s *Service) Wake() <-chan struct{} { return s.wake }

// WakeWrites receives a value when a job that changes files was created.
func (s *Service) WakeWrites() <-chan struct{} { return s.wakeWrites }

// checked identifies the state of the index, of the policy and of the
// connection for which the accesses of a job were verified.
func (ss *session) checked() string {
	b, _ := json.Marshal([]any{ss.state.Generation, ss.state.Commit, ss.policy.Hash(), ss.conn.Scopes})
	return string(b)
}

// refresh withdraws from a job the documents that this connection may no
// longer use. It fails while a source cannot confirm the access.
func (s *Service) refresh(ctx context.Context, ss *session, job *jobs.Job) error {
	store := s.jobs(ss.conn.Workspace)
	used, err := store.Roots(ctx, job.ID)
	if err != nil {
		return err
	}
	roots := map[string]bool{}
	for _, root := range used {
		r, ok := ss.roots[root]
		if !ok || !ss.permits(job.Operation, r) {
			continue
		}
		if err := ss.available(r); err != nil {
			return err
		}
		roots[root] = true
	}
	if job.Checked == ss.checked() {
		return nil
	}
	docs, err := store.Accessible(ctx, job.ID)
	if err != nil {
		return err
	}
	rows, err := ss.tx.QueryContext(ctx, `SELECT id, root FROM documents`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, root string
		if err := rows.Scan(&id, &root); err != nil {
			return err
		}
		if roots[root] && docs[id] == root {
			delete(docs, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	gone := make([]string, 0, len(docs))
	for id := range docs {
		gone = append(gone, id)
	}
	job.Checked = ss.checked()
	return store.Withdraw(ctx, job.ID, gone, job.Checked)
}

// StepJobs advances every unfinished job of a workspace that only reads a
// little, so that a long one does not delay the others. It reports whether some
// can go on now.
func (s *Service) StepJobs(ctx context.Context, workspace string) (more bool, err error) {
	return s.step(ctx, workspace, false, s.stepJob)
}

type stepFunc func(ctx context.Context, store *jobs.Store, workspace string, job *jobs.Job) (more bool, err error)

func (s *Service) step(ctx context.Context, workspace string, writing bool, advance stepFunc) (more bool, err error) {
	store := s.jobs(workspace)
	if store == nil {
		return false, nil
	}
	if err := store.Expire(ctx); err != nil {
		return false, err
	}
	active, err := store.Active(ctx)
	if err != nil {
		return false, err
	}
	var errs []error
	for _, job := range active {
		if writes(job.Operation) != writing {
			continue
		}
		again, err := advance(ctx, store, workspace, job)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, jobs.ErrNotActive) {
			continue
		}
		var reported *itemError
		if errors.As(err, &reported) { // The job goes on without this item.
			errs = append(errs, err)
		} else if err != nil {
			errs = append(errs, err)
			if err := store.Failure(ctx, job.ID); err != nil && !errors.Is(err, jobs.ErrNotActive) {
				errs = append(errs, err)
			}
		}
		more = more || again
	}
	return more, errors.Join(errs...)
}

// owner returns the connection of a job, or nil after stopping the job if the
// connection is closed or lost one of these scopes. Rights are read again at
// each step: a revocation interrupts the job.
func (s *Service) owner(ctx context.Context, store *jobs.Store, workspace string, job *jobs.Job, scopes ...string) (*control.Connection, error) {
	conn, err := s.control.Connection(ctx, workspace, job.Connection)
	if errors.Is(err, control.ErrNotFound) {
		return nil, store.Stop(ctx, job.ID, jobs.Cancelled, ReasonConnectionClosed)
	}
	if err != nil {
		return nil, err
	}
	for _, scope := range scopes {
		if !conn.Has(scope) {
			return nil, store.Stop(ctx, job.ID, jobs.Cancelled, CodePolicyDenied)
		}
	}
	return conn, nil
}

func (s *Service) stepJob(ctx context.Context, store *jobs.Store, workspace string, job *jobs.Job) (more bool, err error) {
	conn, err := s.owner(ctx, store, workspace, job, control.ScopeJobs)
	if conn == nil {
		return false, err
	}
	var req StartRequest
	if err := json.Unmarshal(job.Request, &req); err != nil {
		return false, err
	}
	ss, err := s.begin(ctx, conn)
	if err == nil {
		defer ss.close()
		if job.Selected {
			err = s.refresh(ctx, ss, job)
		} else {
			err = s.selectDocuments(ctx, ss, store, job, &req)
		}
	}
	var known *Error
	if errors.As(err, &known) {
		if known.Retryable || known.Code == CodeSourceUnavailable {
			return false, store.Pause(ctx, job, known.Code)
		}
		return false, store.Stop(ctx, job.ID, jobs.Failed, known.Code)
	}
	if err != nil {
		return false, err
	}
	if !job.Selected {
		return true, nil // Frozen just now, processed from the next step on.
	}
	if job.Operation == OpFindTerms && job.Engine != index.Engine() {
		return true, store.Restart(ctx, job.ID, index.Engine())
	}
	return s.examine(ctx, ss, store, job, &req.Operation)
}

// selectDocuments freezes the selection. An inventory only needs what is
// frozen, hence all its documents are processed at once.
func (s *Service) selectDocuments(ctx context.Context, ss *session, store *jobs.Store, job *jobs.Job, req *StartRequest) error {
	cond, args, roots, err := ss.selected(ctx, req)
	if err != nil {
		return err
	}
	// The selection is as old as its least recently verified source.
	asOf := ss.state.SyncedAt
	first := true
	for p := range roots {
		if v := ss.verified[p]; !v.IsZero() && (first || v.Before(asOf)) {
			asOf, first = v, false
		}
	}
	state := jobs.DocPending
	if job.Operation == OpInventory {
		state = jobs.DocDone
	}
	err = store.Select(ctx, job.ID, jobs.Selection{AsOf: asOf, Generation: ss.state.Generation, Engine: index.Engine(),
		Checked: ss.checked(), Limit: MaxJobFiles, Documents: ss.documents(ctx, cond, args, state)})
	if errors.Is(err, jobs.ErrTooLarge) {
		return fail(CodeLimitExceeded, "sélection trop grande")
	}
	return err
}

func (ss *session) documents(ctx context.Context, cond string, args []any, state string) iter.Seq2[jobs.Document, error] {
	return func(yield func(jobs.Document, error) bool) {
		rows, err := ss.tx.QueryContext(ctx, `SELECT d.id, d.version, d.root, d.extension, substr(d.modified, 1, 7), d.size, d.remote_id
FROM documents d WHERE `+cond+` ORDER BY d.id`, args...)
		if err != nil {
			yield(jobs.Document{}, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			d := jobs.Document{State: state}
			var remote string
			if err := rows.Scan(&d.ID, &d.Version, &d.Root, &d.Extension, &d.Month, &d.Size, &remote); err != nil {
				yield(d, err)
				return
			}
			r := ss.roots[d.Root]
			d.Provider, d.Object = r.Provider, d.ID
			if remote != "" {
				b, _ := json.Marshal([]string{r.Provider, r.Mount().DriveID, remote})
				d.Object = string(b)
			}
			if !yield(d, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(jobs.Document{}, err)
		}
	}
}

const (
	stepDocuments = 100
	stepTime      = time.Second
)

// termResult is what is kept of a term found in a document, in the order of
// the request.
type termResult struct {
	Count    int       `json:"n"`
	Passages []Locator `json:"p,omitempty"`
}

// examine searches the next texts and publishes the results.
func (s *Service) examine(ctx context.Context, ss *session, store *jobs.Store, job *jobs.Job, op *Operation) (more bool, err error) {
	docs, err := store.Pending(ctx, job.ID, stepDocuments)
	if err != nil {
		return false, err
	}
	if len(docs) == 0 {
		return false, store.Finish(ctx, job.ID)
	}
	terms := make([]string, len(op.Terms))
	for i, t := range op.Terms {
		terms[i] = normalizeTerm(t, op.CaseSensitive)
	}
	started := time.Now()
	for i := range docs {
		if i > 0 && time.Since(started) > stepTime {
			docs = docs[:i]
			break
		}
		if err := ss.findTerms(ctx, &docs[i], op, terms); err != nil {
			return false, err
		}
	}
	return true, store.Save(ctx, job.ID, docs)
}

func (ss *session) findTerms(ctx context.Context, d *jobs.Document, op *Operation, terms []string) error {
	var version, status, reason string
	err := ss.tx.QueryRowContext(ctx, `SELECT version, status, reason FROM documents WHERE id = ?`, d.ID).Scan(&version, &status, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		// Only possible if the accesses were checked by a more recent call.
		version = ""
	} else if err != nil {
		return err
	}
	d.State = jobs.DocFailed
	switch {
	case version != d.Version:
		d.Reason = ReasonVersionChanged
		return nil
	case status == index.StatusPending:
		d.Reason = ReasonNotRead
		return nil
	case status != index.StatusIndexed:
		d.Reason = reason
		return nil
	}
	text, err := ss.flatten(ctx, d.ID, !op.CaseSensitive)
	if err != nil {
		return err
	}
	found, results := 0, make([]termResult, len(terms))
	for i, t := range terms {
		r := &results[i]
		if r.Count, r.Passages = text.find(t, maxPassages); r.Count > 0 {
			found++
		}
		d.Occurrences += r.Count
	}
	d.State = jobs.DocDone
	if d.Matched = found > 0 && (op.Match == "any" || found == len(terms)); !d.Matched {
		d.Occurrences = 0
		return nil
	}
	b, err := json.Marshal(results)
	d.Detail = string(b)
	return err
}

// flatten reads the whole text of a document for literal searches.
func (ss *session) flatten(ctx context.Context, id string, fold bool) (*flat, error) {
	rows, err := ss.tx.QueryContext(ctx, `SELECT line_start, page, text FROM fragments WHERE doc_id = ? AND seq > 0 ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	f := &flat{fold: fold}
	for rows.Next() {
		var line, page int
		var text string
		if err := rows.Scan(&line, &page, &text); err != nil {
			return nil, err
		}
		for part := range strings.SplitAfterSeq(text, "\n") {
			if part != "" {
				f.line(part, line, page)
				line++
			}
		}
	}
	return f, rows.Err()
}
