package server

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

// edit gives a file a new content, as its provider does: it keeps the former one.
func (n *node) edit(content string) {
	n.former = append(n.former, n.content)
	n.content, n.rev = content, n.rev+1
}

// versions serves the requests about former versions, for both APIs.
func (f *fakeCloud) versions(w http.ResponseWriter, r *http.Request, reply func(int, any)) bool {
	current, _ := time.Parse(time.RFC3339, day)
	date := func(n *node, i int) string { // One hour apart.
		return current.Add(time.Duration(i-len(n.former)) * time.Hour).Format(time.RFC3339)
	}
	size := func(n *node, i int) int { return len(append(slices.Clone(n.former), n.content)[i]) }
	native := func(n *node) bool { return strings.HasPrefix(n.mime, "application/vnd.google-apps.") }

	if m := regexp.MustCompile(`^/export/(\w+)/(\d+)$`).FindStringSubmatch(r.URL.Path); m != nil {
		http.Redirect(w, r, f.cdn.URL+"/"+m[1]+"@"+m[2], http.StatusFound)
		return true
	}
	m := regexp.MustCompile(`^/(google/files|graph/drives/d1/items)/(\w+)/(revisions|versions)(?:/([^/]+))?(/content)?$`).FindStringSubmatch(r.URL.Path)
	if m == nil {
		return false
	}
	n := f.nodes[m[2]]
	if n == nil || n.removed {
		reply(404, nil)
		return true
	}
	google := m[3] == "revisions"
	if m[4] == "" {
		list := []args{}
		for i := range len(n.former) + 1 {
			who := args{"displayName": fmt.Sprintf("Auteur %d", i)}
			if !google { // Newest first.
				list = slices.Insert(list, 0, args{"id": fmt.Sprintf("%d.0", i+1), "lastModifiedDateTime": date(n, i), "size": size(n, i), "lastModifiedBy": args{"user": who}})
				continue
			}
			v := args{"id": fmt.Sprintf("%s-r%d", n.id, i), "modifiedTime": date(n, i), "lastModifyingUser": who}
			if !native(n) {
				v["size"] = strconv.Itoa(size(n, i))
			}
			list = append(list, v)
		}
		if !google {
			reply(200, args{"value": list})
			return true
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("pageToken")) // Two per page.
		out := args{"revisions": list[from:min(from+2, len(list))]}
		if from+2 < len(list) {
			out["nextPageToken"] = strconv.Itoa(from + 2)
		}
		reply(200, out)
		return true
	}
	i := -1
	if google {
		_, _ = fmt.Sscanf(strings.TrimPrefix(m[4], n.id), "-r%d", &i)
	} else {
		_, _ = fmt.Sscanf(m[4], "%d.0", &i)
		i--
	}
	switch {
	case i < 0 || i >= len(n.former):
		f.t.Errorf("content of the current version asked as a former one: %s", r.URL.Path)
		reply(400, nil)
	case f.erased && google:
		reply(403, args{"error": args{"errors": []args{{"reason": "cannotDownloadRevision"}}}})
	case f.erased:
		reply(404, args{"error": args{"code": "itemNotFound"}})
	case google && native(n):
		reply(200, args{"exportLinks": args{"text/plain": fmt.Sprintf("%s/export/%s/%d", f.api.URL, n.id, i)}})
	case google && r.URL.Query().Get("alt") != "media":
		reply(200, args{})
	default:
		f.download(w, r, fmt.Sprintf("%s@%d", n.id, i))
	}
	return true
}

func versionsOf(t *testing.T, cs *mcp.ClientSession, id string) []service.VersionInfo {
	t.Helper()
	res, code := call[service.VersionsResult](t, cs, "list_versions", args{"id": id})
	if code != "" || res.NextCursor != nil || len(res.Warnings) > 0 {
		t.Fatalf("%s %+v", code, res)
	}
	for i, v := range res.Versions {
		if v.Current != (i == 0) || v.Version == "" || v.ModifiedAt == "" || i > 0 && v.ModifiedAt > res.Versions[i-1].ModifiedAt {
			t.Errorf("version %d: %+v", i, v)
		}
	}
	return res.Versions
}

// The history of a file is the same, whatever the storage.
func TestVersionsEverywhere(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, _ := e.connect(control.Scopes...)
		texts := []string{"titre\nun\nfin\n", "titre\ndeux\nfin\n", "titre\ndeux\nfin\nannexe\n"}
		file, code := call[service.WriteResult](t, cs, "create_file", args{"folder_id": roots(t, cs)[root].ID, "name": "suivi [1].md", "content": texts[0]})
		written := []string{file.Version}
		for _, text := range texts[1:] {
			if code != "" {
				t.Fatal(code)
			}
			file, code = call[service.WriteResult](t, cs, "update_file", args{"id": file.ID, "version": file.Version, "content": text})
			written = append(written, file.Version)
		}
		list := versionsOf(t, cs, file.ID)
		if len(list) != 3 {
			t.Fatalf("%+v", list)
		}
		for i, v := range list {
			text := texts[2-i]
			// OneDrive does not name former versions as it did when they were current.
			if (i == 0 || f == nil || strings.Contains(t.Name(), manifest.ProviderGoogleDrive)) && v.Version != written[2-i] {
				t.Errorf("version %d is not the one written: %+v", i, v)
			}
			if v.Size == nil || *v.Size != int64(len(text)) {
				t.Errorf("size of version %d: %+v", i, v)
			}
			doc, code := call[service.VersionText](t, cs, "read_version", args{"id": file.ID, "version": v.Version})
			if code != "" || doc.Text != text || doc.Version != v.Version || doc.Current != v.Current || doc.View != "text" || doc.Truncated ||
				doc.Title != "suivi [1].md" || doc.URL == "" || doc.Locator.LineStart != 1 || doc.Locator.LineEnd != strings.Count(text, "\n") {
				t.Errorf("version %d: %s %+v", i, code, doc)
			}
		}

		compare := func(in args, want string) service.VersionText {
			t.Helper()
			in["id"], in["view"] = file.ID, "diff"
			doc, code := call[service.VersionText](t, cs, "read_version", in)
			if code != want {
				t.Fatalf("%v: %q, want %q", in, code, want)
			}
			return doc
		}
		doc := compare(args{"version": list[1].Version}, "")
		if doc.Text != "@@ -1,3 +1,3 @@\n titre\n-un\n+deux\n fin\n" || *doc.Added != 1 || *doc.Removed != 1 || doc.CompareTo != list[2].Version || doc.Locator != nil {
			t.Errorf("%+v", doc)
		}
		doc = compare(args{"version": list[0].Version, "compare_to": list[2].Version}, "")
		if doc.Text != "@@ -1,3 +1,4 @@\n titre\n-un\n+deux\n fin\n+annexe\n" || *doc.Added != 2 || !doc.Current {
			t.Errorf("%+v", doc)
		}
		if doc = compare(args{"version": list[0].Version, "compare_to": list[0].Version}, ""); doc.Text != "" || *doc.Added != 0 {
			t.Errorf("%+v", doc)
		}
		compare(args{"version": list[2].Version}, service.CodeInvalidArgument) // Nothing before.
		compare(args{"version": list[0].Version, "compare_to": "x"}, service.CodeVersionUnavailable)
		for _, c := range []struct {
			in   args
			want string
		}{
			{args{"id": file.ID, "version": "x"}, service.CodeVersionUnavailable},
			{args{"id": file.ID, "version": list[0].Version, "view": "autre"}, service.CodeInvalidArgument},
			{args{"id": file.ID, "version": list[0].Version, "compare_to": list[1].Version}, service.CodeInvalidArgument},
			{args{"id": file.ID, "version": list[0].Version, "cursor": "x"}, service.CodeInvalidArgument},
			{args{"id": "doc_x", "version": list[0].Version}, service.CodeNotFound},
		} {
			if _, code := call[service.VersionText](t, cs, "read_version", c.in); code != c.want {
				t.Errorf("%v: %q, want %q", c.in, code, c.want)
			}
		}

		// Everything can be read piece by piece.
		in, whole := args{"id": file.ID, "version": list[1].Version, "view": "diff", "max_chars": 7}, ""
		for {
			part, code := call[service.VersionText](t, cs, "read_version", in)
			if code != "" || part.Truncated != (part.NextCursor != nil) {
				t.Fatalf("%s %+v", code, part)
			}
			if whole += part.Text; part.NextCursor == nil {
				break
			}
			in["cursor"] = *part.NextCursor
		}
		if whole != "@@ -1,3 +1,3 @@\n titre\n-un\n+deux\n fin\n" {
			t.Errorf("%q", whole)
		}
		page, _ := call[service.VersionsResult](t, cs, "list_versions", args{"id": file.ID, "limit": 2})
		if len(page.Versions) != 2 || page.NextCursor == nil || !page.Comparable {
			t.Fatalf("%+v", page)
		}
		last, code := call[service.VersionsResult](t, cs, "list_versions", args{"id": file.ID, "limit": 2, "cursor": *page.NextCursor})
		if code != "" || len(last.Versions) != 1 || last.NextCursor != nil || last.Versions[0].Version != list[2].Version || last.Versions[0].Current {
			t.Errorf("%s %+v", code, last)
		}

		// A new version shifts the pages. The former ones remain readable.
		if _, code := call[service.WriteResult](t, cs, "update_file", args{"id": file.ID, "version": file.Version, "content": "autre\n"}); code != "" {
			t.Fatal(code)
		}
		if _, code := call[service.VersionsResult](t, cs, "list_versions", args{"id": file.ID, "limit": 2, "cursor": *page.NextCursor}); code != service.CodeCursorExpired {
			t.Error(code)
		}
		if doc, code := call[service.VersionText](t, cs, "read_version", args{"id": file.ID, "version": list[2].Version}); code != "" || doc.Text != texts[0] {
			t.Errorf("%s %+v", code, doc)
		}
	})
}

// The history gives nothing that the current files would not.
func TestVersionsRights(t *testing.T) {
	e := setup(t)
	e.commit("Noms/reconduction.md", "autre texte")
	e.commit("Contrats/RH/paie.md", "reconduction secrète, revue")
	// A file taken out of an excluded folder starts a new history.
	e.git("mv", "Contrats/RH/paie.md", "Contrats/paie.md")
	e.commit("Contrats/paie.md", "publiable")
	e.commit("Contrats/logo.png", "PNG")
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	rs := roots(t, cs)
	id := func(root, name string) string {
		t.Helper()
		res, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": rs[root].ID, "limit": 100})
		for _, en := range res.Entries {
			if en.Name == name {
				return en.ID
			}
		}
		t.Fatalf("no %s in %+v", name, res)
		return ""
	}
	secret := strings.TrimSpace(e.git("rev-parse", "HEAD~3:Contrats/RH/paie.md"))
	paie := id("/Contrats", "paie.md")
	list := versionsOf(t, cs, paie)
	for _, v := range list {
		if doc, code := call[service.VersionText](t, cs, "read_version", args{"id": paie, "version": v.Version}); code != "" || strings.Contains(doc.Text, "secrète") {
			t.Errorf("%s %+v", code, doc)
		}
	}
	if len(list) != 1 {
		t.Errorf("%+v", list)
	}
	atlas, noms := id("/Contrats", "atlas.md"), id("/Noms", "reconduction.md")
	for _, c := range []struct{ id, version, want string }{
		{atlas, secret, service.CodeVersionUnavailable}, // A blob of another file.
		{atlas, "HEAD", service.CodeVersionUnavailable},
		{noms, "x", service.CodePolicyDenied},
		{e.srv.indexes["atlas"].PathID("/Contrats/RH/paie.md", false), secret, service.CodeNotFound},
		{e.srv.indexes["atlas"].PathID("/Prive/journal.md", false), "x", service.CodeNotFound},
		{e.srv.indexes["atlas"].PathID("/Ventes/clients.csv", false), "x", service.CodeNotFound},
		{rs["/Contrats"].ID, "x", service.CodeNotFound},
	} {
		if _, code := call[service.VersionText](t, cs, "read_version", args{"id": c.id, "version": c.version}); code != c.want {
			t.Errorf("read %s: %q, want %q", c.id, code, c.want)
		}
		if c.id == atlas {
			continue
		}
		if _, code := call[service.VersionsResult](t, cs, "list_versions", args{"id": c.id}); code != c.want {
			t.Errorf("list %s: %q, want %q", c.id, code, c.want)
		}
	}
	// A file without text has versions, but nothing to read or compare.
	logo := id("/Contrats", "logo.png")
	res, _ := call[service.VersionsResult](t, cs, "list_versions", args{"id": logo})
	if len(res.Versions) != 1 || res.Comparable {
		t.Fatalf("%+v", res)
	}
	for view, want := range map[string]string{"text": service.CodeSourceUnavailable, "diff": service.CodeInvalidArgument} {
		if _, code := call[service.VersionText](t, cs, "read_version", args{"id": logo, "version": res.Versions[0].Version, "view": view, "compare_to": map[string]string{"diff": res.Versions[0].Version}[view]}); code != want {
			t.Errorf("%s: %q, want %q", view, code, want)
		}
	}
}

func TestDriveVersions(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		google := provider == manifest.ProviderGoogleDrive
		f.set("bail", func(n *node) { n.edit("# Bail\nRésiliation expresse.\n") })
		f.set("scan2", func(n *node) { n.parent, n.name, n.mime = "f", "Exposé", "application/vnd.google-apps.presentation" })
		f.set("scan2", func(n *node) { n.edit("plan\nun\n"); n.edit("plan\ndeux\n") })
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		hit := func(query string) service.Hit {
			t.Helper()
			res, _ := call[service.SearchResult](t, cs, "search", args{"query": query})
			if len(res.Results) != 1 {
				t.Fatalf("%s: %+v", query, res)
			}
			return res.Results[0]
		}
		bail := hit("bail")
		list := versionsOf(t, cs, bail.ID)
		if len(list) != 2 || list[0].Version != bail.Version {
			t.Fatalf("%+v %+v", list, bail)
		}
		diff := func(id, version string) (service.VersionText, string) {
			return call[service.VersionText](t, cs, "read_version", args{"id": id, "version": version, "view": "diff"})
		}
		if doc, code := diff(bail.ID, list[0].Version); code != "" || !strings.Contains(doc.Text, "-Tacite reconduction annuelle.\n+Résiliation expresse.\n") {
			t.Errorf("%s %+v", code, doc)
		}
		if google { // The former versions of native documents are exported.
			doc := hit("deux plan")
			native := versionsOf(t, cs, doc.ID)
			if len(native) != 3 || native[0].Size != nil {
				t.Fatalf("%+v", native)
			}
			if doc, code := diff(doc.ID, native[0].Version); code != "" || doc.Text != "@@ -1,2 +1,2 @@\n plan\n-un\n+deux\n" {
				t.Errorf("%s %+v", code, doc)
			}
		}

		// Replaced while it is read: the text may not be that of the version.
		f.do(func() { f.afterDownload = func() { f.nodes["bail"].edit("remplacé") } })
		if _, code := call[service.VersionText](t, cs, "read_version", args{"id": bail.ID, "version": list[0].Version}); code != service.CodeVersionUnavailable {
			t.Error(code)
		}
		list = versionsOf(t, cs, bail.ID)
		f.do(func() { f.erased = true })
		want := service.CodeVersionUnavailable
		if google {
			want = service.CodeSourceUnavailable
		}
		if _, code := diff(bail.ID, list[0].Version); code != want {
			t.Errorf("%q, want %q", code, want)
		}
		if doc, code := call[service.VersionText](t, cs, "read_version", args{"id": bail.ID, "version": list[0].Version}); code != "" || doc.Text != "remplacé" {
			t.Errorf("%s %+v", code, doc)
		}

		// What the index still holds does not matter: the place of the file is
		// checked with the provider.
		for name, change := range map[string]func(){
			"excluded": func() { f.nodes["bail"].parent = "rh" },
			"outside":  func() { f.nodes["bail"].parent = "out" },
			"removed":  func() { f.nodes["bail"].removed = true },
		} {
			f.do(change)
			if _, code := call[service.VersionsResult](t, cs, "list_versions", args{"id": bail.ID}); code != service.CodeNotFound {
				t.Errorf("%s: %q", name, code)
			}
		}
		f.do(func() { f.revoked = true })
		if _, code := call[service.VersionsResult](t, cs, "list_versions", args{"id": bail.ID}); code != service.CodeSourceUnavailable {
			t.Error(code)
		}
	})
}

func TestVersionLimits(t *testing.T) {
	e := setup(t)
	line := strings.Repeat("é", 99) + "\n"
	e.commit("Contrats/gros.txt", strings.Repeat(line, 9_000))
	e.commit("Contrats/gros.txt", strings.Repeat(line, 11_000)) // More than what is compared.
	e.commit("Contrats/crlf.txt", strings.Repeat("\"<a>\"\r\n", 6000))
	e.commit("Contrats/crlf.txt", strings.Repeat("\"<a>\"\n", 6000))
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	id := func(p string) string { return e.srv.indexes["atlas"].PathID(p, false) }
	gros := versionsOf(t, cs, id("/Contrats/gros.txt"))
	if _, code := call[service.VersionText](t, cs, "read_version", args{"id": id("/Contrats/gros.txt"), "version": gros[0].Version, "view": "diff"}); code != service.CodeLimitExceeded {
		t.Error(code)
	}
	doc, code := call[service.VersionText](t, cs, "read_version", args{"id": id("/Contrats/gros.txt"), "version": gros[1].Version})
	if code != "" || !doc.Truncated || doc.Current || len([]rune(doc.Text)) != service.MaxChars || doc.Locator.LineEnd != service.MaxChars/100 {
		t.Errorf("%s %+v", code, doc.Locator)
	}
	in := args{"id": id("/Contrats/gros.txt"), "version": gros[1].Version, "cursor": *doc.NextCursor}
	if next, code := call[service.VersionText](t, cs, "read_version", in); code != "" || next.Locator.LineStart != service.MaxChars/100+1 {
		t.Errorf("%s %+v", code, next.Locator)
	}
	// Escaped characters reduce the size of an answer, without loss.
	crlf := versionsOf(t, cs, id("/Contrats/crlf.txt"))
	in, whole := args{"id": id("/Contrats/crlf.txt"), "version": crlf[0].Version, "view": "diff"}, ""
	for {
		doc, code := call[service.VersionText](t, cs, "read_version", in)
		if code != "" {
			t.Fatal(code)
		}
		if whole += doc.Text; doc.NextCursor == nil {
			break
		}
		in["cursor"] = *doc.NextCursor
	}
	if whole != "@@ -1,6000 +1,6000 @@\n"+strings.Repeat("-\"<a>\"\r\n", 6000)+strings.Repeat("+\"<a>\"\n", 6000) {
		t.Errorf("%d characters", len(whole))
	}
}

func TestConsoleHistory(t *testing.T) {
	e := setup(t)
	e.commitIn("/Été/suivi [1].md", "# Suivi\n\nun <b>\n")
	e.commitIn("/Été/suivi [1].md", "# Suivi\n\ndeux <script>\n")
	e.commitIn("/Été/suivi [1].md", "# Suivi\n\ntrois\n")
	e.commitIn("/Été/logo.png", "PNG un")
	e.commitIn("/Été/logo.png", "PNG deux")
	b := openConsole(e)
	b.login(e)
	at := "/%C3%89t%C3%A9/suivi%20%5B1%5D.md"
	history := extractOne(t, b.get("/spaces/atlas/files"+at, 200), `href="(/spaces/atlas/history/[^"]+)">`)
	page := b.get(history, 200)
	// The last change comes first.
	contains(t, page, "3 versions", "Actuelle", "essai", "GitDrive", "<del>deux <script></del>", "<ins>trois</ins>", "1 ligne ajoutée", "Changements", "Contenu", "Source",
		`href="/spaces/atlas/files`+at+`"`)
	lacks(t, page, "Écart avec l'actuelle", "un <b>")
	links := regexp.MustCompile(`<li><a href="([^"]+)"`).FindAllStringSubmatch(page[strings.Index(page, `aria-label="Versions"`):], -1)
	if len(links) != 3 {
		t.Fatalf("%q", links)
	}
	contains(t, b.get(links[1][1], 200), "<del>un <b></del>", "<ins>deux <script></ins>", "Écart avec l'actuelle")
	contains(t, b.get(links[1][1]+"&view=since", 200), "<del>deux <script></del>", "<ins>trois</ins>")
	oldest := b.get(links[2][1], 200) // Nothing before it: its content is shown.
	contains(t, oldest, `<article class="panel markdown">`, "Écart avec l'actuelle")
	lacks(t, oldest, ">Changements<", "deux")
	contains(t, b.get(links[2][1]+"&view=changes", 200), `<article class="panel markdown">`)
	contains(t, b.get(links[2][1]+"&view=source", 200), `<pre class="code">`, "un <b>")

	raw := extractOne(t, oldest, `href="(/spaces/atlas/raw/[^"]+)" download`)
	res, body := b.raw(raw, "", 200)
	if body != "# Suivi\n\nun <b>\n" || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("%q %v", body, res.Header)
	}
	page = b.get("/spaces/atlas/history/%C3%89t%C3%A9/logo.png?version="+strings.TrimSpace(e.git("rev-parse", "HEAD~1")), 200)
	res, body = b.raw(extractOne(t, page, `<img src="([^"]+)"`), "", 200)
	if isolated(t, res, "image/png"); body != "PNG un" {
		t.Errorf("%q", body)
	}
	lacks(t, page, ">Changements<", ">Source<")

	// A commit that did not change this file is not one of its versions.
	for _, p := range []string{"/spaces/atlas/history", "/spaces/atlas/raw"} {
		b.get(p+at+"?version="+strings.TrimSpace(e.git("rev-parse", "HEAD")), 404)
		b.get(p+at+"?version=HEAD", 404)
		b.get(p+"/absent.md?version=x", 404)
	}
	b.get("/spaces/atlas/history/Contrats", 404)
	lacks(t, openConsole(e).get(history, 200), "suivi")

	e.commitIn("/bin.dat", "a\x00")
	e.commitIn("/bin.dat", "b\x00")
	contains(t, b.get("/spaces/atlas/history/bin.dat", 200), "n'est pas un texte")
	e.commitIn("/fins.txt", "a\r\nb\r\n")
	e.commitIn("/fins.txt", "a\nb")
	contains(t, b.get("/spaces/atlas/history/fins.txt", 200), "Les fins de ligne ont changé", "Sans retour à la ligne final")
	for i := range 120 { // Long, but quick to write.
		e.commitIn("/journal.txt", fmt.Sprintf("jour %d\n", i))
	}
	page = b.get("/spaces/atlas/history/journal.txt", 200)
	contains(t, page, "120 versions", "<ins>jour 119</ins>")
	page = b.get(extractOne(t, page, `href="([^"]+)">Versions plus anciennes`), 200)
	contains(t, page, "<ins>jour 69</ins>", "Versions plus récentes")
	page = b.get(extractOne(t, page, `href="([^"]+)">Versions plus anciennes`), 200)
	contains(t, page, "<ins>jour 19</ins>")
	lacks(t, page, "Versions plus anciennes")
}

func TestConsoleDriveHistory(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.commit(".gitdrive.yaml", cloudManifest(provider, "'/RH/**'"))
		f.set("bail", func(n *node) { n.edit("# Bail\nRésiliation expresse.\n") })
		f.set("img", func(n *node) { n.edit("PNG deux") })
		b := openConsole(e)
		b.login(e)
		b.get("/spaces/atlas/files/Cloud?item=bail", 200)
		page := b.get("/spaces/atlas/history/Cloud?item=bail", 200)
		contains(t, page, "2 versions", "Auteur 1", "Auteur 0", "<del>Tacite reconduction annuelle.</del>", "<ins>Résiliation expresse.</ins>", `href="/spaces/atlas/files/Cloud?item=bail"`)
		lacks(t, page, "Télécharger cette version") // As for the file.

		page = b.get("/spaces/atlas/history/Cloud?item=img", 200)
		res, body := b.raw(extractOne(t, page, `<img src="([^"]+)"`), "", 200)
		if isolated(t, res, "image/png"); body != "PNG deux" {
			t.Errorf("%q", body)
		}
		links := regexp.MustCompile(`<li><a href="([^"]+)"`).FindAllStringSubmatch(page[strings.Index(page, `aria-label="Versions"`):], -1)
		former := links[1][1]
		first := extractOne(t, b.get(former, 200), `<img src="([^"]+)"`)
		if _, body := b.raw(first, "", 200); body != "PNG" {
			t.Errorf("%q", body)
		}
		if _, body := b.raw(first, "bytes=1-", 206); body != "NG" {
			t.Errorf("%q", body)
		}
		f.do(func() { f.erased = true })
		want := "n'a pas conservé cette version"
		if provider == manifest.ProviderGoogleDrive {
			want = "Google ne donne que les anciennes versions marquées"
		}
		contains(t, b.get(former, 200), want)
		contains(t, b.get("/spaces/atlas/history/Cloud?item=bail", 200), want)
		contains(t, b.get("/spaces/atlas/history/Cloud?item=bail&view=content", 200), "Résiliation expresse.")
		for _, id := range []string{"journal", "sub", "f", "absent"} { // Outside of the mount, or not a file.
			b.get("/spaces/atlas/history/Cloud?item="+url.QueryEscape(id), 404)
		}
		b.get("/spaces/atlas/raw/Cloud?version=x&item=img", 404)
	})
}
