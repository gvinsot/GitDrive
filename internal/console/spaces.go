package console

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

var labels = map[string]string{
	manifest.ProviderGit: "Git", manifest.ProviderGoogleDrive: "Google Drive", manifest.ProviderOneDrive: "OneDrive",
	manifest.ProviderRepository: "Sous-dépôt Git",
	"ready":                     "à jour", "indexing": "indexation en cours", "unavailable": "indisponible", "not_indexed": "non indexé",
	"indexed": "texte lu", "metadata": "nom seul", "pending": "en attente de lecture",
	control.ScopeCatalog: "voir les noms", control.ScopeContent: "lire les textes", control.ScopeJobs: "lancer des lots",
	control.ScopeWrite:       "modifier les fichiers",
	"FIRST_READ_IN_PROGRESS": "premier parcours en cours", "ACCOUNT_NOT_CONNECTED": "compte non connecté",
	"ACCESS_REVOKED": "autorisation expirée ou retirée", "FOLDER_NOT_FOUND": "dossier introuvable",
	"SOURCE_ERROR": "accès non vérifié, nouvel essai automatique", "ACCESS_NOT_VERIFIED": "accès non vérifié",
	"REPOSITORY_NOT_FOUND": "copie locale du dépôt introuvable",
}

// modeNames sums up what assistants see.
var modeNames = map[string]string{
	manifest.MCPOff: "Invisible", manifest.MCPMetadata: "Noms visibles",
	manifest.MCPExcerpts: "Textes lisibles", manifest.MCPAggregates: "Calculs seulement",
}

func label(s string) string {
	if l, ok := labels[s]; ok {
		return l
	}
	return s
}

// The effect of each mode for an assistant.
var mcpModes = []option{
	{manifest.MCPOff, "Invisible"},
	{manifest.MCPMetadata, "Noms de fichiers seulement"},
	{manifest.MCPExcerpts, "Noms et textes"},
	{manifest.MCPAggregates, "Calculs seulement (pas encore disponible)"},
}

var indexModes = []option{
	{manifest.IndexFulltext, "Noms et textes"},
	{manifest.IndexMetadata, "Noms seulement"},
}

type option struct{ Value, Label string }

func (c *console) home(r *request) (*result, error) {
	ctx := r.Context()
	names, err := c.Store.Workspaces(ctx)
	if err != nil {
		return nil, err
	}
	type space struct {
		Name      string
		Pending   bool
		Problem   bool
		Items     int
		Providers []string // Of the mounts, without repetition.
	}
	var spaces []space
	for _, n := range names {
		s := space{Name: n}
		active, err := c.Store.Policy(ctx, n)
		if err != nil {
			return nil, err
		}
		sp, err := c.Spaces.Open(ctx, n)
		if err != nil || sp.Problem != nil {
			s.Problem = true
		}
		if err == nil {
			items, err := sp.List(ctx, "")
			if err != nil {
				return nil, err
			}
			s.Items, s.Pending = len(items), sp.Problem == nil && sp.Manifest.Hash() != active.Hash()
			for _, rt := range sp.Roots() {
				if rt.Provider != manifest.ProviderGit && !slices.Contains(s.Providers, rt.Provider) {
					s.Providers = append(s.Providers, rt.Provider)
				}
			}
		}
		spaces = append(spaces, s)
	}
	return &result{page: "home", title: "Espaces", data: map[string]any{"Spaces": spaces}}, nil
}

func (c *console) createSpace(r *request) (*result, error) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if err := c.Spaces.Init(r.Context(), name); err != nil {
		return nil, userError{err.Error()}
	}
	c.done(r, control.Event{Workspace: name, Action: control.ActionCreateSpace})
	return &result{redirect: link([]string{"spaces", name}), notice: "Espace créé. Il est ouvert en entier aux connexions que vous créerez, et à elles seules."}, nil
}

// describeRoot sums up all that a root grants.
func describeRoot(r manifest.Root) string {
	origin := label(r.Provider)
	if r.Space {
		origin = "Tout l'espace"
	}
	parts := []string{origin, strings.ToLower(modeNames[r.MCP])}
	if r.Index == manifest.IndexMetadata {
		parts = append(parts, "seuls les noms sont indexés")
	}
	if r.Writable() {
		parts = append(parts, "modifiable par les assistants")
	}
	if m := r.Mount(); m != nil {
		if r.Remote() {
			parts = append(parts, "compte "+m.Account, "dossier "+m.FolderID)
		}
		if m.URL != "" {
			parts = append(parts, "copie de "+m.URL)
		}
		if m.Repository != "" {
			parts = append(parts, "dépôt "+m.Repository)
		}
		if m.DriveID != "" {
			parts = append(parts, "drive "+m.DriveID)
		}
		except := slices.Clone(m.Exclude)
		for _, f := range m.ExcludeFolders { // The identifier decides, the path may be out of date.
			except = append(except, "le dossier "+f.Path+" ("+f.ID+")")
		}
		if len(except) > 0 {
			parts = append(parts, "sauf "+strings.Join(except, ", "))
		}
	}
	return strings.Join(parts, " · ")
}

// renamed gives, for the new path of each drive that only got another name in
// roots, what the active policy says of it.
func renamed(active *manifest.Manifest, roots []manifest.Root) map[string]manifest.Root {
	has := func(roots []manifest.Root, p string) bool {
		return slices.ContainsFunc(roots, func(r manifest.Root) bool { return r.Path == p })
	}
	var gone []manifest.Root
	for _, r := range active.Roots() {
		if r.Remote() && !has(roots, r.Path) {
			gone = append(gone, r)
		}
	}
	out := map[string]manifest.Root{}
	for _, r := range roots {
		if !r.Remote() || has(active.Roots(), r.Path) {
			continue
		}
		if i := slices.IndexFunc(gone, func(o manifest.Root) bool { return o.Mount().SameFolder(r.Mount()) }); i >= 0 {
			out[r.Path] = gone[i]
			gone = slices.Delete(gone, i, i+1)
		}
	}
	return out
}

// change is a root whose rights or name change. From is its former path, if it
// has another one.
type change struct{ Path, From, Before, After string }

func compare(active, head *manifest.Manifest) []change {
	before, after, from := map[string]string{}, map[string]string{}, map[string]string{}
	var paths []string
	moved := renamed(active, head.Roots())
	for p, r := range moved {
		from[p] = r.Path
	}
	for _, r := range active.Roots() {
		before[r.Path] = describeRoot(r)
		if !slices.Contains(slices.Collect(maps.Values(from)), r.Path) {
			paths = append(paths, r.Path)
		}
	}
	for _, r := range head.Roots() {
		after[r.Path] = describeRoot(r)
		if _, ok := before[r.Path]; !ok {
			paths = append(paths, r.Path)
		}
	}
	var out []change
	for _, p := range paths {
		old := before[cmp.Or(from[p], p)]
		if from[p] != "" || old != after[p] {
			out = append(out, change{p, from[p], old, after[p]})
		}
	}
	return out
}

// everything is the view of a connection having all rights.
func everything(ws string) *control.Connection {
	return &control.Connection{ID: "console", Name: "tous les droits", Workspace: ws, Scopes: control.Scopes}
}

// writable reports whether a policy lets assistants change something. Each of
// them also needs the right to do so.
func writable(m *manifest.Manifest) bool {
	return slices.ContainsFunc(m.Roots(), manifest.Root.Writable)
}

// sharing shows what assistants may see, and the changes to approve.
func (c *console) sharing(r *request) (*result, error) {
	ws := r.PathValue("ws")
	active, err := c.Store.Policy(r.Context(), ws)
	if err != nil {
		return nil, err
	}
	type root struct {
		manifest.Root
		Rights string
		Info   *service.RootInfo
	}
	data := struct {
		Name, Hash, Problem, Indexing string
		Roots                         []root
		Pending                       bool
		Changes                       []change
		Share                         *manifest.Share // Approved or not, nil if unreadable.
		Whole                         bool            // Assistants see the whole workspace.
		ReadOnly                      []string        // Connections that may not write, although the workspace may be changed.
		IndexModes, MCPModes          []option
	}{Name: ws, Whole: active.Share != nil, IndexModes: indexModes, MCPModes: mcpModes[1:3]}

	infos := map[string]*service.RootInfo{}
	desc, err := c.Service.Describe(r.Context(), everything(ws))
	var known *service.Error
	switch {
	case errors.As(err, &known):
		data.Indexing = known.Message
	case err != nil:
		return nil, err
	default:
		for i := range desc.Roots {
			infos[desc.Roots[i].Path] = &desc.Roots[i]
		}
	}
	for _, rt := range active.Roots() {
		data.Roots = append(data.Roots, root{rt, describeRoot(rt), infos[rt.Path]})
	}
	if target, err := c.Spaces.Target(r.Context(), ws); err != nil {
		data.Problem = err.Error()
	} else if data.Share = target.Share; target.Hash() != active.Hash() {
		data.Pending, data.Hash, data.Changes = true, target.Hash(), compare(active, target)
	}
	if writable(active) {
		conns, err := c.Store.Connections(r.Context())
		if err != nil {
			return nil, err
		}
		for _, cn := range conns {
			if cn.Workspace == ws && cn.Usable() && !cn.Has(control.ScopeWrite) {
				data.ReadOnly = append(data.ReadOnly, cn.Name)
			}
		}
	}
	return &result{page: "sharing", title: "Partage et droits", space: ws, section: "sharing", data: data}, nil
}

// spaceShare returns the rights on the whole workspace in the manifest that
// edits apply to, nil if it is unreadable.
func (c *console) spaceShare(ctx context.Context, ws string) *manifest.Share {
	target, err := c.Spaces.Target(ctx, ws)
	if err != nil {
		return nil
	}
	return target.Share
}

// shareSpace sets the rights of the connections on the whole workspace.
func (c *console) shareSpace(r *request) (*result, error) {
	ws := r.PathValue("ws")
	if _, err := c.Store.Policy(r.Context(), ws); err != nil {
		return nil, err
	}
	share := manifest.Share{Index: r.PostFormValue("index"), MCP: r.PostFormValue("mcp"), Write: r.PostFormValue("write") != ""}
	if err := c.Spaces.ShareSpace(r.Context(), ws, share); err != nil {
		return nil, userError{err.Error()}
	}
	c.done(r, control.Event{Action: control.ActionSetRights, Path: manifest.SpacePath})
	return &result{redirect: link([]string{"spaces", ws, "sharing"}), notice: toApprove}, nil
}

// connections lists the clients of the workspace.
func (c *console) connections(r *request) (*result, error) {
	ws := r.PathValue("ws")
	active, err := c.Store.Policy(r.Context(), ws)
	if err != nil {
		return nil, err
	}
	type connection struct {
		*control.Connection
		State string
	}
	data := struct {
		Name        string
		Connections []connection
		Scopes      []option
		Whole       bool
		Writable    bool
	}{Name: ws, Whole: active.Share != nil, Writable: writable(active)}
	for _, s := range control.Scopes {
		o := option{Value: s}
		if slices.Contains(control.DefaultScopes, s) {
			o.Label = "default"
		}
		data.Scopes = append(data.Scopes, o)
	}
	conns, err := c.Store.Connections(r.Context())
	if err != nil {
		return nil, err
	}
	for _, cn := range slices.Backward(conns) {
		if cn.Workspace != ws {
			continue
		}
		state := "active"
		if cn.Revoked {
			state = "révoquée"
		} else if time.Now().After(cn.Expires) {
			state = "expirée"
		}
		data.Connections = append(data.Connections, connection{cn, state})
	}
	return &result{page: "connections", title: "Connexions MCP", space: ws, section: "connections", data: data}, nil
}

func (c *console) approve(r *request) (*result, error) {
	ws, hash := r.PathValue("ws"), r.PostFormValue("hash")
	if hash == "" {
		return nil, userError{"Empreinte du manifeste absente."}
	}
	if _, err := c.Store.Policy(r.Context(), ws); err != nil {
		return nil, err
	}
	if _, err := c.Spaces.Approve(r.Context(), ws, hash); err != nil {
		return nil, userError{err.Error()}
	}
	c.done(r, control.Event{Action: control.ActionApprove, Path: manifest.SpacePath})
	return &result{redirect: link([]string{"spaces", ws, "sharing"}), notice: "Droits activés. L'index se met à jour dans quelques secondes."}, nil
}

func patterns(s string) []string {
	var out []string
	for l := range strings.Lines(s) {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

const toApprove = "Changement enregistré. Rien ne change pour les assistants tant que vous n'avez pas approuvé."

// shareFolder shares a folder of the repository with assistants.
func (c *console) shareFolder(r *request) (*result, error) {
	ws := r.PathValue("ws")
	if _, err := c.Store.Policy(r.Context(), ws); err != nil {
		return nil, err
	}
	write := r.PostFormValue("write") != ""
	m := manifest.Mount{Provider: manifest.ProviderGit, Path: strings.TrimSpace(r.PostFormValue("path")), Index: r.PostFormValue("index"),
		MCP: r.PostFormValue("mcp"), Write: &write, Exclude: patterns(r.PostFormValue("exclude"))}
	if err := c.Spaces.AddMount(r.Context(), ws, m); err != nil {
		return nil, userError{err.Error()}
	}
	c.done(r, control.Event{Action: control.ActionSetRights, Path: m.Path})
	return &result{redirect: filesLink(ws, m.Path), notice: toApprove}, nil
}

// targetRoot finds a root in the manifest that edits apply to.
func (c *console) targetRoot(ctx context.Context, ws, path string) (manifest.Root, error) {
	if _, err := c.Store.Policy(ctx, ws); err != nil {
		return manifest.Root{}, err
	}
	target, err := c.Spaces.Target(ctx, ws)
	if err != nil {
		return manifest.Root{}, userError{err.Error()}
	}
	for _, rt := range target.Roots() {
		if rt.Path == path {
			return rt, nil
		}
	}
	return manifest.Root{}, userError{"Ce dossier est absent du manifeste commité."}
}

// share leads to the rights of a folder: its own, those of the shared folder
// holding it, or the form that shares it.
func (c *console) share(r *request) (*result, error) {
	ctx, ws, p := r.Context(), r.PathValue("ws"), r.FormValue("path")
	if _, err := c.Store.Policy(ctx, ws); err != nil {
		return nil, err
	}
	sp, err := c.Spaces.Open(ctx, ws)
	if err != nil {
		return nil, err
	}
	if _, err := sp.File(ctx, p); err == nil {
		p = parent(p) // Only folders are shared.
	}
	rt, ok := sp.Root(p)
	if ok && !rt.Space {
		return &result{redirect: link([]string{"spaces", ws, "root"}, "path", rt.Path)}, nil
	}
	if p == "" || sp.Problem != nil {
		return &result{redirect: link([]string{"spaces", ws, "sharing"})}, nil
	}
	if _, err := sp.List(ctx, p); err != nil {
		return nil, err
	}
	for _, rt := range sp.Roots() {
		if manifest.Within(p, rt.Path) {
			return nil, userError{"Ce dossier contient " + rt.Path + ", qui a ses propres droits ou est monté. Régler plutôt ceux de ses autres sous-dossiers."}
		}
	}
	return &result{page: "share-folder", title: "Partager " + p, space: ws, section: "sharing", path: p, data: map[string]any{"Space": ws, "Path": p,
		"Index": cmp.Or(rt.Index, manifest.IndexFulltext), "MCP": cmp.Or(rt.MCP, manifest.MCPExcerpts), "Write": rt.Writable(),
		"IndexModes": indexModes, "MCPModes": mcpModes}}, nil
}

func (c *console) root(r *request) (*result, error) {
	ws, p := r.PathValue("ws"), r.FormValue("path")
	rt, err := c.targetRoot(r.Context(), ws, p)
	if err != nil {
		return nil, err
	}
	if rt.Space {
		return &result{redirect: link([]string{"spaces", ws, "sharing"})}, nil
	}
	exclude, except := "", []folderBox(nil)
	if m := rt.Mount(); m != nil {
		exclude = strings.Join(m.Exclude, "\n")
		for _, f := range m.ExcludeFolders {
			except = append(except, tickedBox(f))
		}
	}
	return &result{page: "root", title: "Partage de " + rt.Path, space: ws, section: "sharing", path: rt.Path, data: map[string]any{"Space": ws, "Root": rt, "Exclude": exclude, "Except": except,
		"IndexModes": indexModes, "MCPModes": mcpModes}}, nil
}

func (c *console) updateRoot(r *request) (*result, error) {
	ws, path := r.PathValue("ws"), r.PostFormValue("path")
	if _, err := c.targetRoot(r.Context(), ws, path); err != nil {
		return nil, err
	}
	if err := c.Spaces.UpdateRoot(r.Context(), ws, path, r.PostFormValue("index"), r.PostFormValue("mcp"), r.PostFormValue("write") != "",
		patterns(r.PostFormValue("exclude"))); err != nil {
		return nil, userError{err.Error()}
	}
	c.done(r, control.Event{Action: control.ActionSetRights, Path: path})
	return &result{redirect: link([]string{"spaces", ws, "sharing"}), notice: toApprove}, nil
}

func (c *console) removeRoot(r *request) (*result, error) {
	ws, p := r.PathValue("ws"), r.PostFormValue("path")
	rt, err := c.targetRoot(r.Context(), ws, p)
	if err != nil {
		return nil, err
	}
	active, target, err := c.policies(r.Context(), ws)
	if err != nil {
		return nil, err
	}
	if err := c.Spaces.RemoveRoot(r.Context(), ws, p); err != nil {
		return nil, userError{err.Error()}
	}
	action, notice := control.ActionRemoveRights, toApprove+" Aucun fichier n'est supprimé."
	if rt.Provider != manifest.ProviderGit {
		action = control.ActionRemoveMount
	}
	c.done(r, control.Event{Action: action, Path: p})
	if rt.Provider != manifest.ProviderGit {
		notice = "« " + path.Base(p) + " » est retiré de l'espace. Aucun de ses fichiers n'est supprimé."
		before, ok := activeRoot(active, target.Roots(), p)
		if !ok { // Assistants never had it: there is nothing to review.
			return &result{redirect: filesLink(ws, parent(p)), notice: notice}, nil
		}
		if before.MCP != manifest.MCPOff {
			notice += " Les assistants le voient encore, jusqu'à votre approbation ci-dessous."
		}
	}
	return &result{redirect: link([]string{"spaces", ws, "sharing"}), notice: notice}, nil
}

// policies returns the active manifest and the one that edits apply to.
func (c *console) policies(ctx context.Context, ws string) (active, target *manifest.Manifest, err error) {
	if active, err = c.Store.Policy(ctx, ws); err != nil {
		return nil, nil, err
	}
	if target, err = c.Spaces.Target(ctx, ws); err != nil {
		return nil, nil, userError{err.Error()}
	}
	return active, target, nil
}

// activeRoot returns what the active policy says of the root that has a path in
// the manifest to approve, false if it does not know it.
func activeRoot(active *manifest.Manifest, roots []manifest.Root, p string) (manifest.Root, bool) {
	if r, ok := renamed(active, roots)[p]; ok {
		return r, true
	}
	r, ok := manifest.Find(active.Roots(), p)
	return r, ok && r.Path == p
}

// renameRoot gives another name to a drive. Only VDrive uses it: the drive
// itself does not change.
func (c *console) renameRoot(r *request) (*result, error) {
	ctx, ws, name := r.Context(), r.PathValue("ws"), strings.TrimSpace(r.PostFormValue("name"))
	rt, err := c.driveRoot(ctx, ws, r.PostFormValue("path"))
	if err != nil {
		return nil, err
	}
	p, err := newPath(parent(rt.Path), name)
	if p == rt.Path {
		return &result{redirect: filesLink(ws, p), notice: "Aucun changement."}, nil
	}
	if err == nil {
		err = c.Spaces.RenameMount(ctx, ws, rt.Path, p)
	}
	if err != nil {
		problem, err := refused(err)
		if err != nil {
			return nil, err
		}
		res, err := c.over(r, target{Space: ws, In: parent(rt.Path)}, &modal{View: "rename", Title: "Renommer « " + path.Base(rt.Path) + " »", Icon: rt.Provider,
			Data: map[string]any{"Space": ws, "Path": rt.Path, "Name": name}})
		if err != nil {
			return nil, err
		}
		res.problem = problem
		return res, nil
	}
	c.done(r, control.Event{Action: control.ActionRenameMount, Path: rt.Path, Target: p})
	notice := "« " + path.Base(rt.Path) + " » s'appelle maintenant « " + name + " »."
	active, target, err := c.policies(ctx, ws)
	if err != nil {
		return nil, err
	}
	if before, ok := activeRoot(active, target.Roots(), p); ok && before.Path != p && before.MCP != manifest.MCPOff {
		notice += " Les assistants voient encore « " + path.Base(before.Path) + " », jusqu'à votre approbation."
	}
	return &result{redirect: filesLink(ws, p), notice: notice}, nil
}

func (c *console) createConnection(r *request) (*result, error) {
	ws := r.PathValue("ws")
	days, err := strconv.Atoi(r.PostFormValue("days"))
	if err != nil || days < 1 || days > 366 {
		return nil, userError{"La durée doit être comprise entre 1 et 366 jours."}
	}
	conn, token, err := c.Store.CreateConnection(r.Context(), ws, strings.TrimSpace(r.PostFormValue("name")), r.PostForm["scope"], time.Duration(days)*24*time.Hour)
	if errors.Is(err, control.ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, userError{err.Error()}
	}
	c.done(r, control.Event{Action: control.ActionCreateConnection, Detail: conn.Name})
	return &result{page: "token", title: "Nouvelle connexion", space: ws, section: "connections", data: map[string]any{"Space": ws, "Connection": conn, "Token": token}}, nil
}

// setScopes changes the rights of a connection, which keeps its token.
func (c *console) setScopes(r *request) (*result, error) {
	ws := r.PathValue("ws")
	conn, err := c.Store.Connection(r.Context(), ws, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	scopes := r.PostForm["scope"]
	if len(scopes) == 0 {
		return nil, userError{"Garder au moins un droit, ou révoquer la connexion."}
	}
	if conn, err = c.Store.SetScopes(r.Context(), conn.ID, scopes); errors.Is(err, control.ErrNotFound) {
		return nil, err
	} else if err != nil {
		return nil, userError{err.Error()}
	}
	rights := make([]string, len(conn.Scopes))
	for i, s := range conn.Scopes {
		rights[i] = label(s)
	}
	c.done(r, control.Event{Action: control.ActionSetScopes, Detail: conn.Name + " : " + strings.Join(rights, ", ")})
	return &result{redirect: link([]string{"spaces", ws, "connections"}),
		notice: "Droits de « " + conn.Name + " » modifiés, avec le même jeton. Pour que l'assistant voie ses nouveaux outils, ouvrir une nouvelle conversation."}, nil
}

func (c *console) revokeConnection(r *request) (*result, error) {
	ws := r.PathValue("ws")
	conn, err := c.Store.Connection(r.Context(), ws, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if err := c.Store.Revoke(r.Context(), conn.ID); err != nil {
		return nil, err
	}
	c.done(r, control.Event{Action: control.ActionRevokeConnection, Detail: conn.Name})
	return &result{redirect: link([]string{"spaces", ws, "connections"}), notice: "Connexion révoquée."}, nil
}
