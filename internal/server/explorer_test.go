package server

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

func TestExplorerFiles(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	// The owner sees the whole repository, shared or not.
	page := b.get("/spaces/atlas", 200)
	contains(t, page, "ailleurs.md", "Contrats", "Prive", "Google Drive", `aria-label="Supprimer ailleurs.md"`)
	lacks(t, page, `aria-label="Supprimer Contrats"`) // Mounted: removed from the sharing first.
	contains(t, b.get("/spaces/atlas/files/Contrats", 200), `aria-label="Supprimer RH"`, "historique Git")
	contains(t, b.get("/spaces/atlas/files/Contrats", 200), "RH", "Exclu du partage", "Textes lisibles")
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
