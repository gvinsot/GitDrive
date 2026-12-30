package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

// history sums up what the owner can read, the oldest first.
func (e *env) history(folder string) (out []string) {
	e.t.Helper()
	events, more, err := e.store.Events(e.t.Context(), "atlas", folder, control.EventPosition{}, 1000)
	if err != nil || more {
		e.t.Fatal(more, err)
	}
	for _, ev := range slices.Backward(events) {
		s := ev.Action
		if ev.Path != "" {
			s += " " + ev.Path
		}
		if ev.Target != "" {
			s += " > " + ev.Target
		}
		if ev.Count > 1 {
			s += fmt.Sprintf(" ×%d", ev.Count)
		}
		if ev.Result != "" {
			s += " ! " + ev.Result
		}
		out = append(out, s)
	}
	return out
}

// forget empties the history, to test what follows.
func (e *env) forget() {
	e.t.Helper()
	db, err := control.OpenSQLite(filepath.Join(e.srv.cfg.DBDir, "control.db"))
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM events`); err != nil {
		e.t.Fatal(err)
	}
}

func sameHistory(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("history:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// What an assistant does is told by path, whatever the storage and the outcome.
func TestHistoryOfAssistants(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, conn := e.connect(control.Scopes...)
		sameHistory(t, e.history(""), "connect")
		r := roots(t, cs)[root].ID
		e.forget()
		in := func(p string) string { return manifest.Join(root, p) }
		do := func(want, tool string, a args) service.WriteResult {
			t.Helper()
			out, code := call[service.WriteResult](t, cs, tool, a)
			if code != want {
				t.Fatalf("%s: %q, want %q", tool, code, want)
			}
			return out
		}
		dir := do("", "create_folder", args{"folder_id": r, "name": "Été"})
		file := do("", "create_file", args{"folder_id": dir.ID, "name": "plan.md", "content": "texte confidentiel"})
		for range 3 {
			do("", "fetch", args{"id": file.ID})
		}
		do("", "list_files", args{"folder_id": dir.ID})
		do("", "list_versions", args{"id": file.ID})
		do("", "search", args{"query": "confidentiel"})
		do("", "search", args{"query": "secret", "folder_ids": []string{dir.ID}})
		do(service.CodeVersionConflict, "update_file", args{"id": file.ID, "version": "old", "content": "x"})
		file = do("", "update_file", args{"id": file.ID, "version": file.Version, "content": "autre"})
		do("", "update_file", args{"id": file.ID, "version": file.Version, "content": "encore"})
		do(service.CodeInvalidArgument, "create_file", args{"folder_id": dir.ID, "name": "a/b.md", "content": ""})
		do(service.CodeNotFound, "fetch", args{"id": "doc_absent"})
		other := do("", "create_folder", args{"folder_id": r, "name": "Autre"})
		do("", "move_items", args{"folder_id": other.ID, "items": []args{{"id": dir.ID}}})
		do("", "delete_folder", args{"folder_id": other.ID, "recursive": true})

		inside := []string{"create_folder " + in("Été"), "create_file " + in("Été/plan.md"), "fetch " + in("Été/plan.md") + " ×3", "list_files " + in("Été"),
			"list_versions " + in("Été/plan.md"), "search " + in("Été"), "update_file " + in("Été/plan.md") + " ! VERSION_CONFLICT",
			"update_file " + in("Été/plan.md"), "update_file " + in("Été/plan.md"), "create_file " + in("Été") + " ! INVALID_ARGUMENT",
			"move_items " + in("Été") + " > " + in("Autre")}
		sameHistory(t, e.history(in("Été")), inside...)
		sameHistory(t, e.history(in("Été/plan.md")), inside[1], inside[2], inside[4], inside[6], inside[7], inside[8])
		sameHistory(t, e.history(in("Autre")), "create_folder "+in("Autre"), inside[10], "delete_folder "+in("Autre"))
		all := slices.Insert(slices.Clone(inside), 5, "search /")
		all = slices.Insert(all, 11, "fetch ! NOT_FOUND", "create_folder "+in("Autre"))
		sameHistory(t, e.history(""), append(all, "delete_folder "+in("Autre"))...)

		events, _, _ := e.store.Events(t.Context(), "atlas", "", control.EventPosition{}, 100)
		for _, ev := range events {
			if ev.Connection != conn.ID || ev.Client != "test" || ev.Person != "" || time.Since(ev.At) > time.Minute {
				t.Errorf("%+v", ev)
			}
		}
	})
}

// The history holds neither a text, a query, a term nor a token.
func TestHistoryHoldsNoContent(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	r := roots(t, cs)["/Contrats"].ID
	call[service.SearchResult](t, cs, "search", args{"query": "tacite zebre"})
	call[service.StartResult](t, cs, "start_job", args{"selection": args{"folder_ids": []string{r}}, "operation": args{"type": "find_terms", "terms": []string{"girafe"}}, "dry_run": true})
	doc := moveEntry(t, cs, r, "atlas.md")
	call[service.Document](t, cs, "fetch", args{"id": doc.ID, "locator": args{"section": "Contrat > Prix"}})
	b := openConsole(e)
	b.login(e)
	b.post("/login", 403, "key", "gdc_hippopotame")
	page := b.post("/spaces/atlas/connections", 200, "name", "Claude", "days", "1", "scope", control.ScopeCatalog)
	db, err := control.OpenSQLite(filepath.Join(e.srv.cfg.DBDir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT * FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all strings.Builder
	for rows.Next() {
		v := make([]any, 12)
		p := make([]any, len(v))
		for i := range v {
			p[i] = &v[i]
		}
		if err := rows.Scan(p...); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&all, v...)
	}
	contains(t, all.String(), "/Contrats/atlas.md", "simulation", "create_connection")
	lacks(t, all.String(), "tacite", "zebre", "girafe", "hippopotame", "Prix", "euros", extractOne(t, page, `(gd_\S+?)</pre>`))
}

func TestHistoryOfMoves(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.approve(writableManifest(provider) + strings.Split(gitWritable, "mounts:\n")[1])
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		all := roots(t, cs)
		git, drive := all["/Contrats"].ID, all["/Cloud"].ID
		sub, doc, scan := moveEntry(t, cs, drive, "2025"), moveEntry(t, cs, git, "atlas.md"), moveEntry(t, cs, drive, "scan.png")
		e.forget()
		move(t, cs, "", sub.ID, doc, scan)
		sameHistory(t, e.history("/Cloud/2025"), "move_items /Contrats/atlas.md > /Cloud/2025", "move_items /Cloud/scan.png > /Cloud/2025")
		sameHistory(t, e.history("/Contrats"), "move_items /Contrats/atlas.md > /Cloud/2025")

		// Nothing was moved, or not entirely.
		e.forget()
		move(t, cs, service.CodeInvalidArgument, sub.ID, sub)
		scan = moveEntry(t, cs, sub.ID, "scan.png")
		f.do(func() { f.refuse = 403 })
		call[service.MoveResult](t, cs, "move_items", service.MoveRequest{FolderID: git, Items: []service.MoveItem{scan}})
		f.do(func() { f.lost = true })
		move(t, cs, service.CodeUnconfirmed, drive, moveEntry(t, cs, sub.ID, "bail.md"))
		sameHistory(t, slices.DeleteFunc(e.history(""), func(s string) bool { return strings.HasPrefix(s, "list_files") }),
			"move_items /Cloud/2025 > /Cloud/2025 ! INVALID_ARGUMENT", "move_items /Cloud/2025/scan.png > /Contrats ! copied",
			"move_items /Cloud/2025/bail.md > /Cloud ! WRITE_UNCONFIRMED")
	})
}

// activityAddress is where the left column of a page leads to the history.
func activityAddress(t *testing.T, page string) string {
	t.Helper()
	left, _ := explorerColumns(t, page)
	return extractOne(t, left, `<span>Comptes</span></a>\s*<a href="([^"]+)"[^>]*><svg class="i i-history".*</svg><span>Historique</span>`)
}

func TestHistoryPage(t *testing.T) {
	e := setup(t)
	e.commit(manifest.FileName, "version: 1\nworkspace: atlas\nshare: {mcp: excerpts, write: true}\n")
	b := openConsole(e)
	b.login(e)
	b.approve()
	e.sync()
	b.post("/spaces/atlas/new-folder", 200, "in", "", "name", "Projets", "kind", "local")
	page := b.post("/spaces/atlas/new-file", 200, "in", "/Projets", "name", "plan", "type", "md")
	b.post("/spaces/atlas/save", 200, "path", "/Projets/plan.md", "blob", extractOne(t, page, `name="blob" value="(\w+)"`), "text", "a")
	b.post("/spaces/atlas/new-file", 400, "in", "/Projets", "name", "a/b", "type", "md") // Refused: nothing was done.
	b.post("/spaces/atlas/new-file", 200, "in", "/Noms", "name", "ailleurs", "type", "txt")
	b.post("/spaces/atlas/delete", 200, "path", "/Projets/plan.md")
	cs, _ := e.connect(control.Scopes...)
	call[service.ListResult](t, cs, "list_files", args{"folder_id": roots(t, cs)["/"].ID})

	sameHistory(t, e.history(""), "connect", "approve /", "create_folder /Projets", "create_file /Projets/plan.md", "update_file /Projets/plan.md",
		"create_file /Noms/ailleurs.txt", "delete_file /Projets/plan.md", "connect", "describe_workspace", "list_files /")

	// From the root there is no folder to filter on.
	address := activityAddress(t, b.get("/spaces/atlas", 200))
	left, right := explorerColumns(t, b.get(address, 200))
	contains(t, left, `href="`+address+`" aria-current="page"`, `href="/spaces/atlas/files/Projets#here"`)
	contains(t, right, "<h1>Historique</h1>", "Propriétaire <small>clé d'accès</small>", "Connexion", "test <small>assistant</small>", "Approbation du partage",
		`<a href="/spaces/atlas">Tout l'espace</a>`, `<a href="/spaces/atlas/files/Noms/ailleurs.txt">/Noms/ailleurs.txt</a>`, "Suppression d'un fichier", "Conservé 30 jours", "l'ouvrir à gauche")
	lacks(t, right, "Seulement «", "Plus ancien", `href="/spaces/atlas/files/Projets/plan.md"`) // It is deleted.

	// From a folder, or one of its files, a button only keeps what concerns it.
	for _, from := range []string{"/spaces/atlas/files/Noms", "/spaces/atlas/files/Noms/ailleurs.txt"} {
		address = activityAddress(t, b.get(from, 200))
		page = b.get(address, 200)
		_, right = explorerColumns(t, page)
		contains(t, right, "Seulement « Noms »", "/Projets/plan.md")
		left, right = explorerColumns(t, b.get(extractOne(t, right, `href="(/spaces/atlas/activity[^"]*)">[^«]*Seulement « Noms »`), 200))
		contains(t, right, "Actions sur <strong>/Noms</strong>", "/Noms/ailleurs.txt", "Voir tout l'espace")
		lacks(t, right, "/Projets", "Connexion", "Approbation")
		contains(t, left, `href="/spaces/atlas/files/Noms#here"`)
		_, right = explorerColumns(t, b.get(extractOne(t, right, `href="(/spaces/atlas/activity[^"]*)">[^«]*Voir tout l'espace`), 200))
		contains(t, right, "Seulement « Noms »", "/Projets/plan.md")
	}

	// A deleted folder still has a history. A forged address leads nowhere else.
	b.post("/spaces/atlas/delete", 200, "path", "/Projets", "folder", "1")
	contains(t, b.get("/spaces/atlas/activity?in=/Projets&only=1", 200), "Suppression d'un dossier", "Suppression d'un fichier")
	contains(t, b.get("/spaces/atlas/activity?in=/Contrats&only=1", 200), "Aucune action enregistrée sur ce dossier")
	for _, in := range []string{"/../..", "//", "/.git/x", "%00"} {
		contains(t, b.get("/spaces/atlas/activity?only=1&in="+in, 200), "dans tout l'espace")
	}
	b.get("/spaces/atlas/activity?before=x", 400)
	b.get("/spaces/absent/activity", 404)
	lacks(t, openConsole(e).get("/spaces/atlas/activity", 200), "Projets")

	// Another workspace only shares what concerns all of them.
	b.post("/spaces", 200, "name", "beta")
	page = b.get("/spaces/beta/activity", 200)
	contains(t, page, "Création de l'espace", "Connexion", "Propriétaire")
	lacks(t, page, "/Noms", "test <small>")
	lacks(t, b.get("/spaces/atlas/activity", 200), "Création de l'espace")
}

// The page names every tool, also those that are added later.
func TestHistoryNamesTools(t *testing.T) {
	e := setup(t)
	cs, conn := e.connect(control.Scopes...)
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) < 15 {
		t.Fatal(tools, err)
	}
	for _, tool := range tools.Tools {
		if err := e.store.Record(t.Context(), control.Event{Workspace: "atlas", Connection: conn.ID, Action: tool.Name}); err != nil {
			t.Fatal(err)
		}
	}
	b := openConsole(e)
	b.login(e)
	page := b.get("/spaces/atlas/activity", 200)
	for _, tool := range tools.Tools {
		lacks(t, page, "<td>"+tool.Name)
	}
}

func TestHistoryPages(t *testing.T) {
	e := setup(t)
	events := make([]control.Event, 230)
	for i := range events {
		events[i] = control.Event{Workspace: "atlas", Connection: "conn_x", Action: "fetch", Path: fmt.Sprintf("/Noms/%03d.md", i)}
	}
	if err := e.store.Record(t.Context(), events...); err != nil {
		t.Fatal(err)
	}
	b := openConsole(e)
	b.login(e)
	seen, address := []string{}, "/spaces/atlas/activity?in=/Noms&only=1"
	for range 3 {
		page := b.get(address, 200)
		for part := range strings.SplitSeq(page, "/Noms/") {
			if len(part) > 6 && part[3:6] == ".md" {
				seen = append(seen, part[:3])
			}
		}
		if !strings.Contains(page, "Plus ancien") {
			break
		}
		address = extractOne(t, page, `href="([^"]+)">Plus ancien`)
	}
	if len(seen) != 230 || seen[0] != "229" || seen[229] != "000" || len(slices.Compact(seen)) != 230 {
		t.Errorf("%d events shown", len(seen))
	}
}

func TestHistoryOfDrives(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.commit(manifest.FileName, cloudManifest(provider, "'/RH/**'"))
		f.set("sub", func(n *node) { n.name = "Été/2025" }) // A name that is not a path.
		e.steps()
		b := openConsole(e)
		b.login(e)
		e.forget()
		const at = "/spaces/atlas/files/Cloud"
		b.post("/spaces/atlas/new-folder", 200, "in", "/Cloud", "item", "sub", "name", "Notes", "kind", "local")
		page := b.post("/spaces/atlas/new-file", 200, "in", "/Cloud", "item", lastID(f, "Notes"), "name", "plan", "type", "md")
		id := extractOne(t, page, `name="item" value="(\w+)"`)
		b.post("/spaces/atlas/save", 200, "path", "/Cloud", "item", id, "name", "plan.md", "blob", extractOne(t, page, `name="blob" value="(\w+)"`), "text", "a")
		b.post("/spaces/atlas/delete", 200, "path", "/Cloud", "item", id, "blob", extractOne(t, b.get(at+"?item="+id, 200), `name="blob" value="(\w+)"`))
		b.post("/spaces/atlas/delete", 404, "path", "/Cloud", "item", "journal", "blob", "x")
		f.do(func() { f.lost = true })
		b.post("/spaces/atlas/new-folder", 400, "in", "/Cloud", "item", "sub", "name", "Perdu", "kind", "local")
		b.post("/spaces/atlas/root/rename", 200, "path", "/Cloud", "name", "Drive")
		inside := []string{"create_folder /Cloud/Été_2025/Notes", "create_file /Cloud/Été_2025/Notes/plan.md", "update_file /Cloud/Été_2025/Notes/plan.md", "delete_file /Cloud/Été_2025/Notes/plan.md"}
		sameHistory(t, e.history(""), append(slices.Clone(inside), "create_folder /Cloud ! WRITE_UNCONFIRMED", "rename_mount /Cloud > /Drive")...)
		b.post("/spaces/atlas/root/rename", 200, "path", "/Drive", "name", "Cloud")

		// The paths are those of the assistants, so that both are found together.
		cs, _ := e.connect(control.Scopes...)
		call[service.Document](t, cs, "fetch", args{"id": moveEntry(t, cs, moveFolderID(t, cs, roots(t, cs)["/Cloud"].ID, "Été_2025"), "bail.md").ID})

		address := activityAddress(t, b.get(at+"?item=sub", 200))
		left, right := explorerColumns(t, b.get(address, 200))
		contains(t, left, `href="`+at+`?item=sub#here"`, `href="`+address+`" aria-current="page"`)
		contains(t, right, "Non confirmé, à vérifier", `<a href="`+at+`">/Cloud</a>`)
		filtered := extractOne(t, right, `href="(/spaces/atlas/activity[^"]*)">[^«]*Seulement « Été_2025 »`)
		left, right = explorerColumns(t, b.get(filtered, 200))
		contains(t, left, `href="`+at+`?item=sub#here"`)
		contains(t, right, "/Cloud/Été_2025/Notes/plan.md", "/Cloud/Été_2025/bail.md", "Lecture d'un fichier")
		lacks(t, right, "Non confirmé", "Changement de nom")
		// A drive that does not answer does not hide the history.
		f.do(func() { f.revoked = true })
		_, right = explorerColumns(t, b.get(filtered, 200))
		contains(t, right, "Actions sur <strong>/Cloud</strong>", "/Cloud/Été_2025/Notes/plan.md")
		f.do(func() { f.revoked = false })
	})
}

// moveFolderID finds a folder by the name that assistants see.
func moveFolderID(t *testing.T, cs *mcp.ClientSession, parent, name string) string {
	t.Helper()
	return moveEntry(t, cs, parent, name).ID
}

// Connections are told too, accepted or not, without filling the history.
func TestHistoryOfConnections(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	for range 20 {
		b.post("/login", 403, "key", "faux")
	}
	b.post("/spaces/atlas/connections", 200, "name", "Claude", "days", "1", "scope", control.ScopeCatalog)
	conns, err := e.store.Connections(t.Context())
	if err != nil || len(conns) != 1 {
		t.Fatal(conns, err)
	}
	b.post("/spaces/atlas/connections/"+conns[0].ID, 200)
	b.post("/spaces/atlas/connections/"+conns[0].ID, 404)
	sameHistory(t, e.history(""), "connect", "connect ×20 ! refused", "create_connection", "revoke_connection")

	// A closed connection still used by an assistant explains why it fails.
	e.forget()
	_, token, err := e.store.CreateConnection(t.Context(), "atlas", "Ancien <b>", []string{control.ScopeCatalog}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	post := func(token, body string) int {
		req, _ := http.NewRequest(http.MethodPost, e.http.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	params, _ := json.Marshal(args{"protocolVersion": "2025-06-18", "capabilities": args{}, "clientInfo": args{"name": "<script>\u202eAgent", "version": "1.2"}})
	hello := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` + string(params) + `}`
	if code := post(token, hello); code != 200 {
		t.Fatal(code)
	}
	conns, _ = e.store.Connections(t.Context())
	for _, c := range conns {
		_ = e.store.Revoke(t.Context(), c.ID)
	}
	for _, token := range []string{token, token, "gd_inconnu"} {
		if code := post(token, hello); code != 401 {
			t.Fatal(code)
		}
	}
	sameHistory(t, e.history(""), "connect", "connect ×2 ! refused")
	req, _ := http.NewRequest(http.MethodGet, b.url+"/spaces/atlas/activity", nil)
	res, err := b.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var raw strings.Builder
	if err := res.Write(&raw); err != nil {
		t.Fatal(err)
	}
	contains(t, raw.String(), "Ancien &lt;b&gt;", "<small>&lt;script&gt;Agent 1.2</small>", "Échec : accès refusé")
	lacks(t, raw.String(), "\u202e", "<script>")
}

func TestHistoryOfSignIn(t *testing.T) {
	f := newFakeCloud(t)
	e := setup(t)
	b := openPublic(e, "s", "moi@example.org")
	signIn := func(email string, want int) {
		t.Helper()
		q := b.leave("/login/google").Query()
		f.do(func() {
			f.idToken = idToken(args{"aud": "id", "nonce": q.Get("nonce"), "email": email, "email_verified": true,
				"iss": "https://accounts.google.com", "exp": time.Now().Add(time.Hour).Unix()})
		})
		b.get("/oauth/callback?code=code&state="+url.QueryEscape(q.Get("state")), want)
	}
	signIn("autre@example.org", 403)
	signIn("moi@example.org", 200)
	b.post("/spaces/atlas/new-folder", 200, "in", "", "name", "Projets", "kind", "local")
	page := b.get("/spaces/atlas/activity", 200)
	contains(t, page, "autre@example.org <small>console</small>", "Échec : accès refusé", "moi@example.org <small>propriétaire</small>", "Création d'un dossier")

	// The accounts serve all workspaces, whichever they are managed from.
	f.nodes["root"] = &node{id: "root", name: "Racine", folder: true}
	state := b.leave("/accounts/connect?provider=" + manifest.ProviderGoogleDrive).Query().Get("state")
	contains(t, b.get("/oauth/callback?code=code&state="+state, 200), "Compte connecté")
	b.post("/accounts/google-drive/remove", 200)
	page = b.get("/spaces/atlas/activity", 200)
	contains(t, page, "Connexion d'un compte <small>Google Drive · ", "Retrait d'un compte <small>Google Drive · ")
	lacks(t, b.get("/spaces/atlas/activity?in=/Projets&only=1", 200), "Google Drive ·")
}

// The history outlives a restart, and an existing database gets it.
func TestHistoryIsAddedToOldDatabase(t *testing.T) {
	file := filepath.Join(t.TempDir(), "control.db")
	db, err := control.OpenSQLite(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE workspaces (name TEXT PRIMARY KEY, manifest BLOB NOT NULL, approved_at TEXT NOT NULL) STRICT;
INSERT INTO workspaces VALUES ('atlas', x'78', '')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	for want := range 2 {
		store, err := control.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		names, _ := store.Workspaces(t.Context())
		events, _, err := store.Events(t.Context(), "atlas", "", control.EventPosition{}, 10)
		if err != nil || len(names) != 1 || len(events) != want {
			t.Errorf("%v %d events, %v", names, len(events), err)
		}
		if err := store.Record(t.Context(), control.Event{Workspace: "atlas", Action: "fetch"}); err != nil {
			t.Fatal(err)
		}
		_ = store.Close()
	}
	if info, err := os.Stat(file); err != nil || info.Size() == 0 {
		t.Error(info, err)
	}
}
