package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/diff"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

const (
	versionsPage = 50
	maxDiffLines = 5000
)

// Views of a version. The last one is only for the formats that have a source.
const (
	viewChanges = "changes" // From the version before.
	viewSince   = "since"   // Up to the current version.
	viewContent = "content"
	viewSource  = "source"
)

// past is a version of a file, in a repository or in a drive.
type past struct {
	content
	key, format     string // key designates it in addresses.
	author, message string
	read            func(ctx context.Context) ([]byte, error)
}

// history is a file with its versions, the current one first.
type history struct {
	name, here    string
	path, item    string // As in the address of the file.
	crumbs, trail []crumb
	versions      []past
	more          bool // Older versions are left out.
}

// history finds a file of the repositories or of a mounted drive.
func (c *console) history(ctx context.Context, ws, p, item string) (*history, error) {
	if _, err := c.Store.Policy(ctx, ws); err != nil {
		return nil, err
	}
	sp, err := c.Spaces.Open(ctx, ws)
	if err != nil {
		return nil, err
	}
	if root, ok := sp.Root(p); ok && root.Remote() {
		if root.Path != p {
			return nil, workspace.ErrNotFound
		}
		return c.driveHistory(ctx, ws, root, item)
	}
	list, more, err := sp.History(ctx, p, service.MaxVersions)
	if err != nil {
		return nil, cmp.Or(ctx.Err(), err)
	}
	h := &history{path: p, name: list[0].Name, here: filesLink(ws, p), crumbs: crumbs(ws, p), more: more}
	format := extract.Ext(h.name)
	for _, v := range list {
		h.versions = append(h.versions, past{key: v.Commit, format: format, author: v.Author, message: v.Message,
			content: content{name: v.Name, version: v.Blob, media: browserFormats[format], size: v.Size, modified: v.Modified,
				open: func(ctx context.Context, offset int64) (io.ReadCloser, error) {
					return sp.Stream(ctx, &v.Entry, offset)
				}},
			read: func(ctx context.Context) ([]byte, error) { return sp.Read(ctx, &v.Entry) }})
	}
	return h, nil
}

func (c *console) driveHistory(ctx context.Context, ws string, root manifest.Root, id string) (*history, error) {
	m := root.Mount()
	_, conn, err := c.connector(ctx, m.Account, m.DriveID)
	if err != nil {
		return nil, err
	}
	_, trail, err := cloud.Trail(ctx, conn, m, cmp.Or(id, m.FolderID))
	if err != nil {
		return nil, err
	}
	if len(trail) == 0 || trail[len(trail)-1].Folder {
		return nil, workspace.ErrNotFound
	}
	it := trail[len(trail)-1]
	h := &history{path: root.Path, item: it.ID, name: it.Name, here: filesLink(ws, root.Path, "item", it.ID), crumbs: crumbs(ws, root.Path)}
	for _, t := range trail {
		link := crumb{t.Name, filesLink(ws, root.Path, "item", t.ID)}
		if h.crumbs = append(h.crumbs, link); t.Folder {
			h.trail = append(h.trail, link)
		}
	}
	list, err := conn.Versions(ctx, it)
	if errors.Is(err, cloud.ErrForbidden) {
		return nil, userError{"Le fournisseur ne donne pas l'historique de ce fichier. Il est réservé aux personnes qui peuvent le modifier."}
	}
	if err != nil {
		return nil, err
	}
	if h.more = len(list) > service.MaxVersions; h.more {
		list = list[:service.MaxVersions]
	}
	for _, v := range list {
		h.versions = append(h.versions, past{key: v.Revision(), format: v.Format, author: v.Author,
			content: content{name: v.Name, version: v.Revision(), media: mediaOf(v.Item), size: v.Size, modified: v.Modified,
				open: func(ctx context.Context, offset int64) (io.ReadCloser, error) {
					return conn.Stream(ctx, v.Item, offset)
				}},
			read: func(ctx context.Context) ([]byte, error) {
				return cloud.ReadVersion(ctx, conn, v, extract.MaxSize(v.Format))
			}})
	}
	return h, nil
}

// find returns the position of a version, the current one by default.
func (h *history) find(key string) (int, error) {
	if key == "" {
		return 0, nil
	}
	at := slices.IndexFunc(h.versions, func(v past) bool { return v.key == key })
	if at < 0 {
		return 0, workspace.ErrNotFound
	}
	return at, nil
}

type versionLine struct {
	URL, Author, Message string
	Modified             time.Time
	Size                 int64
	Current, Selected    bool
}

type viewTab struct {
	Name, URL string
	Current   bool
}

// changes is a comparison made readable.
type changes struct {
	diff.Diff
	From, To time.Time
	Notice   string
}

// historyData is what the page of a history shows.
type historyData struct {
	Name, Here   string
	Crumbs       []crumb
	Versions     []versionLine
	Count        string
	Newer, Older string    // Address of the other versions, if any.
	Limited      bool      // The oldest ones are left out.
	Modified     time.Time // Of the version shown.
	Tabs         []viewTab
	Changes      *changes
	Preview      preview
	Media        media
	Raw          string
	Download     string
}

// versions shows the history of a file, and one of its versions: what it
// changed, or its content.
func (c *console) versions(r *request) (*result, error) {
	ctx, ws := r.Context(), r.PathValue("ws")
	h, err := c.history(ctx, ws, "/"+strings.Trim(r.PathValue("path"), "/"), r.FormValue("item"))
	if err != nil {
		return nil, err
	}
	at, err := h.find(r.FormValue("version"))
	if err != nil {
		return nil, err
	}
	link := func(i int, view string) string {
		return spaceLink(ws, "history", h.path, "item", h.item, "version", h.versions[i].key, "view", view)
	}
	view, v := r.FormValue("view"), h.versions[at]
	data := &historyData{Name: h.name, Here: h.here, Crumbs: h.crumbs, Limited: h.more, Modified: v.modified, Media: v.media,
		Count: plural(len(h.versions), "version", "versions"), Raw: spaceLink(ws, "raw", h.path, "item", h.item, "version", v.key)}
	if h.item == "" { // Other files are downloaded from the drive itself.
		data.Download = data.Raw
	}
	first := at / versionsPage * versionsPage
	last := min(first+versionsPage, len(h.versions))
	for i, o := range h.versions[first:last] {
		i += first
		data.Versions = append(data.Versions, versionLine{link(i, view), o.author, o.message, o.modified, o.size, i == 0, i == at})
	}
	if first > 0 {
		data.Newer = link(first-versionsPage, view)
	}
	if last < len(h.versions) {
		data.Older = link(last, view)
	}

	text := v.format != "" && extract.Textual(v.format)
	var views []viewTab
	if text && at+1 < len(h.versions) {
		views = append(views, viewTab{Name: "Changements", URL: viewChanges})
	}
	if text && at > 0 {
		views = append(views, viewTab{Name: "Écart avec l'actuelle", URL: viewSince})
	}
	views = append(views, viewTab{Name: "Contenu", URL: viewContent})
	if pretty[v.format] || v.media.Text || v.media.Kind == "pdf" {
		views = append(views, viewTab{Name: map[bool]string{true: "Texte", false: "Source"}[v.media.Kind == "pdf"], URL: viewSource})
	}
	if !slices.ContainsFunc(views, func(t viewTab) bool { return t.URL == view }) {
		view = views[0].URL // Not every version has the asked one.
		if view == viewSince {
			view = viewContent // The oldest version is read first.
		}
	}
	for _, t := range views {
		data.Tabs = append(data.Tabs, viewTab{t.Name, link(at, t.URL), t.URL == view})
	}

	switch view {
	case viewChanges:
		data.Changes, data.Preview, err = compareVersions(ctx, h.versions[at+1], v)
	case viewSince:
		data.Changes, data.Preview, err = compareVersions(ctx, v, h.versions[0])
	default:
		data.Preview, err = v.preview(ctx, view == viewSource)
	}
	if err != nil {
		if data.Preview = unreadable(err); data.Preview.Kind == "" {
			return nil, cmp.Or(ctx.Err(), err)
		}
	}
	return &result{page: "history", title: "Historique de " + h.name, space: ws, section: "files", path: h.path, trail: h.trail, data: data}, nil
}

// unreadable explains why the provider does not give a version. Its Kind is
// empty for the other errors.
func unreadable(err error) preview {
	switch {
	case errors.Is(err, cloud.ErrTooLarge):
		return noPreview(extract.ReasonTooLarge)
	case errors.Is(err, cloud.ErrConflict):
		return preview{Kind: "none", Problem: "Ce fichier vient de changer : recharger la page depuis le fichier."}
	case errors.Is(err, cloud.ErrNotFound):
		return preview{Kind: "none", Problem: "Le fournisseur n'a pas conservé cette version."}
	case errors.Is(err, cloud.ErrForbidden):
		return preview{Kind: "none", Problem: "Le fournisseur refuse de donner cette version. Pour un fichier ordinaire, Google ne donne que les anciennes versions marquées à conserver (« Keep forever ») dans Google Drive."}
	}
	return preview{}
}

// preview makes the content of a version readable.
func (v *past) preview(ctx context.Context, source bool) (preview, error) {
	if v.media.native(source) { // The browser could not tell why the drive refuses it.
		body, err := v.open(ctx, 0)
		if err != nil {
			return preview{}, err
		}
		body.Close()
		return preview{Kind: v.media.Kind}, nil
	}
	reason := extract.ReasonUnsupported
	if v.format != "" {
		reason = extract.Precheck(v.format, v.size)
	}
	if reason != "" {
		return noPreview(reason), nil
	}
	raw, err := v.read(ctx)
	if err != nil {
		return preview{}, err
	}
	// The images of a document are not those of its time: they are only described.
	return render(ctx, v.format, raw, source, nil)
}

// compareVersions gives what changed between two versions of a text, or a preview that
// tells why it cannot be shown.
func compareVersions(ctx context.Context, before, after past) (*changes, preview, error) {
	var texts [2]string
	for i, v := range []past{before, after} {
		tooLarge := preview{Kind: "none", Problem: "Ce fichier est trop volumineux pour être comparé : lire son contenu."}
		if v.size > diff.MaxSize {
			return nil, tooLarge, nil
		}
		raw, err := v.read(ctx)
		switch {
		case err != nil:
			return nil, preview{}, err
		case len(raw) > diff.MaxSize:
			return nil, tooLarge, nil
		case !extract.IsText(raw):
			return nil, noPreview(extract.ReasonNotText), nil
		}
		texts[i] = string(raw)
	}
	d := &changes{Diff: diff.Compare(texts[0], texts[1]), From: before.modified, To: after.modified}
	if strings.Contains(texts[0], "\r\n") != strings.Contains(texts[1], "\r\n") {
		d.Notice = "Les fins de ligne ont changé (Windows ou Unix) : des lignes d'apparence identique sont marquées comme modifiées."
	}
	lines, size := 0, 0
	for i := range d.Hunks {
		h := &d.Hunks[i]
		for j := range h.Lines {
			h.Lines[j].Text = strings.TrimSuffix(h.Lines[j].Text, "\r")
			size += len(h.Lines[j].Text)
			if lines++; lines > maxDiffLines || size > maxShown {
				d.Notice = strings.TrimSpace(d.Notice + fmt.Sprintf(" Comparaison longue : seules les %d premières lignes sont affichées.", lines-1))
				h.Lines, d.Hunks = h.Lines[:j], d.Hunks[:i+1]
				return d, preview{}, nil
			}
		}
	}
	return d, preview{}, nil
}
