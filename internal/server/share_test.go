package server

import (
	"html"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

// sharedManifest opens the whole workspace, with a drive in a folder that the
// repository does not have, and two folders kept private.
func sharedManifest(provider string) string {
	drive := ""
	if provider == manifest.ProviderOneDrive {
		drive = "drive_id: d1, "
	}
	return "version: 1\nworkspace: atlas\nshare: {mcp: excerpts, write: true}\nmounts:\n" +
		"  - {path: /Externe/Cloud, provider: " + provider + ", account: a, " + drive + "folder_id: f, exclude: ['/RH/**']}\n" +
		"  - {path: /Contrats, provider: git, exclude: ['/RH/**']}\n" +
		"  - {path: /Prive, provider: git, mcp: \"off\"}\n" +
		"  - {path: /Secret/Cache, provider: git, mcp: \"off\"}\n"
}

// One connection gives access to the whole workspace, wherever files are.
func TestConnectionCoversTheWholeSpace(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		e.approve(sharedManifest(provider))
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		space := roots(t, cs)["/"]
		if !space.Writable || space.Status != "ready" {
			t.Fatalf("%+v", space)
		}
		list := func(id string) map[string]string {
			t.Helper()
			out, seen := map[string]string{}, map[string]bool{}
			in := args{"folder_id": id, "limit": 2}
			for {
				res, code := call[service.ListResult](t, cs, "list_files", in)
				if code != "" {
					t.Fatal(code)
				}
				for _, en := range res.Entries {
					if seen[en.ID] {
						t.Errorf("%s listed twice", en.Name)
					}
					out[en.Name], seen[en.ID] = en.ID, true
				}
				if res.NextCursor == nil {
					return out
				}
				in["cursor"] = *res.NextCursor
			}
		}
		names := func(m map[string]string) string {
			var out []string
			for n := range m {
				out = append(out, n)
			}
			slices.Sort(out)
			return strings.Join(out, " ")
		}
		// A single tree, silent on what is private.
		top := list(space.ID)
		if got := names(top); got != "Contrats Externe Noms Ventes ailleurs.md" {
			t.Errorf("top: %s", got)
		}
		outside := list(top["Externe"])
		if got := names(outside); got != "Cloud" {
			t.Errorf("Externe: %s", got)
		}
		if got := list(outside["Cloud"]); got["2025"] == "" || got["RH"] != "" {
			t.Errorf("Cloud: %v", got)
		}
		all := []string{"/Contrats/atlas.md", "/Externe/Cloud/2025/bail.md", "/Noms/reconduction.md", "/Ventes/clients.csv", "/ailleurs.md"}
		expect(t, search("reconduction"), all...)
		res, code := call[service.SearchResult](t, cs, "search", args{"query": "reconduction", "folder_ids": []string{space.ID}})
		if code != "" || len(res.Results) != len(all) || len(res.Warnings) != 0 {
			t.Errorf("%s %+v", code, res)
		}
		est, code := call[service.StartResult](t, cs, "start_job", args{"dry_run": true, "selection": args{"folder_ids": []string{space.ID}},
			"operation": args{"type": "find_terms", "terms": []string{"reconduction"}}})
		if ws := roots(t, cs); code != "" || est.Estimate.Candidates != *ws["/"].Documents+*ws["/Contrats"].Documents+*ws["/Externe/Cloud"].Documents {
			t.Errorf("%s %+v", code, est.Estimate)
		}

		// The same call writes in the repository and in the drive.
		for folder, want := range map[string]string{space.ID: "/a.md", top["Noms"]: "/Noms/a.md", top["Contrats"]: "/Contrats/a.md", outside["Cloud"]: "/Externe/Cloud/a.md"} {
			if out, code := call[service.WriteResult](t, cs, "create_file", args{"folder_id": folder, "name": "a.md", "content": "russule"}); code != "" || out.Path != want {
				t.Errorf("%s %+v, want %s", code, out, want)
			}
		}
		e.steps()
		if got := search("russule"); len(got) != 4 {
			t.Errorf("%v", got)
		}
		for name, want := range map[string]string{"prive": service.CodeInvalidArgument, "Secret": service.CodeInvalidArgument, "externe": service.CodeAlreadyExists, "Contrats": service.CodeAlreadyExists} {
			if _, code := call[service.WriteResult](t, cs, "create_folder", args{"folder_id": space.ID, "name": name}); code != want {
				t.Errorf("%s: %q, want %q", name, code, want)
			}
		}
		// The connection may be limited to reads, on the whole workspace too.
		reader, _ := e.connect(control.DefaultScopes...)
		for p, r := range roots(t, reader) {
			if r.Writable {
				t.Errorf("%s writable without the scope", p)
			}
		}
		// An outage of a part is announced, not hidden.
		f.do(func() { f.revoked = true })
		e.steps()
		res, _ = call[service.SearchResult](t, cs, "search", args{"query": "reconduction", "folder_ids": []string{space.ID}})
		if len(res.Results) != len(all)-1 || len(res.Warnings) != 1 {
			t.Errorf("%+v", res)
		}
		if _, code := call[service.StartResult](t, cs, "start_job", args{"dry_run": true, "selection": args{"folder_ids": []string{space.ID}},
			"operation": args{"type": "inventory", "group_by": []string{"extension"}}}); code != service.CodeSourceUnavailable {
			t.Error(code)
		}
	})
}

// A workspace made when folders were shared one by one is ready to be open as a
// whole: only the approval of the owner is missing.
func TestConsoleOpensTheWholeSpace(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	cs, _ := e.connect(control.Scopes...)
	committed := e.git("rev-parse", "HEAD")
	page := b.get("/spaces/atlas/connections", 200)
	contains(t, page, "il manque votre accord", "Relire et approuver")
	lacks(t, page, "un par un", "donne accès à tout l'espace")
	contains(t, b.get("/", 200), "Partage à approuver")
	// Every folder that changes is listed, private ones first of all.
	page = b.get("/spaces/atlas/sharing", 200)
	contains(t, page, "tout l'espace de la même façon", `path=%2fPrive">/Prive</a>`, "Git · invisible", "Tout l'espace · textes lisibles", "sauf /RH/**")
	lacks(t, page, "modifiable par les assistants</td>", "dossier par dossier")
	e.sync()
	if rs := roots(t, cs); rs["/"].ID != "" || rs["/Prive"].ID != "" {
		t.Error("open before the approval")
	}
	if e.git("rev-parse", "HEAD") != committed {
		t.Error("reading the console made a commit")
	}
	stale := extractOne(t, page, `name="hash" value="(\w+)"`)

	// A folder may be kept private before the approval.
	page = b.post("/spaces/atlas/root", 200, "path", "/Prive", "index", "fulltext", "mcp", "off")
	lacks(t, page, `path=%2fPrive">/Prive</a></strong>`)
	contains(t, b.post("/spaces/atlas/approve", 400, "hash", stale), "a changé")
	b.post("/spaces/atlas/approve", 200, "hash", extractOne(t, page, `name="hash" value="(\w+)"`))
	e.sync()
	rs := roots(t, cs)
	for _, p := range []string{"/", "/Contrats", "/Noms", "/Ventes"} {
		if rs[p].MCP != manifest.MCPExcerpts || rs[p].Writable {
			t.Errorf("%s: %+v", p, rs[p])
		}
	}
	if rs["/Prive"].ID != "" {
		t.Error("the private folder is visible")
	}
	if res, code := call[service.SearchResult](t, cs, "search", args{"query": "montée"}); code != "" || len(res.Results) != 1 || res.Results[0].Path != "/ailleurs.md" {
		t.Errorf("%s %+v", code, res)
	}
	page = b.get("/spaces/atlas/connections", 200)
	contains(t, page, "donne accès à tout l'espace")
	lacks(t, page, "votre accord")
}

func TestConsoleSharesTheWholeSpace(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	cs, _ := e.connect(control.Scopes...)
	page := b.post("/spaces/atlas/share-space", 200, "index", "fulltext", "mcp", "excerpts", "write", "1")
	contains(t, page, "Changements à approuver", "Tout l'espace · textes lisibles · modifiable par les assistants")
	b.post("/spaces/atlas/approve", 200, "hash", extractOne(t, page, `name="hash" value="(\w+)"`))
	e.sync()
	if rs := roots(t, cs); !rs["/"].Writable || !rs["/Prive"].Writable || !rs["/Contrats"].Writable {
		t.Errorf("%+v", rs)
	}
	contains(t, b.get("/spaces/atlas", 200), "Textes lisibles")
	contains(t, b.get("/spaces/atlas/files/ailleurs.md", 200), "Textes lisibles")

	// Mounts are still possible anywhere, and follow the workspace.
	contains(t, b.get("/spaces/atlas/new-folder?in=&kind=git_repository", 200), "Sous-dépôt Git")
	b.post("/spaces/atlas/new-folder", 200, "in", "", "name", "Sub", "kind", "git_repository")
	b.post("/spaces/atlas/new-folder", 200, "in", "", "name", "Local", "kind", "local")
	// A folder may have its own rights, and lose them.
	contains(t, b.get("/spaces/atlas/share?path=/Local", 200), "Droits propres à ce dossier")
	b.post("/spaces/atlas/mounts", 200, "provider", "git", "path", "/Local", "index", "fulltext", "mcp", "excerpts")
	page = b.get("/spaces/atlas/sharing", 200)
	b.post("/spaces/atlas/approve", 200, "hash", extractOne(t, page, `name="hash" value="(\w+)"`))
	e.sync()
	if rs := roots(t, cs); !rs["/Sub"].Writable || rs["/Local"].ID == "" || rs["/Local"].Writable {
		t.Errorf("%+v", rs)
	}
	b.post("/spaces/atlas/share-space", 400, "mcp", "off", "index", "fulltext")

	// A new workspace is open as a whole to its connections.
	b.post("/spaces", 200, "name", "neuf")
	contains(t, b.get("/spaces/neuf/connections", 200), "accès à tout l'espace")
}

func TestAddedDriveFollowsTheSpace(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		f.do(func() {
			f.nodes["root"] = &node{id: "root", name: "Racine", folder: true}
			f.nodes["top"].parent = "root"
		})
		b := openConsole(e)
		b.login(e)
		b.post("/spaces/atlas/share-space", 200, "index", "fulltext", "mcp", "excerpts", "write", "1")
		const pick = "/spaces/atlas/new-drive?account=a"
		page := b.get(pick, 200)
		contains(t, page, `value="excerpts" selected`)
		lacks(t, page, "Compte connecté en lecture seule")

		// An account connected when this right was optional gets it by connecting
		// again, unless the owner refuses.
		e.readOnly()
		page = b.get(pick, 200)
		contains(t, page, "Compte connecté en lecture seule")
		page = b.get(html.UnescapeString(extractOne(t, page, `href="([^"]+)">Autoriser l'écriture`)), 200)
		contains(t, page, "la lecture et l'écriture")
		u, err := url.Parse(extractOne(t, page, `(https://login[^"]+)`))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if q.Get("scope") != consentScope[provider] {
			t.Errorf("scope %q", q.Get("scope"))
		}
		answer := q.Get("redirect_uri") + "?code=code&state=" + q.Get("state")
		for _, scope := range []string{"https://www.googleapis.com/auth/drive.readonly", "https://graph.microsoft.com/Files.Read"} {
			f.do(func() { f.scope = scope })
			contains(t, b.post("/accounts/finish", 400, "address", answer), "n'a pas accordé la lecture et l'écriture")
		}
		f.do(func() {
			f.scope = map[string]string{manifest.ProviderGoogleDrive: consentScope[provider], manifest.ProviderOneDrive: "https://graph.microsoft.com/Files.ReadWrite"}[provider]
		})
		page = b.post("/accounts/finish", 200, "address", answer)
		contains(t, page, "Compte connecté", "Ajouter tout le drive")
		lacks(t, page, "Compte connecté en lecture seule")

		// A drive follows the workspace, unless the owner chooses otherwise.
		contains(t, b.post("/spaces/atlas/new-drive", 200, "in", "", "account", "a", "folder", "sub"), "« 2025 » est ajouté. ")
		contains(t, b.post("/spaces/atlas/new-drive", 200, "in", "", "account", "a", "folder", "out", "mcp", "off"), "Il est invisible")
		b.post("/spaces/atlas/new-drive", 200, "in", "", "account", "a", "folder", "out", "name", "Lu", "index", "fulltext", "mcp", "excerpts")
		check := func(p, mcp string, writable bool) {
			t.Helper()
			m, err := manifest.Parse([]byte(e.git("show", "HEAD:"+manifest.FileName)))
			if err != nil {
				t.Fatal(err)
			}
			if r, _ := manifest.Find(m.Roots(), p); r.Path != p || r.MCP != mcp || r.Writable() != writable {
				t.Errorf("%s: %+v, writable: %v", p, r, r.Writable())
			}
		}
		check("/2025", manifest.MCPExcerpts, true)
		check("/Personnel", manifest.MCPOff, false)
		check("/Lu", manifest.MCPExcerpts, false)
		m := e.git("show", "HEAD:"+manifest.FileName)
		e.commit(manifest.FileName, strings.Replace(m, "write: true", "write: false", 1))
		check("/2025", manifest.MCPExcerpts, false)

		// A refused name keeps the folder of the drive behind the form.
		page = b.post("/spaces/atlas/new-folder", 400, "in", "/2025", "item", "sub", "name", "bail.md", "kind", "local")
		contains(t, page, "<main inert", `name="item" value="sub"`, `value="bail.md"`, ">2025</a>")
	})
}
