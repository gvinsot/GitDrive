package server

import (
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

// explorerColumns keeps assertions about a folder link independent of the
// breadcrumbs, file listing and dialogs in the main panel.
func explorerColumns(t *testing.T, page string) (string, string) {
	t.Helper()
	return extractOne(t, page, `(?s)<nav popover id="nav"[^>]*>(.*?)</nav>`),
		extractOne(t, page, `(?s)<main>(.*?)</main>`)
}

func TestExplorerFolderTree(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	const at = "/spaces/atlas/files/"
	left, right := explorerColumns(t, b.get(at+"Contrats", 200))
	contains(t, left, `href="`+at+`Contrats#here" aria-current="page"`, at+"Contrats/RH", "Exclu du partage")
	lacks(t, left, "atlas.md", "Supprimer", "Retirer")
	contains(t, right, "atlas.md")
	lacks(t, right, "Contrats/RH", "Supprimer RH", "Contrats/sub", "Contrats/lot")
	contains(t, b.get("/spaces/atlas", 200), "<title>atlas · VDrive</title>")
	contains(t, b.get(at+"Contrats/RH", 200), "<title>RH · VDrive</title>")

	b.post("/spaces/atlas/new-folder", 200, "in", "", "kind", "git_repository", "name", "Code")
	b.post("/spaces/atlas/new-folder", 200, "in", "/Code", "kind", "local", "name", "Notes")
	b.post("/spaces/atlas/new-folder", 200, "in", "/Code/Notes", "kind", "local", "name", "Suite")
	left, right = explorerColumns(t, b.get(at+"Code/Notes", 200))
	contains(t, left, "i-git_repository", `href="`+at+`Code/Notes#here" aria-current="page"`, at+"Code/Notes/Suite")
	contains(t, right, "Aucun fichier à ce niveau")
	lacks(t, right, "Suite", "Ce dossier est vide")
}

// On a small screen the menu is above the page: opening one of its folders must
// leave it open on that folder, which #here designates in the next page.
func TestExplorerMenuStaysOpen(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	const veil = `<a class="veil" href="#" aria-label="Fermer le menu"></a>`
	for at, open := range map[string]string{
		"/spaces/atlas":                   `<div class="tree" id="here"><a href="/spaces/atlas#here" aria-current="page"`,
		"/spaces/atlas/files/Contrats":    `<div class="branch" id="here"><a href="/spaces/atlas/files/Contrats#here" aria-current="page"`,
		"/spaces/atlas/files/Contrats/RH": `<div class="branch" id="here"><a href="/spaces/atlas/files/Contrats/RH#here" aria-current="page"`,
	} {
		page := b.get(at, 200)
		left, _ := explorerColumns(t, page)
		contains(t, left, open)
		contains(t, page, veil)
		if n := strings.Count(page, `id="here"`); n != 1 {
			t.Errorf("%s: %d open folders, want 1", at, n)
		}
	}
	// Any other entry shows its page, so the menu closes.
	page := b.get("/spaces/atlas/connections", 200)
	contains(t, page, `href="/spaces/atlas/connections" aria-current="page"`)
	lacks(t, page, `id="here"`, `/connections#here"`)

	css := b.get("/style.css", 200)
	contains(t, css, ".side:has(#here:target) { display: block;", ".side:has(#here:target) + .veil { display: block;")
}

func TestExplorerDriveTree(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.commit(manifest.FileName, cloudManifest(provider, "'/RH/**'"))
		f.set("deep", func(n *node) { n.parent, n.name, n.folder = "sub", "Archives", true })
		b := openConsole(e)
		b.login(e)
		const at = "/spaces/atlas/files/Cloud"
		left, right := explorerColumns(t, b.get(at, 200))
		contains(t, left, "i-"+provider, at+"?item=sub", "Exclu du partage")
		lacks(t, left, "note.txt", "Archives", "Personnel", "Supprimer", "Retirer")
		contains(t, right, "note.txt")
		lacks(t, right, "?item=sub", "Supprimer 2025", "?item=rh")

		f.takeReads()
		left, right = explorerColumns(t, b.get(at+"?item=sub", 200))
		contains(t, left, `href="`+at+`?item=sub#here" aria-current="page"`, at+"?item=deep", "Archives")
		lacks(t, left, "bail.md", `href="`+at+`#here" aria-current="page"`)
		contains(t, right, "bail.md")
		lacks(t, right, "Archives", "?item=deep")
		if reads := f.takeReads(); !slices.Equal(reads, []string{"sub"}) {
			t.Errorf("unexpected drive listings: %v", reads)
		}
		left, right = explorerColumns(t, b.get(at+"?item=deep", 200))
		contains(t, left, at+"?item=sub", `href="`+at+`?item=deep#here" aria-current="page"`)
		contains(t, right, "Ce dossier est vide")
		left, _ = explorerColumns(t, b.get(at+"?item=bail", 200))
		contains(t, left, at+"?item=sub")
		lacks(t, left, "?item=bail")
	})
}

func TestExplorerFolderPaging(t *testing.T) {
	e := setup(t)
	for i := range 501 {
		dir := filepath.Join(e.repo.Dir, "Grand", fmt.Sprintf("d%03d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".gitkeep"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.commit("Grand/note.md", "texte")
	b := openConsole(e)
	b.login(e)
	const at = "/spaces/atlas/files/Grand"
	left, right := explorerColumns(t, b.get(at, 200))
	contains(t, left, at+"/d499", at+"?folders=500#here", "Dossiers suivants")
	lacks(t, left, at+"/d500")
	contains(t, right, "note.md")
	lacks(t, right, "d499", "Dossiers suivants", "Fichiers suivants")
	left, right = explorerColumns(t, b.get(at+"?folders=500", 200))
	contains(t, left, at+"/d500")
	contains(t, right, "note.md")
	left, _ = explorerColumns(t, b.get(at+"/d500", 200))
	contains(t, left, `href="`+at+`/d500#here" aria-current="page"`, "Voir tous les dossiers")
}

func TestExplorerFiles(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	// The owner sees the whole repository, shared or not.
	page := b.get("/spaces/atlas", 200)
	contains(t, page, "ailleurs.md", "Contrats", "Prive", "Google Drive", `aria-label="Supprimer ailleurs.md"`)
	lacks(t, page, `aria-label="Supprimer Contrats"`) // A folder is only deleted once open.
	page = b.get("/spaces/atlas/files/Contrats", 200)
	contains(t, page, "RH", "Exclu du partage", "Textes lisibles", `aria-label="Supprimer Contrats"`, "droits propres") // Shared on its own.
	contains(t, b.get("/spaces/atlas/files/Contrats/RH", 200), `aria-label="Supprimer RH"`, "historique Git")
	contains(t, b.get("/spaces/atlas/files/Contrats/atlas.md", 200), "<h2>Durée</h2>")
	contains(t, b.get("/spaces/atlas/files/Contrats/atlas.md?view=source", 200), "## Durée")
	b.get("/spaces/atlas/files/absent", 404)
	b.get("/spaces/atlas/files/Contrats/absent.md", 404)

	// A folder, then a file in it, edited and deleted.
	contains(t, b.post("/spaces/atlas/new-folder", 200, "in", "", "name", "Équipe & co", "kind", "local"), "Dossier créé", "Ce dossier est vide")
	in := "/Équipe & co"
	contains(t, b.post("/spaces/atlas/new-folder", 400, "in", "", "name", "équipe & CO", "kind", "local"), "porte déjà ce nom")
	page = b.post("/spaces/atlas/new-file", 200, "in", in, "name", "plan", "type", "json")
	contains(t, page, "Enregistrer", "{}")
	blob := extractOne(t, page, `name="blob" value="(\w+)"`)
	file := "/spaces/atlas/files/" + url.PathEscape("Équipe & co") + "/plan.json"
	page = b.post("/spaces/atlas/save", 200, "path", in+"/plan.json", "blob", blob, "text", "{\"b\": [1, null],\r\n \"a\": \"<x>\"}\r\n")
	contains(t, page, "Fichier enregistré", `<span class="key">b</span>`, "2 valeurs", "<x>")
	contains(t, b.get(file+"?view=source", 200), `"b": [1, null],`)
	// The same version cannot be edited twice, and the text is not lost.
	contains(t, b.post("/spaces/atlas/save", 400, "path", in+"/plan.json", "blob", blob, "text", "mon texte"), "a changé", "mon texte")
	contains(t, b.post("/spaces/atlas/save", 200, "path", in+"/plan.json", "blob",
		extractOne(t, b.get(file+"?edit=1", 200), `name="blob" value="(\w+)"`), "text", "{oups"), "JSON invalide", "{oups")
	contains(t, b.get("/spaces/atlas/search?q=PLAN", 200), "Équipe & co/plan.json")
	contains(t, b.get("/spaces/atlas/search?q=reconduction", 200), "tacite", "Noms/reconduction.md")
	contains(t, b.post("/spaces/atlas/delete", 200, "path", in+"/plan.json"), "Ce dossier est vide")
	b.post("/spaces/atlas/delete", 200, "path", in)
	b.get("/spaces/atlas/files/"+url.PathEscape("Équipe & co"), 404)

	// What matters to the rights is out of reach of these forms.
	for _, name := range []string{"", "..", "a/b", ".git", ".GitDrive.yaml", ".gitkeep"} {
		b.post("/spaces/atlas/new-file", 400, "in", "", "name", name, "type", "md")
		b.post("/spaces/atlas/new-folder", 400, "in", "", "name", name, "kind", "local")
	}
	blob = strings.Repeat("0", 40)
	for _, p := range []string{"/.gitdrive.yaml", "/../x", "/.git/config", "x", ""} {
		b.post("/spaces/atlas/save", 400, "path", p, "blob", blob, "text", "x")
		if page := b.postAny("/spaces/atlas/delete", "path", p); strings.Contains(page, "est supprimé") {
			t.Errorf("%q deleted", p)
		}
	}
	contains(t, b.post("/spaces/atlas/delete", 400, "path", "/Contrats"), "partagé ou monté")
	if active, _ := e.store.Policy(t.Context(), "atlas"); active.Hash() != mustParse(t, testManifest).Hash() {
		t.Error("the policy changed")
	}

	// Downloads never run in the browser.
	res, err := b.http.Get(b.url + "/spaces/atlas/raw/ailleurs.md")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if d := res.Header.Get("Content-Disposition"); res.StatusCode != 200 || !strings.HasPrefix(d, "attachment") {
		t.Errorf("%s %q", res.Status, d)
	}
	lacks(t, openConsole(e).get("/spaces/atlas/raw/ailleurs.md", 200), "reconduction")
}

// A folder of the root can be deleted whatever it holds, once the owner has
// seen what leaves the workspace with it.
func TestDeleteFolderHoldingMounts(t *testing.T) {
	f := newFakeCloud(t)
	e := setup(t)
	connectAccount(t, e, manifest.ProviderOneDrive)
	e.approve("version: 1\nworkspace: atlas\nshare: {mcp: excerpts, write: true}\n")
	e.commit(manifest.FileName, "version: 1\nworkspace: atlas\nshare: {mcp: excerpts, write: true} # Tout\n")
	b := openConsole(e)
	b.login(e)
	b.post("/spaces/atlas/new-folder", 200, "in", "", "name", "Travail", "kind", "local")
	b.post("/spaces/atlas/new-file", 200, "in", "/Travail", "name", "note", "type", "md")
	b.post("/spaces/atlas/new-folder", 200, "in", "/Travail", "name", "Code", "kind", manifest.ProviderRepository, "url", "")
	b.post("/spaces/atlas/new-drive", 200, "in", "/Travail", "account", "a", "folder", "f", "name", "Baux")
	b.approve()
	e.steps()
	cs, _ := e.connect(control.Scopes...)
	list, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": roots(t, cs)["/"].ID})
	at := slices.IndexFunc(list.Entries, func(en service.Entry) bool { return en.Name == "Travail" })
	if at < 0 {
		t.Fatalf("%+v", list)
	}
	// Assistants still cannot take a mount away.
	if _, code := call[service.WriteResult](t, cs, "delete_folder", args{"folder_id": list.Entries[at].ID, "recursive": true}); code != service.CodePolicyDenied {
		t.Errorf("%q", code)
	}

	const held = `name="held" value="/Travail/Baux"><input type="hidden" name="held" value="/Travail/Code">`
	lacks(t, b.get("/spaces/atlas", 200), "Supprimer Travail")
	page := b.get("/spaces/atlas/files/Travail", 200)
	contains(t, page, `aria-label="Supprimer Travail"`, held, "<strong>Baux</strong>, <strong>Code</strong>", "ne permet pas de le remonter")
	lacks(t, page, "Retirer ce dossier")
	for _, p := range []string{"/Travail/Baux", "/Travail/Code"} {
		contains(t, b.get("/spaces/atlas/files"+p, 200), `action="/spaces/atlas/root/remove" class="row"><input type="hidden" name="path" value="`+p+`"`)
	}
	// What the owner has not seen is not taken away.
	head := e.git("rev-parse", "HEAD")
	for _, seen := range [][]string{nil, {"/Travail/Baux"}, {"/Travail/Baux", "/Travail/Code", "/Travail/Code"}, {"/Travail/Baux", "/Contrats"}} {
		form := []string{"path", "/Travail", "folder", "1"}
		for _, p := range seen {
			form = append(form, "held", p)
		}
		contains(t, b.post("/spaces/atlas/delete", 400, form...), "recharger la page")
	}
	if e.git("rev-parse", "HEAD") != head {
		t.Error("a refused deletion made a commit")
	}
	e.readOnly() // The right to change the drive is not needed: nothing is deleted there.
	f.takeChanges()
	page = b.post("/spaces/atlas/delete", 200, "path", "/Travail", "folder", "1", "held", "/Travail/Baux", "held", "/Travail/Code")
	contains(t, page, "« Travail » est supprimé", "jusqu'à votre approbation ci-dessous", "Approuver ces droits")
	if c := f.takeChanges(); len(c) > 0 {
		t.Errorf("changes %v", c)
	}
	if n := strings.TrimSpace(e.git("rev-list", "--count", strings.TrimSpace(head)+"..HEAD")); n != "1" {
		t.Errorf("%s commits", n)
	}
	if text := e.git("show", "HEAD:"+manifest.FileName); strings.Contains(text, "Travail") || !strings.Contains(text, "# Tout") {
		t.Errorf("manifest:\n%s", text)
	}
	if status := e.git("status", "--porcelain"); status != "" {
		t.Errorf("working tree: %s", status)
	}
	b.get("/spaces/atlas/files/Travail", 404)
	lacks(t, b.get("/spaces/atlas", 200), "Travail")
	b.approve()
	e.sync()
	if rs := roots(t, cs); len(rs) != 1 {
		t.Errorf("%v", rs)
	}
}

// The own rights of a folder go with it.
func TestDeleteFolderWithOwnRights(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	del := []string{"path", "/Contrats", "folder", "1", "held", "/Contrats"}
	// A file changed on the server is not lost, and the rights stay too.
	name := filepath.Join(e.repo.Dir, "Contrats", "atlas.md")
	saved, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	write := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write([]byte("en cours"))
	contains(t, b.post("/spaces/atlas/delete", 400, del...), "non commitées")
	if e.head("/Contrats") == nil {
		t.Error("the rights are gone, not the folder")
	}
	write(saved)
	contains(t, b.post("/spaces/atlas/delete", 200, del...), "« Contrats » est supprimé", "Relire et approuver")
	if e.head("/Contrats") != nil {
		t.Error("the rights remain")
	}
	lacks(t, b.get("/spaces/atlas", 200), "Supprimer Contrats")
	b.get("/spaces/atlas/files/Contrats", 404)
	if active, _ := e.store.Policy(t.Context(), "atlas"); active.Hash() != mustParse(t, testManifest).Hash() {
		t.Error("the policy changed")
	}
}

func (b *browser) postAny(path string, pairs ...string) string {
	b.t.Helper()
	form := url.Values{}
	for i := 0; i < len(pairs); i += 2 {
		form.Add(pairs[i], pairs[i+1])
	}
	res, err := b.http.PostForm(b.url+path, form)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	var s strings.Builder
	_ = res.Write(&s)
	return s.String()
}

func mustParse(t *testing.T, raw string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// share gives assistants the texts of a mount, through the console.
func (b *browser) share(p string) {
	b.t.Helper()
	page := b.post("/spaces/atlas/root", 200, "path", p, "index", "fulltext", "mcp", "excerpts")
	b.post("/spaces/atlas/approve", 200, "hash", extractOne(b.t, page, `name="hash" value="(\w+)"`))
}

func TestExplorerRepositories(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	cs, _ := e.connect(control.Scopes...)
	hits := func(query string) []service.Hit {
		t.Helper()
		e.sync()
		res, code := call[service.SearchResult](t, cs, "search", args{"query": query})
		if code != "" {
			t.Fatal(code)
		}
		return res.Results
	}

	// A new one is editable, and invisible until approved.
	contains(t, b.post("/spaces/atlas/new-folder", 200, "in", "", "name", "Projet", "kind", "git_repository"), "README.md", "Sous-dépôt Git", "Invisible")
	blob := extractOne(t, b.post("/spaces/atlas/new-file", 200, "in", "/Projet", "name", "idee.md"), `name="blob" value="(\w+)"`)
	b.post("/spaces/atlas/save", 200, "path", "/Projet/idee.md", "blob", blob, "text", "# Idée\nornithorynque")
	if h := hits("ornithorynque"); len(h) != 0 {
		t.Errorf("visible without approval: %+v", h)
	}
	b.share("/Projet")
	if h := hits("ornithorynque"); len(h) != 1 || h[0].Path != "/Projet/idee.md" {
		t.Errorf("%+v", h)
	}
	if _, err := os.Stat(filepath.Join(e.repo.Dir, "Projet")); err == nil {
		t.Error("written in the repository of the workspace")
	}

	// A remote one is copied, read-only, then followed.
	origin, err := gitrepo.Init(t.Context(), filepath.Join(t.TempDir(), "origin"), map[string]string{"guide.md": "# Guide\npangolin"})
	if err != nil {
		t.Fatal(err)
	}
	publish := func() {
		if out, err := exec.Command("git", "-C", origin.Dir, "update-server-info").CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	publish()
	srv := httptest.NewTLSServer(http.FileServer(http.Dir(origin.Dir)))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	options := gitrepo.FetchOptions
	t.Cleanup(func() { gitrepo.FetchOptions = options })
	gitrepo.FetchOptions = append([]string{"-c", "http.sslCAInfo=" + ca}, options...)

	create := func(name, address string, want int) string {
		return b.post("/spaces/atlas/new-folder", want, "in", "", "name", name, "kind", "git_repository", "url", address)
	}
	for _, address := range []string{"file://" + origin.Dir, "ext::sh -c id", "http://127.0.0.1/x", "https://moi:secret@127.0.0.1/x", "--upload-pack=id"} {
		create("Refus", address, 400)
	}
	contains(t, create("Refus", srv.URL+"/absent", 400), "inaccessible")
	contains(t, create("Copie", srv.URL+"/.git", 200), "guide.md", "Lecture seule", "Actualiser")
	b.post("/spaces/atlas/new-file", 400, "in", "/Copie", "name", "x")
	b.post("/spaces/atlas/delete", 400, "path", "/Copie/guide.md")
	b.share("/Copie")
	if h := hits("pangolin"); len(h) != 1 || h[0].Path != "/Copie/guide.md" {
		t.Errorf("%+v", h)
	}
	if err := os.WriteFile(filepath.Join(origin.Dir, "guide.md"), []byte("# Guide\ntamanoir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := origin.CommitAll(t.Context(), "suite"); err != nil {
		t.Fatal(err)
	}
	publish()
	if err := e.srv.updateMirrors(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(hits("tamanoir")) != 1 || len(hits("pangolin")) != 0 {
		t.Error("the copy was not updated")
	}

	// A lost copy blocks its folder only.
	dirs, _ := filepath.Glob(filepath.Join(filepath.Dir(e.repo.Dir), ".repositories", "atlas", "*"))
	for _, d := range dirs {
		if err := os.RemoveAll(d); err != nil {
			t.Fatal(err)
		}
	}
	if len(hits("tamanoir")) != 0 || len(hits("tacite")) != 1 {
		t.Error("unexpected results")
	}
	contains(t, b.get("/spaces/atlas/sharing", 200), "copie locale du dépôt introuvable")
	b.post("/spaces/atlas/root/remove", 200, "path", "/Copie")
	b.get("/spaces/atlas/files/Copie", 404)
}

func TestExplorerFolderChoices(t *testing.T) {
	f := newFakeCloud(t)
	f.nodes["root"] = &node{id: "root", name: "Racine", folder: true}
	f.nodes["top"].parent = "root"
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	// Sources are only offered where they can be mounted.
	page := b.get("/spaces/atlas", 200)
	contains(t, page, "Sous-dépôt Git", "/accounts/connect?provider=google_drive", "/accounts/connect?provider=onedrive")
	lacks(t, b.get("/spaces/atlas/files/Contrats", 200), "/accounts/connect", "pop-repository")
	// A refusal keeps the folder, and what was typed.
	page = b.post("/spaces/atlas/new-folder", 400, "in", "", "name", "Contrats", "kind", "git_repository", "url", "https://git.example/x")
	contains(t, page, "porte déjà ce nom", `value="https://git.example/x"`, "<main inert", `value="Contrats"`)
	b.post("/spaces/atlas/new-folder", 400, "in", "", "name", "Drive", "kind", "google_drive")

	// Once an account is connected, one click leads to its folders and one more
	// adds one, visible or not.
	connectAccount(t, e, manifest.ProviderGoogleDrive)
	contains(t, b.get("/spaces/atlas", 200), "/spaces/atlas/new-drive?provider=google_drive", "/accounts/connect?provider=onedrive")
	contains(t, b.get("/spaces/atlas/new-drive?provider=google_drive", 200), "Mon Drive", "moi@example.org", "Autre compte")
	contains(t, b.post("/spaces/atlas/new-drive", 200, "in", "", "account", "a", "folder", "out", "mcp", "off"),
		"« Personnel » est ajouté. Il est invisible", "journal.txt")
	b.post("/spaces/atlas/new-folder", 200, "in", "", "name", "Notes", "kind", "local")
	contains(t, b.post("/spaces/atlas/new-drive", 200, "in", "/Notes", "account", "a", "folder", "root", "mcp", "excerpts"),
		"« Google Drive » est ajouté", "votre approbation", "Mon Drive")
}
