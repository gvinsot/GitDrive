package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/jobs"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

// Jobs that change files. No transaction spans Git and the drives: each item
// has its own outcome, what is done stays done, and the rest can be resumed.

// Kinds of the items of a job.
const (
	KindFile   = "file"
	KindFolder = "folder"
)

// folderPrefix starts the identifiers of folders.
const folderPrefix = "fld_"

// What becomes of an item whose name, or new name, is taken.
const (
	ConflictError = "error"
	ConflictSkip  = "skip"
)

// StatusReady is the status of an item that a simulation found nothing against.
const StatusReady = "ready"

// Reasons of the outcome of an item, besides the error codes.
const (
	ReasonInPlace      = "ALREADY_IN_PLACE"
	ReasonSameName     = "ALREADY_NAMED"
	ReasonOriginalKept = "ORIGINAL_KEPT" // Copied, but still at its former place.
	ReasonPartialCopy  = "PARTIAL_COPY"  // The original is kept too.
)

const (
	// Items changed together: one commit for a repository. In a drive, a small
	// group bounds the requests sent between two recorded outcomes.
	repositoryChunk = MaxItems
	driveChunk      = 10
	// chunkTime bounds a group, and chunkIndexTime what follows to index it.
	chunkTime      = 5 * time.Minute
	chunkIndexTime = time.Minute
	// stopTime lets a change end when the server stops.
	stopTime = 8 * time.Second
	// maxDelays bounds the waits in a row for a source that does not answer.
	maxDelays = 5
	// maxDelay bounds how far these waits grow by themselves.
	maxDelay = 15 * time.Minute
)

func kindOf(id string) string {
	if strings.HasPrefix(id, folderPrefix) {
		return KindFolder
	}
	return KindFile
}

// treeFiles gives the version of each file of a folder.
type treeFiles map[string]string

// version identifies the content of the folder: it changes with any of its
// files. Neither Git nor the drives have one that can be compared.
func (files treeFiles) version() string {
	h := sha256.New()
	for _, id := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(h, "%s %s\n", id, files[id])
	}
	return "tree_" + hex.EncodeToString(h.Sum(nil)[:12])
}

// ItemResult is an item of a job that changes files.
type ItemResult struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Path    string `json:"path,omitempty" jsonschema:"emplacement actuel, s'il est visible"`
	Version string `json:"version,omitempty" jsonschema:"en simulation, version actuelle à transmettre au lancement ; ensuite, version attendue"`
	Status  string `json:"status" jsonschema:"ready (simulation seulement), pending, done, failed ou skipped"`
	Reason  string `json:"reason,omitempty" jsonschema:"motif d'un échec ou d'un élément ignoré"`
	NewID   string `json:"new_id,omitempty" jsonschema:"identifiant après l'opération : à destination, de la copie, ou de l'élément renommé, qui change dans Git"`
}

// Plan is the simulation of a job that changes files.
type Plan struct {
	Ready   int          `json:"ready"`
	Failed  int          `json:"failed"`
	Skipped int          `json:"skipped"`
	Items   []ItemResult `json:"items" jsonschema:"dans l'ordre de la demande"`
}

// lands reports whether the items of a job go to a common folder.
func (op Operation) lands() bool { return op.Type == OpMove || op.Type == OpCopy }

// normalizeWrite is normalize for the jobs that change files.
func (req *StartRequest) normalizeWrite() error {
	sel, op := &req.Selection, &req.Operation
	if req.RetryOf != "" {
		if len(sel.FolderIDs)+len(sel.DocumentIDs)+len(req.Items) > 0 || sel.Filters != nil || op.Type != "" {
			return fail(CodeInvalidArgument, "retry_of reprend l’opération et les éléments du lot : ne pas fournir selection, items ni operation")
		}
		return nil
	}
	if len(op.GroupBy)+len(op.Terms) > 0 || op.CaseSensitive || op.Match != "" {
		return fail(CodeInvalidArgument, "%s n’accepte pas les paramètres d’inventory et de find_terms", op.Type)
	}
	if op.lands() != (op.DestinationFolderID != "") {
		return fail(CodeInvalidArgument, "destination_folder_id est obligatoire pour move et copy, et réservé à ces opérations")
	}
	if op.Type == OpDelete {
		if op.Conflict != "" {
			return fail(CodeInvalidArgument, "delete n’accepte pas conflict")
		}
	} else {
		req.Confirm = false // Not needed: the same request with it is the same.
		if op.Conflict = cmp.Or(op.Conflict, ConflictError); op.Conflict != ConflictError && op.Conflict != ConflictSkip {
			return fail(CodeInvalidArgument, "conflict doit valoir error ou skip")
		}
	}
	if len(sel.FolderIDs) > 0 || sel.Filters != nil {
		return fail(CodeInvalidArgument, "désigner chaque élément dans items ; un dossier y est traité avec tout son contenu")
	}
	if (len(sel.DocumentIDs) == 0) == (len(req.Items) == 0) {
		return fail(CodeInvalidArgument, "indiquer soit items, soit selection.document_ids")
	}
	if len(sel.DocumentIDs) > 0 {
		if op.Type == OpDelete && !req.DryRun {
			return fail(CodeInvalidArgument, "une suppression exige items, avec la version attendue de chaque élément ; la simulation la donne")
		}
		if op.Type == OpRename {
			return fail(CodeInvalidArgument, "un renommage exige items, avec le new_name de chaque élément")
		}
		for _, id := range slices.Compact(slices.Sorted(slices.Values(sel.DocumentIDs))) {
			if kindOf(id) != KindFile {
				return fail(CodeInvalidArgument, "document_ids n’accepte que des fichiers ; mettre les dossiers dans items")
			}
			req.Items = append(req.Items, JobItem{ID: id})
		}
	}
	if len(req.Items) > MaxItems {
		return fail(CodeLimitExceeded, "répartir en lots de %d éléments au plus", MaxItems)
	}
	seen := map[string]bool{}
	for i := range req.Items {
		it := &req.Items[i]
		kind := kindOf(it.ID)
		switch {
		case it.ID == "" || seen[it.ID]:
			return fail(CodeInvalidArgument, "chaque élément doit avoir un identifiant, et n’être donné qu’une fois")
		case it.Kind != "" && it.Kind != kind:
			return fail(CodeInvalidArgument, "kind ne correspond pas à l’identifiant : %s attendu", kind)
		case it.Version == "" && !req.DryRun && len(sel.DocumentIDs) == 0:
			return fail(CodeInvalidArgument, "version est obligatoire pour chaque élément ; la simulation (dry_run) la donne, y compris pour un dossier")
		case (op.Type == OpRename) != (it.NewName != ""):
			return fail(CodeInvalidArgument, "new_name est obligatoire pour rename, et réservé à cette opération")
		case it.NewName != "" && (!cloud.ValidName(it.NewName) || it.NewName == workspace.Keep):
			return errName
		}
		it.Kind, seen[it.ID] = kind, true
	}
	return nil
}

// startWrite is Start for the jobs that change files.
func (s *Service) startWrite(ctx context.Context, conn *control.Connection, req StartRequest) (*StartResult, error) {
	if !conn.Has(control.ScopeWrite) {
		return nil, fail(CodePolicyDenied, "cette connexion est en lecture seule : le propriétaire peut lui permettre de modifier les fichiers dans la console")
	}
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	store, key := s.jobs(conn.Workspace), req.IdempotencyKey
	_, hash, err := req.body()
	if err != nil {
		return nil, err
	}
	if !req.DryRun {
		// Once done, the same request no longer designates existing items.
		if job, err := store.Find(ctx, conn.ID, key, hash); !errors.Is(err, control.ErrNotFound) {
			return s.started(job, false, err)
		}
	}
	doubtful := map[string]bool{}
	if req.RetryOf != "" {
		if doubtful, err = s.undone(ctx, store, conn, &req); err != nil {
			return nil, err
		}
	}
	trace := traceOf(ctx)
	trace.Detail = map[string]string{OpMove: "déplacement", OpCopy: "copie", OpRename: "renommage", OpDelete: "suppression"}[req.Operation.Type]
	if req.DryRun {
		trace.Detail += ", simulation"
	}
	if req.Operation.Type == OpDelete && !req.DryRun && !req.Confirm {
		return nil, fail(CodeInvalidArgument, "une suppression exige confirm: true : simuler le lot, montrer la liste à l’utilisateur, et ne confirmer qu’avec son accord")
	}
	plan, items, err := s.plan(ctx, ss, &req)
	if req.Operation.lands() {
		trace.moving()
	}
	if err != nil {
		return nil, err
	}
	if req.DryRun {
		out := &StartResult{DryRun: true, Plan: plan}
		if !fits(out) { // Only paths can be that long: identifiers are enough.
			for i := range plan.Items {
				plan.Items[i].Path = ""
			}
		}
		return out, nil
	}
	for i := range items {
		items[i].Attempted = doubtful[items[i].ID]
	}
	body, _, err := req.body()
	if err != nil {
		return nil, err
	}
	return s.started(store.Create(ctx, conn.ID, key, hash, req.Operation.Type, body, MaxActiveJobs, items...))
}

// names gives the new name of each item of a renaming. Only the request holds
// them: like searched terms, they are erased with it.
func (req *StartRequest) names() map[string]string {
	out := map[string]string{}
	for _, it := range req.Items {
		out[it.ID] = it.NewName
	}
	return out
}

// undone completes a request with what a former job left undone. It returns the
// items that this job may have changed nevertheless.
func (s *Service) undone(ctx context.Context, store *jobs.Store, conn *control.Connection, req *StartRequest) (map[string]bool, error) {
	v, err := store.Snapshot(ctx, conn.ID, req.RetryOf)
	if errors.Is(err, control.ErrNotFound) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	defer v.Close()
	if v.State == jobs.Expired || !s.now().Before(v.Expires) {
		return nil, errExpired
	}
	if !writes(v.Operation) {
		return nil, fail(CodeInvalidArgument, "retry_of ne reprend que les lots move, copy, rename et delete")
	}
	var former StartRequest
	if err := json.Unmarshal(v.Request, &former); err != nil {
		return nil, err
	}
	items, err := v.Items(ctx, false, MaxItems, 0)
	if err != nil {
		return nil, err
	}
	names, doubtful := former.names(), map[string]bool{}
	for _, it := range items {
		switch {
		case it.State == jobs.ItemPending:
			return nil, fail(CodeInvalidArgument, "ce lot est encore en cours : attendre sa fin, ou l’arrêter avec cancel_job")
		case it.State == jobs.ItemDone, it.State == jobs.ItemSkipped &&
			(it.Reason == ReasonInPlace || it.Reason == ReasonSameName || it.Reason == CodeAlreadyExists):
			continue // As the request asked.
		}
		req.Items = append(req.Items, JobItem{ID: it.ID, Version: it.Version, Kind: kindOf(it.ID), NewName: names[it.ID]})
		doubtful[it.ID] = it.Reason == CodeUnconfirmed
	}
	if len(req.Items) == 0 {
		return nil, fail(CodeInvalidArgument, "ce lot n’a laissé aucun élément à reprendre")
	}
	req.Operation = former.Operation
	return doubtful, nil
}

// plan checks a request against the index: it asks nothing to the providers. An
// item that cannot be changed does not prevent the others.
func (s *Service) plan(ctx context.Context, ss *session, req *StartRequest) (*Plan, []jobs.Item, error) {
	folders := map[string]map[string]string{} // Their provider's identifiers are not needed.
	p := &planner{ss: ss, op: req.Operation, taken: map[string]map[string]int{}}
	if p.op.lands() {
		var err error
		if p.dst, err = s.writeTarget(ctx, ss, p.op.DestinationFolderID, true, folders); err != nil {
			return nil, nil, err
		}
	}
	out := &Plan{Items: make([]ItemResult, 0, len(req.Items))}
	items := make([]jobs.Item, 0, len(req.Items))
	var places []string
	for _, it := range req.Items {
		r := ItemResult{ID: it.ID, Kind: it.Kind, Version: it.Version, Status: StatusReady}
		pl, err := s.target(ctx, ss, it.ID, it.Kind == KindFolder, p.op.Type != OpCopy, folders)
		if err == nil {
			for _, other := range places {
				if manifest.Within(other, pl.path) || manifest.Within(pl.path, other) {
					return nil, nil, fail(CodeInvalidArgument, "retirer les éléments déjà inclus dans un dossier du lot ; les traiter dans un autre lot")
				}
			}
			places = append(places, pl.path)
			r.Path = pl.path
			if p.op.Type == OpRename {
				aim(ctx, pl.renamed(it.NewName))
			}
			err = p.examine(ctx, pl, it, &r)
		}
		var known *Error
		switch {
		case errors.As(err, &known):
			r.Status, r.Reason = jobs.ItemFailed, known.Code
			out.Failed++
		case err != nil:
			return nil, nil, err
		case r.Status == jobs.ItemSkipped:
			out.Skipped++
		default:
			out.Ready++
		}
		out.Items = append(out.Items, r)
		if it.Version == "" { // Selected without version: the one of this moment is frozen.
			it.Version = r.Version
		}
		items = append(items, jobs.Item{ID: it.ID, Version: it.Version})
	}
	return out, items, nil
}

// planner simulates the items of a request one after the other, on the index.
type planner struct {
	ss  *session
	op  Operation
	dst *place // For move and copy.
	// taken counts the names of the folders that receive one, in upper case, as
	// the former items leave them. A drive may hold homonyms.
	taken map[string]map[string]int
}

// renamed is the path of an item once it has another name.
func (pl *place) renamed(name string) string { return manifest.Join(path.Dir(pl.path), name) }

// examine tells what is known to prevent the change of an item, and gives its
// current version.
func (p *planner) examine(ctx context.Context, pl *place, it JobItem, r *ItemResult) error {
	ss := p.ss
	if pl.path == pl.root.Path {
		return fail(CodePolicyDenied, "une racine ne peut être ni déplacée, ni copiée, ni renommée, ni supprimée")
	}
	name := path.Base(pl.path)
	var size int64
	if r.Kind == KindFolder {
		for _, other := range ss.policy.Roots() {
			if !other.Space && manifest.Within(pl.path, other.Path) {
				return fail(CodePolicyDenied, "ce dossier contient une autre racine")
			}
		}
		files, bytes, err := ss.filesOf(ctx, pl.path)
		if err != nil {
			return err
		}
		r.Version, size = files.version(), bytes
	} else if err := ss.tx.QueryRowContext(ctx, `SELECT name, version, size FROM documents WHERE id = ?`, r.ID).Scan(&name, &r.Version, &size); err != nil {
		return err
	}
	if name == workspace.Keep {
		return fail(CodeInvalidArgument, "ce fichier ne sert qu’à garder son dossier")
	}
	if p.op.Type == OpRename && name == it.NewName {
		r.Status, r.Reason = jobs.ItemSkipped, ReasonSameName
		return nil
	}
	if it.Version != "" && it.Version != r.Version {
		return fail(CodeVersionConflict, "cet élément a changé")
	}
	switch p.op.Type {
	case OpDelete:
		return nil
	case OpRename:
		if index.Hidden(pl.root, pl.renamed(it.NewName), r.Kind == KindFolder) {
			return fail(CodeInvalidArgument, "%s", cloud.ErrName.Error())
		}
		return p.take(ctx, path.Dir(pl.path), name, it.NewName, r)
	}
	if pl.root.Path != p.dst.root.Path && !ss.textAllowed(pl.root) {
		return fail(CodePolicyDenied, "le transfert entre racines exige content.read et le mode excerpts à la source")
	}
	if manifest.Within(pl.path, p.dst.path) {
		return fail(CodeInvalidArgument, "un dossier ne peut être ni déplacé ni copié dans sa propre arborescence")
	}
	if p.op.Type == OpMove && path.Dir(pl.path) == p.dst.path {
		r.Status, r.Reason = jobs.ItemSkipped, ReasonInPlace
		return nil
	}
	// Google copies the files of a mount by itself, whatever their size.
	if p.op.Type == OpCopy && size > maxMoveBytes && (pl.root.Path != p.dst.root.Path || pl.root.Provider != manifest.ProviderGoogleDrive) {
		return fail(CodeLimitExceeded, "copie limitée à %d Mio par élément", maxMoveBytes>>20)
	}
	return p.take(ctx, p.dst.path, "", name, r)
}

// take gives a name to an item in a folder, where it leaves former if it is
// renamed, unless another one has it.
func (p *planner) take(ctx context.Context, dir, former, name string, r *ItemResult) error {
	taken := p.taken[dir]
	if taken == nil {
		var err error
		if taken, err = p.ss.names(ctx, dir); err != nil {
			return err
		}
		p.taken[dir] = taken
	}
	former, name = strings.ToUpper(former), strings.ToUpper(name)
	others := taken[name]
	if former == name { // Only the case changes.
		others--
	}
	if others > 0 {
		if p.op.Conflict == ConflictSkip {
			r.Status, r.Reason = jobs.ItemSkipped, CodeAlreadyExists
			return nil
		}
		return fail(CodeAlreadyExists, "ce nom est déjà pris")
	}
	taken[former]--
	taken[name]++
	return nil
}

// filesOf lists the indexed files of a folder, as many as a job accepts, and adds
// up their known sizes.
func (ss *session) filesOf(ctx context.Context, dir string) (files treeFiles, bytes int64, err error) {
	from, to := manifest.Below(dir)
	rows, err := ss.tx.QueryContext(ctx, `SELECT id, version, max(size, 0) FROM documents WHERE path > ? AND path < ? LIMIT ?`, from, to, maxMoveEntries+1)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	files = treeFiles{}
	for rows.Next() {
		var id, version string
		var size int64
		if err := rows.Scan(&id, &version, &size); err != nil {
			return nil, 0, err
		}
		files[id] = version
		bytes += size
	}
	if len(files) > maxMoveEntries {
		return nil, 0, errTooManyFiles
	}
	return files, bytes, rows.Err()
}

var errTooManyFiles = fail(CodeLimitExceeded, "ce dossier contient plus de %d fichiers, traiter ses sous-dossiers séparément", maxMoveEntries)

// names counts in upper case the names that a folder shows.
func (ss *session) names(ctx context.Context, dir string) (map[string]int, error) {
	out := map[string]int{}
	for at := range ss.roots {
		if at != dir && path.Dir(at) == dir {
			out[strings.ToUpper(path.Base(at))]++
		}
	}
	rows, err := ss.tx.QueryContext(ctx, `SELECT name, '' FROM documents WHERE parent = ?1 UNION ALL SELECT '', path FROM folders WHERE parent = ?1`, dir)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var file, folder string
		if err := rows.Scan(&file, &folder); err != nil {
			return nil, err
		}
		if folder != "" {
			file = path.Base(folder)
		}
		out[strings.ToUpper(file)]++
	}
	return out, rows.Err()
}

// itemError is an unexpected error on some items, that does not stop their job.
type itemError struct{ error }

// StepWrites advances every unfinished job of a workspace that changes files by
// one group of items. It reports whether some can go on now.
func (s *Service) StepWrites(ctx context.Context, workspace string) (more bool, err error) {
	return s.step(ctx, workspace, true, s.stepWrite)
}

// chunk is a group of items of a job, changed together where possible.
type chunk struct {
	s      *Service
	conn   *control.Connection
	op     Operation
	remote bool              // A drive is involved.
	names  map[string]string // New names, by item.
	items  []jobs.Item
	// paths are where the items were, empty if not resolved, and targets the
	// destination folder or the new paths.
	paths, targets []string

	late  bool    // Some changes are not indexed yet.
	doubt bool    // The items still pending may have been changed.
	wait  *Error  // Why the items still pending must wait.
	errs  []error // To log.
}

func (s *Service) stepWrite(ctx context.Context, store *jobs.Store, workspace string, job *jobs.Job) (more bool, err error) {
	if s.now().Before(job.Resume) {
		return false, nil
	}
	conn, err := s.owner(ctx, store, workspace, job, control.ScopeJobs, control.ScopeWrite)
	if conn == nil {
		return false, err
	}
	items, err := store.PendingItems(ctx, job.ID)
	if err != nil {
		return false, err
	}
	if len(items) == 0 {
		if job.Unsynced {
			// Another chance now. The periodic one reports its failures.
			_ = s.storage.Sync(ctx, workspace)
		}
		return false, store.Finish(ctx, job.ID)
	}
	var req StartRequest
	if err := json.Unmarshal(job.Request, &req); err != nil {
		return false, err
	}
	c := &chunk{s: s, conn: conn, op: req.Operation, names: req.names()}
	if err := c.choose(ctx, items); err != nil {
		var known *Error
		switch {
		case !errors.As(err, &known):
			return false, err
		case known.Retryable: // The index is not ready.
			return false, store.Delay(ctx, job.ID, known.Code, s.now().Add(delay(known, 0)))
		}
		return false, store.Stop(ctx, job.ID, jobs.Failed, known.Code)
	}
	if err := store.Attempt(ctx, job.ID, c.items); err != nil {
		return false, err
	}
	c.run(ctx)
	failures := 0
	if c.wait != nil {
		if failures = job.Failures + 1; slices.ContainsFunc(c.items, func(it jobs.Item) bool { return it.State == jobs.ItemDone }) {
			failures = 1
		}
		for i := range c.items {
			if failures > maxDelays && c.items[i].State == jobs.ItemPending {
				c.refuse(i, c.wait.Code)
			}
		}
	}
	// What was changed is recorded even if the server stops.
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTime)
	defer cancel()
	if err := store.SaveItems(save, job.ID, c.items, c.late, failures); err != nil {
		return false, err
	}
	if err := s.control.Record(save, c.events()...); err != nil {
		c.errs = append(c.errs, err)
	}
	if c.wait != nil {
		if err := store.Delay(save, job.ID, c.wait.Code, s.now().Add(delay(c.wait, failures-1))); err != nil {
			return false, err
		}
	}
	if len(c.errs) > 0 {
		err = &itemError{errors.Join(c.errs...)}
	}
	return c.wait == nil, err
}

// delay is how long to wait after some failures in a row: more each time up to
// maxDelay, but never less than what the provider asks.
func delay(e *Error, failures int) time.Duration {
	asked := min(max(e.RetryAfter, 5), int(jobs.Retention/time.Second)) // No job lasts longer.
	least := time.Duration(asked) * time.Second
	return max(least, min(least<<min(failures, 10), maxDelay))
}

// choose keeps the first items that are in the same storage: what one source
// refuses does not delay the others.
func (c *chunk) choose(ctx context.Context, items []jobs.Item) error {
	ss, err := c.s.begin(ctx, c.conn)
	if err != nil {
		return err
	}
	defer ss.close()
	if c.op.lands() {
		if _, c.remote, err = ss.storageOf(ctx, c.op.DestinationFolderID); err != nil {
			return err
		}
	}
	first, limit := "", repositoryChunk
	for i, it := range items {
		at, remote, err := ss.storageOf(ctx, it.ID)
		if err != nil {
			return err
		}
		if i == 0 {
			first, c.remote = at, c.remote || remote
			if c.remote {
				limit = driveChunk
			}
		}
		if at == first && len(c.items) < limit {
			c.items = append(c.items, it)
		}
	}
	c.paths, c.targets = make([]string, len(c.items)), make([]string, len(c.items))
	return nil
}

// storageOf identifies the drive or the repository of an item, if it is indexed.
func (ss *session) storageOf(ctx context.Context, id string) (key string, remote bool, err error) {
	var root string
	err = ss.tx.QueryRowContext(ctx, `SELECT root FROM documents WHERE id = ?1 UNION ALL SELECT root FROM folders WHERE id = ?1`, id).Scan(&root)
	r, ok := ss.roots[root]
	switch {
	case errors.Is(err, sql.ErrNoRows) || err == nil && !ok:
		return "", false, nil
	case err != nil:
		return "", false, err
	case r.Remote():
		return "drive " + r.Path, true, nil
	}
	return repoKey(r), false, nil
}

// run changes the items. If the server stops, it has some time to end.
func (c *chunk) run(ctx context.Context) {
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(stopTime, cancel) })
	defer stop()
	if c.op.lands() {
		all := make([]int, len(c.items))
		for i := range all {
			all[i] = i
		}
		c.move(work, all)
	} else {
		c.change(work)
	}
	for i := range c.items { // What was interrupted is not known.
		c.items[i].Attempted = c.items[i].Attempted || c.doubt || work.Err() != nil
	}
}

// refuse records why an item was not changed. After an interrupted attempt, a
// failure may only mean that this attempt succeeded.
func (c *chunk) refuse(i int, code string) {
	it := &c.items[i]
	if c.op.Type == OpMove && code == CodeAlreadyExists && c.paths[i] != "" && path.Dir(c.paths[i]) == c.targets[i] {
		code = ReasonInPlace
	}
	asAsked := code == ReasonInPlace || code == ReasonSameName
	switch {
	case asAsked && it.Attempted:
		it.State, it.NewID = jobs.ItemDone, it.ID
	case asAsked:
		it.State, it.Reason = jobs.ItemSkipped, code
	case it.Attempted:
		it.State, it.Reason = jobs.ItemFailed, CodeUnconfirmed
	case code == CodeAlreadyExists && c.op.Conflict == ConflictSkip:
		it.State, it.Reason = jobs.ItemSkipped, code
	default:
		it.State, it.Reason = jobs.ItemFailed, code
	}
}

// stops records the failure of an item. It reports whether the source must
// answer again before anything else is tried: this item was not changed.
func (c *chunk) stops(ctx context.Context, i int, err error) bool {
	var known *Error
	if !errors.As(err, &known) {
		c.errs = append(c.errs, err)
		known = fail(CodeInternal, "erreur interne")
	}
	if known.Retryable || ctx.Err() != nil {
		c.wait, c.doubt = known, c.doubt || ctx.Err() != nil
		return true
	}
	c.refuse(i, known.Code)
	return false
}

// unanswered is driveRefusal, that also logs the nature of an unexpected error.
func (c *chunk) unanswered(err error) *Error {
	var known *Error
	if !errors.As(refusal(err), &known) {
		c.errs = append(c.errs, discreet("drive", err))
	}
	return driveRefusal(err)
}

// move moves or copies items together, or each half apart if one of them prevents
// it: they are checked as a whole before anything is changed.
func (c *chunk) move(ctx context.Context, list []int) {
	req := MoveRequest{FolderID: c.op.DestinationFolderID}
	for _, i := range list {
		req.Items = append(req.Items, MoveItem{ID: c.items[i].ID, Version: c.items[i].Version})
	}
	trace := &Trace{}
	b, err := c.s.moveAll(WithTrace(ctx, trace), c.conn, req, c.op.Type == OpCopy, chunkTime, chunkIndexTime)
	for k, it := range trace.Items { // The first ones, up to one that is not found.
		if it.Target != "" && k < len(list) {
			c.paths[list[k]], c.targets[list[k]] = it.Path, it.Target
		}
	}
	left, settled := list, false
	if b != nil {
		left, c.late = nil, c.late || b.late
		for k, i := range list {
			it, st := &c.items[i], b.out.Items[k]
			it.NewID = st.ID
			switch it.State = jobs.ItemFailed; st.Status {
			case StatusMoved:
				it.State = jobs.ItemDone
			case StatusCopied:
				if c.op.Type == OpCopy {
					it.State = jobs.ItemDone
					break
				}
				it.Reason, settled = ReasonOriginalKept, true
			case StatusPartial:
				it.Reason, settled = ReasonPartialCopy, true
			case StatusUnconfirmed:
				it.Reason, settled = CodeUnconfirmed, true
			default:
				it.State = jobs.ItemPending
				left = append(left, i)
			}
		}
	}
	if err == nil || len(left) == 0 {
		return
	}
	failure := moveError(err)
	if failure.Code == CodeInternal {
		if c.remote {
			failure = c.unanswered(err)
		} else {
			c.errs = append(c.errs, discreet(c.op.Type, err))
		}
	}
	switch {
	case failure.Retryable || ctx.Err() != nil:
		c.wait, c.doubt = failure, errors.Is(err, context.DeadlineExceeded)
	case len(left) == 1:
		if !settled {
			c.refuse(left[0], failure.Code)
		}
	case len(left) < len(list):
		// Moves stopped at the first one not made. The others are for later.
		if !settled {
			c.refuse(left[0], failure.Code)
		}
	default:
		half := len(left) / 2
		if c.move(ctx, left[:half]); c.wait == nil {
			c.move(ctx, left[half:])
		}
	}
}

// change deletes or renames the items, all in the same storage.
func (c *chunk) change(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, chunkTime)
	defer cancel()
	places := make([]*place, len(c.items))
	if !c.locate(ctx, places) {
		return
	}
	var list []int
	for i, pl := range places {
		if pl != nil {
			list = append(list, i)
		}
	}
	if len(list) == 0 {
		return
	}
	if c.remote {
		c.changeDrive(ctx, places, list)
		return
	}
	changed := false
	err := c.s.storage.Spaces.Edit(ctx, places[list[0]].policy, "Connexion : "+c.conn.ID, func(sp *workspace.Space) error {
		changed = c.changeRepository(ctx, sp, places, list)
		return nil
	})
	if err != nil { // The repository could not be read.
		for _, i := range list {
			if c.stops(ctx, i, refusal(err)) {
				break
			}
		}
	}
	if changed {
		record, stop := context.WithTimeout(context.WithoutCancel(ctx), chunkIndexTime)
		defer stop()
		c.late = c.s.storage.Sync(record, c.conn.Workspace) != nil
	}
}

// changeRepository changes items of a repository in one commit where possible,
// and reports whether something was changed. Renamings are made in the order of
// the request: one that involves a name left or taken by a former one waits for
// the commit of that one.
func (c *chunk) changeRepository(ctx context.Context, sp *workspace.Space, places []*place, list []int) (changed bool) {
	var ready []int
	files, involved := 0, map[string]bool{}
	commit := func() (goOn bool) {
		group := ready
		ready, files = nil, 0
		clear(involved)
		if len(group) == 0 {
			return true
		}
		if c.commit(ctx, sp, places, group) == nil {
			changed = true
			return true
		}
		// Nothing was changed. One of them, such as a file being edited on the
		// server, does not prevent the others.
		for _, i := range group {
			if err := c.commit(ctx, sp, places, []int{i}); err == nil {
				changed = true
			} else if c.stops(ctx, i, refusal(err)) {
				return false
			}
		}
		return true
	}
	for _, i := range list {
		target := strings.ToUpper(c.targets[i])
		if involved[target] && !commit() {
			return changed
		}
		count, err := c.changeable(ctx, sp, places[i], c.items[i].Version)
		if err != nil {
			if c.stops(ctx, i, refusal(err)) {
				break // The former ones can still be changed, if there is time.
			}
			continue
		}
		if c.op.Type == OpRename {
			if files+count > maxMoveEntries && !commit() {
				return changed
			}
			files += count
			involved[target], involved[strings.ToUpper(c.paths[i])] = true, true
		}
		ready = append(ready, i)
	}
	commit()
	return changed
}

// commit changes items of a repository together, or none of them.
func (c *chunk) commit(ctx context.Context, sp *workspace.Space, places []*place, list []int) error {
	var err error
	if c.op.Type == OpRename {
		renamings := make([]workspace.Renaming, len(list))
		for k, i := range list {
			renamings[k] = workspace.Renaming{Path: places[i].path, Name: c.names[places[i].id]}
		}
		err = sp.RenameAll(ctx, renamings)
	} else {
		paths := make([]string, len(list))
		for k, i := range list {
			paths[k] = places[i].path
		}
		err = sp.DeleteAll(ctx, paths)
	}
	if err != nil {
		return err
	}
	for _, i := range list {
		if c.items[i].State = jobs.ItemDone; c.op.Type == OpRename {
			c.items[i].NewID = c.s.indexes(c.conn.Workspace).PathID(c.targets[i], kindOf(places[i].id) == KindFolder)
		}
	}
	return nil
}

// locate resolves the items to delete or rename, and refuses those that this connection
// may not change. It returns false if they must all wait.
func (c *chunk) locate(ctx context.Context, places []*place) bool {
	ss, err := c.s.begin(ctx, c.conn)
	if err != nil {
		return !c.stops(ctx, 0, err)
	}
	defer ss.close()
	for i, it := range c.items {
		trace := &Trace{}
		pl, err := c.s.writeTarget(WithTrace(ctx, trace), ss, it.ID, kindOf(it.ID) == KindFolder, nil)
		if len(trace.Items) > 0 {
			c.paths[i] = trace.Items[0].Path
		}
		if err == nil && pl.path == pl.root.Path {
			err = fail(CodePolicyDenied, "une racine ne peut être ni renommée ni supprimée")
		}
		if err == nil {
			if places[i] = pl; c.op.Type == OpRename {
				c.targets[i] = pl.renamed(c.names[it.ID])
			}
		} else if c.stops(ctx, i, err) {
			return false
		}
	}
	return true
}

// changeable checks an item of a repository just before it is deleted or renamed,
// and counts its files.
func (c *chunk) changeable(ctx context.Context, sp *workspace.Space, pl *place, version string) (int, error) {
	name := c.names[pl.id]
	if c.op.Type == OpRename && path.Base(pl.path) == name {
		return 0, cloud.ErrSameName
	}
	list := []string{pl.path}
	if kindOf(pl.id) == KindFile {
		if path.Base(pl.path) == workspace.Keep {
			return 0, cloud.ErrName // It only keeps its folder.
		}
		if _, err := current(ctx, sp, pl.path, version); err != nil {
			return 0, err
		}
	} else {
		var err error
		if list, err = pl.below(ctx, sp); err != nil {
			return 0, err
		}
		if len(list) > maxMoveEntries {
			return 0, errTooManyFiles
		}
		x, files := c.s.indexes(c.conn.Workspace), treeFiles{}
		for _, p := range list {
			e, err := sp.File(ctx, p)
			if err != nil {
				return 0, err
			}
			files[x.PathID(p, false)] = e.Blob
		}
		if files.version() != version {
			return 0, gitrepo.ErrConflict
		}
	}
	if c.op.Type != OpRename {
		return len(list), nil
	}
	// Exclusions apply to paths: the new name must not hide anything.
	to := pl.renamed(name)
	for _, p := range list {
		p = to + strings.TrimPrefix(p, pl.path)
		if manifest.ValidatePath(p) != nil {
			return 0, cloud.ErrName
		}
		for at, folder := p, false; len(at) >= len(to); at, folder = path.Dir(at), true {
			if index.Hidden(pl.root, at, folder) {
				return 0, cloud.ErrName
			}
		}
	}
	return len(list), vacant(ctx, sp, path.Dir(pl.path), name, pl.path)
}

// changeDrive changes items of a drive one by one, then indexes the changes
// together.
func (c *chunk) changeDrive(ctx context.Context, places []*place, list []int) {
	first := places[list[0]]
	v, err := c.s.storage.Volume(ctx, first.root.Mount())
	if err != nil {
		for _, i := range list {
			if c.stops(ctx, i, c.unanswered(err)) {
				break
			}
		}
		return
	}
	var changes []cloud.Change
	for _, i := range list {
		pl, version := places[i], c.items[i].Version
		var change cloud.Change
		switch folder := kindOf(pl.id) == KindFolder; {
		case c.op.Type == OpRename && folder:
			change, err = v.Rename(ctx, pl.item, true, c.names[pl.id], pl.reachable, pl.exactly(version))
		case c.op.Type == OpRename:
			change, err = v.Rename(ctx, pl.item, false, c.names[pl.id], pl.moveAllowed, func(files []cloud.Item) error {
				if files[0].Revision() != version {
					return cloud.ErrConflict
				}
				return nil
			})
		case folder:
			change, err = v.TrashExact(ctx, pl.item, pl.shown, pl.exactly(version))
		default:
			change, err = v.Trash(ctx, pl.item, version, pl.allow)
		}
		if err != nil {
			if c.stops(ctx, i, c.unanswered(err)) {
				break
			}
			continue
		}
		if c.items[i].State = jobs.ItemDone; c.op.Type == OpRename {
			c.items[i].NewID = pl.id
		}
		changes = append(changes, change)
	}
	if len(changes) > 0 {
		record, stop := context.WithTimeout(context.WithoutCancel(ctx), chunkIndexTime)
		defer stop()
		_, err := first.remote.RecordBatch(record, changes, nil)
		c.late = err != nil
	}
}

// exactly accepts the files found in a folder of a drive if they make the
// expected version of it.
func (pl *place) exactly(version string) func([]cloud.Item) error {
	return func(found []cloud.Item) error {
		files := treeFiles{}
		for _, it := range found {
			files[pl.remote.RemoteID(it)] = it.Revision()
		}
		if len(files) > maxMoveEntries {
			return cloud.ErrTooMany
		}
		if files.version() != version {
			return cloud.ErrConflict
		}
		return nil
	}
}

// events tells the owner what was done, or not, to each item. One that is still
// pending has no outcome yet, and one out of scope has no path.
func (c *chunk) events() (out []control.Event) {
	for i, it := range c.items {
		if it.State == jobs.ItemPending || c.paths[i] == "" {
			continue
		}
		e := control.Event{Workspace: c.conn.Workspace, Connection: c.conn.ID, Path: c.paths[i], Target: c.targets[i], Detail: "lot", Result: it.Reason}
		switch {
		case c.op.Type == OpMove:
			e.Action = control.ActionMoveItems
		case c.op.Type == OpCopy:
			e.Action = control.ActionCopyItem
		case c.op.Type == OpRename:
			e.Action = control.ActionRenameItem
		case kindOf(it.ID) == KindFolder:
			e.Action = control.ActionDeleteFolder
		default:
			e.Action = control.ActionDeleteFile
		}
		out = append(out, e)
	}
	return out
}
