package server

import (
	"net/url"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

// accountsAddress is where the left column of a page leads to the accounts.
func accountsAddress(t *testing.T, page string) string {
	t.Helper()
	left, _ := explorerColumns(t, page)
	return extractOne(t, left, `href="(/accounts[^"]*)"`)
}

func TestAccountsKeepExplorer(t *testing.T) {
	e := setup(t)
	b := openConsole(e)
	b.login(e)
	const at = "/spaces/atlas/files/Contrats"

	// From a folder, a file or another section, the tree stays where it was.
	for from, open := range map[string]bool{at: true, at + "/atlas.md": true, "/spaces/atlas": false, "/spaces/atlas/sharing": false, "/spaces/atlas/search?q=x": false} {
		address := accountsAddress(t, b.get(from, 200))
		left, right := explorerColumns(t, b.get(address, 200))
		contains(t, left, `href="/spaces/atlas#here"`, `href="`+at+`#here"`, `href="/spaces/atlas/connections"`, `href="`+address+`" aria-current="page"`)
		if strings.Contains(left, at+"/RH") != open {
			t.Errorf("%s: open folder: %v, want %v", from, !open, open)
		}
		contains(t, right, "Aucun compte connecté", "Connecter Google Drive", "Connecter OneDrive", `href="/spaces/atlas"`)
		lacks(t, right, `href="/"`)
	}

	// Without any workspace, there is nothing to keep.
	page := b.get("/accounts", 200)
	contains(t, page, "Aucun compte connecté", `ouvrir un <a href="/">espace</a>`)
	lacks(t, page, `id="nav"`)

	// The address may be stale, or forged.
	b.get("/accounts?space=absent", 404)
	for _, in := range []string{"/Absent", "/../..", "Contrats/", "/Prive&item=x", "/Cloud&item=x"} {
		left, _ := explorerColumns(t, b.get("/accounts?space=atlas&in="+in, 200))
		contains(t, left, `href="`+at+`#here"`)
	}
	contains(t, b.post("/accounts/absent/remove?space=atlas&in=/Contrats", 404), `href="/spaces/atlas">Retour`)
}

func TestAccountsKeepDriveFolder(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.commit(manifest.FileName, cloudManifest(provider, "'/RH/**'"))
		f.set("deep", func(n *node) { n.parent, n.name, n.folder = "sub", "Archives", true })
		b := openConsole(e)
		b.login(e)
		const at = "/spaces/atlas/files/Cloud"
		address := accountsAddress(t, b.get(at+"?item=deep", 200))
		f.takeReads()
		page := b.get(address, 200)
		left, right := explorerColumns(t, page)
		contains(t, left, `href="`+at+`#here"`, `href="`+at+`?item=sub#here"`, `href="`+at+`?item=deep#here"`, "Archives")
		contains(t, right, "lecture et écriture", "Reconnecter")
		if reads := f.takeReads(); len(reads) != 0 {
			t.Errorf("unexpected drive listings: %v", reads)
		}
		// A file is not in the tree: its folder is.
		left, _ = explorerColumns(t, b.get(accountsAddress(t, b.get(at+"?item=bail", 200)), 200))
		contains(t, left, `href="`+at+`?item=sub#here"`)
		lacks(t, left, "bail")
		// Nor is anything outside of the mounted folder.
		left, _ = explorerColumns(t, b.get("/accounts?space=atlas&in=/Cloud&item=journal", 200))
		contains(t, left, `href="`+at+`#here"`)
		lacks(t, left, `href="`+at+`?item=`)

		// Each step of a connection keeps it too, in and behind the modal.
		page = b.get(extractOne(t, right, `href="(/accounts/connect[^"]*alias=[^"]*)">Reconnecter`), 200)
		contains(t, page, "<dialog open", "<main inert", "Reconnecter", `class="button ghost icon-only" href="`+address+`"`, at+"?item=deep")
		contains(t, b.post("/accounts/finish", 400, "address", "faux"), "<main inert", at+"?item=deep")
		u, _ := url.Parse(extractOne(t, page, `(https://login[^"]+)`))
		page = b.post("/accounts/finish", 200, "address", u.Query().Get("redirect_uri")+"?code=code&state="+u.Query().Get("state"))
		left, right = explorerColumns(t, page)
		contains(t, left, at+"?item=deep", `href="`+address+`" aria-current="page"`)
		contains(t, right, "Compte connecté")

		// The page still opens when the drive does not, without losing the folder.
		f.do(func() { f.revoked = true })
		page = b.get(address, 200)
		left, right = explorerColumns(t, page)
		contains(t, left, `href="`+at+`#here"`, `href="`+address+`" aria-current="page"`)
		contains(t, right, "Reconnecter")
		left, right = explorerColumns(t, b.post(extractOne(t, right, `action="(/accounts/[^"]+/remove[^"]*)"`), 200))
		contains(t, left, `href="`+at+`#here"`, `href="`+address+`" aria-current="page"`)
		contains(t, right, "Compte retiré", "Aucun compte connecté")
	})
}
