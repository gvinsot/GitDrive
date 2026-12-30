package server

import (
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/service"
)

func toolNames(t *testing.T, cs *mcp.ClientSession) (names []string) {
	t.Helper()
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// readOnly returns what describe_workspace says of a connection that may not
// write although the workspace may be changed.
func readOnly(t *testing.T, cs *mcp.ClientSession) string {
	t.Helper()
	ws, code := call[service.Workspace](t, cs, "describe_workspace", args{})
	if code != "" {
		t.Fatal(code)
	}
	for _, w := range ws.Warnings {
		if w.Code == service.CodePolicyDenied && strings.Contains(w.Message, "lecture seule") {
			return w.Message
		}
	}
	return ""
}

// The owner lets assistants write in the workspace, but a connection made
// before lacks the right: both are told why, and its token can stay.
func TestConsoleChangesRightsOfConnection(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	cs, conn := e.connect(control.DefaultScopes...)
	const missing = "L'espace permet aux assistants d'écrire"
	lacks(t, b.get("/spaces/atlas/sharing", 200), missing)
	lacks(t, b.get("/spaces/atlas/connections", 200), "Lecture seule")
	if w := readOnly(t, cs); w != "" {
		t.Error("nobody may write, which needs no explanation:", w)
	}

	page := b.post("/spaces/atlas/share-space", 200, "index", "fulltext", "mcp", "excerpts", "write", "1")
	page = b.post("/spaces/atlas/approve", 200, "hash", extractOne(t, page, `name="hash" value="(\w+)"`))
	contains(t, page, missing, "<strong>test</strong> n'en a pas le droit", `href="/spaces/atlas/connections">Voir les connexions`)
	e.sync()
	if tools := toolNames(t, cs); len(tools) != 10 || slices.Contains(tools, "create_file") {
		t.Errorf("%v", tools)
	}
	if w := readOnly(t, cs); !strings.Contains(w, "Connexions MCP") {
		t.Errorf("%q", w)
	}
	page = b.get("/spaces/atlas/connections", 200)
	contains(t, page, "Lecture seule : droit de modifier non coché", `popovertarget="rights-`+conn.ID+`"`)
	address := extractOne(t, page, `action="(/spaces/atlas/scopes/[^"]+)"`)
	form := page[strings.Index(page, address):]
	form = form[:strings.Index(form, "</form>")]
	contains(t, form, `value="content.read" checked`, `value="content.write">`)

	// Same token, and same session for a client that asks again.
	contains(t, b.post(address, 200, "scope", control.ScopeCatalog, "scope", control.ScopeContent, "scope", control.ScopeWrite), "Droits de « test » modifiés", "modifier les fichiers</td>")
	if tools := toolNames(t, cs); len(tools) != 12 || !slices.Contains(tools, "create_file") || slices.Contains(tools, "start_job") {
		t.Errorf("%v", tools)
	}
	if w := readOnly(t, cs); w != "" {
		t.Error(w)
	}
	root := roots(t, cs)["/"]
	if _, code := call[service.WriteResult](t, cs, "create_file", args{"folder_id": root.ID, "name": "essai.md", "content": "a"}); !root.Writable || code != "" {
		t.Errorf("%+v %s", root, code)
	}
	lacks(t, b.get("/spaces/atlas/sharing", 200), missing)
	lacks(t, b.get("/spaces/atlas/connections", 200), "Lecture seule")
	if h := e.history(""); !slices.Contains(h, "set_scopes") {
		t.Errorf("%v", h)
	}
	contains(t, b.get("/spaces/atlas/activity", 200), "Droits d'une connexion MCP", "test : voir les noms, lire les textes, modifier les fichiers")

	// The right alone is not enough either, and can be withdrawn.
	page = b.post("/spaces/atlas/share-space", 200, "index", "fulltext", "mcp", "excerpts")
	b.post("/spaces/atlas/approve", 200, "hash", extractOne(t, page, `name="hash" value="(\w+)"`))
	contains(t, b.get("/spaces/atlas/connections", 200), "Lecture seule tant que")
	b.post(address, 200, "scope", control.ScopeCatalog)
	if tools := toolNames(t, cs); len(tools) != 3 {
		t.Errorf("%v", tools)
	}

	// What is refused changes nothing.
	contains(t, b.post(address, 400), "au moins un droit")
	b.post(address, 400, "scope", "admin")
	b.post("/spaces", 200, "name", "autre")
	b.post(strings.Replace(address, "atlas", "autre", 1), 404, "scope", control.ScopeWrite)
	if c, err := e.store.Connection(t.Context(), "atlas", conn.ID); err != nil || !slices.Equal(c.Scopes, []string{control.ScopeCatalog}) {
		t.Errorf("%v %+v", err, c)
	}
	if err := e.store.Revoke(t.Context(), conn.ID); err != nil {
		t.Fatal(err)
	}
	b.post(address, 404, "scope", control.ScopeWrite)
	if _, err := e.store.SetScopes(t.Context(), conn.ID, control.Scopes); err == nil {
		t.Error("a revoked connection got rights")
	}
}
