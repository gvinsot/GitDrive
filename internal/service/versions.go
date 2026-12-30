package service

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/diff"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

// MaxVersions bounds the history of a file. What exceeds it is announced.
const MaxVersions = 1000

// The HTTP answer must be given within a minute.
const readTime = 40 * time.Second

// Views of read_version.
const (
	viewText = "text"
	viewDiff = "diff"
)

// VersionsRequest is the input of list_versions.
type VersionsRequest struct {
	ID     string `json:"id" jsonschema:"identifiant de document"`
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty" jsonschema:"20 par défaut, 100 au maximum"`
}

// VersionInfo describes a version of a file.
type VersionInfo struct {
	Version    string `json:"version" jsonschema:"à transmettre à read_version"`
	ModifiedAt string `json:"modified_at"`
	Size       *int64 `json:"size,omitempty"`
	Current    bool   `json:"current"`
}

// VersionsResult is the output of list_versions.
type VersionsResult struct {
	ID         string        `json:"id"`
	Title      string        `json:"title"`
	Path       string        `json:"path"`
	Comparable bool          `json:"comparable" jsonschema:"fichier texte : read_version peut donner les différences (view diff)"`
	Versions   []VersionInfo `json:"versions" jsonschema:"de la plus récente à la plus ancienne"`
	Warnings   []Warning     `json:"warnings"`
	NextCursor *string       `json:"next_cursor"`
}

// ReadVersionRequest is the input of read_version.
type ReadVersionRequest struct {
	ID        string `json:"id" jsonschema:"identifiant de document"`
	Version   string `json:"version" jsonschema:"version donnée par list_versions"`
	View      string `json:"view,omitempty" jsonschema:"text (par défaut) : le texte de cette version ; diff : ses différences avec compare_to, pour un fichier texte"`
	CompareTo string `json:"compare_to,omitempty" jsonschema:"avec diff seulement : version de départ. Par défaut, celle qui précède version"`
	Cursor    string `json:"cursor,omitempty"`
	MaxChars  int    `json:"max_chars,omitempty" jsonschema:"12000 au maximum et par défaut"`
}

// VersionText is the output of read_version.
type VersionText struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	URL        string   `json:"url" jsonschema:"celle d'un drive ouvre la version actuelle"`
	Version    string   `json:"version"`
	ModifiedAt string   `json:"modified_at"`
	Current    bool     `json:"current" jsonschema:"faux : ne pas présenter ce texte comme celui du fichier actuel"`
	View       string   `json:"view"`
	CompareTo  string   `json:"compare_to,omitempty"`
	Added      *int     `json:"added,omitempty" jsonschema:"lignes ajoutées depuis compare_to"`
	Removed    *int     `json:"removed,omitempty" jsonschema:"lignes retirées depuis compare_to"`
	Locator    *Locator `json:"locator,omitempty"`
	Text       string   `json:"text" jsonschema:"texte de la version, ou différences au format unifié : - pour une ligne de compare_to, + pour une ligne de version"`
	Truncated  bool     `json:"truncated"`
	NextCursor *string  `json:"next_cursor"`
}

// revision is a content that a document has, or had, wherever it is stored.
type revision struct {
	version, format string
	size            int64 // -1 if unknown.
	modified        time.Time
	read            func(ctx context.Context) ([]byte, error)
}

// track is the history of a document, the current version first.
type track struct {
	title, path, url string
	versions         []revision
	more             bool     // Older versions are left out.
	ss               *session // Closed: only its rights serve, to sign cursors.
}

// track reads the history of a document whose text the connection may read. As
// it is not indexed, it comes from the repository or the provider, which also
// confirms that the file is still in the mounted folder.
func (s *Service) track(ctx context.Context, conn *control.Connection, id string) (*track, error) {
	ss, err := s.begin(ctx, conn)
	if err != nil {
		return nil, err
	}
	defer ss.close()
	t := &track{ss: ss}
	var root string
	err = ss.tx.QueryRowContext(ctx, `SELECT name, path, root, url FROM documents WHERE id = ?`, id).Scan(&t.title, &t.path, &root, &t.url)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		touch(ctx, t.path)
	}
	r, err := ss.readable(root)
	if err != nil {
		return nil, err
	}
	if !r.Remote() {
		ss.close() // Git may take time.
		sp, err := s.storage.Spaces.View(ctx, ss.policy)
		if err != nil {
			return nil, unread(err)
		}
		list, more, err := sp.History(ctx, t.path, MaxVersions)
		if err != nil {
			return nil, unread(cmp.Or(ctx.Err(), err)) // A stopped process does not tell why.
		}
		t.more = more
		for _, v := range list {
			t.versions = append(t.versions, revision{version: v.Blob, format: extract.Ext(v.Name), size: v.Size, modified: v.Modified,
				read: func(ctx context.Context) ([]byte, error) { return sp.Read(ctx, &v.Entry) }})
		}
		return t, nil
	}
	remote := index.Remote{Index: s.indexes(conn.Workspace), Root: r}
	item, err := remote.ItemID(ctx, ss.tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	if err != nil {
		return nil, err
	}
	ss.close()
	drive, err := s.storage.Drive(ctx, r.Mount())
	if err != nil {
		return nil, unread(err)
	}
	it, err := cloud.File(ctx, drive, r.Mount(), item, (&place{root: r}).allow)
	if err != nil {
		return nil, unread(err)
	}
	list, err := drive.Versions(ctx, it)
	if err != nil {
		return nil, unread(err)
	}
	if t.more = len(list) > MaxVersions; t.more {
		list = list[:MaxVersions]
	}
	for _, v := range list {
		t.versions = append(t.versions, revision{version: v.Revision(), format: v.Format, size: v.Size, modified: v.Modified,
			read: func(ctx context.Context) ([]byte, error) {
				data, err := cloud.ReadVersion(ctx, drive, v, extract.MaxSize(v.Format))
				if errors.Is(err, cloud.ErrNotFound) { // The file was found just before.
					err = errErased
				}
				return data, err
			}})
	}
	return t, nil
}

// readable returns a root if its texts may be served.
func (ss *session) readable(root string) (manifest.Root, error) {
	r, ok := ss.roots[root]
	if !ok || !r.NamesVisible() {
		return r, errNotFound
	}
	if !ss.textAllowed(r) {
		return r, fail(CodePolicyDenied, "lecture interdite sur ce dossier ; list_files et search sur les noms restent permis")
	}
	return r, ss.available(r)
}

var errErased = fail(CodeVersionUnavailable, "cette version n’est pas, ou n’est plus, dans l’historique du fichier ; rappeler list_versions")

// unread gives its code to the failure of a reading. Other errors lose their
// detail, which may hold file names.
func unread(err error) error {
	var known *Error
	var limited *cloud.RateLimitError
	switch {
	case errors.As(err, &known):
		return err
	case errors.Is(err, cloud.ErrNotFound), errors.Is(err, workspace.ErrNotFound):
		return errNotFound
	case errors.Is(err, cloud.ErrConflict):
		return &Error{Code: CodeVersionUnavailable, Message: "le fichier vient de changer ; rappeler list_versions", Retryable: true, RetryAfter: 1}
	case errors.Is(err, cloud.ErrForbidden):
		return fail(CodeSourceUnavailable, "le fournisseur refuse de donner cet historique ou cette version ; pour un fichier ordinaire, Google ne donne que les anciennes versions que le propriétaire a marquées à conserver")
	case errors.Is(err, cloud.ErrTooLarge):
		return fail(CodeSourceUnavailable, "aucun texte disponible pour cette version (%s)", extract.ReasonTooLarge)
	case errors.Is(err, cloud.ErrRevoked), errors.Is(err, control.ErrNotFound):
		return fail(CodeSourceUnavailable, "le compte de ce dossier n’est plus connecté")
	case errors.As(err, &limited):
		return &Error{Code: CodeRateLimited, Message: "le fournisseur limite les requêtes", Retryable: true, RetryAfter: max(1, int(limited.After/time.Second))}
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, context.DeadlineExceeded), strings.HasPrefix(err.Error(), "cloud: "):
		return &Error{Code: CodeSourceUnavailable, Message: "la source ne répond pas", Retryable: true, RetryAfter: 60}
	}
	return discreet("read", err)
}

// ListVersions implements list_versions.
func (s *Service) ListVersions(ctx context.Context, conn *control.Connection, req VersionsRequest) (*VersionsResult, error) {
	limit, err := checkLimit(req.Limit, DefaultItems, MaxItems, "limit")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	t, err := s.track(ctx, conn, req.ID)
	if err != nil {
		return nil, err
	}
	// A new version shifts the others: it invalidates the cursor.
	fp := t.ss.fingerprint("list_versions", []any{req.ID, t.versions[0].version, len(t.versions)})
	off, err := s.offset(0, fp, req.Cursor)
	if err != nil {
		return nil, err
	}
	out := &VersionsResult{ID: req.ID, Title: t.title, Path: t.path, Versions: []VersionInfo{}, Warnings: []Warning{},
		Comparable: diffable(t.versions[0].format)}
	if t.more {
		out.Warnings = append(out.Warnings, Warning{CodeLimitExceeded, fmt.Sprintf("historique long : seules les %d versions les plus récentes sont accessibles", MaxVersions)})
	}
	for i, v := range t.versions[off:min(off+limit, len(t.versions))] {
		info := VersionInfo{Version: v.version, ModifiedAt: v.modified.UTC().Format(time.RFC3339), Current: off+i == 0}
		if v.size >= 0 {
			info.Size = &v.size
		}
		out.Versions = append(out.Versions, info)
	}
	if next := off + len(out.Versions); next < len(t.versions) {
		out.NextCursor = s.nextCursor(0, fp, next)
	}
	if !fits(out) {
		return nil, fail(CodeInternal, "liste trop volumineuse")
	}
	return out, nil
}

func diffable(format string) bool { return format != "" && extract.Textual(format) }

// ReadVersion implements read_version.
func (s *Service) ReadVersion(ctx context.Context, conn *control.Connection, req ReadVersionRequest) (*VersionText, error) {
	maxChars, err := checkLimit(req.MaxChars, MaxChars, MaxChars, "max_chars")
	if err != nil {
		return nil, err
	}
	switch {
	case req.View == "":
		req.View = viewText
	case req.View != viewText && req.View != viewDiff:
		return nil, fail(CodeInvalidArgument, "view doit être text ou diff")
	}
	if req.CompareTo != "" && req.View != viewDiff {
		return nil, fail(CodeInvalidArgument, "compare_to demande view diff")
	}
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	t, err := s.track(ctx, conn, req.ID)
	if err != nil {
		return nil, err
	}
	find := func(version string) int {
		return slices.IndexFunc(t.versions, func(v revision) bool { return v.version == version })
	}
	at := find(req.Version)
	if at < 0 {
		return nil, errErased
	}
	v := t.versions[at]
	out := &VersionText{ID: req.ID, Title: t.title, URL: t.url, Version: v.version, ModifiedAt: v.modified.UTC().Format(time.RFC3339),
		Current: at == 0, View: req.View}
	if out.URL == "" {
		out.URL = documentURL(conn.Workspace, t.path, v.version)
	}
	var frags []extract.Fragment
	if req.View == viewText {
		if frags, err = v.fragments(ctx); err != nil {
			return nil, err
		}
	} else {
		from := at + 1
		if req.CompareTo != "" {
			from = find(req.CompareTo)
		}
		switch {
		case from < 0:
			return nil, errErased
		case from == len(t.versions):
			return nil, fail(CodeInvalidArgument, "aucune version plus ancienne n’est accessible ; lire celle-ci avec view text")
		}
		out.CompareTo = t.versions[from].version
		before, err := t.versions[from].text(ctx)
		if err != nil {
			return nil, err
		}
		after, err := v.text(ctx)
		if err != nil {
			return nil, err
		}
		d := diff.Compare(before, after)
		out.Added, out.Removed = &d.Added, &d.Removed
		frags = []extract.Fragment{{Text: d.String()}}
	}

	fp := t.ss.fingerprint("read_version", []any{req.ID, out.Version, out.View, out.CompareTo})
	start, err := s.offset(0, fp, req.Cursor)
	if err != nil {
		return nil, err
	}
	text, first, more := cut(frags, start, maxChars)
	for {
		out.Text = string(text)
		if out.View == viewText {
			out.Locator = &Locator{LineStart: first.line, Page: first.page, Section: first.section,
				LineEnd: first.line + strings.Count(strings.TrimSuffix(out.Text, "\n"), "\n")}
		}
		out.NextCursor = nil
		if more {
			out.NextCursor = s.nextCursor(0, fp, start+len(text))
		}
		out.Truncated = more
		if fits(out) {
			return out, nil
		}
		if len(text) <= 1 {
			return nil, fail(CodeInternal, "version non restituable")
		}
		text, more = text[:len(text)*3/4], true
	}
}

// fragments extracts the text of a version, as the index does for the current one.
func (v *revision) fragments(ctx context.Context) ([]extract.Fragment, error) {
	reason := extract.ReasonUnsupported
	if v.format != "" {
		reason = extract.Precheck(v.format, v.size)
	}
	var frags []extract.Fragment
	if reason == "" {
		data, err := v.read(ctx)
		if err != nil {
			return nil, unread(err)
		}
		if frags, reason, err = extract.Document(ctx, v.format, data); err != nil {
			return nil, unread(err)
		}
	}
	if reason != "" {
		return nil, fail(CodeSourceUnavailable, "aucun texte disponible pour cette version (%s)", reason)
	}
	return frags, nil
}

// text returns the exact text of a version, to compare it.
func (v *revision) text(ctx context.Context) (string, error) {
	notText := fail(CodeInvalidArgument, "les différences ne sont données que pour les fichiers texte ; lire chaque version avec view text")
	tooLarge := fail(CodeLimitExceeded, "comparaison limitée à des fichiers de %d octets ; lire chaque version avec view text", diff.MaxSize)
	if !diffable(v.format) {
		return "", notText
	}
	if v.size > diff.MaxSize {
		return "", tooLarge
	}
	data, err := v.read(ctx)
	switch {
	case err != nil:
		return "", unread(err)
	case len(data) > diff.MaxSize:
		return "", tooLarge
	case !extract.IsText(data):
		return "", notText
	}
	return string(data), nil
}

// cut returns at most n characters of a text from one of them, and its
// position. more is true if others follow.
func cut(frags []extract.Fragment, start, n int) (out []rune, first position, more bool) {
	first.line = 1
	pos := 0
	for _, f := range frags {
		r := []rune(f.Text)
		from := max(start-pos, 0)
		if pos += len(r); from >= len(r) {
			continue
		}
		if len(out) == n {
			return out, first, true
		}
		if out == nil {
			first = position{f.LineStart + strings.Count(string(r[:from]), "\n"), f.Page, f.Section}
		}
		r = r[from:]
		if left := n - len(out); len(r) > left {
			return append(out, r[:left]...), first, true
		}
		out = append(out, r...)
	}
	return out, first, false
}
