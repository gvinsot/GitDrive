package index

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Reasons why a cloud document has no text, besides those of the extractors.
const (
	ReasonNotReadable    = "CONTENT_NOT_AVAILABLE"
	ReasonDownloadFailed = "DOWNLOAD_FAILED"
)

// Reasons why a cloud root is not served.
const (
	SourceNotConnected = "ACCOUNT_NOT_CONNECTED"
	SourceRevoked      = "ACCESS_REVOKED"
	SourceGone         = "FOLDER_NOT_FOUND"
	SourceFailing      = "SOURCE_ERROR"
	// SourceNoRepository concerns git_repository roots.
	SourceNoRepository = "REPOSITORY_NOT_FOUND"
)

const (
	reconcileEvery = 6 * time.Hour
	purgeAfter     = 24 * time.Hour
	maxAttempts    = 5
	batchDocuments = 20
	batchBytes     = 32 << 20
	batchTime      = 15 * time.Second
	documentTime   = 90 * time.Second
)

var (
	// ErrPolicyChanged means the index follows another policy than the caller.
	ErrPolicyChanged = errors.New("the policy of the workspace has changed")
	// ErrGone means the mounted folder no longer exists or is not a folder.
	ErrGone = errors.New("the mounted folder is not accessible")
)

// Source is the state of a cloud root.
type Source struct {
	Verified time.Time // Last time the provider confirmed the access.
	Error    string
}

// Remote synchronizes one cloud root. PolicyHash is the policy it was built
// from: nothing is written once the index follows another one.
type Remote struct {
	Index      *Index
	Root       manifest.Root
	PolicyHash string
	Now        func() time.Time
}

func shortHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:min(n, 64)]
}

// spec identifies everything that determines the indexed content of a root.
func spec(r manifest.Root) string {
	m := r.Mount()
	parts := []any{m.Provider, m.Account, m.DriveID, m.FolderID, m.Index, m.Exclude}
	if len(m.ExcludeFolders) > 0 { // Else the roots indexed by earlier versions remain valid.
		ids := make([]string, len(m.ExcludeFolders))
		for i, f := range m.ExcludeFolders {
			ids[i] = f.ID
		}
		slices.Sort(ids)
		parts = append(parts, ids)
	}
	b, _ := json.Marshal(parts)
	return shortHash(string(b), 64)
}

// pruneSources erases the roots that the policy no longer defines identically.
// Those that were only renamed keep their content: reading a whole drive again
// may take hours.
func (x *Index) pruneSources(ctx context.Context, tx *sql.Tx, policy *manifest.Manifest) error {
	current := map[string]manifest.Root{} // Those without content, in the end.
	for _, r := range policy.Roots() {
		if r.Remote() && r.NamesVisible() {
			current[r.Path] = r
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT root, spec FROM sources`)
	if err != nil {
		return err
	}
	defer rows.Close()
	gone := map[string]string{}
	for rows.Next() {
		var root, sp string
		if err := rows.Scan(&root, &sp); err != nil {
			return err
		}
		if r, ok := current[root]; ok && spec(r) == sp {
			delete(current, root)
		} else {
			gone[root] = sp
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	type move struct {
		from string
		to   manifest.Root
	}
	var moves []move
	for _, root := range slices.Sorted(maps.Keys(gone)) {
		renamed := false
		for _, p := range slices.Sorted(maps.Keys(current)) {
			// Some names hide all that is below them.
			if r := current[p]; spec(r) == gone[root] && sensitive(p) == sensitive(root) {
				moves, renamed = append(moves, move{root, r}), true
				delete(current, p)
				break
			}
		}
		if !renamed {
			if err := purge(ctx, tx, root); err != nil {
				return err
			}
		}
	}
	for n := 0; len(moves) > 0; n++ {
		m, to := moves[0], moves[0].to.Path
		moves = moves[1:]
		if slices.ContainsFunc(moves, func(o move) bool { return o.from == to }) {
			// Names were exchanged. No root has such a path.
			to = fmt.Sprintf("//%d", n)
			moves = append(moves, move{to, m.to})
		}
		if err := x.relocate(ctx, tx, m.to.Mount(), m.from, to); err != nil {
			return err
		}
	}
	return nil
}

// relocate gives another path, which must be free, to all that is derived from
// a cloud root, hence other identifiers.
func (x *Index) relocate(ctx context.Context, tx *sql.Tx, m *manifest.Mount, from, to string) error {
	// Fragments refer to documents, whose identifiers change first.
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
		return err
	}
	for _, kind := range []struct{ prefix, list, update string }{
		{"doc_", `SELECT remote_id FROM documents WHERE root = ? AND remote_id <> ''`, `UPDATE documents SET id = ? WHERE id = ?`},
		{"doc_", `SELECT remote_id FROM documents WHERE root = ? AND remote_id <> ''`, `UPDATE fragments SET doc_id = ? WHERE doc_id = ?`},
		{"fld_", `SELECT id FROM remote_items WHERE root = ?`, `UPDATE folders SET id = ? WHERE id = ?`}, // Files change nothing.
	} {
		remotes, err := column(ctx, tx, kind.list, from)
		if err != nil {
			return err
		}
		update, err := tx.PrepareContext(ctx, kind.update)
		if err != nil {
			return err
		}
		defer update.Close()
		for _, id := range remotes {
			if _, err := update.ExecContext(ctx, x.remoteID(kind.prefix, m, to, id), x.remoteID(kind.prefix, m, from, id)); err != nil {
				return err
			}
		}
	}
	for _, q := range []string{
		`UPDATE documents SET root = ?1, path = ?1 || substr(path, length(?2) + 1), parent = ?1 || substr(parent, length(?2) + 1)
WHERE root = ?2 AND remote_id <> ''`,
		`UPDATE folders SET root = ?1, path = ?1 || substr(path, length(?2) + 1), parent = ?1 || substr(parent, length(?2) + 1)
WHERE root = ?2 AND path <> root`,
		`UPDATE remote_items SET root = ?1 WHERE root = ?2`, `UPDATE sources SET root = ?1 WHERE root = ?2`,
	} {
		if _, err := tx.ExecContext(ctx, q, to, from); err != nil {
			return err
		}
	}
	return nil
}

func column(ctx context.Context, tx *sql.Tx, query string, arguments ...any) (out []string, err error) {
	rows, err := tx.QueryContext(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// purge erases everything derived from a cloud root.
func purge(ctx context.Context, tx *sql.Tx, root string) error {
	for _, q := range []string{
		`DELETE FROM documents WHERE root = ? AND remote_id <> ''`, `DELETE FROM remote_items WHERE root = ?`,
		`DELETE FROM folders WHERE root = ? AND path <> root`, `DELETE FROM sources WHERE root = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, root); err != nil {
			return err
		}
	}
	return nil
}

// Sources returns the state of the cloud roots polled at least once.
func Sources(ctx context.Context, tx *sql.Tx) (map[string]Source, error) {
	rows, err := tx.QueryContext(ctx, `SELECT root, verified, error FROM sources`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Source{}
	for rows.Next() {
		var root string
		var s Source
		var verified int64
		if err := rows.Scan(&root, &verified, &s.Error); err != nil {
			return nil, err
		}
		if verified > 0 {
			s.Verified = time.Unix(verified, 0)
		}
		out[root] = s
	}
	return out, rows.Err()
}

// begin starts a write transaction, provided the policy is still current.
func (r *Remote) begin(ctx context.Context) (*sql.Tx, error) {
	tx, err := r.Index.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	st, err := ReadState(ctx, tx)
	if err == nil && st.ManifestHash != r.PolicyHash {
		err = ErrPolicyChanged
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

type sourceRow struct {
	cursor                 string
	reconciled, failingFor int64
}

func (r *Remote) load(ctx context.Context) (row sourceRow, t *tree, err error) {
	tx, err := r.Index.View(ctx)
	if err != nil {
		return row, nil, err
	}
	defer tx.Rollback()
	return r.loadFrom(ctx, tx)
}

func (r *Remote) loadFrom(ctx context.Context, tx *sql.Tx) (row sourceRow, t *tree, err error) {
	err = tx.QueryRowContext(ctx, `SELECT cursor, reconciled, failing_since FROM sources WHERE root = ? AND spec = ?`,
		r.Root.Path, spec(r.Root)).Scan(&row.cursor, &row.reconciled, &row.failingFor)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return row, nil, err
	}
	t = &tree{root: r.Root, items: map[string]cloud.Item{}}
	rows, err := tx.QueryContext(ctx, `SELECT data FROM remote_items WHERE root = ?`, r.Root.Path)
	if err != nil {
		return row, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		var it cloud.Item
		if err := rows.Scan(&data); err != nil {
			return row, nil, err
		}
		if err := json.Unmarshal(data, &it); err != nil {
			return row, nil, err
		}
		t.items[it.ID] = it
	}
	return row, t, rows.Err()
}

// Poll brings the list of files up to date and confirms the access to the
// folder. Contents are read separately by Extract.
func (r *Remote) Poll(ctx context.Context, c cloud.Connector) error {
	seen := r.Index.recorded.last()
	row, t, err := r.load(ctx)
	if err != nil {
		return err
	}
	folder, err := c.Get(ctx, r.Root.Mount().FolderID)
	if errors.Is(err, cloud.ErrNotFound) || err == nil && (folder.Removed || !folder.Folder) {
		return ErrGone
	}
	if err != nil {
		return err
	}
	t.id = folder.ID

	full := row.cursor == "" || r.Now().Sub(time.Unix(row.reconciled, 0)) > reconcileEvery
	for {
		if full {
			// The cursor is taken first, so changes made while reading the
			// folders are replayed afterwards.
			if row.cursor, err = c.Cursor(ctx); err != nil {
				return err
			}
			t.items = map[string]cloud.Item{}
			if err := t.crawl(ctx, c, t.id); err != nil {
				if errors.Is(err, cloud.ErrNotFound) {
					return ErrGone
				}
				return err
			}
			row.reconciled = r.Now().Unix()
		}
		verified := r.Now()
		changes, next, err := c.Changes(ctx, row.cursor)
		if errors.Is(err, cloud.ErrCursorInvalid) && !full {
			full = true
			continue
		}
		if err != nil {
			return err
		}
		if err := t.apply(ctx, c, changes); err != nil {
			return err
		}
		row.cursor = next
		for {
			if seen, err = r.catchUp(ctx, c, t, seen); err != nil {
				return err
			}
			if err := r.store(ctx, t, row, verified, full, seen); !errors.Is(err, errRecorded) {
				return err
			}
		}
	}
}

type knownDoc struct{ path, name, version, modified, url string }

// store applies the difference between a tree and the index.
func (r *Remote) store(ctx context.Context, t *tree, row sourceRow, verified time.Time, full bool, seen int) error {
	list := t.layout()
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(r.Index.recorded.since(r.Root.Path, seen)) > 0 {
		return errRecorded
	}
	changed, err := r.storeItems(ctx, tx, t)
	if err != nil {
		return err
	}
	if changed {
		if err := r.storeDocuments(ctx, tx, list); err != nil {
			return err
		}
		if err := bump(ctx, tx); err != nil {
			return err
		}
	}
	if full {
		// Give another chance to the contents that could not be read.
		if _, err := tx.ExecContext(ctx, `UPDATE documents SET status = ?, reason = '', attempts = 0
WHERE root = ? AND reason = ?`, StatusPending, r.Root.Path, ReasonDownloadFailed); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO sources
(root, spec, cursor, verified, reconciled, failing_since, error) VALUES (?, ?, ?, ?, ?, 0, '')`,
		r.Root.Path, spec(r.Root), row.cursor, verified.Unix(), row.reconciled); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.Index.recorded.forget(r.Root.Path, seen)
	return nil
}

func (r *Remote) storeItems(ctx context.Context, tx *sql.Tx, t *tree) (changed bool, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, data FROM remote_items WHERE root = ?`, r.Root.Path)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	old := map[string]string{}
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return false, err
		}
		old[id] = data
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for id, it := range t.items {
		it.Modified = it.Modified.UTC()
		data, err := json.Marshal(it)
		if err != nil {
			return false, err
		}
		if old[id] != string(data) {
			changed = true
			if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO remote_items (root, id, data) VALUES (?, ?, ?)`,
				r.Root.Path, id, string(data)); err != nil {
				return false, err
			}
		}
		delete(old, id)
	}
	for id := range old {
		changed = true
		if _, err := tx.ExecContext(ctx, `DELETE FROM remote_items WHERE root = ? AND id = ?`, r.Root.Path, id); err != nil {
			return false, err
		}
	}
	return changed, nil
}

// id identifies a cloud object in this root, whatever its name and location.
func (r *Remote) id(prefix, remote string) string {
	return r.Index.remoteID(prefix, r.Root.Mount(), r.Root.Path, remote)
}

// remoteID identifies an object of a drive mounted at a path.
func (x *Index) remoteID(prefix string, m *manifest.Mount, at, remote string) string {
	return x.id(prefix, "cloud\x00"+at+"\x00"+m.Account+"\x00"+m.DriveID+"\x00"+remote)
}

func (r *Remote) storeDocuments(ctx context.Context, tx *sql.Tx, list []placed) error {
	root := r.Root.Path
	if _, err := tx.ExecContext(ctx, `DELETE FROM folders WHERE root = ? AND path <> root`, root); err != nil {
		return err
	}
	known, err := r.knownDocuments(ctx, tx)
	if err != nil {
		return err
	}
	now := r.Now().UTC().Format(time.RFC3339)
	for _, p := range list {
		if p.Folder {
			if _, err := tx.ExecContext(ctx, `INSERT INTO folders (id, path, parent, root) VALUES (?, ?, ?, ?)`,
				r.id("fld_", p.ID), p.path, p.parent, root); err != nil {
				return err
			}
			continue
		}
		id := r.id("doc_", p.ID)
		version := p.Revision()
		doc := knownDoc{p.path, p.Name, version, p.Modified.UTC().Format(time.RFC3339), p.URL}
		old, exists := known[id]
		delete(known, id)
		if exists && old == doc {
			continue
		}
		if exists && old.version == version {
			if _, err := tx.ExecContext(ctx, `UPDATE documents SET path = ?, parent = ?, name = ?, extension = ?, modified = ?, url = ?
WHERE id = ?`, doc.path, p.parent, doc.name, p.Extension, doc.modified, doc.url, id); err != nil {
				return err
			}
			if old.name != doc.name {
				if err := setTitle(ctx, tx, id, doc.name); err != nil {
					return err
				}
			}
			continue
		}
		status, reason := StatusMetadata, ""
		if r.Root.Index == manifest.IndexFulltext {
			status = StatusPending
			if reason = ReasonNotReadable; p.Format != "" {
				reason = extract.Precheck(p.Format, p.Size)
			}
			if reason != "" {
				status = StatusUnavailable
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO documents
(id, path, parent, root, name, extension, version, size, modified, indexed_at, status, reason, chars, remote_id, url)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`, id, doc.path, p.parent, root, doc.name, p.Extension,
			version, p.Size, doc.modified, now, status, reason, p.ID, doc.url); err != nil {
			return err
		}
		if err := setTitle(ctx, tx, id, doc.name); err != nil {
			return err
		}
	}
	for id := range known {
		if _, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

func (r *Remote) knownDocuments(ctx context.Context, tx *sql.Tx) (map[string]knownDoc, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, path, name, version, modified, url FROM documents
WHERE root = ? AND remote_id <> ''`, r.Root.Path)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]knownDoc{}
	for rows.Next() {
		var id string
		var d knownDoc
		if err := rows.Scan(&id, &d.path, &d.name, &d.version, &d.modified, &d.url); err != nil {
			return nil, err
		}
		out[id] = d
	}
	return out, rows.Err()
}

// Fail records why a root could not be polled. A withdrawn access blocks the
// root at once, and erases what was derived from it: immediately when the
// owner or the provider removed the folder, after a day when the consent may
// simply have expired. For any other error the last verification stands until
// it is too old.
func (r *Remote) Fail(ctx context.Context, reason string) error {
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := r.Now().Unix()
	if _, err := tx.ExecContext(ctx, `INSERT INTO sources (root, spec, cursor, verified, reconciled, failing_since, error)
VALUES (?1, ?2, '', 0, 0, ?3, ?4) ON CONFLICT (root) DO UPDATE SET error = ?4,
failing_since = CASE WHEN failing_since = 0 OR error <> ?4 THEN ?3 ELSE failing_since END`,
		r.Root.Path, spec(r.Root), now, reason); err != nil {
		return err
	}
	if reason != SourceFailing {
		var since int64
		if err := tx.QueryRowContext(ctx, `UPDATE sources SET verified = 0 WHERE root = ? RETURNING failing_since`,
			r.Root.Path).Scan(&since); err != nil {
			return err
		}
		if reason != SourceRevoked || now-since >= int64(purgeAfter/time.Second) {
			if err := purge(ctx, tx, r.Root.Path); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO sources (root, spec, cursor, verified, reconciled, failing_since, error)
VALUES (?, ?, '', 0, 0, ?, ?)`, r.Root.Path, spec(r.Root), since, reason); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

type extracted struct {
	id, version, reason string
	frags               []extract.Fragment
	retry               bool // Nothing could be concluded.
}

// Extract reads the pending contents until the deadline. It reports whether
// some remain. Work is saved in batches, so an interruption loses little.
func (r *Remote) Extract(ctx context.Context, c cloud.Connector, deadline time.Time) (more bool, err error) {
	type task struct {
		id, version string
		item        cloud.Item
	}
	var tasks []task
	rows, err := r.Index.db.QueryContext(ctx, `SELECT d.id, d.version, i.data FROM documents d
JOIN remote_items i ON i.root = d.root AND i.id = d.remote_id
WHERE d.root = ? AND d.status = ? ORDER BY d.attempts, d.id LIMIT 5000`, r.Root.Path, StatusPending)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var t task
		var data []byte
		if err := rows.Scan(&t.id, &t.version, &data); err != nil {
			return false, err
		}
		if err := json.Unmarshal(data, &t.item); err != nil {
			return false, err
		}
		tasks = append(tasks, t)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}

	var batch []extracted
	size, started, failures := 0, time.Now(), 0
	for _, t := range tasks {
		if time.Now().After(deadline) {
			more = true
			break
		}
		res, n, err := r.read(ctx, c, t.item)
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		var limited *cloud.RateLimitError
		if errors.As(err, &limited) || errors.Is(err, cloud.ErrRevoked) {
			return true, errors.Join(err, r.save(ctx, batch))
		}
		if res.id, res.version = t.id, t.version; err != nil {
			res.retry = true
			failures++
		} else {
			failures = 0
		}
		batch, size = append(batch, res), size+n
		if failures == 3 {
			// Probably an outage: do not condemn every document.
			return true, errors.Join(err, r.save(ctx, batch))
		}
		if len(batch) >= batchDocuments || size >= batchBytes || time.Since(started) > batchTime {
			if err := r.save(ctx, batch); err != nil {
				return true, err
			}
			batch, size, started = nil, 0, time.Now()
		}
	}
	return more || len(tasks) == 5000, r.save(ctx, batch)
}

func (r *Remote) read(ctx context.Context, c cloud.Connector, it cloud.Item) (res extracted, size int, err error) {
	// The extraction has its own limit, and may have to wait for others.
	download, cancel := context.WithTimeout(ctx, documentTime)
	defer cancel()
	data, err := c.Read(download, it, extract.MaxSize(it.Format))
	switch {
	case errors.Is(err, cloud.ErrTooLarge):
		return extracted{reason: extract.ReasonTooLarge}, 0, nil
	case errors.Is(err, cloud.ErrForbidden):
		return extracted{reason: ReasonNotReadable}, 0, nil
	case err != nil:
		return res, 0, err
	}
	// The content must be that of the listed version, not of a newer one.
	now, err := c.Get(download, it.ID)
	if err != nil {
		return res, 0, err
	}
	if now.Version != it.Version || now.Removed {
		res.retry = true // The next poll will list the new version.
		return res, 0, nil
	}
	res.frags, res.reason, err = extract.Document(ctx, it.Format, data)
	return res, len(data), err
}

// save stores contents, except for documents that changed meanwhile.
func (r *Remote) save(ctx context.Context, batch []extracted) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	changed := false
	now := r.Now().UTC().Format(time.RFC3339)
	for _, b := range batch {
		if b.retry {
			if _, err := tx.ExecContext(ctx, `UPDATE documents SET attempts = attempts + 1,
status = CASE WHEN attempts + 1 >= ?1 THEN ?2 ELSE status END, reason = CASE WHEN attempts + 1 >= ?1 THEN ?3 ELSE reason END
WHERE id = ?4 AND version = ?5 AND status = ?6`, maxAttempts, StatusUnavailable, ReasonDownloadFailed, b.id, b.version, StatusPending); err != nil {
				return err
			}
			continue
		}
		status, chars := StatusIndexed, 0
		if b.reason != "" {
			status = StatusUnavailable
		}
		for _, f := range b.frags {
			chars += f.Len
		}
		res, err := tx.ExecContext(ctx, `UPDATE documents SET status = ?, reason = ?, chars = ?, indexed_at = ?
WHERE id = ? AND version = ? AND status = ?`, status, b.reason, chars, now, b.id, b.version, StatusPending)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			continue
		}
		changed = true
		if err := addFragments(ctx, tx, b.id, b.frags); err != nil {
			return fmt.Errorf("index a document: %w", err)
		}
	}
	if changed {
		if err := bump(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}
