package server

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

// rooted puts the folders of the fake drive under its root, named as OneDrive
// does, with a folder whose name no pattern could designate.
func (f *fakeCloud) rooted() {
	f.do(func() {
		for _, n := range []node{
			{id: "root", name: "root", folder: true},
			{id: "fam", parent: "out", name: "2024 [Famille]", folder: true},
			{id: "noel", parent: "fam", name: "noel.txt", content: "reconduction des vœux"},
		} {
			f.nodes[n.id] = &n
		}
		f.nodes["top"].parent, f.nodes["out"].parent = "root", "root"
	})
}

// head is a mount of the committed manifest, nil if absent.
func (e *env) head(p string) *manifest.Mount {
	e.t.Helper()
	for _, r := range mustParse(e.t, e.git("show", "HEAD:"+manifest.FileName)).Roots() {
		if r.Path == p {
			return r.Mount()
		}
	}
	return nil
}

func (b *browser) approve() {
	b.t.Helper()
	page := b.get("/spaces/atlas/sharing", 200)
	b.post("/spaces/atlas/approve", 200, "hash", extractOne(b.t, page, `name="hash" value="(\w+)"`))
}

func TestWholeDriveExceptFolders(t *testing.T) {
	const rh, fam = "rh/Mon Drive/Contrats/RH", "fam/Personnel/2024 [Famille]"
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		f.rooted()
		e.commit(manifest.FileName, "version: 1\nworkspace: atlas\nmounts: []\n")
		b := openConsole(e)
		b.login(e)
		name := map[string]string{manifest.ProviderGoogleDrive: "Google Drive", manifest.ProviderOneDrive: "OneDrive"}[provider]

		// The whole drive is offered first, then any folder.
		page := b.get("/spaces/atlas/new-drive?account=a", 200)
		contains(t, page, "Tout le drive", "Ajouter tout le drive", "Tout sauf certains dossiers", "<strong>"+name+"</strong>")
		lacks(t, page, "Dossier parent", ">root<")
		contains(t, b.get("/spaces/atlas/new-drive?account=a&folder=f", 200), "Ce dossier en entier", "Ajouter ce dossier", "Dossier parent")

		// Opening folders keeps what is ticked elsewhere.
		choose := func(at string, except ...string) string {
			t.Helper()
			return b.get("/spaces/atlas/new-drive/except?"+url.Values{"account": {"a"}, "folder": {"root"}, "at": {at}, "except": except,
				"index": {"fulltext"}, "mcp": {"excerpts"}, "write": {"1"}}.Encode(), 200)
		}
		page = choose("")
		contains(t, page, `value="top/Mon Drive">`, `value="out/Personnel">`, `name="mcp" value="excerpts"`, `name="write" value="1"`)
		lacks(t, page, "Exclus ailleurs", `/Mon Drive" checked`, `/Personnel" checked`)
		page = choose("out", rh)
		contains(t, page, `value="`+fam+`">`, "Exclus ailleurs", `value="`+rh+`" checked`, "1 fichier, inclus")
		page = choose("f", rh, fam)
		contains(t, page, `value="`+rh+`" checked`, `value="`+fam+`" checked`, `value="sub/Mon Drive/Contrats/2025">`)
		contains(t, choose("rh", rh), "« RH » est exclu")
		page = b.get("/spaces/atlas/new-drive/options?"+url.Values{"account": {"a"}, "folder": {"root"}, "except": {rh, fam}}.Encode(), 200)
		contains(t, page, "<strong>Mon Drive/Contrats/RH</strong>, <strong>Personnel/2024 [Famille]</strong>", `name="except" value="`+fam+`"`)
		lacks(t, page, "paie.txt", "noel.txt")

		page = b.post("/spaces/atlas/new-drive", 200, "in", "", "account", "a", "folder", "root", "index", "fulltext", "mcp", "excerpts", "write", "1",
			"except", rh, "except", fam)
		contains(t, page, "« "+name+" » est ajouté", "Sauf 2 dossiers", "Mon Drive", "Personnel")
		m := e.head("/" + name)
		if m == nil || m.FolderID != "root" || !slices.Equal(m.ExcludeFolders, []manifest.Folder{{ID: "rh", Path: "/Mon Drive/Contrats/RH"}, {ID: "fam", Path: "/Personnel/2024 [Famille]"}}) {
			t.Fatalf("%+v", m)
		}

		// They are not even in the workspace of the owner.
		at := "/spaces/atlas/files/" + url.PathEscape(name)
		page = b.get(at+"?item=out", 200)
		contains(t, page, "journal.txt")
		lacks(t, page, "2024 [Famille]")
		for _, id := range []string{"rh", "paie", "fam", "noel"} {
			b.get(at+"?item="+id, 404)
		}
		contains(t, b.get("/spaces/atlas/sharing", 200), "le dossier /Personnel/2024 [Famille] (fam)")
		b.approve()
		f.takeReads()
		e.steps()
		for _, id := range f.takeReads() {
			if slices.Contains([]string{"rh", "paie", "fam", "noel"}, id) {
				t.Errorf("%s was read", id)
			}
		}
		found := func(want ...string) {
			t.Helper()
			got := slices.DeleteFunc(search("reconduction"), func(p string) bool { return !strings.HasPrefix(p, "/"+name+"/") })
			for i, w := range want {
				want[i] = "/" + name + "/" + w
			}
			expect(t, got, want...)
		}
		found("Mon Drive/Contrats/2025/bail.md", "Personnel/journal.txt")

		// The identifier decides: renamed or moved, they remain excluded, also
		// when the whole drive is read again.
		f.set("rh", func(n *node) { n.parent, n.name = "top", "Social" })
		f.set("fam", func(n *node) { n.parent = "root" })
		e.steps()
		found("Mon Drive/Contrats/2025/bail.md", "Personnel/journal.txt")
		f.do(func() { f.expired = true })
		e.steps()
		f.do(func() { f.expired = false })
		e.steps()
		found("Mon Drive/Contrats/2025/bail.md", "Personnel/journal.txt")
		lacks(t, b.get(at, 200), "2024 [Famille]")

		// Nothing is written there, and a homonym does not reveal them.
		cs, _ := e.connect(control.Scopes...)
		f.takeChanges()
		in := args{"folder_id": roots(t, cs)["/"+name].ID, "name": "2024 [famille]"}
		if _, code := call[service.WriteResult](t, cs, "create_folder", in); code != service.CodeInvalidArgument {
			t.Errorf("homonym: %q", code)
		}
		b.post("/spaces/atlas/new-file", 404, "in", "/"+name, "item", "rh", "name", "a", "type", "md")
		b.post("/spaces/atlas/delete", 404, "path", "/"+name, "item", "paie", "blob", "x")
		if c := f.takeChanges(); len(c) > 0 {
			t.Errorf("changes %v", c)
		}
		// What leaves an excluded folder is no longer excluded, and conversely.
		f.set("paie", func(n *node) { n.parent = "top" })
		f.set("journal", func(n *node) { n.parent = "fam" })
		e.steps()
		found("Mon Drive/Contrats/2025/bail.md", "Mon Drive/paie.txt")
	})
}

func TestChangeExcludedFolders(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		e.commit(manifest.FileName, cloudManifest(provider, "'/RH/**'"))
		b := openConsole(e)
		b.login(e)
		const at, form = "/spaces/atlas/files/Cloud", "/spaces/atlas/root/except"
		contains(t, b.get(at, 200), "Exclure des dossiers", "2025")
		page := b.get(form+"?path=/Cloud", 200)
		contains(t, page, "Dossiers exclus", `value="sub/2025">`, "Enregistrer")
		lacks(t, page, `/2025" checked`, `/RH" checked`)

		page = b.post(form, 200, "path", "/Cloud", "except", "sub/2025")
		contains(t, page, "Rien ne change pour les assistants", "Sauf 1 dossier<")
		expect(t, search("tacite"), "/Cloud/2025/bail.md") // Not approved.
		b.approve()                                        // Of the whole workspace too, /Contrats included.
		e.sync()
		expect(t, search("tacite"), "/Contrats/atlas.md")
		e.steps()
		expect(t, search("tacite"), "/Contrats/atlas.md")
		if got := search("homonyme"); len(got) != 2 {
			t.Errorf("%v", got)
		}
		contains(t, b.get(form+"?path=/Cloud", 200), `value="sub/2025" checked`)
		contains(t, b.get("/spaces/atlas/root?path=/Cloud", 200), "Dossiers exclus : <strong>2025</strong>", "Choisir les dossiers exclus")
		// The other settings do not lose them.
		b.post("/spaces/atlas/root", 200, "path", "/Cloud", "index", "fulltext", "mcp", "excerpts", "exclude", "/RH/**")
		if m := e.head("/Cloud"); !m.Skips("sub") || !m.Excluded("/Cloud/RH/x") {
			t.Errorf("%+v", m)
		}
		// Neither the order nor a renaming is a change to approve.
		b.post(form, 200, "path", "/Cloud", "except", "sub/2025", "except", "rh/RH")
		contains(t, b.post(form, 200, "path", "/Cloud", "except", "rh/Social", "except", "sub/2025"), "Aucun changement.")

		contains(t, b.post(form, 200, "path", "/Cloud"), "Exclure des dossiers")
		if m := e.head("/Cloud"); m.ExcludeFolders != nil {
			t.Errorf("%+v", m)
		}
		b.approve()
		e.steps()
		expect(t, search("tacite"), "/Cloud/2025/bail.md", "/Contrats/atlas.md")

		// Only the folders of a mounted drive can be opened.
		for _, id := range []string{"out", "top", "absent", "bail"} {
			b.get(form+"?path=/Cloud&at="+id, 404)
		}
		b.get(form+"?path=/Absent", 400)
		b.post(form, 400, "path", "/Cloud", "except", "f/")
	})
}

// Deleting a folder must not take away one that nobody sees in it.
func TestDeleteFolderKeepsExcludedOnes(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		f.do(func() {
			f.nodes["deep"] = &node{id: "deep", parent: "sub", name: "Baux", folder: true}
			f.nodes["kept"] = &node{id: "kept", parent: "deep", name: "Gardé", folder: true}
		})
		text := strings.Replace(writableManifest(provider), "write: true", "write: true, exclude_folders: [{id: kept, path: /2025/Baux/Gardé}]", 1)
		e.commit(manifest.FileName, text)
		e.approve(text)
		e.steps()
		b := openConsole(e)
		b.login(e)
		cs, _ := e.connect(control.Scopes...)
		list, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": roots(t, cs)["/Cloud"].ID})
		at := slices.IndexFunc(list.Entries, func(en service.Entry) bool { return en.Name == "2025" })
		if at < 0 {
			t.Fatalf("%+v", list)
		}
		in := args{"folder_id": list.Entries[at].ID, "recursive": true}
		if _, code := call[service.WriteResult](t, cs, "delete_folder", in); code != service.CodePolicyDenied {
			t.Errorf("%q", code)
		}
		for _, id := range []string{"sub", "deep"} {
			contains(t, b.post("/spaces/atlas/delete", 400, "path", "/Cloud", "item", id, "folder", "1"), "contient un dossier exclu")
		}
		b.post("/spaces/atlas/delete", 404, "path", "/Cloud", "item", "kept", "folder", "1")
		if c := f.takeChanges(); len(c) > 0 {
			t.Errorf("changes %v", c)
		}
		// Once it is elsewhere, nothing holds the others back.
		f.do(func() { f.nodes["kept"].parent = "out" })
		b.post("/spaces/atlas/delete", 200, "path", "/Cloud", "item", "deep", "folder", "1")
		if _, code := call[service.WriteResult](t, cs, "delete_folder", in); code != "" {
			t.Error(code)
		}
		if c := f.takeChanges(); len(c) != 2 {
			t.Errorf("changes %v", c)
		}
	})
}

func TestRemoveDrive(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		e.commit(manifest.FileName, cloudManifest(provider, ""))
		b := openConsole(e)
		b.login(e)
		remove := func(p string) string {
			t.Helper()
			return b.post("/spaces/atlas/root/remove", 200, "path", p)
		}
		// Never approved: the owner goes on in the folder that held it.
		b.post("/spaces/atlas/new-folder", 200, "in", "", "name", "Notes", "kind", "local")
		page := b.post("/spaces/atlas/new-drive", 200, "in", "/Notes", "account", "a", "folder", "out")
		contains(t, page, "Retirer ce dossier de l'espace ?", "Aucun fichier du drive n'est supprimé", `action="/spaces/atlas/root/remove"`)
		page = remove("/Notes/Personnel")
		contains(t, page, "« Personnel » est retiré de l'espace", "Ce dossier est vide")
		lacks(t, page, "jusqu'à votre approbation")
		b.get("/spaces/atlas/files/Notes/Personnel", 404)
		// Inside of the drive, a folder is deleted, not removed from the workspace.
		lacks(t, b.get("/spaces/atlas/files/Cloud?item=sub", 200), "Retirer ce dossier")

		// Approved: assistants lose it with the approval.
		contains(t, remove("/Cloud"), "« Cloud » est retiré de l'espace", "jusqu'à votre approbation ci-dessous", "Approuver ces droits")
		b.get("/spaces/atlas/files/Cloud", 404)
		expect(t, search("tacite"), "/Cloud/2025/bail.md")
		b.approve() // Of the whole workspace too, /Contrats included.
		e.sync()
		expect(t, search("tacite"), "/Contrats/atlas.md")
		e.steps()
		expect(t, search("tacite"), "/Contrats/atlas.md")
		if c := f.takeChanges(); len(c) > 0 {
			t.Errorf("changes %v", c)
		}

		// It can be added again, and removed whatever prevents to read it.
		add := func() {
			t.Helper()
			contains(t, b.post("/spaces/atlas/new-drive", 200, "in", "", "account", "a", "folder", "f", "name", "Baux"), "« Baux » est ajouté")
		}
		const offer = `name="path" value="/Baux">`
		broken := func(want int, message string) {
			t.Helper()
			for _, at := range []string{"/files/Baux", "/root/except?path=/Baux"} {
				contains(t, b.get("/spaces/atlas"+at, want), message, offer, "Retirer de l'espace")
			}
			contains(t, remove("/Baux"), "« Baux » est retiré de l'espace")
		}
		add()
		f.do(func() { f.nodes["f"].removed = true })
		broken(404, "n'existe plus")
		f.do(func() { f.nodes["f"].removed = false })
		add()
		if err := e.store.RemoveAccount(t.Context(), "a"); err != nil {
			t.Fatal(err)
		}
		broken(200, "n'est pas connecté")
		connectAccount(t, e, provider)
		add()
		f.do(func() { f.revoked = true })
		broken(200, "Reconnecter")
	})
}
