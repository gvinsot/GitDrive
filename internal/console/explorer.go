package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/extract"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

const (
	pageSize = 500
	maxFound = 100
	// maxEdit bounds an edited file, maxEditForm its encoded form.
	maxEdit     = 1 << 20
	maxEditForm = 4 << 20
	kindLocal   = "local"
)

// spaceLink builds the address of a virtual path in a section of a workspace.
func spaceLink(ws, section, p string, query ...string) string {
	segments := []string{"spaces", ws, section}
	for s := range strings.SplitSeq(p, "/") {
		if s != "" {
			segments = append(segments, s)
		}
	}
	return link(segments, query...)
}

func filesLink(ws, p string, query ...string) string {
	if p == "" || p == manifest.SpacePath {
		return link([]string{"spaces", ws}, query...)
	}
	return spaceLink(ws, "files", p, query...)
}

func parent(p string) string { return p[:max(0, strings.LastIndexByte(p, '/'))] }

// sharing tells what assistants see of a path, under the approved policy.
type sharing struct {
	Mode    string
	Pending bool // The manifest to approve differs.
}

func sharingOf(active *manifest.Manifest, sp *workspace.Space, p string) sharing {
	s := sharing{Mode: manifest.MCPOff}
	before, after := "", ""
	if r, ok := manifest.Find(active.Roots(), p); ok {
		s.Mode, before = r.MCP, describeRoot(r)
	}
	if r, ok := sp.Root(p); ok {
		after = describeRoot(r)
		if from, ok := renamed(active, sp.Roots())[r.Path]; ok { // Assistants still see it there.
			s.Mode, before = from.MCP, ""
		}
	}
	s.Pending = before != after
	return s
}

type crumb struct{ Name, URL string }

func crumbs(ws, p string) []crumb {
	out := []crumb{{ws, filesLink(ws, "")}}
	at := ""
	for s := range strings.SplitSeq(strings.Trim(p, "/"), "/") {
		if s != "" {
			at += "/" + s
			out = append(out, crumb{s, filesLink(ws, at)})
		}
	}
	return out
}

// item is a file or a search result.
type item struct {
	Name, URL      string
	Folder, Hidden bool
	Size           int64
	Modified       time.Time
	Delete         *deletion
}

// removal is what the form that takes a mount out of the space needs.
type removal struct {
	Space, Path string
	Mount       *manifest.Mount
}

// deletion is what the form that deletes an item needs.
type deletion struct {
	Space, Path, Name string
	Item, Blob        string // In a drive only: the item, and its version if it is a file.
	Folder            bool
	Key               string // Distinguishes the dialogs of a page.
	// Held are the mounts and outputs that would leave the space with a folder,
	// Leaving those whose files are not in the repository, by path from it.
	Held, Leaving []string
	Own           bool // The folder, or one that it holds, has its own rights.
	Repository    bool // One of Leaving is a separate repository.
}

// folderData is what the page of a folder shows.
type folderData struct {
	Space, Path, Next string
	Item              string // Folder of a drive, if any.
	Crumbs            []crumb
	Folders           []*navNode
	NextFolders       string
	Files             []item
	Sharing           sharing
	Root              *manifest.Root // The mount or output holding the folder.
	IsRoot            bool
	ReadOnly          bool
	Delete            *deletion
	Remove            *removal
	Original          string
	Readme            *preview
	Drives            []driveLink      // Set if a source can be mounted here.
	Name              string           // Of the drive in the workspace, if any.
	Account           *control.Account // Of the drive, if any.
}

// fileData is what the page of a file shows.
type fileData struct {
	Space, Path, Name string
	Item              string // File of a drive, if any.
	Crumbs            []crumb
	Sharing           sharing
	Size              int64
	Modified          time.Time
	Preview           preview
	Source            bool
	Here              string // Address of the page.
	CanEdit           bool
	Delete            *deletion
	Media             media
	Raw               string // Address of the content, for the browser to show it.
	Download          string
	History           string // Address of the versions.
	Original          string
	Text, Blob        string
	Problem           string
}

// files shows a folder or a file of the workspace.
func (c *console) files(r *request) (*result, error) {
	ctx, ws := r.Context(), r.PathValue("ws")
	active, err := c.Store.Policy(ctx, ws)
	if err != nil {
		return nil, err
	}
	sp, err := c.Spaces.Open(ctx, ws)
	if err != nil {
		return nil, err
	}
	p := strings.TrimSuffix("/"+strings.Trim(r.PathValue("path"), "/"), "/")
	root, inRoot := sp.Root(p)
	if inRoot && root.Remote() {
		if root.Path != p {
			return nil, workspace.ErrNotFound
		}
		return c.drive(r, root, sharingOf(active, sp, p))
	}
	if p != "" {
		e, err := sp.File(ctx, p)
		if err == nil {
			return c.file(r, sp, e, sharingOf(active, sp, p))
		}
		if !errors.Is(err, workspace.ErrNotFound) {
			return nil, err
		}
	}
	from, _ := strconv.Atoi(r.FormValue("from"))
	folders, _ := strconv.Atoi(r.FormValue("folders"))
	return c.folder(ctx, active, sp, p, from, folders)
}

// folderAt shows a folder that is not the one of the request.
func (c *console) folderAt(r *request, to target, p string) (*result, error) {
	ctx, ws := r.Context(), to.Space
	active, err := c.Store.Policy(ctx, ws)
	if err != nil {
		return nil, err
	}
	sp, err := c.Spaces.Open(ctx, ws)
	if err != nil {
		return nil, err
	}
	if root, ok := sp.Root(p); ok && root.Remote() && to.Item != "" {
		return c.drive(r, root, sharingOf(active, sp, p)) // It reads the same item.
	}
	return c.folder(ctx, active, sp, p, 0, 0)
}

// deletable describes how to delete an item of the repositories, or returns nil
// if it cannot be: it is read-only, or a mount to take out of the space instead.
func deletable(sp *workspace.Space, p string, folder bool, key string) *deletion {
	if p == "" || sp.ReadOnly(p) || manifest.ValidatePath(p) != nil {
		return nil
	}
	d := &deletion{Space: sp.Name, Path: p, Name: path.Base(p), Folder: folder, Key: key}
	if !folder {
		return d
	}
	for _, rt := range sp.Held(p) {
		d.Held = append(d.Held, rt.Path)
		if rt.Provider == manifest.ProviderGit {
			d.Own = true
			continue
		}
		if rt.Path == p {
			return nil
		}
		d.Leaving = append(d.Leaving, strings.TrimPrefix(rt.Path, p+"/"))
		d.Repository = d.Repository || rt.Provider == manifest.ProviderRepository
	}
	return d
}

// folder shows a folder of the repositories, paging folders and files independently.
func (c *console) folder(ctx context.Context, active *manifest.Manifest, sp *workspace.Space, p string, from, folders int) (*result, error) {
	ws := sp.Name
	root, inRoot := sp.Root(p)
	entries, err := sp.List(ctx, p)
	if err != nil {
		return nil, err
	}
	data := &folderData{Space: ws, Path: p, Crumbs: crumbs(ws, p), Sharing: sharingOf(active, sp, p), ReadOnly: sp.ReadOnly(p),
		IsRoot: inRoot && root.Path == p}
	if inRoot {
		data.Root = &root
	}
	if data.IsRoot && root.Provider != manifest.ProviderGit {
		data.Remove = &removal{Space: ws, Path: p, Mount: root.Mount()}
	}
	if !inRoot || root.Space {
		if data.Drives, err = c.driveLinks(ctx, ws, p); err != nil {
			return nil, err
		}
	}
	data.Delete = deletable(sp, p, true, "")
	// List sorts folders first. A large tree must never push files off the page.
	n := 0
	for n < len(entries) && entries[n].Folder {
		n++
	}
	if folders < 0 || folders >= n {
		folders = 0
	}
	if from < 0 || from >= len(entries)-n {
		from = 0
	}
	offset := func(i int) string {
		if i == 0 {
			return ""
		}
		return strconv.Itoa(i)
	}
	if n > folders+pageSize {
		data.NextFolders = filesLink(ws, p, "from", offset(from), "folders", offset(folders+pageSize))
	}
	for _, e := range entries[folders:min(n, folders+pageSize)] {
		node := &navNode{Name: e.Name, URL: filesLink(ws, e.Path), Items: e.Items, Hidden: inRoot && index.Hidden(root, e.Path, true)}
		if e.Mount != nil {
			node.Provider = e.Mount.Provider
			s := sharingOf(active, sp, e.Path)
			node.Sharing = &s
		}
		data.Folders = append(data.Folders, node)
	}
	files := entries[n:]
	if len(files) > from+pageSize {
		data.Next = filesLink(ws, p, "from", offset(from+pageSize), "folders", offset(folders))
	}
	for i, e := range files {
		if from == 0 && strings.EqualFold(e.Name, "readme.md") && e.Size <= maxShown {
			raw, err := sp.Read(ctx, &e)
			if err != nil {
				return nil, err
			}
			v, err := render(ctx, "md", raw, false, imageAddress(ws, e.Path))
			if err != nil {
				return nil, err
			}
			if v.Kind == "markdown" {
				data.Readme = &v
			}
		}
		if i < from || i >= from+pageSize {
			continue
		}
		data.Files = append(data.Files, item{Name: e.Name, URL: filesLink(ws, e.Path), Size: e.Size, Modified: e.Modified,
			Hidden: inRoot && index.Hidden(root, e.Path, false), Delete: deletable(sp, e.Path, false, strconv.Itoa(i))})
	}
	return &result{page: "folder", title: cmp.Or(p[strings.LastIndex(p, "/")+1:], ws), space: ws, section: "files", path: p, data: data}, nil
}

// editable reports whether a text can be edited in a form.
func editable(data []byte) bool {
	return len(data) <= maxEdit && utf8.Valid(data) && !slices.Contains(data, 0)
}

func (c *console) file(r *request, sp *workspace.Space, e *workspace.Entry, s sharing) (*result, error) {
	ctx, ws, format := r.Context(), sp.Name, extract.Ext(e.Name)
	here := filesLink(ws, e.Path)
	data := &fileData{Space: ws, Path: e.Path, Name: e.Name, Crumbs: crumbs(ws, e.Path), Sharing: s, Size: e.Size, Modified: e.Modified,
		Source: r.FormValue("view") == "source", Here: here, Download: spaceLink(ws, "raw", e.Path), History: spaceLink(ws, "history", e.Path), Blob: e.Blob}
	data.Delete = deletable(sp, e.Path, false, "")
	data.Media, data.Raw = browserFormats[format], data.Download
	res := &result{page: "file", title: e.Name, space: ws, section: "files", path: e.Path, data: data}
	if data.Media.native(data.Source) {
		data.Preview.Kind = data.Media.Kind
		return res, nil
	}
	if reason := extract.Precheck(format, e.Size); reason != "" {
		data.Preview = noPreview(reason)
		return res, nil
	}
	raw, err := sp.Read(ctx, e)
	if err != nil {
		return nil, err
	}
	data.CanEdit = data.Delete != nil && editable(raw)
	if r.FormValue("edit") != "" {
		if !data.CanEdit {
			return nil, userError{"Ce fichier ne peut pas être modifié ici."}
		}
		data.Text, res.page = string(raw), "editor"
		return res, nil
	}
	data.Preview, err = render(ctx, format, raw, data.Source, imageAddress(ws, e.Path))
	return res, err
}

// drive shows a folder or a file of a mounted drive, read from the provider at
// each request. Nothing outside of the mounted folder is reachable.
func (c *console) drive(r *request, root manifest.Root, s sharing) (*result, error) {
	ctx, ws, m := r.Context(), r.PathValue("ws"), root.Mount()
	// The approved drive, even if the alias now designates another account.
	acc, conn, err := c.connector(ctx, m.Account, m.DriveID)
	if err != nil {
		return c.unavailable(r, ws, root, err)
	}
	// Nothing proves that an item is inside the mounted folder, except its parents.
	it, trail, err := cloud.Trail(ctx, conn, m, cmp.Or(r.FormValue("item"), m.FolderID))
	if errors.Is(err, cloud.ErrNotFound) && r.FormValue("item") != "" {
		return nil, workspace.ErrNotFound
	}
	if err != nil {
		return c.unavailable(r, ws, root, err)
	}
	if len(trail) > 0 {
		it = trail[len(trail)-1]
	}
	writable := c.canWrite(ctx, acc.Provider, acc.Alias)
	res := &result{space: ws, section: "files", path: root.Path, trail: openFolders(ws, root.Path, trail)}
	trailCrumbs, names := crumbs(ws, root.Path), []string(nil)
	for _, t := range trail {
		names = append(names, t.Name)
		trailCrumbs = append(trailCrumbs, crumb{t.Name, filesLink(ws, root.Path, "item", t.ID)})
		if t.Folder {
			res.item = t.ID
		}
	}
	trashable := func(it cloud.Item, key string) *deletion {
		if !writable {
			return nil
		}
		d := &deletion{Space: ws, Path: root.Path, Name: it.Name, Item: it.ID, Folder: it.Folder, Key: key}
		if !it.Folder {
			d.Blob = it.Revision()
		}
		return d
	}
	original := ""
	if strings.HasPrefix(it.URL, "https://") {
		original = it.URL
	}
	res.title = path.Base(index.Path(root.Path, names...))
	if !it.Folder {
		data := &fileData{Space: ws, Path: root.Path, Name: it.Name, Crumbs: trailCrumbs, Sharing: s, Size: it.Size, Modified: it.Modified,
			Source: r.FormValue("view") == "source", Here: filesLink(ws, root.Path, "item", it.ID), Original: original, Item: it.ID, Blob: it.Revision(), Delete: trashable(it, ""),
			History: spaceLink(ws, "history", root.Path, "item", it.ID)}
		res.page, res.data = "file", data
		data.Media, data.Raw = mediaOf(it), spaceLink(ws, "raw", root.Path, "item", it.ID)
		native := data.Media.native(data.Source)
		reason := extract.Precheck(it.Format, it.Size)
		if it.Format == "" {
			reason = extract.ReasonUnsupported
		}
		if reason != "" && !native {
			data.Preview = noPreview(reason)
			return res, nil
		}
		var raw []byte
		if native { // The browser could not tell why the drive refuses it.
			var body io.ReadCloser
			if body, err = conn.Stream(ctx, it, 0); err == nil {
				body.Close()
			}
		} else {
			raw, err = conn.Read(ctx, it, extract.MaxSize(it.Format))
		}
		switch {
		case errors.Is(err, cloud.ErrTooLarge):
			data.Preview = noPreview(extract.ReasonTooLarge)
			return res, nil
		case errors.Is(err, cloud.ErrForbidden):
			data.Preview = preview{Kind: "none", Problem: "Le propriétaire de ce fichier en interdit le téléchargement."}
			return res, nil
		case err != nil:
			return nil, err
		case native:
			data.Preview.Kind = data.Media.Kind
			return res, nil
		}
		data.CanEdit = writable && cloud.Editable(it) && editable(raw)
		if r.FormValue("edit") != "" {
			if !data.CanEdit {
				return nil, userError{"Ce fichier ne peut pas être modifié ici."}
			}
			data.Text, res.page = string(raw), "editor"
			return res, nil
		}
		data.Preview, err = render(ctx, it.Format, raw, data.Source, nil)
		return res, err
	}
	items, full, err := children(ctx, conn, it.ID)
	if err != nil {
		return nil, err
	}
	data := &folderData{Space: ws, Path: root.Path, Crumbs: trailCrumbs, Sharing: s, Root: &root, Name: path.Base(root.Path), Account: acc, IsRoot: len(trail) == 0, ReadOnly: !writable, Item: it.ID, Original: original}
	if data.Delete = trashable(it, ""); data.IsRoot { // The mounted folder itself only leaves the space.
		data.Delete, data.Remove = nil, &removal{Space: ws, Path: root.Path, Mount: m}
	}
	if full {
		res.problem = fmt.Sprintf("Dossier très grand : seuls %d éléments sont affichés.", maxBrowse)
	}
	for i, ch := range items {
		if m.Skips(ch.ID) {
			continue // The page tells how many folders are left out.
		}
		url := filesLink(ws, root.Path, "item", ch.ID)
		hidden := index.HiddenItem(root, append(slices.Clip(names), ch.Name), ch.Folder)
		if ch.Folder {
			data.Folders = append(data.Folders, &navNode{Name: ch.Name, URL: url, Hidden: hidden})
		} else {
			data.Files = append(data.Files, item{Name: ch.Name, URL: url, Size: ch.Size, Modified: ch.Modified, Hidden: hidden, Delete: trashable(ch, strconv.Itoa(i))})
		}
	}
	res.page, res.data = "folder", data
	return res, nil
}

// explained turns the refusal of an edit into a message for the owner. Other
// failures lose their detail, which may hold file names.
func explained(err error) error {
	var file *fs.PathError
	var process *exec.ExitError
	var limited *cloud.RateLimitError
	switch {
	case err == nil, errors.Is(err, workspace.ErrNotFound), errors.Is(err, control.ErrNotFound), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.Is(err, cloud.ErrNotFound), errors.Is(err, cloud.ErrRevoked), errors.Is(err, cloud.ErrToken), errors.As(err, &limited):
		return err
	case errors.As(err, &file):
		return fmt.Errorf("file operation: %w", file.Err)
	case errors.As(err, &process):
		return fmt.Errorf("git: exit status %d", process.ExitCode())
	}
	message := strings.TrimSuffix(err.Error(), ".")
	first, size := utf8.DecodeRuneInString(message)
	return userError{strings.ToUpper(string(first)) + message[size:] + "."}
}

// refused returns the message of an error to show in the form that caused it,
// or the error if it is not a mistake of the owner.
func refused(err error) (string, error) {
	var user userError
	if err = explained(err); errors.As(err, &user) {
		return user.message, nil
	}
	return "", err
}

// newName reads the name of a new item, and returns its path.
func newName(r *request) (string, error) {
	return newPath(r.PostFormValue("in"), strings.TrimSpace(r.PostFormValue("name")))
}

// newPath returns the path of a new item of a folder.
func newPath(in, name string) (string, error) {
	switch {
	case name == "" || name == "." || name == "..":
		return "", userError{"Donner un nom."}
	case strings.ContainsAny(name, `/\`):
		return "", userError{"Un nom ne peut contenir ni « / » ni « \\ »."}
	case len(name) > 200:
		return "", userError{"Ce nom est trop long."}
	}
	p := in + "/" + name
	if manifest.ValidatePath(p) != nil || name == workspace.Keep {
		return "", userError{"Ce nom est réservé ou contient des caractères interdits."}
	}
	return p, nil
}

// fileTypes are proposed for a new file. Other names keep their extension.
var fileTypes = []struct{ Ext, Name, Hint string }{
	{"md", "Markdown", "Note ou document mis en forme"},
	{"yml", "YAML", "Configuration, données lisibles"},
	{"json", "JSON", "Données structurées"},
	{"csv", "CSV", "Tableau"},
	{"txt", "Texte", "Texte simple"},
}

func (c *console) newFile(r *request) (*result, error) {
	return c.newFileForm(r, "")
}

func (c *console) newFileForm(r *request, problem string) (*result, error) {
	ws, in := r.PathValue("ws"), r.FormValue("in")
	if _, err := c.Store.Policy(r.Context(), ws); err != nil {
		return nil, err
	}
	return &result{page: "new-file", title: "Nouveau fichier", space: ws, section: "files", path: in, problem: problem, data: map[string]any{
		"Space": ws, "In": in, "Item": r.FormValue("item"), "Crumbs": crumbs(ws, in), "Name": r.FormValue("name"), "Type": cmp.Or(r.FormValue("type"), "md"), "Types": fileTypes}}, nil
}

func (c *console) createFile(r *request) (*result, error) {
	ws := r.PathValue("ws")
	if _, err := c.Store.Policy(r.Context(), ws); err != nil {
		return nil, err
	}
	p, err := newName(r)
	if err == nil {
		ext := extract.Ext(p)
		if path.Ext(p) == "" {
			for _, t := range fileTypes {
				if t.Ext == r.PostFormValue("type") {
					ext, p = t.Ext, p+"."+t.Ext
				}
			}
		}
		content := ""
		switch title := strings.TrimSuffix(path.Base(p), path.Ext(p)); ext {
		case "md":
			content = "# " + title + "\n"
		case "yml", "yaml":
			content = "# " + title + "\n"
		case "json":
			content = "{}\n"
		}
		if r.PostFormValue("item") == "" {
			if err = c.Spaces.CreateFile(r.Context(), ws, p, []byte(content)); err == nil {
				c.done(r, control.Event{Action: control.ActionCreateFile, Path: p})
			}
		} else {
			var ch cloud.Change
			if ch, err = c.createOnDrive(r, path.Base(p), []byte(content)); err == nil {
				return &result{redirect: filesLink(ws, r.PostFormValue("in"), "item", ch.Item.ID, "edit", "1")}, nil
			}
		}
	}
	if err != nil {
		message, err := refused(err)
		if err != nil {
			return nil, err
		}
		return c.newFileForm(r, message)
	}
	return &result{redirect: filesLink(ws, p, "edit", "1")}, nil
}

// volume opens for changes the drive mounted at a path of the committed
// manifest.
func (c *console) volume(ctx context.Context, ws, p string) (*cloud.Volume, error) {
	rt, err := c.targetRoot(ctx, ws, p)
	if err != nil {
		return nil, err
	}
	if !rt.Remote() {
		return nil, workspace.ErrNotFound
	}
	accounts, err := c.Accounts(ctx, false)
	if err != nil {
		return nil, userError{err.Error()}
	}
	return accounts.Volume(ctx, rt.Mount())
}

// anything: the owner also sees what is hidden from assistants.
func anything([]string, bool) bool { return true }

// createOnDrive creates a file, or a folder if content is nil, in the folder
// of a drive given by the form.
func (c *console) createOnDrive(r *request, name string, content []byte) (cloud.Change, error) {
	mount, action := r.PostFormValue("in"), control.ActionCreateFile
	v, err := c.volume(r.Context(), r.PathValue("ws"), mount)
	if err != nil {
		return cloud.Change{}, err
	}
	var ch cloud.Change
	if content == nil {
		action = control.ActionCreateFolder
		ch, err = v.CreateFolder(r.Context(), r.PostFormValue("item"), name, anything)
	} else {
		ch, err = v.CreateFile(r.Context(), r.PostFormValue("item"), name, content, anything)
	}
	c.changed(r, action, mount, ch, err)
	return ch, err
}

// saveOnDrive replaces an edited text. If it is refused, the text is given back.
func (c *console) saveOnDrive(r *request, s sharing) (*result, error) {
	ctx, ws, p, id, blob := r.Context(), r.PathValue("ws"), r.PostFormValue("path"), r.PostFormValue("item"), r.PostFormValue("blob")
	text := strings.ReplaceAll(r.PostFormValue("text"), "\r\n", "\n")
	here := filesLink(ws, p, "item", id)
	v, err := c.volume(ctx, ws, p)
	if err == nil && !editable([]byte(text)) {
		err = userError{"Ce texte est trop long ou contient des caractères interdits"}
	}
	if err == nil {
		var ch cloud.Change
		ch, err = v.Replace(ctx, id, blob, func(old []byte) []byte { return keepBreaks(old, text) }, anything)
		c.changed(r, control.ActionUpdateFile, p, ch, err)
	}
	if err == nil {
		return &result{redirect: here, notice: "Fichier enregistré."}, nil
	}
	conflict := errors.Is(err, cloud.ErrConflict)
	message, err := refused(err)
	if err != nil {
		return nil, err
	}
	if conflict {
		message += keptText
	}
	name := cmp.Or(r.PostFormValue("name"), path.Base(p))
	return &result{page: "editor", title: name, space: ws, section: "files", path: p, problem: message,
		data: &fileData{Space: ws, Path: p, Name: name, Item: id, Crumbs: append(crumbs(ws, p), crumb{name, here}), Sharing: s, Here: here, Text: text, Blob: blob}}, nil
}

const keptText = " Votre texte est conservé ci-dessous : le copier, annuler pour voir la version actuelle, puis reporter vos changements."

// keepBreaks gives a text coming from a form, which has lost them, the line
// breaks of the file it replaces.
func keepBreaks(old []byte, text string) []byte {
	if strings.Contains(string(old), "\r\n") {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	return []byte(text)
}

// saveFile commits an edited text. If it is refused, the text is given back.
func (c *console) saveFile(r *request) (*result, error) {
	ctx, ws, p, blob := r.Context(), r.PathValue("ws"), r.PostFormValue("path"), r.PostFormValue("blob")
	active, err := c.Store.Policy(ctx, ws)
	if err != nil {
		return nil, err
	}
	sp, err := c.Spaces.Open(ctx, ws)
	if err != nil {
		return nil, err
	}
	if r.PostFormValue("item") != "" {
		return c.saveOnDrive(r, sharingOf(active, sp, p))
	}
	// Forms always send CRLF.
	text := strings.ReplaceAll(r.PostFormValue("text"), "\r\n", "\n")
	content := text
	e, err := sp.File(ctx, p)
	if err == nil {
		old, err := sp.Read(ctx, e)
		if err != nil {
			return nil, err
		}
		content = string(keepBreaks(old, text))
	} else if !errors.Is(err, workspace.ErrNotFound) {
		return nil, err
	}
	switch {
	case err != nil:
		err = gitrepo.ErrConflict // Deleted meanwhile.
	case !editable([]byte(content)):
		err = userError{"Ce texte est trop long ou contient des caractères interdits"}
	default:
		message := strings.Join(strings.Fields(r.PostFormValue("message")), " ")
		err = c.Spaces.SaveFile(ctx, ws, p, blob, []byte(content), message)
	}
	if err == nil {
		c.done(r, control.Event{Action: control.ActionUpdateFile, Path: p})
		return &result{redirect: filesLink(ws, p), notice: "Fichier enregistré."}, nil
	}
	conflict := errors.Is(err, gitrepo.ErrConflict)
	message, err := refused(err)
	if err != nil {
		return nil, err
	}
	if conflict {
		message += keptText
	}
	return &result{page: "editor", title: path.Base(p), space: ws, section: "files", path: p, problem: message,
		data: &fileData{Space: ws, Path: p, Name: path.Base(p), Crumbs: crumbs(ws, p), Sharing: sharingOf(active, sp, p),
			Here: filesLink(ws, p), Text: text, Blob: blob}}, nil
}

// deleteItem deletes a file, or a folder with all it holds.
func (c *console) deleteItem(r *request) (*result, error) {
	ws, p, action := r.PathValue("ws"), r.PostFormValue("path"), control.ActionDeleteFile
	active, err := c.Store.Policy(r.Context(), ws)
	if err != nil {
		return nil, err
	}
	if r.PostFormValue("folder") != "" {
		action = control.ActionDeleteFolder
	}
	if id := r.PostFormValue("item"); id != "" {
		v, err := c.volume(r.Context(), ws, p)
		if err != nil {
			return nil, explained(err)
		}
		var ch cloud.Change
		if action == control.ActionDeleteFolder {
			ch, err = v.TrashTree(r.Context(), id)
		} else {
			ch, err = v.Trash(r.Context(), id, r.PostFormValue("blob"), anything)
		}
		c.changed(r, action, p, ch, err)
		if err != nil {
			return nil, explained(err)
		}
		return &result{redirect: filesLink(ws, p, "item", ch.Item.ParentID), notice: "« " + ch.Item.Name + " » est dans la corbeille du drive."}, nil
	}
	held := r.PostForm["held"]
	if err := c.Spaces.Delete(r.Context(), ws, p, held...); err != nil {
		return nil, explained(err)
	}
	c.done(r, control.Event{Action: action, Path: p})
	res := &result{redirect: filesLink(ws, parent(p)), notice: "« " + path.Base(p) + " » est supprimé. Il reste dans l'historique Git."}
	for _, rt := range active.Roots() {
		if rt.Provider != manifest.ProviderGit && rt.MCP != manifest.MCPOff && slices.Contains(held, rt.Path) {
			res.redirect = link([]string{"spaces", ws, "sharing"})
			res.notice += " Les assistants voient encore ce qui y était monté, jusqu'à votre approbation ci-dessous."
			break
		}
	}
	return res, nil
}

func (c *console) newFolder(r *request) (*result, error) { return c.newFolderForm(r, "") }

// newFolderForm shows the form of a new folder above the one that will hold it.
func (c *console) newFolderForm(r *request, problem string) (*result, error) {
	ws, in, kind := r.PathValue("ws"), r.FormValue("in"), r.FormValue("kind")
	title, icon := "Nouveau sous-dépôt Git", manifest.ProviderRepository
	if kind != manifest.ProviderRepository {
		title, icon, kind = "Nouveau dossier", "folder", kindLocal
	}
	res, err := c.over(r, target{Space: ws, In: in, Item: r.FormValue("item")}, &modal{View: "folder", Title: title, Icon: icon, Data: map[string]any{
		"Space": ws, "In": in, "Item": r.FormValue("item"), "Kind": kind, "Name": r.FormValue("name"), "URL": r.FormValue("url")}})
	if err != nil {
		return nil, err
	}
	res.problem = problem
	return res, nil
}

// createFolder creates a folder of the repository, or a separate repository.
func (c *console) createFolder(r *request) (*result, error) {
	ctx, ws := r.Context(), r.PathValue("ws")
	if _, err := c.Store.Policy(ctx, ws); err != nil {
		return nil, err
	}
	p, err := newName(r)
	res := &result{redirect: filesLink(ws, p)}
	if err == nil {
		switch r.PostFormValue("kind") {
		case kindLocal:
			if r.PostFormValue("item") != "" {
				var ch cloud.Change
				if ch, err = c.createOnDrive(r, path.Base(p), nil); err == nil {
					return &result{redirect: filesLink(ws, r.PostFormValue("in"), "item", ch.Item.ID), notice: "Dossier créé."}, nil
				}
				break
			}
			if err = c.Spaces.CreateFolder(ctx, ws, p); err == nil {
				c.done(r, control.Event{Action: control.ActionCreateFolder, Path: p})
			}
			res.notice = "Dossier créé."
		case manifest.ProviderRepository:
			address := strings.TrimSpace(r.PostFormValue("url"))
			if address != "" && manifest.ValidateURL(address) != nil {
				err = userError{"L'adresse doit être de la forme https://hôte/chemin, sans identifiant, mot de passe ni paramètre"}
				break
			}
			res.notice = "Sous-dépôt créé. Il suivra le partage de tout l'espace dès que vous l'aurez approuvé."
			if err = c.Spaces.AddRepository(ctx, ws, manifest.Mount{Path: p, URL: address}); err == nil {
				c.done(r, control.Event{Action: control.ActionAddMount, Path: p, Detail: label(manifest.ProviderRepository)})
			}
		default:
			return nil, userError{"Type de dossier inconnu."}
		}
	}
	if err != nil {
		message, err := refused(err)
		if err != nil {
			return nil, err
		}
		return c.newFolderForm(r, message)
	}
	return res, nil
}

// refreshMount updates the copy of a remote repository at once.
func (c *console) refreshMount(r *request) (*result, error) {
	ws, p := r.PathValue("ws"), r.PostFormValue("path")
	rt, err := c.targetRoot(r.Context(), ws, p)
	if err != nil {
		return nil, err
	}
	if rt.Provider != manifest.ProviderRepository || rt.Mount().URL == "" {
		return nil, userError{"Ce dossier n'a pas de dépôt distant."}
	}
	if err := c.Spaces.Refresh(r.Context(), ws, rt.Mount()); err != nil {
		return nil, explained(err)
	}
	c.done(r, control.Event{Action: control.ActionRefreshMount, Path: p})
	return &result{redirect: filesLink(ws, p), notice: "Copie à jour avec le dépôt distant."}, nil
}

// search looks for names in the repositories, and for texts in what is shared
// with assistants, which is all that is indexed.
func (c *console) search(r *request) (*result, error) {
	ctx, ws, q := r.Context(), r.PathValue("ws"), strings.TrimSpace(r.FormValue("q"))
	if _, err := c.Store.Policy(ctx, ws); err != nil {
		return nil, err
	}
	sp, err := c.Spaces.Open(ctx, ws)
	if err != nil {
		return nil, err
	}
	type hit struct {
		service.Hit
		URL string
	}
	data := struct {
		Space, Query, Refusal, More string
		Names                       []item
		Limited                     bool
		Hits                        []hit
	}{Space: ws, Query: q}
	if q != "" {
		found, more, err := sp.Find(ctx, q, maxFound)
		if err != nil {
			return nil, err
		}
		data.Limited = more
		for _, e := range found {
			data.Names = append(data.Names, item{Name: strings.TrimPrefix(e.Path, "/"), URL: filesLink(ws, e.Path), Folder: e.Folder})
		}
		texts, err := c.Service.Search(ctx, everything(ws), service.SearchRequest{Query: q})
		if data.Refusal, err = refusal("", err); err != nil {
			return nil, err
		}
		if texts != nil {
			for _, h := range texts.Results {
				address := link([]string{"spaces", ws, "read"}, "id", h.ID)
				if _, err := sp.File(ctx, h.Path); err == nil {
					address = filesLink(ws, h.Path)
				} else if h.Locator == nil {
					address = ""
				}
				data.Hits = append(data.Hits, hit{h, address})
			}
			if texts.NextCursor != nil {
				data.More = link([]string{"spaces", ws, "explore"}, "q", q)
			}
		}
	}
	return &result{page: "search", title: "Recherche", space: ws, section: "search", data: data}, nil
}

// openFolders are the folders of a trail, as the left column shows them below
// the mount of a drive.
func openFolders(ws, mount string, trail []cloud.Item) (out []crumb) {
	for _, it := range trail {
		if it.Folder {
			out = append(out, crumb{it.Name, filesLink(ws, mount, "item", it.ID)})
		}
	}
	return out
}

// nav is the frame of the pages of a workspace.
type nav struct {
	Space, Section, Query string
	Accounts, Activity    string // Addresses that keep the open folder.
	Spaces                []string
	Tree                  navNode
	Pending               bool
	Opening               bool // Assistants do not see the whole workspace yet.
	Problem               bool
}

// navNode is a folder of the tree. It is only deleted once open, from its page.
type navNode struct {
	Name, URL, Provider string
	Current, Hidden     bool
	Children            []*navNode
	More                string
	Items               int
	Sharing             *sharing
}

const maxNav = 100

func (c *console) nav(ctx context.Context, res *result) (*nav, error) {
	here := target{Space: res.space, In: res.path, Item: res.item}
	n := &nav{Space: res.space, Section: res.section, Accounts: accountsLink(here), Activity: activityLink(here, false, "")}
	var err error
	if n.Spaces, err = c.Store.Workspaces(ctx); err != nil {
		return nil, err
	}
	active, err := c.Store.Policy(ctx, res.space)
	if err != nil {
		return nil, err
	}
	sp, err := c.Spaces.Open(ctx, res.space)
	if err != nil { // The page itself tells what matters.
		n.Problem = true
		return n, nil
	}
	n.Problem = sp.Problem != nil
	n.Pending = sp.Problem == nil && sp.Manifest.Hash() != active.Hash()
	n.Opening = active.Share == nil
	n.Tree.URL = filesLink(sp.Name, "")
	return n, n.Tree.expand(ctx, sp, "", res)
}

// expand lists Git siblings on the way to the open folder. At the destination
// reuse the page's listing and verified drive trail, without more provider calls.
func (node *navNode) expand(ctx context.Context, sp *workspace.Space, dir string, res *result) error {
	if dir == res.path {
		for _, folder := range res.trail {
			child := &navNode{Name: folder.Name, URL: folder.URL}
			node.Children = []*navNode{child}
			node = child
		}
		if data, ok := res.data.(*folderData); ok {
			node.Current = true
			node.Children, node.More = data.Folders, data.NextFolders
			return nil
		}
		if len(res.trail) != 0 || isDrive(node.Provider) {
			return nil
		}
	}
	entries, err := sp.List(ctx, dir)
	if errors.Is(err, workspace.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.Folder {
			break
		}
		open := manifest.Within(e.Path, res.path)
		if len(node.Children) >= maxNav && !open {
			node.More = node.URL
			continue
		}
		child := &navNode{Name: e.Name, URL: filesLink(sp.Name, e.Path)}
		if e.Mount != nil {
			child.Provider = e.Mount.Provider
		}
		if open {
			if err := child.expand(ctx, sp, e.Path, res); err != nil {
				return err
			}
		}
		node.Children = append(node.Children, child)
	}
	return nil
}
