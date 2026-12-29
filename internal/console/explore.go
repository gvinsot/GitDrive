package console

import (
	"context"
	"errors"
	"slices"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/service"
)

const namesOnly = "names"

// viewer returns the connection whose view is simulated: a real one, or a
// fictitious one with all rights or the right to see names only.
func (c *console) viewer(ctx context.Context, ws, as string) (*control.Connection, error) {
	if _, err := c.Store.Policy(ctx, ws); err != nil {
		return nil, err
	}
	conn := everything(ws)
	switch as {
	case "":
	case namesOnly:
		conn.Scopes = []string{control.ScopeCatalog}
	default:
		return c.Store.Connection(ctx, ws, as)
	}
	return conn, nil
}

func (c *console) viewers(ctx context.Context, ws string) ([]option, error) {
	out := []option{{"", "connexion fictive, tous les droits"}, {namesOnly, "connexion fictive, noms seulement"}}
	conns, err := c.Store.Connections(ctx)
	if err != nil {
		return nil, err
	}
	for _, cn := range conns {
		if cn.Workspace != ws {
			continue
		}
		if _, err := c.Store.Connection(ctx, ws, cn.ID); err == nil {
			out = append(out, option{cn.ID, cn.Name + " (" + cn.ID + ")"})
		}
	}
	return out, nil
}

// explore shows exactly what the tools answer to a connection.
func (c *console) explore(r *request) (*result, error) {
	ctx, ws := r.Context(), r.PathValue("ws")
	as, folder, query, cursor := r.FormValue("as"), r.FormValue("folder"), r.FormValue("q"), r.FormValue("cursor")
	conn, err := c.viewer(ctx, ws, as)
	if err != nil {
		return nil, err
	}
	data := struct {
		Space, As, Query, Folder, Refusal, Next string
		Viewers                                 []option
		CanRead                                 bool
		Workspace                               *service.Workspace
		List                                    *service.ListResult
		Search                                  *service.SearchResult
	}{Space: ws, As: as, Query: query, Folder: folder, CanRead: conn.Has(control.ScopeContent)}
	if data.Viewers, err = c.viewers(ctx, ws); err != nil {
		return nil, err
	}
	var next *string
	switch {
	case !slices.Contains(conn.Scopes, control.ScopeCatalog):
		// The server does not offer these tools to such a connection.
		data.Refusal = "Cette connexion n'a pas le droit de voir les noms : ni liste, ni recherche."
	case query != "":
		req := service.SearchRequest{Query: query, Cursor: cursor}
		if folder != "" {
			req.FolderIDs = []string{folder}
		}
		if data.Search, err = c.Service.Search(ctx, conn, req); err == nil {
			next = data.Search.NextCursor
		}
	case folder != "":
		if data.List, err = c.Service.List(ctx, conn, service.ListRequest{FolderID: folder, Cursor: cursor, Limit: 50}); err == nil {
			next = data.List.NextCursor
		}
	default:
		data.Workspace, err = c.Service.Describe(ctx, conn)
	}
	if data.Refusal, err = refusal(data.Refusal, err); err != nil {
		return nil, err
	}
	if next != nil {
		data.Next = link([]string{"spaces", ws, "explore"}, "as", as, "folder", folder, "q", query, "cursor", *next)
	}
	return &result{page: "explore", title: "Vue des assistants", space: ws, section: "explore", data: data}, nil
}

func refusal(current string, err error) (string, error) {
	var known *service.Error
	if errors.As(err, &known) {
		return known.Error(), nil
	}
	return current, err
}

func (c *console) read(r *request) (*result, error) {
	ctx, ws, as, id := r.Context(), r.PathValue("ws"), r.FormValue("as"), r.FormValue("id")
	conn, err := c.viewer(ctx, ws, as)
	if err != nil {
		return nil, err
	}
	data := struct {
		Space, As, Refusal, Next string
		Document                 *service.Document
	}{Space: ws, As: as}
	if !conn.Has(control.ScopeContent) {
		data.Refusal = "Cette connexion n'a pas le droit de lire les textes."
	} else {
		data.Document, err = c.Service.Fetch(ctx, conn, service.FetchRequest{ID: id, Cursor: r.FormValue("cursor")})
	}
	if data.Refusal, err = refusal(data.Refusal, err); err != nil {
		return nil, err
	}
	if data.Document != nil && data.Document.NextCursor != nil {
		data.Next = link([]string{"spaces", ws, "read"}, "as", as, "id", id, "cursor", *data.Document.NextCursor)
	}
	return &result{page: "read", title: "Lecture", space: ws, section: "explore", data: data}, nil
}
