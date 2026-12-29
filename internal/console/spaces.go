package console

import (
	"context"
	"errors"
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
	"ready": "à jour", "indexing": "indexation en cours", "unavailable": "indisponible", "not_indexed": "non indexé",
	"indexed": "texte lu", "metadata": "nom seul", "pending": "en attente de lecture",
	control.ScopeCatalog: "voir les noms", control.ScopeContent: "lire les textes", control.ScopeJobs: "lancer des lots",
	"FIRST_READ_IN_PROGRESS": "premier parcours en cours", "ACCOUNT_NOT_CONNECTED": "compte non connecté",
	"ACCESS_REVOKED": "autorisation expirée ou retirée", "FOLDER_NOT_FOUND": "dossier introuvable",
	"SOURCE_ERROR": "accès non vérifié, nouvel essai automatique", "ACCESS_NOT_VERIFIED": "accès non vérifié",
}

func label(s string) string {
	if l, ok := labels[s]; ok {
		return l
	}
	return s
}

// The effect of each mode for an assistant.
var mcpModes = []option{
	{manifest.MCPOff, "off : invisible"},
	{manifest.MCPMetadata, "metadata : noms de fichiers seulement"},
	{manifest.MCPExcerpts, "excerpts : noms et textes"},
	{manifest.MCPAggregates, "aggregates : calculs seulement (pas encore disponible)"},
}

var indexModes = []option{
	{manifest.IndexFulltext, "fulltext : noms et textes"},
	{manifest.IndexMetadata, "metadata : noms seulement"},
}

type option struct{ Value, Label string }

func (c *console) home(r *request) (*result, error) {
	names, err := c.Store.Workspaces(r.Context())
	if err != nil {
		return nil, err
	}
	accounts, err := c.Store.Accounts(r.Context())
	if err != nil {
		return nil, err
	}
	type space struct {
		Name    string
		Pending bool
		Problem string
	}
	var spaces []space
	for _, n := range names {
		s := space{Name: n}
		active, err := c.Store.Policy(r.Context(), n)
		if err != nil {
			return nil, err
		}
		if _, head, err := c.Spaces.Committed(r.Context(), n); err != nil {
			s.Problem = err.Error()
		} else {
			s.Pending = head.Hash() != active.Hash()
		}
		spaces = append(spaces, s)
	}
	return &result{page: "home", title: "Espaces", data: map[string]any{"Spaces": spaces, "Accounts": accounts}}, nil
}

func (c *console) createSpace(r *request) (*result, error) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if err := c.Spaces.Init(r.Context(), name); err != nil {
		return nil, userError{err.Error()}
	}
	return &result{redirect: link([]string{"spaces", name}), notice: "Espace créé. Rien n'est encore visible par les assistants."}, nil
}

// describeRoot sums up all that a root grants.
func describeRoot(r manifest.Root) string {
	parts := []string{label(r.Provider), "index " + r.Index, "MCP " + r.MCP}
	if m := r.Mount(); m != nil {
		if r.Remote() {
			parts = append(parts, "compte "+m.Account, "dossier "+m.FolderID)
		}
		if m.DriveID != "" {
			parts = append(parts, "drive "+m.DriveID)
		}
		if len(m.Exclude) > 0 {
			parts = append(parts, "sauf "+strings.Join(m.Exclude, ", "))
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

func (c *console) space(r *request) (*result, error) {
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
	type connection struct {
		*control.Connection
		State string
	}
	data := struct {
		Name, Hash, Problem, Indexing string
		Roots                         []root
		Pending                       bool
		Changes                       []change
		Connections                   []connection
		Scopes                        []string
		IndexModes, MCPModes          []option
	}{Name: ws, Scopes: control.Scopes, IndexModes: indexModes, MCPModes: mcpModes}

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
	} else if head.Hash() != active.Hash() {
		data.Pending, data.Hash, data.Changes = true, head.Hash(), compare(active, head)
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
	return &result{page: "space", title: ws, data: data}, nil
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
	return &result{redirect: link([]string{"spaces", ws}), notice: "Politique activée. L'index se met à jour dans quelques secondes."}, nil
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

const toApprove = "Manifeste commité. Rien ne change tant que vous n'avez pas approuvé."

func mountFromForm(r *request) manifest.Mount {
	v := func(k string) string { return strings.TrimSpace(r.FormValue(k)) }
	return manifest.Mount{Path: v("path"), Provider: v("provider"), Account: v("account"), DriveID: v("drive_id"),
		FolderID: v("folder_id"), Index: v("index"), MCP: v("mcp"), Exclude: patterns(r.FormValue("exclude"))}
}

func (c *console) addMount(r *request) (*result, error) {
	ws := r.PathValue("ws")
	if ws == "-" { // Chosen in the form of a cloud folder.
		ws = r.PostFormValue("space")
	}
	if _, err := c.Store.Policy(r.Context(), ws); err != nil {
		return nil, err
	}
	if err := c.Spaces.AddMount(r.Context(), ws, mountFromForm(r)); err != nil {
		return nil, userError{err.Error()}
	}
	return &result{redirect: link([]string{"spaces", ws}), notice: toApprove}, nil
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

func (c *console) root(r *request) (*result, error) {
	ws := r.PathValue("ws")
	rt, err := c.committedRoot(r.Context(), ws, r.FormValue("path"))
	if err != nil {
		return nil, err
	}
	exclude := ""
	if m := rt.Mount(); m != nil {
		exclude = strings.Join(m.Exclude, "\n")
	}
	return &result{page: "root", title: rt.Path, data: map[string]any{"Space": ws, "Root": rt, "Exclude": exclude,
		"IndexModes": indexModes, "MCPModes": mcpModes}}, nil
}

func (c *console) updateRoot(r *request) (*result, error) {
	ws, path := r.PathValue("ws"), r.PostFormValue("path")
	if _, err := c.committedRoot(r.Context(), ws, path); err != nil {
		return nil, err
	}
	if err := c.Spaces.UpdateRoot(r.Context(), ws, path, r.PostFormValue("index"), r.PostFormValue("mcp"),
		patterns(r.PostFormValue("exclude"))); err != nil {
		return nil, userError{err.Error()}
	}
	return &result{redirect: link([]string{"spaces", ws}), notice: toApprove}, nil
}

func (c *console) removeRoot(r *request) (*result, error) {
	ws, path := r.PathValue("ws"), r.PostFormValue("path")
	if _, err := c.committedRoot(r.Context(), ws, path); err != nil {
		return nil, err
	}
	if err := c.Spaces.RemoveRoot(r.Context(), ws, path); err != nil {
		return nil, userError{err.Error()}
	}
	return &result{redirect: link([]string{"spaces", ws}), notice: toApprove + " Aucun fichier n'est supprimé."}, nil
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
	return &result{page: "token", title: "Nouvelle connexion", data: map[string]any{"Space": ws, "Connection": conn, "Token": token}}, nil
}

func (c *console) revokeConnection(r *request) (*result, error) {
	ws := r.PathValue("ws")
	if _, err := c.Store.Connection(r.Context(), ws, r.PathValue("id")); err != nil {
		return nil, err
	}
	if err := c.Store.Revoke(r.Context(), r.PathValue("id")); err != nil {
		return nil, err
	}
	return &result{redirect: link([]string{"spaces", ws}), notice: "Connexion révoquée."}, nil
}
