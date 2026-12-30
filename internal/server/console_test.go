package server

import (
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/console"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
	"github.com/gvinsot/GitDrive/internal/workspace"
)

// browser is the owner using the console.
type browser struct {
	t    *testing.T
	url  string
	http *http.Client
}

func openConsole(e *env) *browser {
	e.t.Helper()
	h := console.New(console.Config{Store: e.store, Service: e.srv.Service(), Accounts: e.srv.Accounts,
		Spaces: workspace.New(filepath.Dir(e.repo.Dir), e.store),
		OAuthClient: func(string) (cloud.OAuthClient, error) {
			return cloud.OAuthClient{ID: "id", Secret: "s", Tenant: e.tenant}, nil
		},
		Hosts: []string{"console.example"}, Logger: slog.New(slog.DiscardHandler)})
	srv := httptest.NewServer(h)
	e.t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &browser{e.t, srv.URL, &http.Client{Jar: jar}}
}

func (b *browser) send(req *http.Request, want int) string {
	b.t.Helper()
	res, err := b.http.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		b.t.Fatalf("%s %s: %s\n%s", req.Method, req.URL, res.Status, body)
	}
	if !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		b.t.Error("no content security policy")
	}
	return html.UnescapeString(string(body))
}

func (b *browser) get(path string, want int) string {
	b.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, b.url+path, nil)
	return b.send(req, want)
}

func (b *browser) post(path string, want int, pairs ...string) string {
	b.t.Helper()
	form := url.Values{}
	for i := 0; i < len(pairs); i += 2 {
		form.Add(pairs[i], pairs[i+1])
	}
	req, _ := http.NewRequest(http.MethodPost, b.url+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", b.url)
	return b.send(req, want)
}

func (b *browser) login(e *env) {
	b.t.Helper()
	key, err := e.store.NewConsoleKey(b.t.Context())
	if err != nil {
		b.t.Fatal(err)
	}
	if !strings.Contains(b.post("/login", 200, "key", key), "Espaces") {
		b.t.Fatal("not logged in")
	}
}

func contains(t *testing.T, page string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(page, w) {
			t.Errorf("%q is missing from:\n%s", w, page)
		}
	}
}

func lacks(t *testing.T, page string, unwanted ...string) {
	t.Helper()
	for _, w := range unwanted {
		if strings.Contains(page, w) {
			t.Errorf("%q leaked in:\n%s", w, page)
		}
	}
}

func extractOne(t *testing.T, page, pattern string) string {
	t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("%s not found in:\n%s", pattern, page)
	}
	return m[1]
}

func TestConsoleProtection(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	contains(t, b.get("/", 200), "vdrive console key") // No key yet.
	b.post("/login", 403, "key", "")
	b.login(e)

	// Another browser has no access, for any page or action.
	other := openConsole(e)
	for _, p := range []string{"/", "/spaces/atlas", "/spaces/atlas/explore", "/spaces/atlas/new-drive?provider=google_drive"} {
		lacks(t, other.get(p, 200), "atlas")
	}
	other.post("/spaces/atlas/connections", 200, "name", "x", "days", "1", "scope", control.ScopeCatalog)
	if conns, _ := e.store.Connections(t.Context()); len(conns) != 0 {
		t.Error("connection created without session")
	}
	other.post("/login", 403, "key", "gdc_faux")

	for name, change := range map[string]func(*http.Request){
		"cross-site":  func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"other port":  func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:1") },
		"rebinding":   func(r *http.Request) { r.Host = "attacker.example" },
		"null origin": func(r *http.Request) { r.Header.Set("Origin", "null") },
	} {
		req, _ := http.NewRequest(http.MethodPost, b.url+"/spaces", strings.NewReader("name=pirate"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		change(req)
		b.send(req, 403)
		if _, err := e.store.Policy(t.Context(), "pirate"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, b.url+"/login", nil)
	req.Host = "console.example"
	b.send(req, 200)

	b.get("/spaces/absent", 404)
	b.get("/spaces/absent/explore", 404)
	b.post("/spaces", 400, "name", "../x")
	// A new key closes the sessions.
	if _, err := e.store.NewConsoleKey(t.Context()); err != nil {
		t.Fatal(err)
	}
	contains(t, b.get("/", 200), "Clé d'accès")
	b.login(e)
	b.post("/logout", 200)
	contains(t, b.get("/", 200), "Clé d'accès")
}

func TestConsoleSpace(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	page := b.get("/spaces/atlas/sharing", 200)
	contains(t, page, "/Contrats", "sauf /RH/**", "/Prive", "Invisible", "non indexé")

	// A change is shown, and has no effect before its approval.
	page = b.post("/spaces/atlas/root", 200, "path", "/Prive", "index", "fulltext", "mcp", "excerpts", "exclude", "/x/**\n\n*.zip")
	contains(t, page, "Changements à approuver", "textes lisibles · sauf /x/**, *.zip")
	hash := extractOne(t, page, `name="hash" value="(\w+)"`)
	e.sync()
	lacks(t, b.get("/spaces/atlas/explore?q=privée", 200), "journal.md")
	b.post("/spaces/atlas/root/remove", 200, "path", "/Noms")
	contains(t, b.post("/spaces/atlas/approve", 400, "hash", hash), "a changé")
	b.post("/spaces/atlas/approve", 400)
	hash = extractOne(t, b.get("/spaces/atlas/sharing", 200), `name="hash" value="(\w+)"`)
	b.post("/spaces/atlas/approve", 200, "hash", hash)
	contains(t, b.get("/spaces/atlas/sharing", 200), "indexation en cours")
	e.sync()
	contains(t, b.get("/spaces/atlas/explore?q=privée", 200), "journal.md")
	b.post("/spaces/atlas/root", 400, "path", "/Prive", "index", "metadata", "mcp", "excerpts")

	// The tree starts from the name of the workspace.
	contains(t, b.post("/spaces", 200, "name", "neuf"), "Documents", "ouvert en entier", "<span>neuf</span></a>")
	b.post("/spaces/neuf/mounts", 200, "path", "/Notes", "index", "fulltext", "mcp", "off")
	contains(t, b.get("/", 200), "Partage à approuver")
}

func TestConsoleSimulation(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	create := func(scope string) string {
		page := b.post("/spaces/atlas/connections", 200, "name", "claude", "days", "30", "scope", scope)
		token := extractOne(t, page, `(gd_[\w-]+)`)
		c, err := e.store.Authenticate(t.Context(), token)
		if err != nil || !c.Has(scope) || len(c.Scopes) != 1 || time.Until(c.Expires) > 30*24*time.Hour {
			t.Fatalf("%v %+v", err, c)
		}
		return c.ID
	}
	names, content := create(control.ScopeCatalog), create(control.ScopeContent)
	b.post("/spaces/atlas/connections", 400, "name", "x", "days", "0", "scope", control.ScopeCatalog)
	b.post("/spaces/atlas/connections", 400, "name", "x", "days", "9")

	all := b.get("/spaces/atlas/explore?q=reconduction", 200)
	contains(t, all, "atlas.md", "tacite reconduction", "reconduction.md")
	lacks(t, all, "secrète", "mot de passe", "privée")
	page := b.get("/spaces/atlas/explore?q=reconduction&as="+names, 200)
	contains(t, page, "reconduction.md")
	lacks(t, page, "tacite")
	contains(t, b.get("/spaces/atlas/explore?q=reconduction&as="+content, 200), "ni liste, ni recherche")

	id := extractOne(t, all, `read\?as=&id=(doc_\w+)`)
	contains(t, b.get("/spaces/atlas/read?id="+id, 200), "renouvelé par tacite")
	lacks(t, b.get("/spaces/atlas/read?id="+id+"&as="+names, 200), "renouvelé")

	// Folders are paginated by following links.
	folder := extractOne(t, b.get("/spaces/atlas/explore", 200), `folder=(fld_\w+)">/Contrats<`)
	lot := extractOne(t, b.get("/spaces/atlas/explore?folder="+folder, 200), `folder=(fld_\w+)">lot/`)
	contains(t, b.get("/spaces/atlas/explore?folder="+lot, 200), "f00.txt", "f29.txt")
	long := b.get("/spaces/atlas/explore?folder="+folder, 200)
	address := "/spaces/atlas/read?id=" + extractOne(t, long, `id=(doc_\w+)">long.txt`)
	first := b.get(address, 200)
	res, err := b.http.Get(b.url + address)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	contains(t, string(raw), "&lt;ligne&gt;") // Markup of documents is escaped.
	lacks(t, string(raw), "<ligne>")
	contains(t, b.get(extractOne(t, first, `href="([^"]+cursor=[^"]+)"`), 200), "longue")

	b.post("/spaces/atlas/connections/"+names, 200)
	b.get("/spaces/atlas/explore?as="+names, 404)
	if _, err := e.store.Connection(t.Context(), "atlas", names); err == nil {
		t.Error("still active")
	}
	b.post("/spaces", 200, "name", "autre")
	b.post("/spaces/autre/connections/"+content, 404)
	b.get("/spaces/autre/explore?as="+content, 404)
}

func TestConsoleAccounts(t *testing.T) {
	for _, provider := range []string{manifest.ProviderGoogleDrive, manifest.ProviderOneDrive} {
		t.Run(provider, func(t *testing.T) {
			f := newFakeCloud(t)
			f.nodes["root"] = &node{id: "root", name: "Racine", folder: true}
			f.nodes["top"].parent = "root"
			e := setup(t)
			b := openConsole(e)
			b.login(e)
			b.post("/accounts/finish", 400, "address", "x")
			b.get("/accounts/connect?provider=dropbox", 400)
			b.get("/accounts/connect?provider="+provider+"&alias=Mauvais+alias", 400)
			page := b.get("/accounts/connect?provider="+provider+"&space=atlas&in=/", 200)
			contains(t, page, "<dialog open", "<main inert", `href="/spaces/atlas/files/Contrats#here"`, "ailleurs.md") // The folder stays behind.
			u, _ := url.Parse(extractOne(t, page, `(https://login[^"]+)`))
			back := u.Query().Get("redirect_uri") + "?code=code&state="
			contains(t, b.post("/accounts/finish", 400, "address", back+"faux"), "ne correspond pas", "/accounts/finish", "<main inert")
			page = b.post("/accounts/finish", 200, "address", back+u.Query().Get("state"))
			contains(t, page, "Compte connecté", "<main inert", "Mon Drive", "Ajouter tout le drive")
			b.post("/accounts/finish", 400, "address", back+u.Query().Get("state"))
			alias := strings.ReplaceAll(provider, "_", "-")
			contains(t, page, `name="account" value="`+alias+`"`)

			at := "/spaces/atlas/new-drive?account=" + alias
			contains(t, b.get(at+"&folder=f", 200), "RH", "note.txt", "Ajouter ce dossier", "Dossier parent", `value="excerpts" selected`)
			contains(t, b.get(at+"&folder=absent", 404), "Réessayer", "<main inert")
			b.get(at+"&folder=bail", 400)
			b.get("/spaces/atlas/new-drive?account=absent", 404)
			b.get("/spaces/atlas/new-drive?provider=dropbox", 400)
			f.takeReads()
			options := strings.Replace(at, "?", "/options?", 1) + "&folder=f"
			page = b.get(options+"&exclude=/RH/**", 200)
			contains(t, page, `name="name" value="Contrats"`, "2025/bail.md", "4 fichiers inclus, 2 éléments exclus", `value="excerpts" selected`)
			lacks(t, page, "paie")
			for _, id := range f.takeReads() {
				if id != "f" && id != "sub" {
					t.Errorf("%s was read by the preview", id)
				}
			}
			contains(t, b.get(options+"&name=../y", 200), "ne peut contenir")
			contains(t, b.get(options+"&exclude=[", 200), `role="alert"`)

			b.post("/spaces/atlas/root/remove", 200, "path", "/Cloud")
			add := func(want int, pairs ...string) string {
				return b.post("/spaces/atlas/new-drive", want, append([]string{"in", "", "account", alias}, pairs...)...)
			}
			b.post("/spaces/atlas/new-drive", 400, "in", "", "account", alias) // Never the whole drive by mistake.
			// A name that is taken is asked again, without losing the choices.
			contains(t, add(400, "folder", "f", "mcp", "metadata"), "porte déjà ce nom", `name="name" value="Contrats"`, `value="metadata" selected`)
			contains(t, add(400, "folder", "f", "name", "a/b"), "ni « \\ ».</span>")
			contains(t, b.post("/spaces/atlas/new-drive", 400, "in", "/Contrats", "account", alias, "folder", "sub"), "déjà partagé")
			page = add(200, "folder", "f", "name", "Drive", "mcp", "excerpts", "exclude", "/RH/**")
			// The owner browses the drive at once, never above the mounted folder.
			contains(t, page, "Relire et approuver", "2025", "note.txt", "Exclu du partage")
			lacks(t, page, "Lecture seule", "lecture seule")
			contains(t, b.get("/spaces/atlas/files/Drive?item=sub", 200), "bail.md", ">2025</a>")
			contains(t, b.get("/spaces/atlas/files/Drive?item=bail", 200), "<h1>Bail</h1>", "Tacite reconduction")
			b.get("/spaces/atlas/files/Drive?item=journal", 404)
			b.get("/spaces/atlas/files/Drive?item=top", 404)
			b.get("/spaces/atlas/files/Drive/2025", 404)
			b.post("/spaces/atlas/new-file", 400, "in", "/Drive", "name", "x")
			page = b.get("/spaces/atlas/sharing", 200)
			b.post("/spaces/atlas/approve", 200, "hash", extractOne(t, page, `name="hash" value="(\w+)"`))
			e.steps()
			contains(t, b.get("/spaces/atlas/sharing", 200), "4 documents, 0 en attente, 1 sans texte")
			contains(t, b.get("/spaces/atlas/explore?q=tacite", 200), "/Drive/2025/bail.md")
			cs, _ := e.connect(control.Scopes...)
			res, code := call[service.SearchResult](t, cs, "search", args{"query": "annuelle"})
			if code != "" || len(res.Results) != 1 {
				t.Errorf("%s %+v", code, res)
			}

			f.do(func() { f.revoked = true })
			contains(t, b.get(at, 502), "a expiré", "Reconnecter", "alias="+alias)
			contains(t, b.get("/spaces/atlas/files/Drive", 200), "a expiré", "Reconnecter", "open=%2FDrive")
			contains(t, b.post("/accounts/"+alias+"/remove", 200), "Compte retiré")
			b.get(at, 404)

			// The next account does not inherit the folders of the removed one.
			f.do(func() { f.revoked = false })
			u, _ = url.Parse(extractOne(t, b.get("/accounts/connect?provider="+provider, 200), `(https://login[^"]+)`))
			contains(t, b.post("/accounts/finish", 200, "address", back+u.Query().Get("state")), "Compte connecté", alias+"-2")

			// A mounted folder tells which account it misses, and comes back.
			page = b.get("/spaces/atlas/files/Drive", 200)
			contains(t, page, "n'est pas connecté", "<main inert")
			page = b.get(strings.ReplaceAll(extractOne(t, page, `href="(/accounts/connect[^"]+)" autofocus`), "&amp;", "&"), 200)
			u, _ = url.Parse(extractOne(t, page, `(https://login[^"]+)`))
			contains(t, b.post("/accounts/finish", 200, "address", back+u.Query().Get("state")), "Compte reconnecté", "2025", "note.txt")
		})
	}
}
