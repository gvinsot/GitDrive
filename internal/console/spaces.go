package console

import (
	"cmp"
	"context"
	"errors"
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

type change struct{ Path, Before, After string }

func compare(active, head *manifest.Manifest) []change {
	before, after := map[string]string{}, map[string]string{}
	var paths []string
	for _, r := range active.Roots() {
		before[r.Path] = describeRoot(r)
		paths = append(paths, r.Path)
	}
	for _, r := range head.Roots() {
		after[r.Path] = describeRoot(r)
		if _, ok := before[r.Path]; !ok {
			paths = append(paths, r.Path)
		}
	}
	var out []change
	for _, p := range paths {
		if before[p] != after[p] {
			out = append(out, change{p, before[p], after[p]})
		}
	}
	return out
}

// everything is the view of a connection having all rights.
func everything(ws string) *control.Connection {
	return &control.Connection{ID: "console", Name: "tous les droits", Workspace: ws, Scopes: control.Scopes}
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
		Share                         *manifest.Share // Committed, approved or not.
		Whole                         bool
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
	if _, head, err := c.Spaces.Committed(r.Context(), ws); err != nil {
		data.Problem = err.Error()
	} else if data.Share = head.Share; head.Hash() != active.Hash() {
		data.Pending, data.Hash, data.Changes = true, head.Hash(), compare(active, head)
	}
	return &result{page: "sharing", title: "Partage et droits", space: ws, section: "sharing", data: data}, nil
}

// spaceShare returns the rights on the whole workspace in the manifest that
// edits apply to, nil if there are none.
func (c *console) spaceShare(ctx context.Context, ws string) *manifest.Share {
	_, head, err := c.Spaces.Committed(ctx, ws)
	if err != nil {
		return nil
	}
	return head.Share
}

// shareSpace opens the whole workspace to its connections, or ends it.
func (c *console) shareSpace(r *request) (*result, error) {
	ws := r.PathValue("ws")
	if _, err := c.Store.Policy(r.Context(), ws); err != nil {
		return nil, err
	}
	var share *manifest.Share
	if r.PostFormValue("stop") == "" {
		share = &manifest.Share{Index: r.PostFormValue("index"), MCP: r.PostFormValue("mcp"), Write: r.PostFormValue("write") != ""}
	}
	if err := c.Spaces.ShareSpace(r.Context(), ws, share); err != nil {
		return nil, userError{err.Error()}
	}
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
	}{Name: ws, Whole: active.Share != nil}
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
	return &result{redirect: filesLink(ws, m.Path), notice: toApprove}, nil
}

// committedRoot finds a root in the manifest that edits apply to.
func (c *console) committedRoot(ctx context.Context, ws, path string) (manifest.Root, error) {
	if _, err := c.Store.Policy(ctx, ws); err != nil {
		return manifest.Root{}, err
	}
	_, head, err := c.Spaces.Committed(ctx, ws)
	if err != nil {
		return manifest.Root{}, userError{err.Error()}
	}
	for _, rt := range head.Roots() {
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
	rt, shared := sp.Root(p)
	if shared && !rt.Space {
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
			return nil, userError{"Ce dossier contient " + rt.Path + ", déjà partagé ou monté. Partager plutôt ses autres sous-dossiers un par un."}
		}
	}
	return &result{page: "share-folder", title: "Partager " + p, space: ws, section: "sharing", path: p, data: map[string]any{"Space": ws, "Path": p, "Whole": shared,
		"Index": cmp.Or(rt.Index, manifest.IndexFulltext), "MCP": cmp.Or(rt.MCP, manifest.MCPExcerpts), "Write": rt.Writable(),
		"IndexModes": indexModes, "MCPModes": mcpModes}}, nil
}

func (c *console) root(r *request) (*result, error) {
	ws, p := r.PathValue("ws"), r.FormValue("path")
	rt, err := c.committedRoot(r.Context(), ws, p)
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
	return &result{page: "root", title: "Partage de " + rt.Path, space: ws, section: "sharing", path: rt.Path, data: map[string]any{"Space": ws, "Root": rt, "Exclude": exclude, "Except": except, "Whole": c.spaceShare(r.Context(), ws) != nil,
		"IndexModes": indexModes, "MCPModes": mcpModes}}, nil
}

func (c *console) updateRoot(r *request) (*result, error) {
	ws, path := r.PathValue("ws"), r.PostFormValue("path")
	if _, err := c.committedRoot(r.Context(), ws, path); err != nil {
		return nil, err
	}
	if err := c.Spaces.UpdateRoot(r.Context(), ws, path, r.PostFormValue("index"), r.PostFormValue("mcp"), r.PostFormValue("write") != "",
		patterns(r.PostFormValue("exclude"))); err != nil {
		return nil, userError{err.Error()}
	}
	return &result{redirect: link([]string{"spaces", ws, "sharing"}), notice: toApprove}, nil
}

func (c *console) removeRoot(r *request) (*result, error) {
	ws, p := r.PathValue("ws"), r.PostFormValue("path")
	rt, err := c.committedRoot(r.Context(), ws, p)
	if err != nil {
		return nil, err
	}
	active, err := c.Store.Policy(r.Context(), ws)
	if err != nil {
		return nil, err
	}
	if err := c.Spaces.RemoveRoot(r.Context(), ws, p); err != nil {
		return nil, userError{err.Error()}
	}
	notice := toApprove + " Aucun fichier n'est supprimé."
	if rt.Provider != manifest.ProviderGit {
		notice = "« " + path.Base(p) + " » est retiré de l'espace. Aucun de ses fichiers n'est supprimé."
		before, ok := manifest.Find(active.Roots(), p)
		if !ok || before.Path != p { // Assistants never had it: there is nothing to review.
			return &result{redirect: filesLink(ws, parent(p)), notice: notice}, nil
		}
		if before.MCP != manifest.MCPOff {
			notice += " Les assistants le voient encore, jusqu'à votre approbation ci-dessous."
		}
	}
	return &result{redirect: link([]string{"spaces", ws, "sharing"}), notice: notice}, nil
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
	return &result{page: "token", title: "Nouvelle connexion", space: ws, section: "connections", data: map[string]any{"Space": ws, "Connection": conn, "Token": token}}, nil
}

func (c *console) revokeConnection(r *request) (*result, error) {
	ws := r.PathValue("ws")
	if _, err := c.Store.Connection(r.Context(), ws, r.PathValue("id")); err != nil {
		return nil, err
	}
	if err := c.Store.Revoke(r.Context(), r.PathValue("id")); err != nil {
		return nil, err
	}
	return &result{redirect: link([]string{"spaces", ws, "connections"}), notice: "Connexion révoquée."}, nil
}
