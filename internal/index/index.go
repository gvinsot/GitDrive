// Package index maintains the SQLite FTS5 index of one workspace. Each
// workspace has its own database file, hence no cross-workspace query exists.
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
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Document states.
const (
	StatusIndexed     = "indexed"     // Text is searchable.
	StatusMetadata    = "metadata"    // Text is not indexed, by policy.
	StatusUnavailable = "unavailable" // Text could not be extracted.
	StatusPending     = "pending"     // Text of a cloud file is not read yet.
)

const schemaVersion = "2"

// rulesVersion must change with what is left out of the index: Hidden, or the
// paths of gitrepo.Files. What earlier rules let in is not served any more. The
// texts already read are kept.
const rulesVersion = "2"

// Fragment 0 of each document carries only its title, the others only text.
const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS folders (
  id TEXT PRIMARY KEY, path TEXT NOT NULL UNIQUE, parent TEXT NOT NULL, root TEXT NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS folders_parent ON folders (parent);
CREATE TABLE IF NOT EXISTS documents (
  id TEXT PRIMARY KEY, path TEXT NOT NULL, parent TEXT NOT NULL, root TEXT NOT NULL,
  name TEXT NOT NULL, extension TEXT NOT NULL, version TEXT NOT NULL, size INTEGER NOT NULL,
  modified TEXT NOT NULL, indexed_at TEXT NOT NULL, status TEXT NOT NULL, reason TEXT NOT NULL,
  chars INTEGER NOT NULL, remote_id TEXT NOT NULL DEFAULT '', url TEXT NOT NULL DEFAULT '',
  attempts INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX IF NOT EXISTS documents_parent ON documents (parent);
CREATE INDEX IF NOT EXISTS documents_root ON documents (root, status);
CREATE TABLE IF NOT EXISTS sources (
  root TEXT PRIMARY KEY, spec TEXT NOT NULL, cursor TEXT NOT NULL, verified INTEGER NOT NULL,
  reconciled INTEGER NOT NULL, failing_since INTEGER NOT NULL, error TEXT NOT NULL
) STRICT;
CREATE TABLE IF NOT EXISTS remote_items (
  root TEXT NOT NULL, id TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY (root, id)
) STRICT, WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS fragments (
  id INTEGER PRIMARY KEY, doc_id TEXT NOT NULL REFERENCES documents (id) ON DELETE CASCADE,
  seq INTEGER NOT NULL, pos INTEGER NOT NULL, len INTEGER NOT NULL,
  line_start INTEGER NOT NULL, line_end INTEGER NOT NULL, page INTEGER NOT NULL, section TEXT NOT NULL,
  title TEXT NOT NULL, text TEXT NOT NULL, UNIQUE (doc_id, seq)
) STRICT;
CREATE VIRTUAL TABLE IF NOT EXISTS fts USING fts5 (
  title, text, content='fragments', content_rowid='id', tokenize="unicode61 remove_diacritics 2"
);
CREATE TRIGGER IF NOT EXISTS fragments_ai AFTER INSERT ON fragments BEGIN
  INSERT INTO fts (rowid, title, text) VALUES (new.id, new.title, new.text);
END;
CREATE TRIGGER IF NOT EXISTS fragments_ad AFTER DELETE ON fragments BEGIN
  INSERT INTO fts (fts, rowid, title, text) VALUES ('delete', old.id, old.title, old.text);
END;`

// Index is the index of one workspace.
type Index struct {
	db        *sql.DB
	workspace string
	recorded  records
}

// State identifies the content of the index.
type State struct {
	Generation   int64
	Commit       string
	ManifestHash string
	// Repositories gives the indexed commit of each git_repository root, empty
	// if its repository could not be read.
	Repositories map[string]string
	SyncedAt     time.Time
}

// Open opens or creates an index file.
func Open(file, workspace string) (*Index, error) {
	db, err := control.OpenSQLite(file)
	if err != nil {
		return nil, err
	}
	if err := prepare(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", file, err)
	}
	return &Index{db: db, workspace: workspace}, nil
}

// prepare creates the schema. An index only holds derived data, so one having
// another schema is emptied and rebuilt.
func prepare(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tables int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name = 'meta'`).Scan(&tables); err != nil {
		return err
	}
	if tables > 0 {
		var previous string
		err := tx.QueryRow(`SELECT value FROM meta WHERE key = 'engine'`).Scan(&previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if !strings.HasPrefix(previous, schemaVersion+"/") {
			for _, t := range []string{"fts", "fragments", "documents", "folders", "sources", "remote_items", "meta"} {
				if _, err := tx.Exec(`DROP TABLE IF EXISTS ` + t); err != nil {
					return err
				}
			}
		}
	}
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes the database.
func (x *Index) Close() error { return x.db.Close() }

// View starts a read-only transaction: every query sees the same generation.
func (x *Index) View(ctx context.Context) (*sql.Tx, error) {
	return x.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
}

func (x *Index) id(prefix, p string) string {
	sum := sha256.Sum256([]byte(x.workspace + "\x00" + p))
	return prefix + hex.EncodeToString(sum[:12])
}

// ReadState returns the state of the index, zero before the first sync.
func ReadState(ctx context.Context, tx *sql.Tx) (State, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key, value FROM meta`)
	if err != nil {
		return State{}, err
	}
	defer rows.Close()
	kv := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return State{}, err
		}
		kv[k] = v
	}
	st := State{Commit: kv["commit"], ManifestHash: kv["manifest"]}
	if kv["engine"] != engine() {
		// Produced by another parser or schema: force a new synchronization.
		st.ManifestHash = ""
	}
	if kv["rules"] != rulesVersion {
		st.ManifestHash = ""
	}
	st.Generation, _ = strconv.ParseInt(kv["generation"], 10, 64)
	st.SyncedAt, _ = time.Parse(time.RFC3339, kv["synced_at"])
	if v := kv["repositories"]; v != "" {
		if err := json.Unmarshal([]byte(v), &st.Repositories); err != nil {
			return State{}, err
		}
	}
	return st, rows.Err()
}

// Engine identifies what produced the texts of the index.
func Engine() string { return engine() }

// engine identifies what produced the index. Installing the PDF extractor
// changes it, so that documents skipped until then are read.
var engine = sync.OnceValue(func() string {
	v := schemaVersion + "/" + extract.ParserVersion
	if extract.HasPDF() {
		v += "+pdf"
	}
	return v
})

// sensitive reports whether a repository file must never be indexed, whatever
// the manifest says.
func sensitive(p string) bool {
	for seg := range strings.SplitSeq(strings.ToLower(p), "/") {
		if seg == ".git" || strings.HasPrefix(seg, ".gitdrive") || strings.HasPrefix(seg, ".env") ||
			seg == ".ssh" || seg == ".aws" || seg == ".netrc" || seg == ".npmrc" || seg == ".git-credentials" ||
			strings.HasPrefix(seg, "id_rsa") || strings.HasPrefix(seg, "id_ed25519") || strings.HasPrefix(seg, "id_ecdsa") {
			return true
		}
	}
	switch extract.Ext(p) {
	case "pem", "key", "p12", "pfx", "kdbx", "jks":
		return true
	}
	return false
}

// Sync brings the index to the current commit under the given policy. All
// changes are applied in one transaction. It reports whether anything changed.
func (x *Index) Sync(ctx context.Context, repo gitrepo.Repo, policy *manifest.Manifest) (bool, error) {
	commit, err := repo.Head(ctx)
	if err != nil {
		return false, err
	}
	view, err := x.View(ctx)
	if err != nil {
		return false, err
	}
	st, err := ReadState(ctx, view)
	_ = view.Rollback()
	if err != nil {
		return false, err
	}
	roots := policy.Roots()
	repositories := map[string]string{}
	for _, r := range roots {
		if r.Provider == manifest.ProviderRepository {
			// A missing repository must not stop the rest of the workspace.
			repositories[r.Path], _ = repo.Sub(r.Mount().Repository).Head(ctx)
		}
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if st.Commit == commit && st.ManifestHash == policy.Hash() && maps.Equal(st.Repositories, repositories) {
		return false, nil
	}

	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var previous string
	err = tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'engine'`).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if previous != engine() {
		for _, t := range []string{"documents", "sources", "remote_items"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+t); err != nil {
				return false, err
			}
		}
	}
	var rules string
	err = tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'rules'`).Scan(&rules)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if rules != rulesVersion {
		// The next poll applies the rules, and serves the cloud roots again.
		if _, err := tx.ExecContext(ctx, `UPDATE sources SET verified = 0`); err != nil {
			return false, err
		}
	}
	// A cloud root whose definition changed is read again from scratch: a new
	// exclusion must hide what was indexed before it.
	if err := x.pruneSources(ctx, tx, policy); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM folders WHERE root NOT IN (SELECT root FROM sources)`); err != nil {
		return false, err
	}
	known, err := knownVersions(ctx, tx)
	if err != nil {
		return false, err
	}

	for _, r := range roots {
		if err := x.addFolders(ctx, tx, r.Path, r.Path); err != nil {
			return false, err
		}
	}
	for _, r := range roots {
		if _, ok := manifest.Find(roots, manifest.SpacePath); ok && !r.Space && r.MCP != manifest.MCPOff {
			// The folders leading to a mount may not exist in the repository.
			if err := x.addFolders(ctx, tx, manifest.SpacePath, path.Dir(r.Path)); err != nil {
				return false, err
			}
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	local := func(p string) (manifest.Root, bool) { return rootOf(roots, p) }
	if err := x.syncRepo(ctx, tx, repo, commit, "/", local, known, now); err != nil {
		return false, err
	}
	for _, r := range roots {
		if c := repositories[r.Path]; c != "" {
			only := func(string) (manifest.Root, bool) { return r, true }
			if err := x.syncRepo(ctx, tx, repo.Sub(r.Mount().Repository), c, r.Path+"/", only, known, now); err != nil {
				return false, err
			}
		}
	}
	// What remains is gone, or no longer covered by the policy.
	for id := range known {
		if _, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE id = ?`, id); err != nil {
			return false, err
		}
	}
	encoded, err := json.Marshal(repositories)
	if err != nil {
		return false, err
	}
	for k, v := range map[string]string{
		"commit": commit, "repositories": string(encoded), "manifest": policy.Hash(), "engine": engine(), "rules": rulesVersion, "synced_at": now,
	} {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`, k, v); err != nil {
			return false, err
		}
	}
	if err := bump(ctx, tx); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// syncRepo indexes the files of one commit, placed under prefix. What it finds
// is removed from known.
func (x *Index) syncRepo(ctx context.Context, tx *sql.Tx, repo gitrepo.Repo, commit, prefix string,
	rootOf func(string) (manifest.Root, bool), known map[string]string, now string,
) error {
	files, err := repo.Files(ctx, commit)
	if err != nil {
		return err
	}
	times, err := repo.ModTimes(ctx, commit)
	if err != nil {
		return err
	}
	blobs, err := repo.Blobs(ctx)
	if err != nil {
		return err
	}
	defer blobs.Close()
	for _, f := range files {
		p := prefix + f.Path
		root, ok := rootOf(p)
		// Aggregated and hidden roots are left out: nothing can query their
		// documents yet, so their names are not copied needlessly.
		if !ok || !root.NamesVisible() || Hidden(root, p, false) || strings.ContainsAny(p, "\r\n") {
			continue
		}
		id := x.id("doc_", p)
		if err := x.addFolders(ctx, tx, root.Path, path.Dir(p)); err != nil {
			return err
		}
		modified := times[f.Path].UTC().Format(time.RFC3339)
		if known[id] == f.Blob+"/"+root.Index {
			delete(known, id)
			if _, err := tx.ExecContext(ctx, `UPDATE documents SET root = ?, modified = ? WHERE id = ?`, root.Path, modified, id); err != nil {
				return err
			}
			continue
		}
		delete(known, id)
		f.Path = strings.TrimPrefix(p, "/")
		if err := x.replace(ctx, tx, blobs, id, f, root, modified, now); err != nil {
			return fmt.Errorf("index a document: %w", err)
		}
	}
	return nil
}

// bump starts a new generation, which expires the cursors given to clients.
func bump(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('generation', '1')
ON CONFLICT (key) DO UPDATE SET value = CAST(CAST(value AS INTEGER) + 1 AS TEXT)`)
	return err
}

func rootOf(roots []manifest.Root, p string) (manifest.Root, bool) {
	// A mount hides the files that the repository has at the same place.
	r, ok := manifest.Find(roots, p)
	return r, ok && r.Provider == manifest.ProviderGit && p != r.Path
}

func knownVersions(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, version, status FROM documents WHERE remote_id = ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, version, status string
		if err := rows.Scan(&id, &version, &status); err != nil {
			return nil, err
		}
		mode := manifest.IndexFulltext
		if status == StatusMetadata {
			mode = manifest.IndexMetadata
		}
		out[id] = version + "/" + mode
	}
	return out, rows.Err()
}

// addFolders records dir and its ancestors up to the root.
func (x *Index) addFolders(ctx context.Context, tx *sql.Tx, root, dir string) error {
	for {
		parent := path.Dir(dir)
		if dir == root {
			parent = ""
		}
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO folders (id, path, parent, root) VALUES (?, ?, ?, ?)`,
			x.id("fld_", dir), dir, parent, root)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 || dir == root {
			return err
		}
		dir = parent
	}
}

func (x *Index) replace(ctx context.Context, tx *sql.Tx, blobs *gitrepo.BlobReader, id string,
	f gitrepo.File, root manifest.Root, modified, now string,
) error {
	p := "/" + f.Path
	name := path.Base(p)
	status, reason := StatusMetadata, ""
	var frags []extract.Fragment
	if root.Index == manifest.IndexFulltext {
		status = StatusIndexed
		if reason = extract.Precheck(extract.Ext(name), f.Size); reason == "" {
			data, err := blobs.Read(f.Blob)
			if err != nil {
				return err
			}
			if frags, reason, err = extract.Document(ctx, extract.Ext(name), data); err != nil {
				return err
			}
		}
		if reason != "" {
			status = StatusUnavailable
		}
	}
	chars := 0
	for _, fr := range frags {
		chars += fr.Len
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM documents WHERE id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO documents
(id, path, parent, root, name, extension, version, size, modified, indexed_at, status, reason, chars)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, p, path.Dir(p), root.Path, name, extract.Ext(name),
		f.Blob, f.Size, modified, now, status, reason, chars); err != nil {
		return err
	}
	if err := setTitle(ctx, tx, id, name); err != nil {
		return err
	}
	return addFragments(ctx, tx, id, frags)
}

const insertFragment = `INSERT INTO fragments (doc_id, seq, pos, len, line_start, line_end, page, section, title, text)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

func setTitle(ctx context.Context, tx *sql.Tx, id, name string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM fragments WHERE doc_id = ? AND seq = 0`, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, insertFragment, id, 0, 0, 0, 0, 0, 0, "", name, "")
	return err
}

func addFragments(ctx context.Context, tx *sql.Tx, id string, frags []extract.Fragment) error {
	for i, fr := range frags {
		if _, err := tx.ExecContext(ctx, insertFragment, id, i+1, fr.Pos, fr.Len, fr.LineStart, fr.LineEnd,
			fr.Page, fr.Section, "", fr.Text); err != nil {
			return err
		}
	}
	return nil
}
