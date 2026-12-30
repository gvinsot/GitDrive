package console

import (
	"cmp"
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

// The folders left out of a mount are ticked in a modal, before the drive is
// added or later. Without script, opening a folder submits the form: the ticked
// boxes travel with it, including those of the folders shown elsewhere.

// exceptValue is what a ticked box sends: an identifier, followed by a path from
// the mounted folder. No provider uses "/" in its identifiers.
func exceptValue(f manifest.Folder) string { return f.ID + "/" + strings.TrimPrefix(f.Path, "/") }

// excepted reads the ticked boxes of a form.
func excepted(r *request) (out []manifest.Folder) {
	for _, v := range r.Form["except"] {
		id, p, _ := strings.Cut(v, "/")
		if id == "" || slices.ContainsFunc(out, func(f manifest.Folder) bool { return strings.EqualFold(f.ID, id) }) {
			continue
		}
		out = append(out, manifest.Folder{ID: id, Path: "/" + p})
	}
	return out
}

// cleanName makes a segment of path from the name of an item of a drive.
func cleanName(name string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, name))
}

// folderBox is a folder that can be ticked.
type folderBox struct {
	ID, Name, Value string
	Ticked          bool
}

func tickedBox(f manifest.Folder) folderBox {
	return folderBox{ID: f.ID, Name: cmp.Or(strings.TrimPrefix(f.Path, "/"), f.ID), Value: exceptValue(f), Ticked: true}
}

// field is a hidden field of a form.
type field struct{ Name, Value string }

// chooser is the page where folders are ticked.
type chooser struct {
	Space, Path string // Path is the mount, empty while it is not added yet.
	Action      string // Address of this page.
	Back        string
	Fields      []field // What the page must keep.
	Crumbs      []folderBox
	Folders     []folderBox
	Elsewhere   []folderBox // Ticked, but not among Folders.
	Inside      string      // Name of the ticked folder holding this one, if any.
	Files       int
	Full        bool
}

// choose reads the folder at of a drive, to tick folders in it. mounted is the
// folder that is, or will be, mounted.
func choose(ctx context.Context, conn cloud.Connector, mounted, name, at string, ticked []manifest.Folder) (*chooser, error) {
	top, trail, err := cloud.Trail(ctx, conn, &manifest.Mount{FolderID: mounted}, cmp.Or(at, mounted))
	if err != nil {
		return nil, err
	}
	find := func(id string) int {
		return slices.IndexFunc(ticked, func(f manifest.Folder) bool { return strings.EqualFold(f.ID, id) })
	}
	ch, here, p := &chooser{Crumbs: []folderBox{{ID: top.ID, Name: name}}}, top, ""
	for _, it := range trail {
		if !it.Folder {
			return nil, cloud.ErrNotFound
		}
		here, p = it, p+"/"+cleanName(it.Name)
		ch.Crumbs = append(ch.Crumbs, folderBox{ID: it.ID, Name: it.Name})
		if ch.Inside == "" && find(it.ID) >= 0 {
			ch.Inside = it.Name
		}
	}
	items, full, err := children(ctx, conn, here.ID)
	if err != nil {
		return nil, err
	}
	ch.Full = full
	shown := make([]bool, len(ticked))
	for _, it := range items {
		if !it.Folder {
			ch.Files++
			continue
		}
		box := folderBox{ID: it.ID, Name: it.Name, Value: exceptValue(manifest.Folder{ID: it.ID, Path: p + "/" + cleanName(it.Name)})}
		if i := find(it.ID); i >= 0 {
			box.Ticked, shown[i] = true, true
		}
		ch.Folders = append(ch.Folders, box)
	}
	for i, f := range ticked {
		if !shown[i] {
			ch.Elsewhere = append(ch.Elsewhere, tickedBox(f))
		}
	}
	return ch, nil
}

// newDriveExcept ticks the folders to leave out of a drive about to be added.
func (c *console) newDriveExcept(r *request) (*result, error) {
	p, res, err := c.pick(r)
	if p == nil {
		return res, err
	}
	ch, err := choose(r.Context(), p.conn, p.here.ID, hereName(p), r.FormValue("at"), excepted(r))
	if err != nil {
		return c.unreadable(r, p, err)
	}
	ch.Space, ch.Action = p.to.Space, link([]string{"spaces", p.to.Space, "new-drive", "except"})
	name := cmp.Or(r.FormValue("name"), p.name)
	ch.Back = p.back(name, r.FormValue("mcp"))
	ch.Fields = []field{{"account", p.account.Alias}, {"in", p.to.In}, {"folder", p.here.ID}, {"name", name}}
	for _, name := range []string{"index", "mcp", "write", "exclude"} { // Chosen in the other pages.
		if v := r.FormValue(name); v != "" {
			ch.Fields = append(ch.Fields, field{name, v})
		}
	}
	return c.over(r, p.to, &modal{View: "except", Title: "Choisir les dossiers à exclure", Icon: p.account.Provider, Data: ch})
}

// driveRoot finds the mount of a drive in the manifest that edits apply to.
func (c *console) driveRoot(ctx context.Context, ws, p string) (manifest.Root, error) {
	rt, err := c.targetRoot(ctx, ws, p)
	if err == nil && !rt.Remote() {
		err = workspace.ErrNotFound
	}
	return rt, err
}

// except ticks the folders left out of a mounted drive.
func (c *console) except(r *request) (*result, error) {
	ctx, ws := r.Context(), r.PathValue("ws")
	rt, err := c.driveRoot(ctx, ws, r.FormValue("path"))
	if err != nil {
		return nil, err
	}
	m, ticked := rt.Mount(), excepted(r)
	if r.FormValue("at") == "" { // The page has just been opened.
		ticked = m.ExcludeFolders
	}
	_, conn, err := c.connector(ctx, m.Account, m.DriveID)
	var ch *chooser
	if err == nil {
		ch, err = choose(ctx, conn, m.FolderID, path.Base(rt.Path), r.FormValue("at"), ticked)
	}
	if errors.Is(err, cloud.ErrNotFound) && r.FormValue("at") != "" { // Not the mount itself.
		return nil, workspace.ErrNotFound
	}
	if err != nil {
		return c.unavailable(r, ws, rt, err)
	}
	ch.Space, ch.Path, ch.Action = ws, rt.Path, link([]string{"spaces", ws, "root", "except"})
	ch.Back, ch.Fields = filesLink(ws, rt.Path), []field{{"path", rt.Path}}
	res, err := c.over(r, target{Space: ws, In: parent(rt.Path)}, &modal{View: "except", Title: "Dossiers exclus", Icon: rt.Provider, Data: ch})
	if err == nil {
		res.modal.Close = ch.Back
	}
	return res, err
}

func (c *console) saveExcept(r *request) (*result, error) {
	ctx, ws := r.Context(), r.PathValue("ws")
	rt, err := c.driveRoot(ctx, ws, r.PostFormValue("path"))
	if err != nil {
		return nil, err
	}
	folders, m := excepted(r), rt.Mount()
	if len(folders) == len(m.ExcludeFolders) && !slices.ContainsFunc(folders, func(f manifest.Folder) bool { return !m.Skips(f.ID) }) {
		return &result{redirect: filesLink(ws, rt.Path), notice: "Aucun changement."}, nil
	}
	if err := c.Spaces.ExcludeFolders(ctx, ws, rt.Path, folders); err != nil {
		return nil, explained(err)
	}
	c.done(r, control.Event{Action: control.ActionExcludeFolders, Path: rt.Path})
	return &result{redirect: filesLink(ws, rt.Path), notice: toApprove}, nil
}

// unavailable explains why a mounted drive cannot be read, and proposes what
// may solve it: another consent, another try, or to remove it.
func (c *console) unavailable(r *request, ws string, rt manifest.Root, cause error) (*result, error) {
	m, name, to := rt.Mount(), path.Base(rt.Path), target{Space: ws, In: parent(rt.Path), Open: rt.Path}
	switch {
	case errors.Is(cause, control.ErrNotFound):
		return c.askAccount(r, to, m.Provider, m.Account, "Le compte du dossier « "+name+" » n'est pas connecté.", nil)
	case errors.Is(cause, cloud.ErrRevoked):
		return c.askAccount(r, to, m.Provider, m.Account, revoked, nil)
	}
	status, message := c.explain(r.Pattern, cause)
	res, err := c.over(r, to, &modal{View: "unreadable", Title: name, Icon: m.Provider,
		Data: map[string]any{"Tabs": nil, "Retry": filesLink(ws, rt.Path), "Space": ws, "Remove": rt.Path}})
	if err != nil {
		return nil, err
	}
	res.problem, res.status = message, status
	return res, nil
}
