// Package jobs stores the batch jobs of one workspace: their frozen selection,
// their progress and their results. It holds identifiers, counts and positions,
// but neither names nor texts of documents. Only the request of a job, erased when
// it expires, may hold what was typed: searched terms or new names. Jobs that
// read keep a row for each document, those that change files one for each item,
// see items.go.
package jobs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/control"
)

// States of a job.
const (
	Queued    = "queued"
	Running   = "running"
	Paused    = "paused"
	Completed = "completed"
	Partial   = "partial"
	Failed    = "failed"
	Cancelled = "cancelled"
	Expired   = "expired" // Results are erased, the identifier is remembered.
)

// States of a document in a job.
const (
	DocPending   = "pending"
	DocDone      = "done"
	DocFailed    = "failed"
	DocWithdrawn = "withdrawn" // No longer accessible: its contribution is erased.
)

const (
	// Retention is how long a job and its results are kept.
	Retention = 7 * 24 * time.Hour
	// tombstone is how long an expired job is still recognized.
	tombstone = 30 * 24 * time.Hour
	// maxFailures bounds the consecutive internal errors of a job.
	maxFailures = 5
)

var (
	// ErrConflict means an idempotency key was used for another request.
	ErrConflict = errors.New("idempotency key already used for another request")
	// ErrTooMany means the workspace has too many unfinished jobs.
	ErrTooMany = errors.New("too many unfinished jobs")
	// ErrNotActive means the job ended meanwhile, for instance by cancellation.
	ErrNotActive = errors.New("the job is no longer active")
)

const schemaVersion = 2

// schema is the first version. The later ones are added to it, so that the jobs
// and the idempotency keys of an earlier version remain.
const schema = `
CREATE TABLE jobs (
  id TEXT PRIMARY KEY, connection TEXT NOT NULL, idem_key TEXT, body_hash TEXT NOT NULL,
  operation TEXT NOT NULL, request TEXT NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
  created INTEGER NOT NULL, updated INTEGER NOT NULL, expires INTEGER NOT NULL,
  selected INTEGER NOT NULL DEFAULT 0, as_of INTEGER NOT NULL DEFAULT 0, generation INTEGER NOT NULL DEFAULT 0,
  engine TEXT NOT NULL DEFAULT '', checked TEXT NOT NULL DEFAULT '',
  revision INTEGER NOT NULL DEFAULT 0, failures INTEGER NOT NULL DEFAULT 0,
  UNIQUE (connection, idem_key)
) STRICT;
CREATE TABLE documents (
  job_id TEXT NOT NULL REFERENCES jobs (id) ON DELETE CASCADE, doc_id TEXT NOT NULL,
  object TEXT NOT NULL, version TEXT NOT NULL, root TEXT NOT NULL,
  provider TEXT NOT NULL, extension TEXT NOT NULL, month TEXT NOT NULL, size INTEGER NOT NULL,
  state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
  matched INTEGER NOT NULL DEFAULT 0, occurrences INTEGER NOT NULL DEFAULT 0, detail TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (job_id, doc_id), UNIQUE (job_id, object)
) STRICT, WITHOUT ROWID;
CREATE INDEX documents_state ON documents (job_id, state);`

const active = `('queued', 'running', 'paused')`

// additions brings version 1 to version 2.
const additions = `
ALTER TABLE jobs ADD COLUMN resume INTEGER NOT NULL DEFAULT 0;
ALTER TABLE jobs ADD COLUMN unsynced INTEGER NOT NULL DEFAULT 0;` + itemsSchema

// Job is a batch job.
type Job struct {
	ID, Connection, Operation string
	Request                   []byte // Normalized request, in JSON.
	State, Reason             string
	Created, Updated, Expires time.Time
	Selected                  bool // The selection is frozen.
	// AsOf and Generation identify the state of the index at the selection.
	AsOf       time.Time
	Generation int64
	Engine     string // What produced the texts already examined.
	Checked    string // Index state for which the accesses were last checked.
	Revision   int64  // Changes with the results.
	Failures   int    // In a row.
	// Resume is when a paused job that changes files may go on.
	Resume time.Time
	// Unsynced is set if changes made by the job could not be indexed at once.
	Unsynced bool
}

// Active reports whether the job may still progress.
func (j *Job) Active() bool { return j.State == Queued || j.State == Running || j.State == Paused }

// Document is a selected document and its contribution.
type Document struct {
	ID string
	// Object identifies the source file: two mounts may show the same one.
	Object                     string
	Version, Root              string
	Provider, Extension, Month string
	Size                       int64 // -1 if unknown.
	State, Reason              string
	Matched                    bool
	Occurrences                int
	Detail                     string
}

// Selection is what a job froze.
type Selection struct {
	AsOf            time.Time
	Generation      int64
	Engine, Checked string
	Documents       iter.Seq2[Document, error]
	Limit           int
}

// Store is the job database of one workspace.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens or creates a job file.
func Open(file string) (*Store, error) {
	db, err := control.OpenSQLite(file)
	if err != nil {
		return nil, err
	}
	if err := prepare(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", file, err)
	}
	s := &Store{db: db, now: time.Now}
	if err := s.settle(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", file, err)
	}
	return s, nil
}

// prepare creates the schema, or completes that of version 1. Jobs are
// temporary, so those of any other schema are dropped.
func prepare(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version == schemaVersion {
		return err
	}
	change := `DROP TABLE IF EXISTS items;` + additions
	if version != 1 {
		change = `DROP TABLE IF EXISTS items; DROP TABLE IF EXISTS documents; DROP TABLE IF EXISTS jobs;` + schema + additions
	}
	if _, err := tx.Exec(change + fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

const columns = `SELECT id, connection, operation, request, state, reason, created, updated, expires,
selected, as_of, generation, engine, checked, revision, failures, resume, unsynced FROM jobs `

func scan(row interface{ Scan(...any) error }) (*Job, error) {
	var j Job
	var created, updated, expires, asOf, resume int64
	err := row.Scan(&j.ID, &j.Connection, &j.Operation, &j.Request, &j.State, &j.Reason, &created, &updated, &expires,
		&j.Selected, &asOf, &j.Generation, &j.Engine, &j.Checked, &j.Revision, &j.Failures, &resume, &j.Unsynced)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, control.ErrNotFound
	}
	j.Created, j.Updated, j.Expires, j.AsOf = time.Unix(created, 0), time.Unix(updated, 0), time.Unix(expires, 0), time.Unix(asOf, 0)
	j.Resume = time.Unix(resume, 0)
	return &j, err
}

// Create records a job, or returns the one already created with the same key
// and the same body. maxActive bounds the unfinished jobs of the workspace.
// items are what a job changes, none if it only reads.
func (s *Store) Create(ctx context.Context, conn, key, hash, operation string, request []byte, maxActive int, items ...Item) (*Job, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	now := s.now()
	if err := expire(ctx, tx, now); err != nil {
		return nil, false, err
	}
	var id, known string
	err = tx.QueryRowContext(ctx, `SELECT id, body_hash FROM jobs WHERE connection = ? AND idem_key = ?`, conn, key).Scan(&id, &known)
	created := errors.Is(err, sql.ErrNoRows)
	switch {
	case created:
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE state IN `+active).Scan(&n); err != nil {
			return nil, false, err
		}
		if n >= maxActive {
			return nil, false, ErrTooMany
		}
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		id = "job_" + hex.EncodeToString(b)
		if _, err := tx.ExecContext(ctx, `INSERT INTO jobs (id, connection, idem_key, body_hash, operation, request, state, created, updated, expires)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, conn, key, hash, operation, string(request), Queued,
			now.Unix(), now.Unix(), now.Add(Retention).Unix()); err != nil {
			return nil, false, err
		}
		if err := addItems(ctx, tx, id, items); err != nil {
			return nil, false, err
		}
	case err != nil:
		return nil, false, err
	case known != hash:
		return nil, false, ErrConflict
	}
	j, err := scan(tx.QueryRowContext(ctx, columns+`WHERE id = ?`, id))
	if err != nil {
		return nil, false, err
	}
	return j, created, tx.Commit()
}

// Get returns a job of a connection, or control.ErrNotFound.
func (s *Store) Get(ctx context.Context, conn, id string) (*Job, error) {
	return scan(s.db.QueryRowContext(ctx, columns+`WHERE id = ? AND connection = ?`, id, conn))
}

// Active lists the unfinished jobs, oldest first.
func (s *Store) Active(ctx context.Context) ([]*Job, error) {
	rows, err := s.db.QueryContext(ctx, columns+`WHERE state IN `+active+` ORDER BY created, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Job
	for rows.Next() {
		j, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// Expire erases the jobs whose retention is over.
func (s *Store) Expire(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := expire(ctx, tx, s.now()); err != nil {
		return err
	}
	return tx.Commit()
}

func expire(ctx context.Context, tx *sql.Tx, now time.Time) error {
	for _, table := range []string{"documents", "items"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE job_id IN
(SELECT id FROM jobs WHERE expires <= ? AND state <> ?)`, now.Unix(), Expired); err != nil {
			return err
		}
	}
	// The request may hold searched terms: it goes with the results.
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET state = ?1, reason = '', request = '', body_hash = '', idem_key = NULL,
revision = revision + 1 WHERE expires <= ?2 AND state <> ?1`, Expired, now.Unix()); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE expires <= ?`, now.Add(-tombstone).Unix())
	return err
}

// update changes an active job in a transaction, together with what fn does.
func (s *Store) update(ctx context.Context, id string, fn func(*sql.Tx) error, set string, args ...any) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET `+set+`, updated = ?, revision = revision + 1 WHERE id = ? AND state IN `+active,
		append(args, s.now().Unix(), id)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotActive
	}
	if fn != nil {
		if err := fn(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ErrTooLarge means a selection exceeds its limit.
var ErrTooLarge = errors.New("selection too large")

// Select freezes the selection of a job, all at once.
func (s *Store) Select(ctx context.Context, id string, sel Selection) error {
	return s.update(ctx, id, func(tx *sql.Tx) error {
		// A file seen through two mounts is counted once.
		stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO documents
(job_id, doc_id, object, version, root, provider, extension, month, size, state) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		n := 0
		for d, err := range sel.Documents {
			if err != nil {
				return err
			}
			if n++; n > sel.Limit {
				return ErrTooLarge
			}
			if _, err := stmt.ExecContext(ctx, id, d.ID, d.Object, d.Version, d.Root, d.Provider, d.Extension, d.Month, d.Size, d.State); err != nil {
				return err
			}
		}
		return nil
	}, `state = ?, reason = '', failures = 0, selected = 1, as_of = ?, generation = ?, engine = ?, checked = ?`,
		Running, sel.AsOf.Unix(), sel.Generation, sel.Engine, sel.Checked)
}

// Pending returns some documents that remain to be processed.
func (s *Store) Pending(ctx context.Context, id string, limit int) ([]Document, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT doc_id, version FROM documents WHERE job_id = ? AND state = ? ORDER BY doc_id LIMIT ?`,
		id, DocPending, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Document
	for rows.Next() {
		var d Document
		if err := rows.Scan(&d.ID, &d.Version); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Save publishes contributions. The state of each document is the resumption
// point: both are written at once, so none is counted twice or lost.
func (s *Store) Save(ctx context.Context, id string, docs []Document) error {
	return s.update(ctx, id, func(tx *sql.Tx) error {
		for _, d := range docs {
			if _, err := tx.ExecContext(ctx, `UPDATE documents SET state = ?, reason = ?, matched = ?, occurrences = ?, detail = ?
WHERE job_id = ? AND doc_id = ? AND state = ?`, d.State, d.Reason, d.Matched, d.Occurrences, d.Detail, id, d.ID, DocPending); err != nil {
				return err
			}
		}
		return nil
	}, `state = ?, reason = '', failures = 0`, Running)
}

// Finish ends a job whose documents or items are all processed. An item skipped
// as the request asked is not missing.
func (s *Store) Finish(ctx context.Context, id string) error {
	return s.update(ctx, id, nil, `reason = '', state = CASE WHEN EXISTS (SELECT 1 FROM documents WHERE job_id = jobs.id AND state <> ?)
OR EXISTS (SELECT 1 FROM items WHERE job_id = jobs.id AND state <> ? AND state <> ?) THEN ? ELSE ? END`,
		DocDone, ItemDone, ItemSkipped, Partial, Completed)
}

// Stop ends a job early. The items not tried yet will not be.
func (s *Store) Stop(ctx context.Context, id, state, reason string) error {
	return s.update(ctx, id, func(tx *sql.Tx) error { return skipRest(ctx, tx, id) }, `state = ?, reason = ?`, state, reason)
}

// Pause suspends a job until its source is available again.
func (s *Store) Pause(ctx context.Context, j *Job, reason string) error {
	if j.State == Paused && j.Reason == reason {
		return nil
	}
	return s.update(ctx, j.ID, nil, `state = ?, reason = ?`, Paused, reason)
}

// Failure counts an internal error, and gives up after several in a row.
func (s *Store) Failure(ctx context.Context, id string) error {
	return s.update(ctx, id, func(tx *sql.Tx) error { return skipRest(ctx, tx, id) }, `failures = failures + 1, state = CASE WHEN failures + 1 >= ? THEN ? ELSE state END,
reason = CASE WHEN failures + 1 >= ? THEN 'INTERNAL' ELSE reason END`, maxFailures, Failed, maxFailures)
}

// Restart examines all texts again: they are now extracted by another engine.
func (s *Store) Restart(ctx context.Context, id, engine string) error {
	return s.update(ctx, id, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE documents SET state = ?, reason = '', matched = 0, occurrences = 0, detail = ''
WHERE job_id = ? AND state <> ?`, DocPending, id, DocWithdrawn)
		return err
	}, `engine = ?`, engine)
}

// Roots returns the roots of the documents not withdrawn.
func (s *Store) Roots(ctx context.Context, id string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT root FROM documents WHERE job_id = ? AND state <> ?`, id, DocWithdrawn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			return nil, err
		}
		out = append(out, root)
	}
	return out, rows.Err()
}

// Accessible returns the documents of a job not withdrawn, with their root.
func (s *Store) Accessible(ctx context.Context, id string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT doc_id, root FROM documents WHERE job_id = ? AND state <> ?`, id, DocWithdrawn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var doc, root string
		if err := rows.Scan(&doc, &root); err != nil {
			return nil, err
		}
		out[doc] = root
	}
	return out, rows.Err()
}

// Withdraw erases the contributions of documents that are no longer
// accessible, whatever the state of the job, and records the index state for
// which this was checked.
func (s *Store) Withdraw(ctx context.Context, id string, docs []string, checked string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, doc := range docs {
		if _, err := tx.ExecContext(ctx, `UPDATE documents SET state = ?, reason = '', version = '', extension = '', month = '',
provider = '', size = 0, matched = 0, occurrences = 0, detail = '' WHERE job_id = ? AND doc_id = ?`, DocWithdrawn, id, doc); err != nil {
			return err
		}
	}
	set := `checked = ?`
	if len(docs) > 0 {
		set += `, revision = revision + 1, state = CASE state WHEN 'completed' THEN 'partial' ELSE state END`
	}
	if _, err := tx.ExecContext(ctx, `UPDATE jobs SET `+set+` WHERE id = ?`, checked, id); err != nil {
		return err
	}
	return tx.Commit()
}

// Snapshot is a consistent view of a job and its results.
type Snapshot struct {
	*Job
	tx *sql.Tx
}

// Snapshot opens a view of a job. The caller must Close it.
func (s *Store) Snapshot(ctx context.Context, conn, id string) (*Snapshot, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	j, err := scan(tx.QueryRowContext(ctx, columns+`WHERE id = ? AND connection = ?`, id, conn))
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return &Snapshot{j, tx}, nil
}

// Close ends the view.
func (v *Snapshot) Close() { _ = v.tx.Rollback() }

// Totals counts the documents or the items of a job by state.
type Totals struct {
	Selected, Done, Failed, Skipped, Withdrawn, Matched, Occurrences int
}

// Totals returns the counters of the job.
func (v *Snapshot) Totals(ctx context.Context) (t Totals, err error) {
	err = v.tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE state = 'done'), count(*) FILTER (WHERE state = 'failed'),
count(*) FILTER (WHERE state = 'withdrawn'), coalesce(sum(matched), 0), coalesce(sum(occurrences), 0) FROM documents WHERE job_id = ?`, v.ID).
		Scan(&t.Selected, &t.Done, &t.Failed, &t.Withdrawn, &t.Matched, &t.Occurrences)
	if err != nil || t.Selected > 0 {
		return t, err
	}
	err = v.tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE state = 'done'), count(*) FILTER (WHERE state = 'failed'),
count(*) FILTER (WHERE state = 'skipped') FROM items WHERE job_id = ?`, v.ID).Scan(&t.Selected, &t.Done, &t.Failed, &t.Skipped)
	return t, err
}

// Reason is a cause of failure.
type Reason struct {
	Code  string
	Files int
}

// Reasons counts the failed documents or items by cause.
func (v *Snapshot) Reasons(ctx context.Context) ([]Reason, error) {
	rows, err := v.tx.QueryContext(ctx, `SELECT reason, count(*) FROM (
SELECT reason FROM documents WHERE job_id = ?1 AND state = ?2 UNION ALL SELECT reason FROM items WHERE job_id = ?1 AND state = ?3)
GROUP BY reason ORDER BY reason`, v.ID, DocFailed, ItemFailed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reason
	for rows.Next() {
		var r Reason
		if err := rows.Scan(&r.Code, &r.Files); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Dimensions of an inventory.
const (
	ByExtension = "extension"
	ByMonth     = "modified_month"
	ByProvider  = "provider"
)

// dimensions maps them to columns: no other name ever reaches a query.
var dimensions = map[string]string{ByExtension: "extension", ByMonth: "month", ByProvider: "provider"}

// ValidDimension reports whether an inventory can be grouped by name.
func ValidDimension(name string) bool { return dimensions[name] != "" }

// Group is a line of an inventory. Values follow the requested dimensions.
type Group struct {
	Values              []string
	Files, UnknownSizes int
	KnownBytes          int64
}

// Groups counts the documents, by values of the dimensions.
func (v *Snapshot) Groups(ctx context.Context, by []string) ([]Group, error) {
	cols := make([]string, len(by))
	for i, name := range by {
		if cols[i] = dimensions[name]; cols[i] == "" {
			return nil, fmt.Errorf("unknown dimension %q", name)
		}
	}
	list := strings.Join(cols, ", ")
	rows, err := v.tx.QueryContext(ctx, `SELECT count(*), count(*) FILTER (WHERE size < 0), coalesce(sum(size) FILTER (WHERE size >= 0), 0), `+
		list+` FROM documents WHERE job_id = ? AND state = ? GROUP BY `+list+` ORDER BY `+list, v.ID, DocDone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		g := Group{Values: make([]string, len(by))}
		dest := []any{&g.Files, &g.UnknownSizes, &g.KnownBytes}
		for i := range g.Values {
			dest = append(dest, &g.Values[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Filter restricts a list of documents.
type Filter struct {
	State   string
	Matched bool
	// By and Values designate a group.
	By, Values []string
}

// Documents lists documents, those with the most occurrences first.
func (v *Snapshot) Documents(ctx context.Context, f Filter, limit, offset int) ([]Document, error) {
	cond, args := `job_id = ? AND state = ?`, []any{v.ID, f.State}
	if f.Matched {
		cond += ` AND matched = 1`
	}
	for i, name := range f.By {
		cond += ` AND ` + dimensions[name] + ` = ?`
		args = append(args, f.Values[i])
	}
	rows, err := v.tx.QueryContext(ctx, `SELECT doc_id, version, reason, occurrences, detail FROM documents WHERE `+cond+`
ORDER BY occurrences DESC, doc_id LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Document
	for rows.Next() {
		var d Document
		if err := rows.Scan(&d.ID, &d.Version, &d.Reason, &d.Occurrences, &d.Detail); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
