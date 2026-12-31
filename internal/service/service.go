// Package service implements the MCP tools independently of the transport:
// access control, pagination, response limits and business errors.
package service

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/jobs"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Limits of the MCP contract.
const (
	DefaultItems     = 20
	MaxItems         = 100
	MaxChars         = 12000
	MaxResponseBytes = 64 << 10
	cursorTTL        = 15 * time.Minute
	maxQueryRunes    = 500
	maxQueryTerms    = 32
	maxSnippetRunes  = 600
)

// Error codes.
const (
	CodeNotFound           = "NOT_FOUND"
	CodePolicyDenied       = "POLICY_DENIED"
	CodeIndexIncomplete    = "INDEX_INCOMPLETE"
	CodeSourceUnavailable  = "SOURCE_UNAVAILABLE"
	CodeInvalidArgument    = "INVALID_ARGUMENT"
	CodeCursorExpired      = "CURSOR_EXPIRED"
	CodeVersionUnavailable = "VERSION_UNAVAILABLE"
	CodeLimitExceeded      = "LIMIT_EXCEEDED"
	CodeIdempotency        = "IDEMPOTENCY_CONFLICT"
	CodeResultExpired      = "RESULT_EXPIRED"
	CodeVersionConflict    = "VERSION_CONFLICT"
	CodeAlreadyExists      = "ALREADY_EXISTS"
	CodeRateLimited        = "RATE_LIMITED"
	CodeUnconfirmed        = jobs.ReasonUnconfirmed
	CodeInternal           = "INTERNAL"
)

// Error is a business failure, reported as a tool result.
type Error struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	Retryable  bool   `json:"retryable"`
	RetryAfter int    `json:"retry_after_seconds,omitempty"`
	RequestID  string `json:"request_id"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func fail(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

var errNotFound = fail(CodeNotFound, "objet absent ou hors du périmètre de cette connexion")

// Service answers tool calls.
type Service struct {
	control   *control.Store
	indexes   func(workspace string) *index.Index
	jobs      func(workspace string) *jobs.Store
	cursorKey []byte
	storage   Storage
	accessTTL time.Duration
	now       func() time.Time
	// Signal a new job, that only reads or that changes files.
	wake, wakeWrites chan struct{}
}

// New creates a Service. indexes and jobStores return nil for a workspace not yet loaded.
// Cloud files are only served for accessTTL after their provider last
// confirmed the access.
func New(c *control.Store, indexes func(string) *index.Index, jobStores func(string) *jobs.Store, storage Storage, accessTTL time.Duration) *Service {
	// The key is per process: a restart merely expires pending cursors.
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return &Service{control: c, indexes: indexes, jobs: jobStores, cursorKey: key, storage: storage, accessTTL: accessTTL, now: time.Now,
		wake: make(chan struct{}, 1), wakeWrites: make(chan struct{}, 1)}
}

// Filters restricts files on their metadata.
type Filters struct {
	Extension      string `json:"extension,omitempty" jsonschema:"extension sans point, par exemple md"`
	ModifiedFrom   string `json:"modified_from,omitempty" jsonschema:"date ISO 8601 incluse"`
	ModifiedBefore string `json:"modified_before,omitempty" jsonschema:"date ISO 8601 exclue"`
}

// Warning signals a limit of the answer.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Locator is a position in a document. Lines are numbered from 1. They are the
// paragraphs of a DOCX, and the non-empty rows of an XLSX.
type Locator struct {
	LineStart int    `json:"line_start,omitempty" jsonschema:"première ligne, à partir de 1"`
	LineEnd   int    `json:"line_end,omitempty" jsonschema:"dernière ligne incluse"`
	Page      int    `json:"page,omitempty" jsonschema:"page d'un PDF, à partir de 1"`
	Section   string `json:"section,omitempty" jsonschema:"titre complet tel que renvoyé par search"`
}

// session is the consistent view used by one call.
type session struct {
	tx     *sql.Tx
	state  index.State
	conn   *control.Connection
	policy *manifest.Manifest
	roots  map[string]manifest.Root
	// blocked gives the reason why a cloud root cannot be served now.
	blocked  map[string]string
	verified map[string]time.Time
}

func (s *Service) begin(ctx context.Context, conn *control.Connection) (*session, error) {
	policy, err := s.control.Policy(ctx, conn.Workspace)
	if errors.Is(err, control.ErrNotFound) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	notReady := &Error{Code: CodeIndexIncomplete, Message: "indexation en cours, réessayer", Retryable: true, RetryAfter: 5}
	x := s.indexes(conn.Workspace)
	if x == nil {
		return nil, notReady
	}
	tx, err := x.View(ctx)
	if err != nil {
		return nil, err
	}
	st, err := index.ReadState(ctx, tx)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	// After a policy change nothing is served until the index has applied it.
	if st.ManifestHash != policy.Hash() {
		_ = tx.Rollback()
		return nil, notReady
	}
	ss := &session{tx: tx, state: st, conn: conn, policy: policy, roots: map[string]manifest.Root{},
		blocked: map[string]string{}, verified: map[string]time.Time{}}
	sources, err := index.Sources(ctx, tx)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	for _, r := range policy.Roots() {
		if r.MCP != manifest.MCPOff {
			ss.roots[r.Path] = r
		}
		if r.Provider == manifest.ProviderRepository && r.NamesVisible() && st.Repositories[r.Path] == "" {
			ss.blocked[r.Path] = index.SourceNoRepository
		}
		if !r.Remote() || !r.NamesVisible() {
			continue
		}
		src, polled := sources[r.Path]
		ss.verified[r.Path] = src.Verified
		switch {
		case !polled:
			ss.blocked[r.Path] = "FIRST_READ_IN_PROGRESS"
		case s.now().Sub(src.Verified) <= s.accessTTL:
		case src.Error != "":
			ss.blocked[r.Path] = src.Error
		default:
			ss.blocked[r.Path] = "ACCESS_NOT_VERIFIED"
		}
	}
	return ss, nil
}

func (ss *session) close() { _ = ss.tx.Rollback() }

// available fails if the files of a root cannot be served at the moment.
func (ss *session) available(r manifest.Root) error {
	reason, ok := ss.blocked[r.Path]
	if !ok {
		return nil
	}
	e := fail(CodeSourceUnavailable, "la source de ce dossier n’est pas disponible (%s)", reason)
	if reason != index.SourceNotConnected && reason != index.SourceRevoked && reason != index.SourceGone {
		e.Retryable, e.RetryAfter = true, 60
	}
	return e
}

// textAllowed combines the mode of the root and the scopes of the connection.
func (ss *session) textAllowed(r manifest.Root) bool {
	return r.TextVisible() && ss.conn.Has(control.ScopeContent)
}

type cursor struct {
	Request    string `json:"r"`
	Generation int64  `json:"g"`
	Expires    int64  `json:"e"`
	Offset     int    `json:"o"`
}

// fingerprint binds a cursor to the request, the identity and its rights.
func (ss *session) fingerprint(tool string, request any) string {
	b, _ := json.Marshal([]any{tool, request, ss.conn.ID, ss.conn.Scopes, ss.policy.Hash()})
	sum := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Service) mac(payload []byte) []byte {
	m := hmac.New(sha256.New, s.cursorKey)
	m.Write(payload)
	return m.Sum(nil)
}

func (s *Service) nextCursor(generation int64, fp string, offset int) *string {
	b, _ := json.Marshal(cursor{fp, generation, s.now().Add(cursorTTL).Unix(), offset})
	c := base64.RawURLEncoding.EncodeToString(append(s.mac(b), b...))
	return &c
}

func (s *Service) offset(generation int64, fp, raw string) (int, error) {
	if raw == "" {
		return 0, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) < sha256.Size {
		return 0, fail(CodeInvalidArgument, "curseur invalide")
	}
	var c cursor
	expired := fail(CodeCursorExpired, "curseur expiré ou incompatible, recommencer sans curseur")
	if !hmac.Equal(b[:sha256.Size], s.mac(b[sha256.Size:])) || json.Unmarshal(b[sha256.Size:], &c) != nil {
		return 0, expired
	}
	if c.Request != fp || c.Generation != generation || s.now().Unix() >= c.Expires {
		return 0, expired
	}
	return c.Offset, nil
}

func checkLimit(n, def, maximum int, name string) (int, error) {
	if n == 0 {
		return def, nil
	}
	if n < 1 || n > maximum {
		return 0, fail(CodeInvalidArgument, "%s doit être compris entre 1 et %d", name, maximum)
	}
	return n, nil
}

// fits checks the size of a response sent both as structured content and as
// its JSON text, with room for the protocol envelope.
func fits(v any) bool {
	b, err := json.Marshal(v)
	if err != nil {
		return false
	}
	quoted, _ := json.Marshal(string(b))
	return len(b)+len(quoted)+1024 <= MaxResponseBytes
}

func parseDate(name, v string) (string, error) {
	for _, layout := range []string{time.RFC3339, time.DateOnly} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC().Format(time.RFC3339), nil
		}
	}
	return "", fail(CodeInvalidArgument, "%s doit être une date ISO 8601", name)
}

// where translates filters into conditions on the alias d.
func (f *Filters) where() (string, []any, error) {
	if f == nil {
		return "", nil, nil
	}
	var b strings.Builder
	var args []any
	if f.Extension != "" {
		b.WriteString(" AND d.extension = ?")
		args = append(args, strings.ToLower(strings.TrimPrefix(f.Extension, ".")))
	}
	if f.ModifiedFrom != "" {
		v, err := parseDate("modified_from", f.ModifiedFrom)
		if err != nil {
			return "", nil, err
		}
		b.WriteString(" AND d.modified >= ?")
		args = append(args, v)
	}
	if f.ModifiedBefore != "" {
		v, err := parseDate("modified_before", f.ModifiedBefore)
		if err != nil {
			return "", nil, err
		}
		b.WriteString(" AND d.modified < ?")
		args = append(args, v)
	}
	return b.String(), args, nil
}

// folder resolves an identifier to a visible folder.
func (ss *session) folder(ctx context.Context, id string) (string, manifest.Root, error) {
	var p, root string
	err := ss.tx.QueryRowContext(ctx, `SELECT path, root FROM folders WHERE id = ?`, id).Scan(&p, &root)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", manifest.Root{}, err
	}
	if err == nil {
		touch(ctx, p)
	}
	r, ok := ss.roots[root]
	if err != nil || !ok {
		return "", manifest.Root{}, errNotFound
	}
	return p, r, nil
}

// covered lists the visible roots that a folder of r holds files of.
func (ss *session) covered(p string, r manifest.Root) []manifest.Root {
	out := []manifest.Root{r}
	if r.Space {
		for _, other := range ss.roots {
			if !other.Space && manifest.Within(p, other.Path) {
				out = append(out, other)
			}
		}
	}
	return out
}

// RootInfo describes an exposed root.
type RootInfo struct {
	ID          string `json:"id"`
	Path        string `json:"path" jsonschema:"« / » est l'espace entier : ses fichiers, et les autres racines comme sous-dossiers"`
	Provider    string `json:"provider"`
	Index       string `json:"index"`
	MCP         string `json:"mcp"`
	Output      bool   `json:"output"`
	Writable    bool   `json:"writable" jsonschema:"cette connexion peut y créer, modifier et supprimer des fichiers"`
	Status      string `json:"status" jsonschema:"ready, indexing (contenu partiel), unavailable ou not_indexed"`
	Reason      string `json:"reason,omitempty"`
	VerifiedAt  string `json:"access_verified_at,omitempty" jsonschema:"dernière confirmation de l'accès par Google ou Microsoft"`
	Documents   *int   `json:"documents,omitempty"`
	Pending     *int   `json:"documents_pending,omitempty"`
	Unavailable *int   `json:"documents_without_text,omitempty"`
}

// Limits lists the bounds a client must know.
type Limits struct {
	DefaultItems     int `json:"default_items"`
	MaxItems         int `json:"max_items"`
	MaxChars         int `json:"max_chars"`
	MaxResponseBytes int `json:"max_response_bytes"`
	MaxWriteBytes    int `json:"max_write_bytes" jsonschema:"taille d'un fichier créé ou modifié"`
	MaxJobFiles      int `json:"max_job_files" jsonschema:"documents par lot"`
	MaxActiveJobs    int `json:"max_active_jobs" jsonschema:"lots en cours dans l'espace"`
}

// Workspace is the answer of describe_workspace.
type Workspace struct {
	Workspace   string     `json:"workspace"`
	Commit      string     `json:"commit"`
	Generation  int64      `json:"index_generation"`
	IndexedAt   string     `json:"indexed_at"`
	Scopes      []string   `json:"scopes"`
	Roots       []RootInfo `json:"roots"`
	TextFormats string     `json:"text_formats"`
	Limits      Limits     `json:"limits"`
	Warnings    []Warning  `json:"warnings"`
}

// Describe implements describe_workspace.
func (s *Service) Describe(ctx context.Context, conn *control.Connection) (*Workspace, error) {
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	out := &Workspace{
		Workspace: conn.Workspace, Commit: ss.state.Commit, Generation: ss.state.Generation,
		IndexedAt: ss.state.SyncedAt.Format(time.RFC3339), Scopes: conn.Scopes, Roots: []RootInfo{},
		TextFormats: "texte UTF-8 (Markdown, code, CSV, JSON…) jusqu’à 10 Mio ; PDF avec couche texte, DOCX et XLSX jusqu’à 50 Mio ; Google Docs, Sheets et Slides jusqu’à 10 Mio",
		Limits:      Limits{DefaultItems, MaxItems, MaxChars, MaxResponseBytes, MaxWriteBytes, MaxJobFiles, MaxActiveJobs},
		Warnings:    []Warning{},
	}
	readOnly := false // Although the workspace may be changed.
	for _, r := range ss.policy.Roots() {
		if r.MCP == manifest.MCPOff {
			continue
		}
		readOnly = readOnly || r.Writable() && !conn.Has(control.ScopeWrite)
		info := RootInfo{Path: r.Path, Provider: r.Provider, Index: r.Index, MCP: r.MCP, Output: r.Output, Status: "ready",
			Writable: r.Writable() && conn.Has(control.ScopeWrite)}
		if err := ss.tx.QueryRowContext(ctx, `SELECT id FROM folders WHERE path = ?`, r.Path).Scan(&info.ID); err != nil {
			return nil, err
		}
		if v := ss.verified[r.Path]; !v.IsZero() {
			info.VerifiedAt = v.UTC().Format(time.RFC3339)
		}
		switch {
		case !r.NamesVisible():
			info.Status = "not_indexed"
		case ss.blocked[r.Path] != "":
			info.Status, info.Reason = "unavailable", ss.blocked[r.Path]
		default:
			var n, pending, missing int
			if err := ss.tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE status = 'pending'),
count(*) FILTER (WHERE status = 'unavailable') FROM documents WHERE root = ?`, r.Path).Scan(&n, &pending, &missing); err != nil {
				return nil, err
			}
			info.Documents, info.Pending, info.Unavailable = &n, &pending, &missing
			if pending > 0 {
				info.Status = "indexing"
			}
		}
		out.Roots = append(out.Roots, info)
	}
	if out.Warnings, err = ss.gaps(ctx, nil); err != nil {
		return nil, err
	}
	if readOnly {
		out.Warnings = append(out.Warnings, Warning{CodePolicyDenied, "cette connexion est en lecture seule, donc sans outil d’écriture, alors que l’espace permet d’écrire. " +
			"Le propriétaire peut l’autoriser, sans changer de jeton : console, page « Connexions MCP », « Modifier », « modifier les fichiers »"})
	}
	if !fits(out) {
		return nil, fail(CodeInternal, "description de l’espace trop volumineuse")
	}
	return out, nil
}

// gaps lists what searches cannot cover in the exposed roots.
func (ss *session) gaps(ctx context.Context, selected map[string]bool) ([]Warning, error) {
	out := []Warning{}
	for _, r := range ss.policy.Roots() {
		if _, ok := ss.roots[r.Path]; !ok || selected != nil && !selected[r.Path] {
			continue
		}
		switch {
		case !r.NamesVisible():
			out = append(out, Warning{CodePolicyDenied, r.Path + " : seuls des agrégats sont autorisés, contenu non couvert"})
		case ss.blocked[r.Path] != "":
			out = append(out, Warning{CodeSourceUnavailable, r.Path + " : source indisponible, contenu non couvert (" + ss.blocked[r.Path] + ")"})
		case r.Remote() && ss.textAllowed(r):
			var n int
			if err := ss.tx.QueryRowContext(ctx, `SELECT count(*) FROM documents WHERE root = ? AND status = 'pending'`, r.Path).Scan(&n); err != nil {
				return nil, err
			}
			if n > 0 {
				out = append(out, Warning{CodeIndexIncomplete, fmt.Sprintf("%s : texte de %d documents pas encore lu", r.Path, n)})
			}
		}
	}
	return out, nil
}

// ListRequest is the input of list_files.
type ListRequest struct {
	FolderID string   `json:"folder_id" jsonschema:"identifiant obtenu par describe_workspace ou list_files"`
	Filters  *Filters `json:"filters,omitempty" jsonschema:"s'applique aux fichiers ; les sous-dossiers restent listés"`
	Cursor   string   `json:"cursor,omitempty"`
	Limit    int      `json:"limit,omitempty" jsonschema:"20 par défaut, 100 au maximum"`
}

// Entry is a child of a folder.
type Entry struct {
	ID         string `json:"id"`
	Kind       string `json:"kind" jsonschema:"folder ou file"`
	Name       string `json:"name"`
	Extension  string `json:"extension,omitempty"`
	Version    string `json:"version,omitempty"`
	Size       *int64 `json:"size,omitempty"`
	ModifiedAt string `json:"modified_at,omitempty"`
	TextStatus string `json:"text_status,omitempty" jsonschema:"indexed, metadata, pending ou unavailable"`
	Reason     string `json:"reason,omitempty"`
}

// ListResult is the output of list_files.
type ListResult struct {
	Path       string  `json:"path"`
	Entries    []Entry `json:"entries"`
	NextCursor *string `json:"next_cursor"`
}

// List implements list_files.
func (s *Service) List(ctx context.Context, conn *control.Connection, req ListRequest) (*ListResult, error) {
	limit, err := checkLimit(req.Limit, DefaultItems, MaxItems, "limit")
	if err != nil {
		return nil, err
	}
	cond, condArgs, err := req.Filters.where()
	if err != nil {
		return nil, err
	}
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	p, root, err := ss.folder(ctx, req.FolderID)
	if err != nil {
		return nil, err
	}
	if !root.NamesVisible() {
		return nil, fail(CodePolicyDenied, "ce dossier n’autorise que des agrégats")
	}
	if err := ss.available(root); err != nil {
		return nil, err
	}
	fp := ss.fingerprint("list_files", []any{req.FolderID, req.Filters})
	off, err := s.offset(ss.state.Generation, fp, req.Cursor)
	if err != nil {
		return nil, err
	}
	args, mounts := []any{p}, ""
	if root.Space {
		// The other roots are folders of the workspace, wherever they are stored.
		for at := range ss.roots {
			if at != p && path.Dir(at) == p {
				mounts += " OR path = ?"
				args = append(args, at)
			}
		}
	}
	args = append(append(args, p), condArgs...)
	rows, err := ss.tx.QueryContext(ctx, `
SELECT 0 AS k, id, path AS name, '', '', 0, '', '', '' FROM folders WHERE parent = ?`+mounts+`
UNION ALL
SELECT 1, d.id, d.name, d.extension, d.version, d.size, d.modified, d.status, d.reason
FROM documents d WHERE d.parent = ?`+cond+`
ORDER BY k, name, id LIMIT ? OFFSET ?`, append(args, limit+1, off)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &ListResult{Path: p, Entries: []Entry{}}
	for rows.Next() {
		var e Entry
		var kind int
		var size int64
		if err := rows.Scan(&kind, &e.ID, &e.Name, &e.Extension, &e.Version, &size, &e.ModifiedAt, &e.TextStatus, &e.Reason); err != nil {
			return nil, err
		}
		if e.Kind = "folder"; kind == 1 {
			e.Kind = "file"
			if size >= 0 {
				e.Size = &size
			}
		}
		e.Name = path.Base(e.Name)
		out.Entries = append(out.Entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	more := len(out.Entries) > limit
	out.Entries = out.Entries[:min(limit, len(out.Entries))]
	for {
		out.NextCursor = nil
		if more {
			out.NextCursor = s.nextCursor(ss.state.Generation, fp, off+len(out.Entries))
		}
		if fits(out) {
			return out, nil
		}
		if len(out.Entries) <= 1 {
			return nil, fail(CodeInternal, "élément trop volumineux")
		}
		out.Entries, more = out.Entries[:len(out.Entries)*3/4], true
	}
}

// SearchRequest is the input of search.
type SearchRequest struct {
	Query     string   `json:"query" jsonschema:"termes tous requis dans un même passage ; guillemets pour une expression exacte"`
	FolderIDs []string `json:"folder_ids,omitempty" jsonschema:"limite la recherche à ces dossiers et à leurs descendants"`
	Filters   *Filters `json:"filters,omitempty"`
	Cursor    string   `json:"cursor,omitempty"`
	Limit     int      `json:"limit,omitempty" jsonschema:"20 par défaut, 100 au maximum"`
}

// Hit is a search result: the best passage of a document.
type Hit struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	URL        string   `json:"url"`
	Path       string   `json:"path"`
	Version    string   `json:"version"`
	ModifiedAt string   `json:"modified_at"`
	Match      string   `json:"match" jsonschema:"text ou name"`
	Locator    *Locator `json:"locator,omitempty"`
	Snippet    string   `json:"snippet,omitempty"`
}

// SearchResult is the output of search.
type SearchResult struct {
	Results    []Hit     `json:"results"`
	Exhaustive bool      `json:"exhaustive" jsonschema:"toujours faux : une recherche classée ne prouve pas une absence"`
	IndexedAt  string    `json:"indexed_at"`
	Warnings   []Warning `json:"warnings"`
	NextCursor *string   `json:"next_cursor"`
}

// ftsQuery quotes every term, so no FTS5 operator can be injected.
func ftsQuery(q string) (string, error) {
	if utf8.RuneCountInString(q) > maxQueryRunes {
		return "", fail(CodeInvalidArgument, "requête limitée à %d caractères", maxQueryRunes)
	}
	var terms []string
	add := func(t string) {
		if strings.ContainsFunc(t, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			terms = append(terms, `"`+strings.ReplaceAll(t, "\x00", " ")+`"`)
		}
	}
	q = strings.NewReplacer("“", `"`, "”", `"`, "«", `"`, "»", `"`).Replace(q)
	for i, part := range strings.Split(q, `"`) {
		if i%2 == 1 {
			add(part)
			continue
		}
		for _, w := range strings.Fields(part) {
			add(w)
		}
	}
	if len(terms) == 0 || len(terms) > maxQueryTerms {
		return "", fail(CodeInvalidArgument, "la requête doit contenir de 1 à %d termes", maxQueryTerms)
	}
	return strings.Join(terms, " "), nil
}

// Search implements search.
func (s *Service) Search(ctx context.Context, conn *control.Connection, req SearchRequest) (*SearchResult, error) {
	limit, err := checkLimit(req.Limit, DefaultItems, MaxItems, "limit")
	if err != nil {
		return nil, err
	}
	match, err := ftsQuery(req.Query)
	if err != nil {
		return nil, err
	}
	if len(req.FolderIDs) > MaxItems {
		return nil, fail(CodeInvalidArgument, "folder_ids est limité à %d éléments", MaxItems)
	}
	cond, condArgs, err := req.Filters.where()
	if err != nil {
		return nil, err
	}
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	fp := ss.fingerprint("search", []any{match, req.FolderIDs, req.Filters})
	off, err := s.offset(ss.state.Generation, fp, req.Cursor)
	if err != nil {
		return nil, err
	}

	args := []any{match}
	// Rights: names of visible roots, text only where excerpts are allowed.
	rights := []string{"0"}
	for p, r := range ss.roots {
		switch {
		case ss.blocked[p] != "":
			continue
		case ss.textAllowed(r):
			rights = append(rights, "d.root = ?")
		case r.NamesVisible():
			rights = append(rights, "(d.root = ? AND f.seq = 0)")
		default:
			continue
		}
		args = append(args, p)
	}
	var selected map[string]bool
	scope := ""
	if len(req.FolderIDs) == 0 {
		touch(ctx, manifest.SpacePath)
	} else {
		selected = map[string]bool{}
		var parts []string
		for _, id := range req.FolderIDs {
			p, r, err := ss.folder(ctx, id)
			if err != nil {
				return nil, err
			}
			for _, in := range ss.covered(p, r) {
				selected[in.Path] = true
			}
			from, to := manifest.Below(p)
			parts = append(parts, "(d.path > ? AND d.path < ?)")
			args = append(args, from, to)
		}
		scope = " AND (" + strings.Join(parts, " OR ") + ")"
	}
	args = append(append(args, condArgs...), limit+1, off)
	rows, err := ss.tx.QueryContext(ctx, `
WITH hits AS MATERIALIZED (SELECT rowid AS id, bm25(fts, 4.0, 1.0) AS score FROM fts WHERE fts MATCH ?)
SELECT f.id, f.seq, f.line_start, f.line_end, f.page, f.section, min(h.score) AS best,
  d.id, d.name, d.path, d.version, d.modified, d.url
FROM hits h JOIN fragments f ON f.id = h.id JOIN documents d ON d.id = f.doc_id
WHERE (`+strings.Join(rights, " OR ")+`)`+scope+cond+`
GROUP BY d.id ORDER BY best, d.id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &SearchResult{Results: []Hit{}, IndexedAt: ss.state.SyncedAt.Format(time.RFC3339)}
	if out.Warnings, err = ss.gaps(ctx, selected); err != nil {
		return nil, err
	}
	var rowids []int64
	for rows.Next() {
		var h Hit
		var loc Locator
		var rowid int64
		var seq int
		var score float64
		if err := rows.Scan(&rowid, &seq, &loc.LineStart, &loc.LineEnd, &loc.Page, &loc.Section, &score,
			&h.ID, &h.Title, &h.Path, &h.Version, &h.ModifiedAt, &h.URL); err != nil {
			return nil, err
		}
		if h.Match = "name"; seq > 0 {
			h.Match, h.Locator = "text", &loc
		}
		if h.URL == "" {
			h.URL = documentURL(conn.Workspace, h.Path, h.Version)
		}
		out.Results = append(out.Results, h)
		rowids = append(rowids, rowid)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	more := len(out.Results) > limit
	out.Results = out.Results[:min(limit, len(out.Results))]
	for i := range out.Results {
		h := &out.Results[i]
		if h.Locator == nil {
			continue
		}
		if err := ss.tx.QueryRowContext(ctx, `SELECT snippet(fts, 1, '', '', '…', 48) FROM fts WHERE fts MATCH ? AND rowid = ?`,
			match, rowids[i]).Scan(&h.Snippet); err != nil {
			return nil, err
		}
		if r := []rune(h.Snippet); len(r) > maxSnippetRunes {
			h.Snippet = string(r[:maxSnippetRunes]) + "…"
		}
	}
	for {
		out.NextCursor = nil
		if more {
			out.NextCursor = s.nextCursor(ss.state.Generation, fp, off+len(out.Results))
		}
		if fits(out) {
			return out, nil
		}
		if len(out.Results) <= 1 {
			return nil, fail(CodeInternal, "résultat trop volumineux")
		}
		out.Results, more = out.Results[:len(out.Results)*3/4], true
	}
}

// documentURL identifies a document without web page, such as a Git file.
func documentURL(workspace, p, version string) string {
	return (&url.URL{Scheme: "vdrive", Host: workspace, Path: p, RawQuery: "version=" + version}).String()
}

// FetchRequest is the input of fetch.
type FetchRequest struct {
	ID       string   `json:"id" jsonschema:"identifiant de document"`
	Version  string   `json:"version,omitempty" jsonschema:"version attendue ; échoue si elle n'est plus disponible"`
	Locator  *Locator `json:"locator,omitempty" jsonschema:"section, page ou plage de lignes ; document entier par défaut"`
	Cursor   string   `json:"cursor,omitempty"`
	MaxChars int      `json:"max_chars,omitempty" jsonschema:"12000 au maximum et par défaut"`
}

// Document is the output of fetch.
type Document struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	URL        string  `json:"url"`
	Version    string  `json:"version"`
	Locator    Locator `json:"locator"`
	Text       string  `json:"text"`
	IndexedAt  string  `json:"indexed_at"`
	Truncated  bool    `json:"truncated"`
	NextCursor *string `json:"next_cursor"`
}

// Fetch implements fetch.
func (s *Service) Fetch(ctx context.Context, conn *control.Connection, req FetchRequest) (*Document, error) {
	maxChars, err := checkLimit(req.MaxChars, MaxChars, MaxChars, "max_chars")
	if err != nil {
		return nil, err
	}
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	out := &Document{ID: req.ID}
	var p, root, status, reason string
	var chars int
	err = ss.tx.QueryRowContext(ctx, `SELECT name, path, root, version, indexed_at, status, reason, chars, url
FROM documents WHERE id = ?`, req.ID).Scan(&out.Title, &p, &root, &out.Version, &out.IndexedAt, &status, &reason, &chars, &out.URL)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		touch(ctx, p)
	}
	if _, err := ss.readable(root); err != nil { // No root has an empty path.
		return nil, err
	}
	if req.Version != "" && req.Version != out.Version {
		return nil, fail(CodeVersionUnavailable, "la version demandée n’est pas la version indexée ; list_versions et read_version donnent accès aux versions précédentes")
	}
	if status == index.StatusPending {
		return nil, &Error{Code: CodeIndexIncomplete, Message: "texte pas encore lu, réessayer", Retryable: true, RetryAfter: 60}
	}
	if status != index.StatusIndexed {
		return nil, fail(CodeSourceUnavailable, "aucun texte disponible pour ce document (%s)", reason)
	}
	if out.URL == "" {
		out.URL = documentURL(conn.Workspace, p, out.Version)
	}

	start, end, err := ss.locate(ctx, req.ID, req.Locator, chars)
	if err != nil {
		return nil, err
	}
	fp := ss.fingerprint("fetch", []any{req.ID, out.Version, req.Locator})
	off, err := s.offset(ss.state.Generation, fp, req.Cursor)
	if err != nil {
		return nil, err
	}
	start = max(start, off)
	text, first, err := ss.read(ctx, req.ID, start, min(end, start+maxChars))
	if err != nil {
		return nil, err
	}
	for {
		out.Text = string(text)
		out.Locator = Locator{LineStart: first.line, LineEnd: first.line, Page: first.page, Section: first.section}
		out.Locator.LineEnd += strings.Count(strings.TrimSuffix(out.Text, "\n"), "\n")
		out.NextCursor = nil
		if next := start + len(text); next < end {
			out.NextCursor = s.nextCursor(ss.state.Generation, fp, next)
		}
		out.Truncated = out.NextCursor != nil
		if fits(out) {
			return out, nil
		}
		if len(text) <= 1 {
			return nil, fail(CodeInternal, "document non restituable")
		}
		text = text[:len(text)*3/4]
	}
}

type position struct {
	line, page int
	section    string
}

// read returns the characters [start, end) and the position of the first one.
func (ss *session) read(ctx context.Context, id string, start, end int) ([]rune, position, error) {
	rows, err := ss.tx.QueryContext(ctx, `SELECT pos, line_start, page, section, text FROM fragments
WHERE doc_id = ? AND seq > 0 AND pos < ? AND pos + len > ? ORDER BY seq`, id, end, start)
	if err != nil {
		return nil, position{}, err
	}
	defer rows.Close()
	var out []rune
	at := position{line: 1}
	for rows.Next() {
		var pos, line, page int
		var section, text string
		if err := rows.Scan(&pos, &line, &page, &section, &text); err != nil {
			return nil, position{}, err
		}
		r := []rune(text)
		from, to := max(start-pos, 0), min(end-pos, len(r))
		if out == nil {
			at = position{line + strings.Count(string(r[:from]), "\n"), page, section}
		}
		out = append(out, r[from:to]...)
	}
	return out, at, rows.Err()
}

// locate converts a locator into a character range.
func (ss *session) locate(ctx context.Context, id string, l *Locator, chars int) (start, end int, err error) {
	if l == nil || *l == (Locator{}) {
		return 0, chars, nil
	}
	if l.Section != "" {
		if l.LineStart != 0 || l.LineEnd != 0 || l.Page != 0 {
			return 0, 0, fail(CodeInvalidArgument, "indiquer une section, une page ou des lignes, pas plusieurs")
		}
		// First contiguous run of fragments carrying this section.
		err = ss.tx.QueryRowContext(ctx, `
WITH s AS (SELECT min(seq) AS a FROM fragments WHERE doc_id = ?1 AND seq > 0 AND section = ?2)
SELECT f.pos, coalesce((SELECT min(pos) FROM fragments, s WHERE doc_id = ?1 AND seq > s.a AND section <> ?2), ?3)
FROM fragments f, s WHERE f.doc_id = ?1 AND f.seq = s.a`, id, l.Section, chars).Scan(&start, &end)
		if errors.Is(err, sql.ErrNoRows) {
			err = fail(CodeInvalidArgument, "section introuvable dans cette version")
		}
		return start, end, err
	}
	if l.Page != 0 {
		if l.LineStart != 0 || l.LineEnd != 0 {
			return 0, 0, fail(CodeInvalidArgument, "indiquer une section, une page ou des lignes, pas plusieurs")
		}
		var from, to sql.NullInt64
		if err := ss.tx.QueryRowContext(ctx, `SELECT min(pos), max(pos + len) FROM fragments
WHERE doc_id = ? AND seq > 0 AND page = ?`, id, l.Page).Scan(&from, &to); err != nil {
			return 0, 0, err
		}
		if !from.Valid {
			return 0, 0, fail(CodeInvalidArgument, "page absente ou sans texte dans cette version")
		}
		return int(from.Int64), int(to.Int64), nil
	}
	if l.LineStart < 1 || l.LineEnd != 0 && l.LineEnd < l.LineStart {
		return 0, 0, fail(CodeInvalidArgument, "plage de lignes invalide")
	}
	start, ok, err := ss.lineStart(ctx, id, l.LineStart)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return 0, 0, fail(CodeInvalidArgument, "le document compte moins de %d lignes", l.LineStart)
	}
	end = chars
	if l.LineEnd != 0 {
		if e, ok, err := ss.lineStart(ctx, id, l.LineEnd+1); err != nil {
			return 0, 0, err
		} else if ok {
			end = e
		}
	}
	return start, end, nil
}

// lineStart returns the offset of the first character of a line.
func (ss *session) lineStart(ctx context.Context, id string, line int) (int, bool, error) {
	var pos, first int
	var text string
	err := ss.tx.QueryRowContext(ctx, `SELECT pos, line_start, text FROM fragments
WHERE doc_id = ? AND seq > 0 AND line_end >= ? ORDER BY seq LIMIT 1`, id, line).Scan(&pos, &first, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	for ; first < line; first++ {
		i := strings.IndexByte(text, '\n') + 1
		pos += utf8.RuneCountInString(text[:i])
		text = text[i:]
	}
	return pos, true, nil
}
