package server

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

// change serves the requests that change the drive, for both APIs.
func (f *fakeCloud) change(w http.ResponseWriter, r *http.Request, reply func(int, any)) {
	body, _ := io.ReadAll(r.Body)
	if f.refuse != 0 && f.accept > 0 {
		f.accept--
	} else if f.refuse != 0 {
		reply(f.refuse, nil)
		f.refuse = 0
		return
	}
	f.changes = append(f.changes, r.Method+" "+r.URL.Path)
	show := func(n *node) {
		f.log = append(f.log, n.id)
		if f.lost {
			f.lost = false
			reply(502, nil)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/graph") {
			reply(200, f.graphItem(n, false))
			return
		}
		reply(200, f.googleFile(n))
	}
	add := func(parent, name string, folder bool, content []byte) {
		if f.nodes[parent] == nil || !f.nodes[parent].folder {
			reply(404, nil)
			return
		}
		n := &node{id: fmt.Sprintf("new%d", len(f.nodes)), parent: parent, name: name, folder: folder, content: string(content)}
		f.nodes[n.id] = n
		show(n)
	}
	var meta struct {
		Name, MimeType  string
		Parents         []string
		ParentReference struct{ ID string }
		Folder          *struct{}
		Trashed         bool
	}
	if p, ok := strings.CutPrefix(r.URL.Path, "/graph/drives/d1/items/"); ok {
		if m := regexp.MustCompile(`^(\w+):/(.+):/content$`).FindStringSubmatch(p); m != nil && r.Method == http.MethodPut {
			if r.URL.Query().Get("@microsoft.graph.conflictBehavior") != "fail" {
				f.t.Error("a file could be overwritten")
			}
			add(m[1], m[2], false, body)
			return
		}
		id, op, _ := strings.Cut(p, "/")
		n := f.nodes[id]
		if n == nil {
			reply(404, nil)
			return
		}
		if r.Method == http.MethodPost && op == "children" {
			if json.Unmarshal(body, &meta) != nil || meta.Folder == nil {
				f.t.Errorf("not a folder: %s", body)
			}
			add(id, meta.Name, true, nil)
			return
		}
		if r.Header.Get("If-Match") != fmt.Sprintf(`"%s,%d"`, n.id, n.rev) {
			reply(412, nil)
			return
		}
		switch {
		case r.Method == http.MethodPatch && op == "":
			if json.Unmarshal(body, &meta) != nil || (meta.ParentReference.ID == "") == (meta.Name == "") {
				f.t.Errorf("neither a move nor a renaming: %s", body)
				reply(400, nil)
				return
			}
			if meta.Name != "" {
				for _, o := range f.nodes {
					if o != n && !o.removed && o.parent == n.parent && strings.EqualFold(o.name, meta.Name) {
						reply(409, args{"error": args{"code": "nameAlreadyExists"}})
						return
					}
				}
				n.name = meta.Name
			} else {
				n.parent = meta.ParentReference.ID
			}
			show(n)
		case r.Method == http.MethodDelete && op == "":
			n.removed = true
			f.log = append(f.log, id)
			w.WriteHeader(204)
		case r.Method == http.MethodPut && op == "content":
			n.edit(string(body))
			show(n)
		default:
			reply(405, nil)
		}
		return
	}
	id := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	n := f.nodes[id]
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/upload/files":
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		parts := multipart.NewReader(strings.NewReader(string(body)), params["boundary"])
		first, err := parts.NextPart()
		if err == nil {
			err = json.NewDecoder(first).Decode(&meta)
		}
		second, err2 := parts.NextPart()
		if err != nil || err2 != nil || len(meta.Parents) != 1 {
			f.t.Errorf("%v %v %+v", err, err2, meta)
			reply(400, nil)
			return
		}
		content, _ := io.ReadAll(second)
		add(meta.Parents[0], meta.Name, false, content)
	case r.Method == http.MethodPost && id == "copy":
		src := f.nodes[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/google/files/"), "/copy")]
		if json.Unmarshal(body, &meta) != nil || len(meta.Parents) != 1 || src == nil || src.removed || src.folder {
			f.t.Errorf("not the copy of a file: %s %s", r.URL.Path, body)
			reply(400, nil)
			return
		}
		cp := *src
		cp.id, cp.parent, cp.name = fmt.Sprintf("new%d", len(f.nodes)), meta.Parents[0], meta.Name
		f.nodes[cp.id] = &cp
		if f.duringCopy != nil {
			f.duringCopy()
			f.duringCopy = nil
		}
		show(&cp)
	case r.Method == http.MethodPost && r.URL.Path == "/google/files":
		if json.Unmarshal(body, &meta) != nil || !strings.HasSuffix(meta.MimeType, ".folder") {
			f.t.Errorf("not a folder: %s", body)
		}
		add(meta.Parents[0], meta.Name, true, nil)
	case r.Method != http.MethodPatch || n == nil:
		reply(404, nil)
	case r.URL.Query().Get("addParents") != "":
		if r.URL.Query().Get("removeParents") != n.parent {
			reply(412, nil)
			return
		}
		n.parent = r.URL.Query().Get("addParents")
		show(n)
	case strings.HasPrefix(r.URL.Path, "/upload/"):
		n.edit(string(body))
		show(n)
	case json.Unmarshal(body, &meta) == nil && meta.Name != "" && !meta.Trashed:
		n.name = meta.Name
		show(n)
	default:
		if string(body) != `{"trashed":true}` {
			f.t.Errorf("unexpected change %s", body)
		}
		n.removed = true
		f.log = append(f.log, id)
		reply(200, f.googleFile(n))
	}
}

func (f *fakeCloud) takeChanges() []string {
	f.Lock()
	defer f.Unlock()
	out := f.changes
	f.changes = nil
	return out
}

func writableManifest(provider string) string {
	return strings.Replace(cloudManifest(provider, "'/RH/**'"), "mcp: excerpts", "mcp: excerpts, write: true", 1)
}

const gitWritable = "version: 1\nworkspace: atlas\nmounts:\n" +
	"  - {path: /Contrats, provider: git, index: fulltext, mcp: excerpts, write: true, exclude: ['/RH/**']}\n" +
	"  - {path: /Noms, provider: git, index: fulltext, mcp: excerpts}\n"

// everyStorage runs a test against each kind of writable root. f is nil when
// the files are in a repository.
func everyStorage(t *testing.T, test func(t *testing.T, e *env, root string, f *fakeCloud)) {
	t.Run("git", func(t *testing.T) {
		e := setup(t)
		e.approve(gitWritable)
		e.sync()
		test(t, e, "/Contrats", nil)
	})
	t.Run("git_repository", func(t *testing.T) {
		e := setup(t)
		if _, err := gitrepo.Init(t.Context(), e.repo.Sub("abcdefgh").Dir, map[string]string{"README.md": "# Sub\n"}); err != nil {
			t.Fatal(err)
		}
		// Approved, but absent from the committed manifest: only the former counts.
		e.approve("version: 1\nworkspace: atlas\nmounts:\n  - {path: /Sub, provider: git_repository, repository: abcdefgh, index: fulltext, mcp: excerpts, write: true, exclude: ['/RH/**']}\n")
		e.sync()
		test(t, e, "/Sub", nil)
	})
	t.Run("space", func(t *testing.T) {
		e := setup(t)
		e.approve("version: 1\nworkspace: atlas\nshare: {mcp: excerpts, write: true}\nmounts:\n  - {path: /RH, provider: git, mcp: \"off\"}\n")
		e.sync()
		test(t, e, "/", nil)
	})
	for _, provider := range []string{manifest.ProviderGoogleDrive, manifest.ProviderOneDrive} {
		t.Run(provider, func(t *testing.T) {
			f := newFakeCloud(t)
			e := setup(t)
			connectAccount(t, e, provider)
			e.approve(writableManifest(provider))
			e.steps()
			test(t, e, "/Cloud", f)
		})
	}
}

// The same calls have the same results, whatever the storage.
func TestWriteEverywhere(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, _ := e.connect(control.Scopes...)
		r := roots(t, cs)[root]
		if !r.Writable {
			t.Fatalf("%+v", r)
		}
		write := func(want, tool string, in args) service.WriteResult {
			t.Helper()
			out, code := call[service.WriteResult](t, cs, tool, in)
			if code != want {
				t.Fatalf("%s %v: %q, want %q", tool, in, code, want)
			}
			if want == "" && len(out.Warnings) > 0 {
				t.Errorf("%+v", out.Warnings)
			}
			return out
		}
		fetch := func(id string) (service.Document, string) {
			t.Helper()
			return call[service.Document](t, cs, "fetch", args{"id": id})
		}
		dir := write("", "create_folder", args{"folder_id": r.ID, "name": "Synthèses 100%"})
		if dir.Path != manifest.Join(root, "Synthèses 100%") {
			t.Errorf("%+v", dir)
		}
		// Everything is readable at once, and stays so after a synchronization.
		file := write("", "create_file", args{"folder_id": dir.ID, "name": "été #1.md", "content": "# Été\nchanterelle\n"})
		for range 2 {
			doc, code := fetch(file.ID)
			if code != "" || doc.Text != "# Été\nchanterelle\n" || doc.Version != file.Version || doc.Title != "été #1.md" {
				t.Fatalf("%s %+v %+v", code, doc, file)
			}
			if res, _ := call[service.SearchResult](t, cs, "search", args{"query": "chanterelle", "folder_ids": []string{dir.ID}}); len(res.Results) != 1 || res.Results[0].Path != file.Path {
				t.Errorf("%+v", res)
			}
			e.steps()
		}
		write(service.CodeAlreadyExists, "create_file", args{"folder_id": dir.ID, "name": "ÉTÉ #1.md", "content": "x"})
		write(service.CodeAlreadyExists, "create_folder", args{"folder_id": r.ID, "name": "synthèses 100%"})

		next := write("", "update_file", args{"id": file.ID, "version": file.Version, "content": "girolle\n"})
		if next.ID != file.ID || next.Version == file.Version || next.Path != file.Path {
			t.Errorf("%+v", next)
		}
		if doc, code := fetch(file.ID); code != "" || doc.Text != "girolle\n" || doc.Version != next.Version {
			t.Errorf("%s %+v", code, doc)
		}
		// A version that was not the last one read changes nothing.
		write(service.CodeVersionConflict, "update_file", args{"id": file.ID, "version": file.Version, "content": "perdu"})
		write(service.CodeVersionConflict, "delete_file", args{"id": file.ID, "version": file.Version})
		write("", "delete_file", args{"id": file.ID, "version": next.Version})
		if _, code := fetch(file.ID); code != service.CodeNotFound {
			t.Error(code)
		}
		e.steps()
		if list, code := call[service.ListResult](t, cs, "list_files", args{"folder_id": dir.ID}); code != "" ||
			slices.ContainsFunc(list.Entries, func(en service.Entry) bool { return en.Name == "été #1.md" }) {
			t.Errorf("%s %+v", code, list)
		}

		// A folder is deleted alone if it is empty, with all it holds if asked.
		sub := write("", "create_folder", args{"folder_id": dir.ID, "name": "a"})
		deep := write("", "create_file", args{"folder_id": sub.ID, "name": "girolle.md", "content": "girolle\n"})
		void := write("", "create_folder", args{"folder_id": sub.ID, "name": "vide"})
		if out := write("", "delete_folder", args{"folder_id": void.ID}); out.ID != void.ID || out.Path != void.Path || out.Version != "" {
			t.Errorf("%+v, want %+v", out, void)
		}
		write(service.CodeNotFound, "delete_folder", args{"folder_id": void.ID})
		write(service.CodeInvalidArgument, "delete_folder", args{"folder_id": dir.ID})
		if _, code := fetch(deep.ID); code != "" {
			t.Errorf("refused, but %s", code)
		}
		// Nothing tells that a folder holds what is hidden, but it is kept.
		if f != nil {
			f.takeChanges()
			parent := lastID(f, "a")
			f.set("cache", func(n *node) { n.parent, n.name, n.content = parent, ".env", "x" })
		} else {
			e.commitIn(sub.Path+"/.env", "x")
		}
		for _, id := range []string{sub.ID, dir.ID} {
			write(service.CodePolicyDenied, "delete_folder", args{"folder_id": id, "recursive": true})
		}
		write(service.CodePolicyDenied, "delete_folder", args{"folder_id": r.ID, "recursive": true})
		write(service.CodeNotFound, "delete_folder", args{"folder_id": "fld_x", "recursive": true})
		write(service.CodeNotFound, "delete_folder", args{"folder_id": deep.ID, "recursive": true})
		if f != nil {
			if c := f.takeChanges(); len(c) > 0 {
				t.Errorf("refused requests changed the drive: %v", c)
			}
			f.set("cache", func(n *node) { n.removed = true })
		} else {
			e.commitIn(sub.Path+"/.env", "")
		}
		write("", "delete_folder", args{"folder_id": dir.ID, "recursive": true})
		if f != nil {
			if c := f.takeChanges(); len(c) != 1 {
				t.Errorf("changes %v", c)
			}
		}
		for range 2 {
			if _, code := fetch(deep.ID); code != service.CodeNotFound {
				t.Errorf("file of a deleted folder: %q", code)
			}
			for _, id := range []string{dir.ID, sub.ID} {
				if _, code := call[service.ListResult](t, cs, "list_files", args{"folder_id": id}); code != service.CodeNotFound {
					t.Errorf("deleted folder: %q", code)
				}
			}
			e.steps()
		}

		// An empty text is a text.
		write("", "create_file", args{"folder_id": r.ID, "name": "vide.txt", "content": ""})
		if f != nil {
			f.takeChanges()
		}
		for _, name := range []string{"", ".", "..", "a/b.md", `a\b.md`, ".git", ".gitdrive.yaml", ".env", ".gitkeep", "RH", "rh?", "x.", " x.md", "a\nb.md",
			"cle.pem", "rapport.docx", "scan.png", strings.Repeat("a", 201)} {
			if name != "RH" { // Only the folder of that name is excluded.
				write(service.CodeInvalidArgument, "create_file", args{"folder_id": r.ID, "name": name, "content": "x"})
			}
			if name != "cle.pem" && !strings.Contains(name, ".docx") && !strings.Contains(name, ".png") {
				write(service.CodeInvalidArgument, "create_folder", args{"folder_id": r.ID, "name": name})
			}
		}
		write(service.CodeInvalidArgument, "create_file", args{"folder_id": r.ID, "name": "x.md", "content": "a\x00b"})
		write(service.CodeLimitExceeded, "create_file", args{"folder_id": r.ID, "name": "x.md", "content": strings.Repeat("a", service.MaxWriteBytes+1)})
		write(service.CodeNotFound, "create_file", args{"folder_id": "fld_x", "name": "x.md", "content": "x"})
		write(service.CodeNotFound, "create_file", args{"folder_id": next.ID, "name": "x.md", "content": "x"})
		dir = write("", "create_folder", args{"folder_id": r.ID, "name": "Autre"})
		if f != nil {
			f.takeChanges()
		}
		write(service.CodeNotFound, "update_file", args{"id": dir.ID, "version": "x", "content": "x"})
		write(service.CodeNotFound, "delete_file", args{"id": dir.ID, "version": "x"})
		if f != nil {
			if c := f.takeChanges(); len(c) > 0 {
				t.Errorf("refused requests changed the drive: %v", c)
			}
		}
	})
}

// Each of the three agreements of the owner is necessary.
func TestWriteRights(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		try := func(scopes ...string) string {
			t.Helper()
			cs, _ := e.connect(scopes...)
			r := roots(t, cs)["/Cloud"]
			_, code := call[service.WriteResult](t, cs, "create_file", args{"folder_id": r.ID, "name": "x.md", "content": "x"})
			if r.Writable != (code == "" || strings.Contains(e.policyText(), "write: true")) {
				t.Errorf("writable %v, %q", r.Writable, code)
			}
			return code
		}
		e.readOnly()
		if code := try(control.Scopes...); code != service.CodePolicyDenied { // Neither the folder...
			t.Error(code)
		}
		e.approve(writableManifest(provider))
		e.steps()
		if code := try(control.Scopes...); code != service.CodePolicyDenied { // ...nor the account.
			t.Error(code)
		}
		connectAccount(t, e, provider)
		cs, _ := e.connect(control.DefaultScopes...)
		if roots(t, cs)["/Cloud"].Writable {
			t.Error("writable without the scope")
		}
		for _, tool := range []string{"create_file", "update_file", "create_folder", "delete_file", "delete_folder", "move_items"} {
			if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args{}}); err == nil {
				t.Errorf("%s callable without content.write", tool)
			}
		}
		if c := f.takeChanges(); len(c) > 0 {
			t.Errorf("changes %v", c)
		}
		if code := try(control.Scopes...); code != "" {
			t.Error(code)
		}
	})
}

func (e *env) policyText() string {
	p, err := e.store.Policy(e.t.Context(), "atlas")
	if err != nil {
		e.t.Fatal(err)
	}
	if p.Roots()[0].Writable() {
		return "write: true"
	}
	return ""
}

// The index may be late: the drive has the last word before each change.
func TestWriteChecksTheDrive(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		e.approve(writableManifest(provider))
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		hit := func(q string) service.Hit {
			t.Helper()
			res, _ := call[service.SearchResult](t, cs, "search", args{"query": q})
			if len(res.Results) == 0 {
				t.Fatalf("%s not found", q)
			}
			return res.Results[0]
		}
		update := func(h service.Hit) string {
			t.Helper()
			_, code := call[service.WriteResult](t, cs, "update_file", args{"id": h.ID, "version": h.Version, "content": "nouveau"})
			return code
		}
		want := func(got, code string) {
			t.Helper()
			if got != code {
				t.Errorf("%q, want %q", got, code)
			}
		}
		bail := hit("tacite")
		for _, parent := range []string{"out", "rh"} { // Outside of the mount, then excluded.
			f.do(func() { f.nodes["bail"].parent = parent })
			want(update(bail), service.CodeNotFound)
		}
		f.do(func() { f.nodes["bail"].parent, f.nodes["bail"].rev = "sub", 7 })
		want(update(bail), service.CodeVersionConflict)
		f.do(func() { f.nodes["bail"].rev, f.nodes["bail"].content = 0, "\xff\x00" }) // Not a text.
		want(update(bail), service.CodeInvalidArgument)
		f.do(func() { f.nodes["bail"].content = "# Bail\nTacite reconduction annuelle.\n" })
		for status, code := range map[int]string{403: service.CodePolicyDenied, 409: service.CodeVersionConflict, 412: service.CodeVersionConflict,
			423: service.CodeSourceUnavailable, 507: service.CodeLimitExceeded, 500: service.CodeUnconfirmed} {
			f.do(func() { f.refuse = status })
			want(update(bail), code)
		}
		f.do(func() { f.down = true })
		want(update(bail), service.CodeSourceUnavailable)
		f.do(func() { f.down = false })
		if c := f.takeChanges(); len(c) > 0 {
			t.Errorf("changes %v", c)
		}

		// A lost answer is not retried: it would create a homonym in Google Drive.
		in := args{"folder_id": roots(t, cs)["/Cloud"].ID, "name": "unique.md", "content": "morille"}
		f.do(func() { f.lost = true })
		_, code := call[service.WriteResult](t, cs, "create_file", in)
		want(code, service.CodeUnconfirmed)
		_, code = call[service.WriteResult](t, cs, "create_file", in)
		want(code, service.CodeAlreadyExists)
		if c := f.takeChanges(); len(c) != 1 {
			t.Errorf("changes %v", c)
		}
		e.steps()
		expect(t, search("morille"), "/Cloud/unique.md")

		// A homonym hidden from assistants is not revealed.
		f.set("cache", func(n *node) { n.parent, n.name, n.folder = "f", "Rh", true })
		_, code = call[service.WriteResult](t, cs, "create_folder", args{"folder_id": in["folder_id"], "name": "RH"})
		want(code, service.CodeInvalidArgument)
	})
}

// lastID returns the identifier of the only item of the drive with this name.
func lastID(f *fakeCloud, name string) (id string) {
	f.t.Helper()
	f.do(func() {
		for _, n := range f.nodes {
			if n.name == name && !n.removed {
				if id != "" {
					f.t.Errorf("several items named %s", name)
				}
				id = n.id
			}
		}
	})
	return id
}

// Before a folder is deleted, the drive tells what it really holds.
func TestDeleteFolderChecksTheDrive(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		e.approve(writableManifest(provider))
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		list, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": roots(t, cs)["/Cloud"].ID})
		at := slices.IndexFunc(list.Entries, func(en service.Entry) bool { return en.Name == "2025" })
		if at < 0 {
			t.Fatalf("%+v", list)
		}
		want := func(code string) {
			t.Helper()
			if _, got := call[service.WriteResult](t, cs, "delete_folder", args{"folder_id": list.Entries[at].ID, "recursive": true}); got != code {
				t.Errorf("%q, want %q", got, code)
			}
		}
		for _, parent := range []string{"out", "rh"} { // Outside of the mount, then excluded.
			f.do(func() { f.nodes["sub"].parent = parent })
			want(service.CodeNotFound)
		}
		f.do(func() { f.nodes["sub"].parent = "f" })
		// Added since the last synchronization.
		f.do(func() { f.nodes["cle"] = &node{id: "cle", parent: "sub", name: "id_rsa", content: "x"} })
		want(service.CodePolicyDenied)
		f.do(func() { delete(f.nodes, "cle") })
		f.do(func() {
			for i := range 100 {
				id := fmt.Sprintf("many%d", i)
				f.nodes[id] = &node{id: id, parent: "sub", name: id, folder: true}
			}
		})
		want(service.CodeLimitExceeded)
		f.do(func() { delete(f.nodes, "many0") })
		for status, code := range map[int]string{403: service.CodePolicyDenied, 412: service.CodeVersionConflict,
			423: service.CodeSourceUnavailable, 500: service.CodeUnconfirmed} {
			f.do(func() { f.refuse = status })
			want(code)
		}
		if c := f.takeChanges(); len(c) > 0 {
			t.Errorf("changes %v", c)
		}
		expect(t, search("tacite"), "/Cloud/2025/bail.md")
		want("")
		if c := f.takeChanges(); len(c) != 1 || !strings.HasSuffix(c[0], "/sub") {
			t.Errorf("changes %v", c)
		}
		expect(t, search("tacite"))
	})
}

// A folder that leads to another root is kept, and an excluded one is unknown.
func TestDeleteFolderKeepsRoots(t *testing.T) {
	e := setup(t)
	e.commitIn("/Dossier/Prive/secret.md", "x")
	e.commitIn("/Dossier/note.md", "x")
	e.approve("version: 1\nworkspace: atlas\nshare: {mcp: excerpts, write: true}\nmounts:\n  - {path: /Dossier/Prive, provider: git, mcp: \"off\"}\n")
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	list, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": roots(t, cs)["/"].ID})
	at := slices.IndexFunc(list.Entries, func(en service.Entry) bool { return en.Name == "Dossier" })
	if at < 0 {
		t.Fatalf("%+v", list)
	}
	head := e.git("rev-parse", "HEAD")
	for _, recursive := range []bool{false, true} {
		if _, code := call[service.WriteResult](t, cs, "delete_folder", args{"folder_id": list.Entries[at].ID, "recursive": recursive}); code != service.CodePolicyDenied {
			t.Errorf("%q", code)
		}
	}
	if e.git("rev-parse", "HEAD") != head {
		t.Error("a refused deletion made a commit")
	}
}

func TestWriteGitPolicy(t *testing.T) {
	e := setup(t)
	// A committed manifest widens nothing before its approval.
	e.commit(".gitdrive.yaml", gitWritable)
	e.sync()
	cs, conn := e.connect(control.Scopes...)
	in := args{"folder_id": roots(t, cs)["/Contrats"].ID, "name": "x.md", "content": "x"}
	if _, code := call[service.WriteResult](t, cs, "create_file", in); code != service.CodePolicyDenied {
		t.Error(code)
	}
	e.approve(gitWritable)
	e.sync()
	if _, code := call[service.WriteResult](t, cs, "create_file", args{"folder_id": roots(t, cs)["/Noms"].ID, "name": "x.md", "content": "x"}); code != service.CodePolicyDenied {
		t.Error(code)
	}
	if _, code := call[service.WriteResult](t, cs, "create_file", in); code != "" {
		t.Fatal(code)
	}
	head, err := e.repo.Head(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := e.repo.ReadFile(t.Context(), head, "Contrats/x.md", 100); err != nil || string(raw) != "x" {
		t.Errorf("%q %v", raw, err)
	}
	if m := e.git("log", "-1", "--format=%B"); !strings.Contains(m, "Crée x.md") || !strings.Contains(m, conn.ID) {
		t.Errorf("message %q", m)
	}
	// Hidden names stay unknown, and excluded files out of reach.
	for _, name := range []string{"rh", "RH", ".ENV"} {
		if _, code := call[service.WriteResult](t, cs, "create_folder", args{"folder_id": in["folder_id"], "name": name}); code != service.CodeInvalidArgument {
			t.Errorf("%s: %s", name, code)
		}
	}
}

// A poll that started before a change must not undo it in the index.
func TestWriteDuringPoll(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		e.approve(writableManifest(provider))
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		folder := roots(t, cs)["/Cloud"].ID
		note := func(id string) string {
			_, code := call[service.Document](t, cs, "fetch", args{"id": id})
			return code
		}
		var made service.WriteResult
		during := func(tool string, in args) {
			t.Helper()
			done := false
			f.do(func() {
				f.afterChanges = func() {
					var code string
					if made, code = call[service.WriteResult](t, cs, tool, in); code != "" || len(made.Warnings) > 0 {
						t.Errorf("%s: %s %+v", tool, code, made)
					}
					done = true
				}
			})
			e.steps()
			if !done {
				t.Fatal("no change during the poll")
			}
		}
		during("create_file", args{"folder_id": folder, "name": "a.md", "content": "bolet"})
		if code := note(made.ID); code != "" {
			t.Errorf("created file: %s", code)
		}
		expect(t, search("bolet"), "/Cloud/a.md")
		during("update_file", args{"id": made.ID, "version": made.Version, "content": "lactaire"})
		expect(t, search("bolet"))
		expect(t, search("lactaire"), "/Cloud/a.md")
		during("delete_file", args{"id": made.ID, "version": made.Version})
		if code := note(made.ID); code != service.CodeNotFound {
			t.Errorf("deleted file: %q", code)
		}
		during("create_folder", args{"folder_id": folder, "name": "Dossier"})
		parent := made
		during("create_file", args{"folder_id": parent.ID, "name": "b.md", "content": "pleurote"})
		expect(t, search("pleurote"), "/Cloud/Dossier/b.md")
		file := made
		during("delete_folder", args{"folder_id": parent.ID, "recursive": true})
		if code := note(file.ID); code != service.CodeNotFound {
			t.Errorf("file of a deleted folder: %q", code)
		}
	})
}

func TestConsoleEditsDrives(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.commit(".gitdrive.yaml", cloudManifest(provider, "'/RH/**'"))
		b := openConsole(e)
		b.login(e)
		const at = "/spaces/atlas/files/Cloud"
		e.readOnly()
		contains(t, b.get("/accounts", 200), "lecture seule", "Autoriser l'écriture")
		contains(t, b.get(at, 200), "Lecture seule")
		lacks(t, b.get(at+"?item=bail", 200), "Modifier</a>", "Supprimer")
		contains(t, b.post("/spaces/atlas/new-file", 400, "in", "/Cloud", "item", "f", "name", "a", "type", "md"), "connecté qu'en lecture")
		connectAccount(t, e, provider)
		contains(t, b.get("/accounts", 200), "lecture et écriture")
		lacks(t, b.get(at, 200), "Lecture seule")

		contains(t, b.post("/spaces/atlas/new-folder", 200, "in", "/Cloud", "item", "sub", "name", "Notes", "kind", "local"), "Dossier créé", "vide")
		page := b.post("/spaces/atlas/new-file", 200, "in", "/Cloud", "item", "sub", "name", "plan", "type", "md")
		contains(t, page, "Enregistrer", "# plan")
		id, blob := extractOne(t, page, `name="item" value="(\w+)"`), extractOne(t, page, `name="blob" value="(\w+)"`)
		save := []string{"path", "/Cloud", "item", id, "name", "plan.md", "blob", blob, "text", "# Cèpe\r\nfin\r\n"}
		contains(t, b.post("/spaces/atlas/save", 200, save...), "Fichier enregistré", "<h1>Cèpe</h1>")
		f.do(func() {
			if got := f.nodes[id].content; got != "# Cèpe\nfin\n" {
				t.Errorf("%q", got)
			}
		})
		contains(t, b.post("/spaces/atlas/save", 400, save...), "a changé", "# Cèpe")
		contains(t, b.post("/spaces/atlas/new-file", 400, "in", "/Cloud", "item", "sub", "name", "PLAN.md", "type", "md"), "porte déjà ce nom")
		page = b.get(at+"?item="+id, 200)
		contains(t, b.post("/spaces/atlas/delete", 200, "path", "/Cloud", "item", id, "blob", extractOne(t, page, `name="blob" value="(\w+)"`)), "corbeille du drive")

		// A folder leaves with all it holds, even what assistants do not see.
		page = b.get(at, 200)
		contains(t, page, `aria-label="Supprimer note.txt"`, `action="/spaces/atlas/root/remove"`)
		lacks(t, page, `aria-label="Supprimer 2025"`, `aria-label="Supprimer RH"`, `aria-label="Supprimer Cloud"`)
		contains(t, b.get(at+"?item=rh", 200), `aria-label="Supprimer RH"`, "corbeille du drive")
		f.takeChanges()
		contains(t, b.post("/spaces/atlas/delete", 200, "path", "/Cloud", "item", "rh", "folder", "1"), "« RH » est dans la corbeille du drive")
		if c := f.takeChanges(); len(c) != 1 || !strings.HasSuffix(c[0], "/rh") {
			t.Errorf("changes %v", c)
		}
		lacks(t, b.get(at, 200), "RH")

		// The forms do not reach what is outside of the mounted folder.
		f.takeChanges()
		b.post("/spaces/atlas/new-file", 404, "in", "/Cloud", "item", "out", "name", "a", "type", "md")
		b.post("/spaces/atlas/save", 404, "path", "/Cloud", "item", "journal", "blob", "x", "text", "x")
		b.post("/spaces/atlas/delete", 404, "path", "/Cloud", "item", "journal", "blob", "x")
		b.post("/spaces/atlas/delete", 404, "path", "/Cloud", "item", "f", "blob", "x")
		for _, id := range []string{"f", "out", "top", "bail"} { // Not even the mounted folder, nor a file.
			b.post("/spaces/atlas/delete", 404, "path", "/Cloud", "item", id, "folder", "1")
		}
		if c := f.takeChanges(); len(c) > 0 {
			t.Errorf("changes %v", c)
		}
		// The right of assistants is granted by the owner, and reviewed.
		page = b.post("/spaces/atlas/root", 200, "path", "/Cloud", "index", "fulltext", "mcp", "excerpts", "write", "1")
		contains(t, page, "modifiable par les assistants")
		contains(t, b.get("/spaces/atlas/root?path="+url.QueryEscape("/Cloud"), 200), `value="1" checked`)
	})
}

// commitIn commits a file given by its virtual path, wherever it is stored. An
// empty content deletes it.
func (e *env) commitIn(p, content string) {
	e.t.Helper()
	dir := e.repo.Dir
	if below, ok := strings.CutPrefix(p, "/Sub/"); ok {
		dir, p = e.repo.Sub("abcdefgh").Dir, "/"+below
	}
	name := filepath.Join(dir, filepath.FromSlash(p))
	err := os.MkdirAll(filepath.Dir(name), 0o750)
	if content == "" {
		err = os.Remove(name)
	} else if err == nil {
		err = os.WriteFile(name, []byte(content), 0o600)
	}
	if err == nil {
		err = gitrepo.Repo{Dir: dir}.CommitAll(e.t.Context(), "essai")
	}
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) git(arguments ...string) string {
	e.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", e.repo.Dir}, arguments...)...).Output()
	if err != nil {
		e.t.Fatal(err)
	}
	return string(out)
}
