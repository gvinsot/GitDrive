package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

// drives is a manifest that opens the whole workspace, with the given mounts of
// the account "a": the fields of each one follow its path.
func drives(provider string, mounts ...string) string {
	out := "version: 1\nworkspace: atlas\nshare: {mcp: excerpts, write: true}\nmounts:\n"
	for i := 0; i+1 < len(mounts); i += 2 {
		out += "  - {path: " + mounts[i] + ", provider: " + provider + ", account: a, " + mounts[i+1]
		if provider == manifest.ProviderOneDrive {
			out += ", drive_id: d1"
		}
		out += "}\n"
	}
	return out
}

func TestNameWholeDrives(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		f.rooted()
		e.commit(manifest.FileName, "version: 1\nworkspace: atlas\nshare: {mcp: excerpts, write: true}\nmounts: []\n")
		b := openConsole(e)
		b.login(e)
		usual := map[string]string{manifest.ProviderGoogleDrive: "Google Drive", manifest.ProviderOneDrive: "OneDrive"}[provider]
		const pick = "/spaces/atlas/new-drive?account=a"
		add := func(want int, pairs ...string) string {
			t.Helper()
			return b.post("/spaces/atlas/new-drive", want, append([]string{"in", "", "account", "a"}, pairs...)...)
		}
		contains(t, b.get(pick, 200), `name="whole" value="`+usual+`"`)
		lacks(t, b.get(pick+"&folder=out", 200), `name="whole"`)

		contains(t, add(200, "folder", "root", "whole", " Perso "), "« Perso » est ajouté")
		contains(t, b.get(pick, 200), `name="whole" value="`+usual+`"`)
		contains(t, add(200, "folder", "root"), "« "+usual+" » est ajouté")
		// The next ones get another name, also if it is not chosen.
		contains(t, b.get(pick, 200), `name="whole" value="`+usual+` 2"`)
		contains(t, add(200, "folder", "root", "whole", ""), "« "+usual+" 2 » est ajouté")
		contains(t, b.get(pick, 200), `name="whole" value="`+usual+` 3"`)
		for _, p := range []string{"/Perso", "/" + usual, "/" + usual + " 2"} {
			if m := e.head(p); m == nil || m.FolderID != "root" {
				t.Errorf("%s: %+v", p, m)
			}
		}
		// A name already used is refused, without losing what was typed.
		contains(t, add(400, "folder", "root", "whole", "perso"), "porte déjà ce nom", `name="name" value="perso"`)
		// The name of the drive is not the one of a folder added from its row.
		contains(t, add(200, "folder", "out", "whole", "Perso"), "« Personnel » est ajouté")

		// It follows the owner through the other pages.
		page := b.get("/spaces/atlas/new-drive/except?account=a&folder=root&whole=Archives", 200)
		contains(t, page, `name="name" value="Archives"`, "whole=Archives")
		page = b.get("/spaces/atlas/new-drive/options?account=a&folder=root&whole=Archives", 200)
		contains(t, page, `name="name" value="Archives"`, "whole=Archives")
	})
}

func TestRenameDrive(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		before := drives(provider, "/Cloud", "folder_id: f, exclude: ['/RH/**']", "/Coffre", `folder_id: out, mcp: "off"`)
		e.commit(manifest.FileName, before)
		e.approve(before)
		e.steps()
		b := openConsole(e)
		b.login(e)
		rename := func(want int, p, name string) string {
			t.Helper()
			return b.post("/spaces/atlas/root/rename", want, "path", p, "name", name)
		}
		who := map[string]string{manifest.ProviderGoogleDrive: "moi@example.org", manifest.ProviderOneDrive: "Moi"}[provider]
		contains(t, b.get("/spaces/atlas/files/Cloud", 200), `action="/spaces/atlas/root/rename"`, `name="name" value="Cloud"`, " · "+who)
		lacks(t, b.get("/spaces/atlas/files/Cloud?item=sub", 200), "root/rename")

		for _, name := range []string{"", " ", "a/b", "..", ".gitdrive", "contrats", "Coffre"} {
			contains(t, rename(400, "/Cloud", name), "Renommer « Cloud »", `name="path" value="/Cloud"`)
		}
		rename(400, "/Absent", "x")
		rename(400, "/Contrats", "x") // A folder of the repository.
		contains(t, rename(200, "/Cloud", "Cloud"), "Aucun changement.")
		if strings.TrimSpace(e.git("show", "HEAD:"+manifest.FileName)) != strings.TrimSpace(before) {
			t.Error("the manifest changed")
		}

		// Assistants keep the former name until the approval.
		page := rename(200, "/Cloud", "Drive de Léa")
		contains(t, page, "« Cloud » s'appelle maintenant « Drive de Léa »", "voient encore « Cloud »", "À approuver", "Textes lisibles", "2025")
		b.get("/spaces/atlas/files/Cloud", 404)
		e.steps()
		expect(t, search("tacite"), "/Cloud/2025/bail.md", "/Contrats/atlas.md")
		page = rename(200, "/Coffre", "Privé")
		lacks(t, page, "voient encore", "Textes lisibles")
		contains(t, page, "Invisible", "À approuver")
		page = b.get("/spaces/atlas/sharing", 200)
		contains(t, page, "renommé, anciennement /Cloud", "renommé, anciennement /Coffre")
		lacks(t, page, "<td>absent</td>", "<td>retiré</td>")

		// Then the new one, at once: nothing is read again.
		cs, _ := e.connect(control.Scopes...)
		before2, _ := call[service.SearchResult](t, cs, "search", args{"query": "annuelle"})
		b.approve()
		f.takeReads()
		e.sync()
		expect(t, search("annuelle"), "/Drive de Léa/2025/bail.md")
		r := roots(t, cs)["/Drive de Léa"]
		if r.Status != "ready" || *r.Documents != 4 || r.VerifiedAt == "" || roots(t, cs)["/Cloud"].ID != "" {
			t.Errorf("%+v", r)
		}
		e.steps()
		if got := f.takeReads(); len(got) > 0 {
			t.Errorf("read again: %v", got)
		}
		after, _ := call[service.SearchResult](t, cs, "search", args{"query": "annuelle"})
		if doc, code := call[service.Document](t, cs, "fetch", args{"id": after.Results[0].ID}); code != "" || !strings.Contains(doc.Text, "Tacite") {
			t.Errorf("%s %+v", code, doc)
		}
		if after.Results[0].Version != before2.Results[0].Version {
			t.Error("the version changed")
		}
		// Its folders can be listed, written to, and still follow the drive.
		list, code := call[service.ListResult](t, cs, "list_files", args{"folder_id": r.ID})
		if code != "" || len(list.Entries) != 4 || list.Entries[0].Name != "2025" {
			t.Fatalf("%s %+v", code, list)
		}
		if made, code := call[service.WriteResult](t, cs, "create_file", args{"folder_id": list.Entries[0].ID, "name": "a.md", "content": "morille"}); code != "" || made.Path != "/Drive de Léa/2025/a.md" {
			t.Errorf("%s %+v", code, made)
		}
		f.set("sub", func(n *node) { n.name = "Archives" })
		e.steps()
		expect(t, search("morille"), "/Drive de Léa/Archives/a.md")
		expect(t, search("annuelle"), "/Drive de Léa/Archives/bail.md")

		// Only the case may change. Going back leaves nothing to approve.
		contains(t, rename(200, "/Drive de Léa", "DRIVE de Léa"), "À approuver")
		rename(200, "/DRIVE de Léa", "Drive de Léa")
		lacks(t, b.get("/spaces/atlas/sharing", 200), "Changements à approuver")
		// Removed before the approval of its new name, it is still visible.
		rename(200, "/Drive de Léa", "Autre")
		contains(t, b.post("/spaces/atlas/root/remove", 200, "path", "/Autre"), "Les assistants le voient encore")
		if e.head("/Autre") != nil || e.head("/Privé") == nil {
			t.Error("wrong mount removed")
		}
	})
}

// dump returns all that the index derives from the drives, but the dates.
func (e *env) dump() (out []string) {
	e.t.Helper()
	tx, err := e.srv.indexes["atlas"].View(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range []string{
		`SELECT 'document ' || id || path || ' ' || parent || ' ' || root || ' ' || name || version || status || chars || remote_id FROM documents WHERE remote_id <> ''`,
		`SELECT 'folder ' || id || path || ' ' || parent || ' ' || root FROM folders`,
		`SELECT 'item ' || root || ' ' || id FROM remote_items`, `SELECT 'source ' || root || spec FROM sources`,
		`SELECT 'fragment ' || doc_id || seq || title || text FROM fragments`,
	} {
		rows, err := tx.QueryContext(e.t.Context(), q)
		if err != nil {
			e.t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				e.t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			e.t.Fatal(err)
		}
	}
	slices.Sort(out)
	return out
}

// An index that followed new names is the one that a full reading would give.
func TestIndexFollowsRenamedDrives(t *testing.T) {
	const all, contracts, personal = "folder_id: root", "folder_id: f, exclude: ['/RH/**']", "folder_id: out"
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		f.rooted()
		none := drives(provider)
		for i, step := range []struct {
			mounts []string
			read   bool // Something has to be read.
		}{
			{[]string{"/A", all, "/B", contracts, "/C", personal}, true},
			{[]string{"/A", all, "/Bé", contracts, "/C", personal}, false},
			// Mounts that overlap in the drive exchange their names.
			{[]string{"/Bé", all, "/A", contracts, "/C", personal}, false},
			{[]string{"/A", all, "/C", contracts, "/Bé", personal}, false},
			{[]string{"/C", all, "/Notes/C", contracts, "/A", personal}, false},
			// One takes the name of a mount that is removed.
			{[]string{"/A", all, "/Notes/C", contracts}, false},
			// Another exclusion hides at once, and is read again.
			{[]string{"/B", "folder_id: root, exclude: ['/Personnel/**']", "/Notes/C", contracts}, true},
		} {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				policy := drives(provider, step.mounts...)
				e.approve(policy)
				f.takeReads()
				e.sync()
				moved := e.dump()
				e.steps()
				if got := f.takeReads(); (len(got) > 0) != step.read {
					t.Errorf("reads %v", got)
				}
				followed := e.dump()
				if !step.read && !slices.Equal(moved, followed) {
					t.Errorf("incomplete before the first poll:\n%s\n\n%s", strings.Join(moved, "\n"), strings.Join(followed, "\n"))
				}
				e.approve(none)
				e.sync()
				if len(search("intime")) > 0 {
					t.Error("a removed drive is still indexed")
				}
				e.approve(policy)
				e.steps()
				if fresh := e.dump(); !slices.Equal(followed, fresh) {
					t.Errorf("followed:\n%s\n\nfresh:\n%s", strings.Join(followed, "\n"), strings.Join(fresh, "\n"))
				}
			})
		}
	})
}
