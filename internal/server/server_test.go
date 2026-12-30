package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/service"
)

const testManifest = `version: 1
workspace: atlas
mounts:
  - {path: /Contrats, provider: git, index: fulltext, mcp: excerpts, exclude: ['/RH/**']}
  - {path: /Noms, provider: git, index: fulltext, mcp: metadata}
  - {path: /Ventes, provider: git, index: metadata, mcp: aggregates}
  - {path: /Prive, provider: git, index: fulltext, mcp: "off"}
  - {path: /Cloud, provider: google_drive, account: a, folder_id: f, index: fulltext, mcp: excerpts}
`

type env struct {
	t     *testing.T
	repo  gitrepo.Repo
	store *control.Store
	srv   *Server
	http  *httptest.Server
	// Tenant of the Microsoft application given to the consoles opened later.
	tenant string
}

func setup(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		".gitdrive.yaml":        testManifest,
		"Contrats/atlas.md":     "# Contrat\nIntro.\n\n## Durée\nLe contrat est renouvelé par tacite reconduction.\n\n## Prix\nCent euros.\n",
		"Contrats/RH/paie.md":   "reconduction secrète exclue",
		"Contrats/.env":         "reconduction du mot de passe",
		"Contrats/sub/scan.png": "PNG",
		"Noms/reconduction.md":  "texte confidentiel zebre",
		"Ventes/clients.csv":    "client,reconduction\n",
		"Prive/journal.md":      "reconduction privée",
		"ailleurs.md":           "reconduction non montée",
	}
	for i := range 30 {
		files[fmt.Sprintf("Contrats/lot/f%02d.txt", i)] = "avenant commun\n"
	}
	files["Contrats/long.txt"] = strings.Repeat("\"é\\\t<ligne> longue\n", 3000)
	repo, err := gitrepo.Init(t.Context(), filepath.Join(dir, "repos", "atlas"), files)
	if err != nil {
		t.Fatal(err)
	}
	store, err := control.Open(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.Approve(t.Context(), []byte(testManifest)); err != nil {
		t.Fatal(err)
	}
	srv := New(Config{DBDir: dir, ReposDir: filepath.Join(dir, "repos"), SyncInterval: time.Second, CloudInterval: time.Minute, AccessTTL: 5 * time.Minute,
		KeyFile:        filepath.Join(dir, "secrets", "key"),
		AllowedOrigins: []string{"https://ok.example"}, Logger: slog.New(slog.DiscardHandler)}, store)
	t.Cleanup(func() { _ = srv.Close() })
	e := &env{t: t, repo: repo, store: store, srv: srv, http: httptest.NewServer(srv.Handler())}
	t.Cleanup(e.http.Close)
	e.sync()
	return e
}

func (e *env) sync() {
	e.t.Helper()
	if err := e.srv.Sync(e.t.Context()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) commit(name, content string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.repo.Dir, name), []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
	if err := e.repo.CommitAll(e.t.Context(), "test"); err != nil {
		e.t.Fatal(err)
	}
}

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func (e *env) connect(scopes ...string) (*mcp.ClientSession, *control.Connection) {
	e.t.Helper()
	c, token, err := e.store.CreateConnection(e.t.Context(), "atlas", "test", scopes, time.Hour)
	if err != nil {
		e.t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(e.t.Context(), &mcp.StreamableClientTransport{
		Endpoint: e.http.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer(token)}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = cs.Close() })
	return cs, c
}

// call decodes the text form of a result, and returns the error code if any.
func call[Out any](t *testing.T, cs *mcp.ClientSession, tool string, args any) (Out, string) {
	t.Helper()
	var out Out
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if b, _ := json.Marshal(res); len(b) > service.MaxResponseBytes {
		t.Errorf("%s: response of %d bytes", tool, len(b))
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError {
		var e service.Error
		if json.Unmarshal([]byte(text), &e) != nil || e.RequestID == "" {
			return out, "UNSTRUCTURED: " + text
		}
		return out, e.Code
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out, ""
}

type args = map[string]any

func roots(t *testing.T, cs *mcp.ClientSession) map[string]service.RootInfo {
	t.Helper()
	ws, code := call[service.Workspace](t, cs, "describe_workspace", args{})
	if code != "" {
		t.Fatal(code)
	}
	out := map[string]service.RootInfo{}
	for _, r := range ws.Roots {
		out[r.Path] = r
	}
	return out
}

func TestSearchThenCite(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	res, code := call[service.SearchResult](t, cs, "search", args{"query": `"TACITE réconduction"`})
	if code != "" || len(res.Results) != 1 {
		t.Fatalf("%s %+v", code, res)
	}
	h := res.Results[0]
	if h.Title != "atlas.md" || h.Locator.Section != "Contrat > Durée" || h.Locator.LineStart != 4 || !strings.Contains(h.Snippet, "tacite") {
		t.Errorf("hit %+v %+v", h, h.Locator)
	}
	if len(res.Warnings) != 2 { // Cloud not connected, Ventes aggregated.
		t.Errorf("warnings %+v", res.Warnings)
	}
	for _, loc := range []args{{"section": h.Locator.Section}, {"line_start": 4, "line_end": 6}} {
		doc, code := call[service.Document](t, cs, "fetch", args{"id": h.ID, "version": h.Version, "locator": loc})
		if code != "" || doc.Text != "## Durée\nLe contrat est renouvelé par tacite reconduction.\n\n" ||
			doc.Locator.LineStart != 4 || doc.Locator.LineEnd != 6 || doc.Truncated {
			t.Errorf("%v: %s %+v", loc, code, doc)
		}
	}
	if _, code := call[service.Document](t, cs, "fetch", args{"id": h.ID, "locator": args{"line_start": 99}}); code != service.CodeInvalidArgument {
		t.Error(code)
	}
	// A cited version is never replaced by the current one.
	e.commit("Contrats/atlas.md", "# Nouveau\n")
	e.sync()
	if _, code := call[service.Document](t, cs, "fetch", args{"id": h.ID, "version": h.Version}); code != service.CodeVersionUnavailable {
		t.Error(code)
	}
	if res, _ := call[service.SearchResult](t, cs, "search", args{"query": "tacite"}); len(res.Results) != 0 {
		t.Error("stale text is still searchable")
	}
}

func TestIsolationBetweenModes(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	rs := roots(t, cs)
	if _, ok := rs["/Prive"]; ok || len(rs) != 4 {
		t.Errorf("roots %+v", rs)
	}
	res, _ := call[service.SearchResult](t, cs, "search", args{"query": "reconduction"})
	var got []string
	for _, h := range res.Results {
		got = append(got, h.Path+":"+h.Match)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"/Contrats/atlas.md:text", "/Noms/reconduction.md:name"}) {
		t.Errorf("visible results %v", got)
	}
	if res, _ := call[service.SearchResult](t, cs, "search", args{"query": "zebre"}); len(res.Results) != 0 {
		t.Error("metadata root leaks its text")
	}
	noms, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": rs["/Noms"].ID})
	if _, code := call[service.Document](t, cs, "fetch", args{"id": noms.Entries[0].ID}); code != service.CodePolicyDenied {
		t.Error(code)
	}
	for folder, want := range map[string]string{
		rs["/Ventes"].ID: service.CodePolicyDenied, rs["/Cloud"].ID: service.CodeSourceUnavailable, "fld_x": service.CodeNotFound,
	} {
		if _, code := call[service.ListResult](t, cs, "list_files", args{"folder_id": folder}); code != want {
			t.Errorf("list: %s, want %s", code, want)
		}
	}
	contrats, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": rs["/Contrats"].ID})
	var names []string
	for _, en := range contrats.Entries {
		names = append(names, en.Name)
	}
	if !slices.Equal(names, []string{"lot", "sub", "atlas.md", "long.txt"}) {
		t.Errorf("entries %v", names)
	}
	sub, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": contrats.Entries[1].ID})
	if len(sub.Entries) != 1 || sub.Entries[0].Reason != "UNSUPPORTED_FORMAT" {
		t.Errorf("scan %+v", sub)
	}
}

func TestScopes(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.ScopeCatalog)
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 3 {
		t.Fatalf("%v %+v", err, tools)
	}
	if res, _ := call[service.SearchResult](t, cs, "search", args{"query": "tacite"}); len(res.Results) != 0 {
		t.Error("text searched without content.read")
	}
	for _, tool := range []string{"fetch", "list_versions", "read_version"} {
		if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args{"id": "x", "version": "y"}}); err == nil {
			t.Errorf("%s callable without content.read", tool)
		}
	}
}

func TestPagination(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	seen := map[string]bool{}
	query := args{"query": "avenant", "limit": 7, "filters": args{"extension": "txt"}}
	var first string
	for {
		res, code := call[service.SearchResult](t, cs, "search", query)
		if code != "" {
			t.Fatal(code)
		}
		for _, h := range res.Results {
			if seen[h.ID] {
				t.Errorf("%s returned twice", h.Path)
			}
			seen[h.ID] = true
		}
		if res.NextCursor == nil {
			break
		}
		if query["cursor"] = *res.NextCursor; first == "" {
			first = *res.NextCursor
		}
	}
	if len(seen) != 30 {
		t.Errorf("%d results", len(seen))
	}
	// A cursor is bound to its request, connection and index generation.
	if _, code := call[service.SearchResult](t, cs, "search", args{"query": "autre", "cursor": first}); code != service.CodeCursorExpired {
		t.Error(code)
	}
	other, _ := e.connect(control.Scopes...)
	query["cursor"] = first
	if _, code := call[service.SearchResult](t, other, "search", query); code != service.CodeCursorExpired {
		t.Error(code)
	}
	e.commit("Contrats/new.txt", "avenant")
	e.sync()
	if _, code := call[service.SearchResult](t, cs, "search", query); code != service.CodeCursorExpired {
		t.Error(code)
	}
}

func TestLongDocumentIsReadWithoutLoss(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	res, _ := call[service.SearchResult](t, cs, "search", args{"query": "long.txt"})
	req := args{"id": res.Results[0].ID}
	var b strings.Builder
	for {
		doc, code := call[service.Document](t, cs, "fetch", req)
		if code != "" {
			t.Fatal(code)
		}
		if line := 1 + strings.Count(b.String(), "\n"); doc.Locator.LineStart != line {
			t.Fatalf("line %d, want %d", doc.Locator.LineStart, line)
		}
		b.WriteString(doc.Text)
		if !doc.Truncated {
			break
		}
		req["cursor"] = *doc.NextCursor
	}
	if want := strings.Repeat("\"é\\\t<ligne> longue\n", 3000); b.String() != want {
		t.Errorf("read %d bytes of %d", b.Len(), len(want))
	}
}

func TestRevocationAndPolicyChange(t *testing.T) {
	e := setup(t)
	cs, conn := e.connect(control.Scopes...)
	// Committing a wider manifest grants nothing until it is approved.
	wider := strings.Replace(testManifest, `mcp: "off"`, "mcp: excerpts", 1)
	e.commit(".gitdrive.yaml", wider)
	e.sync()
	if _, ok := roots(t, cs)["/Prive"]; ok {
		t.Error("unapproved manifest applied")
	}
	// Once restricted, nothing is served from the former index.
	if _, err := e.store.Approve(t.Context(), []byte("version: 1\nworkspace: atlas\n")); err != nil {
		t.Fatal(err)
	}
	if _, code := call[service.SearchResult](t, cs, "search", args{"query": "tacite"}); code != service.CodeIndexIncomplete {
		t.Error(code)
	}
	e.sync()
	if res, code := call[service.SearchResult](t, cs, "search", args{"query": "tacite"}); code != "" || len(res.Results) != 0 {
		t.Error("withdrawn document is still visible")
	}
	if err := e.store.Revoke(t.Context(), conn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "describe_workspace", Arguments: args{}}); err == nil {
		t.Error("revoked connection still works")
	}
}

func TestInvalidQueries(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	for _, q := range []string{"", "* - ()", strings.Repeat("a", 501)} {
		if _, code := call[service.SearchResult](t, cs, "search", args{"query": q}); code != service.CodeInvalidArgument {
			t.Errorf("%.10q: %s", q, code)
		}
	}
	for _, q := range []string{`tacite OR title:zebre`, `"non fermé`, `NEAR(a b)`, `l'accord*`, `a" OR "b`} {
		if _, code := call[service.SearchResult](t, cs, "search", args{"query": q}); code != "" {
			t.Errorf("%q: %s", q, code)
		}
	}
}

func TestHTTPProtection(t *testing.T) {
	e := setup(t)
	_, token, err := e.store.CreateConnection(t.Context(), "atlas", "x", control.Scopes, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		token, origin string
		want          int
	}{{"", "", 401}, {"gd_wrong", "", 401}, {token, "https://evil.example", 403}, {token, "https://ok.example", 200}, {token, "", 200}} {
		req, _ := http.NewRequest(http.MethodPost, e.http.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("origin %q: %d %s", c.origin, res.StatusCode, body)
		}
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		if res, err := http.Get(e.http.URL + p); err != nil || res.StatusCode != 200 {
			t.Errorf("%s: %v %v", p, res, err)
		}
	}
}
