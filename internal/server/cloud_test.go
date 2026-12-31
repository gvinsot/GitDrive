package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/index"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/secret"
	"github.com/gvinsot/GitDrive/internal/service"
)

type node struct {
	id, parent, name, mime, content string
	folder, removed                 bool
	rev                             int
	former                          []string // Previous contents, oldest first.
}

// fakeCloud serves one drive through both the Google and the Graph API.
type fakeCloud struct {
	idToken string // Returned with the tokens.
	guest   bool   // The account is a personal one, without drive in an organization.
	// Drive and name of the OneDrive account that consents. The refresh token
	// "former" remains the one of the account "d1".
	drive, name string
	scope       string // Granted by the consent, if it is not what was requested.
	t           *testing.T
	sync.Mutex
	nodes            map[string]*node
	log              []string // Changed identifiers. A cursor is a position in it.
	refresh          int      // Number of the only valid refresh token.
	revoked, expired bool     // Consent withdrawn, change cursors lost.
	limited          int      // Number of requests to reject with 429.
	down             bool
	changes          []string // Requests that changed the drive.
	afterDownload    func()   // Under the lock, after the next file is sent.
	afterChanges     func()   // Runs once, before the next list of changes is received.
	refuse           int      // Status of the next change, instead of doing it.
	accept           int      // Changes to do before the refused one.
	duringCopy       func()   // Under the lock, before the answer to the next copy.
	lost             bool     // The next change is done, but its answer lost.
	reads            []string // Identifiers whose content or children were read.
	ranges           []string // Parts of contents that were asked for.
	whole            bool     // Contents are sent whole, whatever the part asked for.
	locked           string   // File whose content is refused.
	erased           bool     // Previous contents are no longer given.
	api, cdn         *httptest.Server
}

func newFakeCloud(t *testing.T) *fakeCloud {
	f := &fakeCloud{t: t, drive: "d1", name: "Moi", nodes: map[string]*node{}}
	for _, n := range []node{
		{id: "top", name: "Mon Drive", folder: true},
		{id: "f", parent: "top", name: "Contrats", folder: true},
		{id: "rh", parent: "f", name: "RH", folder: true},
		{id: "paie", parent: "rh", name: "paie.txt", content: "reconduction secrète"},
		{id: "sub", parent: "f", name: "2025", folder: true},
		{id: "bail", parent: "sub", name: "bail.md", content: "# Bail\nTacite reconduction annuelle.\n"},
		{id: "dup1", parent: "f", name: "note.txt", content: "homonyme un"},
		{id: "dup2", parent: "f", name: "note.txt", content: "homonyme deux"},
		{id: "img", parent: "f", name: "scan.png", content: "PNG"},
		{id: "env", parent: "f", name: ".env", content: "reconduction du mot de passe"},
		{id: "out", parent: "top", name: "Personnel", folder: true},
		{id: "journal", parent: "out", name: "journal.txt", content: "reconduction intime"},
	} {
		f.nodes[n.id] = &n
	}
	f.cdn = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("token sent to the download host")
		}
		f.Lock()
		defer f.Unlock()
		f.download(w, r, r.URL.Path[1:])
	}))
	f.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.serve(w, r)
		if strings.HasSuffix(r.URL.Path, "/changes") || strings.HasSuffix(r.URL.Path, "/delta") {
			f.Lock()
			hook := f.afterChanges
			f.afterChanges = nil
			f.Unlock()
			if hook != nil {
				hook()
			}
		}
	}))
	t.Cleanup(f.api.Close)
	t.Cleanup(f.cdn.Close)
	upload := cloud.GoogleUpload
	t.Cleanup(func() { cloud.GoogleUpload = upload })
	cloud.GoogleUpload = f.api.URL + "/upload"
	export := cloud.GoogleExport
	t.Cleanup(func() { cloud.GoogleExport = export })
	cloud.GoogleExport = f.api.URL + "/export"
	google, graph, endpoint, unit := cloud.GoogleAPI, cloud.GraphAPI, cloud.Endpoint, cloud.RetryUnit
	t.Cleanup(func() {
		cloud.GoogleAPI, cloud.GraphAPI, cloud.Endpoint, cloud.RetryUnit = google, graph, endpoint, unit
	})
	cloud.GoogleAPI, cloud.GraphAPI, cloud.RetryUnit = f.api.URL+"/google", f.api.URL+"/graph", time.Millisecond
	cloud.Endpoint = func(_, tenant string) oauth2.Endpoint {
		return oauth2.Endpoint{AuthURL: "https://login.example/" + tenant, TokenURL: f.api.URL + "/token?tenant=" + tenant, AuthStyle: oauth2.AuthStyleInParams}
	}
	return f
}

// set changes the drive and records the change.
func (f *fakeCloud) set(id string, change func(*node)) {
	f.Lock()
	defer f.Unlock()
	if f.nodes[id] == nil {
		f.nodes[id] = &node{id: id}
	}
	change(f.nodes[id])
	f.log = append(f.log, id)
}

func (f *fakeCloud) do(change func()) {
	f.Lock()
	defer f.Unlock()
	change()
}

func (f *fakeCloud) takeReads() []string {
	f.Lock()
	defer f.Unlock()
	out := f.reads
	f.reads = nil
	return out
}

func (f *fakeCloud) serve(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if f.down {
		reply(503, nil)
		return
	}
	if r.URL.Path == "/token" {
		_ = r.ParseForm()
		if r.Form.Get("refresh_token") == "former" {
			reply(200, args{"access_token": "former", "token_type": "Bearer", "expires_in": 1})
			return
		}
		ok := r.Form.Get("refresh_token") == "refresh-"+strconv.Itoa(f.refresh)
		if r.Form.Get("grant_type") == "authorization_code" {
			ok = r.Form.Get("code") == "code" && r.Form.Get("code_verifier") != ""
		}
		if !ok || f.revoked {
			reply(400, args{"error": "invalid_grant"})
			return
		}
		f.refresh++
		// Expires at once: every request refreshes, and must use the new token.
		answer := args{"access_token": "access", "token_type": "Bearer", "expires_in": 1, "refresh_token": "refresh-" + strconv.Itoa(f.refresh), "id_token": f.idToken}
		if f.scope != "" {
			answer["scope"] = f.scope
		}
		if f.guest && r.Form.Get("tenant") == organization {
			answer["access_token"] = "guest"
		}
		reply(200, answer)
		return
	}
	if r.Header.Get("Authorization") == "Bearer guest" { // As SharePoint answers.
		reply(401, args{"error": args{"code": "accessDenied"}})
		return
	}
	former := r.Header.Get("Authorization") == "Bearer former"
	if !former && r.Header.Get("Authorization") != "Bearer access" {
		reply(401, nil)
		return
	}
	if former && r.URL.Path == "/graph/me/drive" {
		reply(200, args{"id": "d1", "owner": args{"user": args{"displayName": "Moi"}}})
		return
	}
	if f.drive != "d1" && strings.HasPrefix(r.URL.Path, "/graph/drives/d1") {
		reply(404, args{"error": args{"code": "itemNotFound"}})
		return
	}
	if f.limited > 0 {
		f.limited--
		reply(429, nil)
		return
	}
	if r.Method != http.MethodGet {
		f.change(w, r, reply)
		return
	}
	if f.versions(w, r, reply) {
		return
	}
	if p, ok := strings.CutPrefix(r.URL.Path, "/google"); ok {
		f.google(w, r, p, reply)
	} else {
		f.graph(w, r, strings.TrimPrefix(r.URL.Path, "/graph"), reply)
	}
}

func (f *fakeCloud) download(w http.ResponseWriter, r *http.Request, id string) {
	content, from := "", 0
	if file, version, ok := strings.Cut(id, "@"); ok {
		n, _ := strconv.Atoi(version)
		content = f.nodes[file].former[n]
	} else {
		content = f.nodes[id].content
	}
	if part := r.Header.Get("Range"); part != "" {
		f.ranges = append(f.ranges, part)
		if _, err := fmt.Sscanf(part, "bytes=%d-", &from); err != nil || from >= len(content) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if !f.whole {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(content)-1, len(content)))
			w.WriteHeader(http.StatusPartialContent)
			content = content[from:]
		}
	}
	_, _ = io.WriteString(w, content)
	if f.afterDownload != nil {
		f.afterDownload()
		f.afterDownload = nil
	}
}

func (f *fakeCloud) children(id string) []*node {
	f.reads = append(f.reads, id)
	var out []*node
	for _, n := range f.nodes {
		if n.parent == id && !n.removed {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b *node) int { return strings.Compare(a.id, b.id) })
	return out
}

const day = "2026-12-01T10:00:00Z"

func (f *fakeCloud) googleFile(n *node) args {
	mime := n.mime
	if n.folder {
		mime = "application/vnd.google-apps.folder"
	}
	out := args{"id": n.id, "name": n.name, "mimeType": mime, "parents": []string{n.parent}, "modifiedTime": day,
		"webViewLink": "https://drive.example/" + n.id}
	if !n.folder && !strings.HasPrefix(n.mime, "application/vnd.google-apps.") {
		out["size"], out["headRevisionId"] = strconv.Itoa(len(n.content)), fmt.Sprintf("%s-r%d", n.id, n.rev)
	}
	return out
}

func (f *fakeCloud) google(w http.ResponseWriter, r *http.Request, p string, reply func(int, any)) {
	q := r.URL.Query()
	id, export := strings.CutSuffix(strings.TrimPrefix(p, "/files/"), "/export")
	switch {
	case p == "/about":
		reply(200, args{"user": args{"emailAddress": "moi@example.org"}})
	case p == "/changes/startPageToken":
		reply(200, args{"startPageToken": strconv.Itoa(len(f.log))})
	case p == "/changes":
		from, _ := strconv.Atoi(q.Get("pageToken"))
		if f.expired {
			reply(410, nil)
			return
		}
		list := []args{}
		if from < len(f.log) { // One change per page.
			n := f.nodes[f.log[from]]
			c := args{"changeType": "file", "fileId": n.id, "removed": n.removed}
			if !n.removed {
				c["file"] = f.googleFile(n)
			}
			list = append(list, c)
			from++
		}
		out := args{"changes": list, "nextPageToken": strconv.Itoa(from)}
		if from == len(f.log) {
			out = args{"changes": list, "newStartPageToken": strconv.Itoa(from)}
		}
		reply(200, out)
	case p == "/files":
		parent := regexp.MustCompile(`^'(\w+)' in parents and trashed = false$`).FindStringSubmatch(q.Get("q"))
		files := []args{}
		for _, n := range f.children(parent[1]) {
			files = append(files, f.googleFile(n))
		}
		reply(200, args{"files": files})
	case f.nodes[id] == nil || f.nodes[id].removed:
		reply(404, nil)
	case f.locked == id && q.Get("alt") == "media":
		reply(403, args{"error": args{"errors": []args{{"reason": "cannotDownloadFile"}}}})
	case export || q.Get("alt") == "media":
		f.reads = append(f.reads, id)
		f.download(w, r, id)
	default:
		reply(200, f.googleFile(f.nodes[id]))
	}
}

func (f *fakeCloud) graphItem(n *node, delta bool) args {
	out := args{"id": n.id, "name": n.name, "parentReference": args{"id": n.parent}, "lastModifiedDateTime": day,
		"webUrl": "https://onedrive.example/" + n.id, "eTag": fmt.Sprintf(`"%s,%d"`, n.id, n.rev)}
	if n.parent == "" { // As on personal accounts, where this parent cannot be opened.
		out["root"], out["parentReference"] = args{}, args{"id": "D1!0"}
	}
	switch {
	case n.removed:
		return args{"id": n.id, "deleted": args{"state": "deleted"}}
	case n.folder:
		out["folder"] = args{"childCount": 1}
	default:
		out["file"], out["size"] = args{"mimeType": "application/octet-stream"}, len(n.content)
		if !delta { // As OneDrive for Business does.
			out["cTag"] = fmt.Sprintf(`"c:{%s},%d"`, n.id, n.rev)
		}
	}
	return out
}

func (f *fakeCloud) graph(w http.ResponseWriter, r *http.Request, p string, reply func(int, any)) {
	p = strings.TrimPrefix(strings.TrimPrefix(p, "/me/drive"), "/drives/d1")
	if p == "/root" || p == "/root/children" {
		p = "/items" + p
	}
	id, op, _ := strings.Cut(strings.TrimPrefix(p, "/items/"), "/")
	switch {
	case p == "":
		reply(200, args{"id": f.drive, "owner": args{"user": args{"displayName": f.name}}})
	case p == "/root/delta":
		token := r.URL.Query().Get("token")
		from, err := strconv.Atoi(token)
		if token == "latest" {
			from, err = len(f.log), nil
		}
		if err != nil || f.expired {
			reply(410, args{"error": args{"code": "resyncRequired"}})
			return
		}
		items, seen := []args{}, map[string]bool{}
		for _, id := range slices.Backward(f.log[from:]) { // Latest state, children first.
			if !seen[id] {
				seen[id] = true
				items = append(items, f.graphItem(f.nodes[id], true))
			}
		}
		reply(200, args{"value": items, "@odata.deltaLink": f.api.URL + "/graph/drives/d1/root/delta?token=" + strconv.Itoa(len(f.log))})
	case f.nodes[id] == nil || f.nodes[id].removed:
		reply(404, args{"error": args{"code": "itemNotFound"}})
	case op == "children":
		items := []args{}
		for _, n := range f.children(id) {
			items = append(items, f.graphItem(n, false))
		}
		reply(200, args{"value": items})
	case op == "content" && f.locked == id:
		reply(403, args{"error": args{"code": "accessDenied"}})
	case op == "content":
		f.reads = append(f.reads, id)
		http.Redirect(w, r, f.cdn.URL+"/"+id, http.StatusFound)
	default:
		reply(200, f.graphItem(f.nodes[id], false))
	}
}

// consentScope is what the owner is always asked for.
var consentScope = map[string]string{
	manifest.ProviderGoogleDrive: "https://www.googleapis.com/auth/drive",
	manifest.ProviderOneDrive:    "Files.ReadWrite offline_access openid",
}

// organization is the tenant of a Microsoft application reserved for it.
const organization = "11111111-2222-3333-4444-555555555555"

func idToken(claims args) string {
	raw, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(raw) + ".x"
}

// readOnly makes the account look like those connected when the right to change
// files was optional.
func (e *env) readOnly() {
	e.t.Helper()
	acc, err := e.store.Account(e.t.Context(), "a")
	if err != nil {
		e.t.Fatal(err)
	}
	box, err := secret.Load(e.srv.cfg.KeyFile)
	if err != nil {
		e.t.Fatal(err)
	}
	raw, err := box.Open(acc.Sealed, acc.ID)
	var c args
	if err != nil || json.Unmarshal(raw, &c) != nil || c["Write"] != true {
		e.t.Fatalf("not connected for changes: %v", err)
	}
	delete(c, "Write")
	raw, _ = json.Marshal(c)
	previous := acc.ID
	acc.ID = control.NewAccountID()
	acc.Sealed = box.Seal(raw, acc.ID)
	if err := e.store.SaveAccount(e.t.Context(), acc, previous); err != nil {
		e.t.Fatal(err)
	}
}

// connectAccount goes through the consent as the owner would.
func connectAccount(t *testing.T, e *env, provider string) {
	t.Helper()
	connectAccountAs(t, e, provider, "a")
}

func connectAccountAs(t *testing.T, e *env, provider, alias string) {
	t.Helper()
	key := e.srv.cfg.KeyFile
	if err := secret.Create(key); err != nil && !os.IsExist(err) {
		t.Fatal(err)
	}
	box, err := secret.Load(key)
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		defer inW.Close()
		var shown strings.Builder
		buf := make([]byte, 4096)
		for !strings.Contains(shown.String(), "coller ici") {
			n, err := outR.Read(buf)
			if err != nil {
				return
			}
			shown.Write(buf[:n])
		}
		u, _ := url.Parse(regexp.MustCompile(`https://login\S+`).FindString(shown.String()))
		q := u.Query()
		if want := consentScope[provider]; q.Get("scope") != want {
			t.Errorf("scope %q, want %q", q.Get("scope"), want)
		}
		if q.Get("code_challenge_method") != "S256" {
			t.Error("PKCE is missing")
		}
		fmt.Fprintf(inW, "%s?code=code&state=%s\n", q.Get("redirect_uri"), q.Get("state"))
	}()
	acc, err := cloud.NewAccounts(e.store, box).Connect(t.Context(), provider, alias, cloud.OAuthClient{ID: "id", Secret: "s", Tenant: "common"}, inR, outW)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(acc.Sealed), "refresh") {
		t.Error("the refresh token is stored in clear")
	}
}

// steps polls every cloud root once, as the workers do.
func (e *env) steps() {
	e.t.Helper()
	e.sync()
	policy, err := e.store.Policy(e.t.Context(), "atlas")
	if err != nil {
		e.t.Fatal(err)
	}
	for _, r := range cloudRoots(policy) {
		e.srv.cloudStep(e.t.Context(), "atlas", policy, r)
	}
}

func (e *env) approve(manifest string) {
	e.t.Helper()
	if _, err := e.store.Approve(e.t.Context(), []byte(manifest)); err != nil {
		e.t.Fatal(err)
	}
}

func cloudManifest(provider, exclude string) string {
	drive := ""
	if provider == manifest.ProviderOneDrive {
		drive = "drive_id: d1, "
	}
	return "version: 1\nworkspace: atlas\nmounts:\n  - {path: /Cloud, provider: " + provider + ", account: a, " + drive +
		"folder_id: f, index: fulltext, mcp: excerpts, exclude: [" + exclude + "]}\n"
}

func bothProviders(t *testing.T, test func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string)) {
	for _, provider := range []string{manifest.ProviderGoogleDrive, manifest.ProviderOneDrive} {
		t.Run(provider, func(t *testing.T) {
			f := newFakeCloud(t)
			e := setup(t)
			connectAccount(t, e, provider)
			e.approve(cloudManifest(provider, "'/RH/**'"))
			e.steps()
			cs, _ := e.connect(control.Scopes...)
			test(t, provider, e, f, func(q string) []string {
				t.Helper()
				res, code := call[service.SearchResult](t, cs, "search", args{"query": q})
				if code != "" {
					t.Fatal(code)
				}
				out := []string{}
				for _, h := range res.Results {
					out = append(out, h.Path)
				}
				slices.Sort(out)
				return out
			})
		})
	}
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCloudReadAndCite(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		// Neither excluded, sensitive nor outside files are visible...
		expect(t, search("reconduction"), "/Cloud/2025/bail.md")
		// ...nor were they even read.
		for _, id := range f.takeReads() {
			if slices.Contains([]string{"rh", "paie", "env", "out", "journal", "top", "img"}, id) {
				t.Errorf("%s was read", id)
			}
		}
		if got := search("homonyme"); len(got) != 2 || got[0] == got[1] {
			t.Errorf("homonyms %v", got)
		}
		cs, _ := e.connect(control.Scopes...)
		res, _ := call[service.SearchResult](t, cs, "search", args{"query": "tacite"})
		doc, code := call[service.Document](t, cs, "fetch", args{"id": res.Results[0].ID, "version": res.Results[0].Version})
		if code != "" || doc.Locator.Section != "Bail" || !strings.HasSuffix(doc.URL, ".example/bail") {
			t.Errorf("%s %+v", code, doc)
		}
		r := roots(t, cs)["/Cloud"]
		if r.Status != "ready" || *r.Documents != 4 || *r.Unavailable != 1 || r.VerifiedAt == "" {
			t.Errorf("%+v", r)
		}
		list, code := call[service.ListResult](t, cs, "list_files", args{"folder_id": r.ID})
		if code != "" || len(list.Entries) != 4 || list.Entries[0].Name != "2025" || list.Entries[1].Name != "note.txt" {
			t.Errorf("%s %+v", code, list)
		}
	})
}

func TestCloudChanges(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		f.takeReads()
		e.steps()
		if got := f.takeReads(); len(got) != 0 {
			t.Errorf("useless reads %v", got)
		}
		// Renaming keeps the identity and does not download again.
		cs, _ := e.connect(control.Scopes...)
		before, _ := call[service.SearchResult](t, cs, "search", args{"query": "tacite"})
		f.set("bail", func(n *node) { n.name = "loyer.md" })
		f.set("sub", func(n *node) { n.name = "Archives" })
		e.steps()
		expect(t, search("tacite"), "/Cloud/Archives/loyer.md")
		expect(t, search("bail.md"))
		after, _ := call[service.SearchResult](t, cs, "search", args{"query": "tacite"})
		if before.Results[0].ID != after.Results[0].ID || before.Results[0].Version != after.Results[0].Version {
			t.Error("identity lost by a renaming")
		}
		if slices.Contains(f.takeReads(), "bail") {
			t.Error("content downloaded again")
		}
		// New content replaces the old one.
		f.set("bail", func(n *node) { n.content, n.rev = "résiliation expresse", 2 })
		e.steps()
		expect(t, search("tacite"))
		expect(t, search("expresse"), "/Cloud/Archives/loyer.md")
		// A folder moved in comes with its descendants, announced or not.
		f.set("out", func(n *node) { n.parent = "sub" })
		e.steps()
		expect(t, search("intime"), "/Cloud/Archives/Personnel/journal.txt")
		// Moved below an excluded folder, it disappears.
		f.set("out", func(n *node) { n.parent = "rh" })
		e.steps()
		expect(t, search("intime"))
		// An excluded folder that is renamed becomes visible, and conversely.
		f.set("rh", func(n *node) { n.name = "Social" })
		f.set("sub", func(n *node) { n.name = "RH" })
		e.steps()
		expect(t, search("secrète"), "/Cloud/Social/paie.txt")
		expect(t, search("expresse"))
		// Deletion, and a file created together with its folder.
		f.set("rh", func(n *node) { n.removed = true })
		f.set("n1", func(n *node) { n.parent, n.name, n.folder = "f", "Nouveau", true })
		f.set("n2", func(n *node) { n.parent, n.name, n.content = "n1", "a.txt", "avenant" })
		e.steps()
		expect(t, search("secrète"))
		expect(t, search("avenant"), "/Cloud/Nouveau/a.txt")
		// A lost cursor leads to a full reading.
		f.set("n2", func(n *node) { n.removed = true })
		f.do(func() { f.expired = true })
		e.steps()
		f.do(func() { f.expired = false })
		e.steps()
		expect(t, search("avenant"))
		expect(t, search("un"), "/Cloud/note.txt")
	})
}

func TestCloudAccessLoss(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		cs, _ := e.connect(control.Scopes...)
		res, _ := call[service.SearchResult](t, cs, "search", args{"query": "tacite"})
		id := res.Results[0].ID
		fetch := func() string {
			_, code := call[service.Document](t, cs, "fetch", args{"id": id})
			return code
		}
		// A short outage or rate limit changes nothing.
		f.do(func() { f.limited = 2 })
		e.steps()
		f.do(func() { f.down = true })
		e.steps()
		if code := fetch(); code != "" {
			t.Error(code)
		}
		// An outage longer than the validity of the last check blocks.
		x := e.srv.indexes["atlas"]
		tx, err := x.View(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		src, err := index.Sources(t.Context(), tx)
		_ = tx.Rollback()
		if err != nil || src["/Cloud"].Error != index.SourceFailing || time.Since(src["/Cloud"].Verified) > time.Minute {
			t.Errorf("%v %+v", err, src)
		}
		e.srv.service = service.New(e.store, func(string) *index.Index { return x }, e.srv.jobStore, service.Storage{}, -time.Hour)
		if code := fetch(); code != service.CodeSourceUnavailable {
			t.Error(code)
		}
		expect(t, search("tacite"))
		e.srv.service = service.New(e.store, func(string) *index.Index { return x }, e.srv.jobStore, service.Storage{}, time.Hour)
		// Withdrawing the consent blocks at once.
		f.do(func() { f.down, f.revoked = false, true })
		e.steps()
		if code := fetch(); code != service.CodeSourceUnavailable {
			t.Error(code)
		}
		if r := roots(t, cs)["/Cloud"]; r.Status != "unavailable" || r.Reason != index.SourceRevoked || r.Documents != nil {
			t.Errorf("%+v", r)
		}
		// Connecting again restores the service, removing the account erases it.
		f.do(func() { f.revoked = false })
		connectAccount(t, e, provider)
		e.steps()
		if code := fetch(); code != "" {
			t.Error(code)
		}
		if err := e.store.RemoveAccount(t.Context(), "a"); err != nil {
			t.Fatal(err)
		}
		e.steps()
		if code := fetch(); code != service.CodeNotFound {
			t.Error(code)
		}
	})
}

func TestCloudPolicyChange(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		old, err := e.store.Policy(t.Context(), "atlas")
		if err != nil {
			t.Fatal(err)
		}
		// A new exclusion hides indexed files before any further poll, and a
		// late worker of the former policy cannot bring them back.
		e.approve(cloudManifest(provider, "'/2025/**'"))
		e.sync()
		e.srv.cloudStep(t.Context(), "atlas", old, cloudRoots(old)[0])
		expect(t, search("tacite"))
		e.steps()
		expect(t, search("tacite"))
		expect(t, search("secrète"), "/Cloud/RH/paie.txt")
		// The mounted folder is deleted: everything is erased.
		f.set("f", func(n *node) { n.removed = true })
		e.steps()
		expect(t, search("secrète"))
		cs, _ := e.connect(control.Scopes...)
		if r := roots(t, cs)["/Cloud"]; r.Reason != index.SourceGone {
			t.Errorf("%+v", r)
		}
	})
}

// Exclusions hold whatever the name of a file, and for what was indexed before
// they were completed.
func TestCloudExclusions(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, search func(string) []string) {
		// One pattern for the mounted folder only, another written on another system.
		e.approve(cloudManifest(provider, "'/*.md', '/Salari\u00e9s/**'"))
		add := func(id, parent, name string) {
			f.set(id, func(n *node) {
				n.parent, n.name, n.folder, n.content = parent, name, name == "Salarie\u0301s", "ornithorynque"
			})
		}
		add("staff", "f", "Salarie\u0301s")
		add("staff1", "staff", "a.txt")
		add("kept", "f", "visible.txt")
		if provider == manifest.ProviderGoogleDrive { // OneDrive refuses such names.
			add("slash", "f", "Paie 01/2026.md")
		}
		e.steps()
		expect(t, search("ornithorynque"), "/Cloud/visible.txt")
		cs, _ := e.connect(control.Scopes...)
		res, code := call[service.ListResult](t, cs, "list_files", args{"folder_id": roots(t, cs)["/Cloud"].ID})
		if raw, _ := json.Marshal(res); code != "" || strings.Contains(string(raw), "Paie") || strings.Contains(string(raw), "Salari") {
			t.Errorf("%s %s", code, raw)
		}

		// An index made by the former rules may hold what is now excluded.
		db, err := control.OpenSQLite(filepath.Join(e.srv.cfg.DBDir, "index-atlas.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, q := range []string{`UPDATE remote_items SET data = replace(data, 'visible.txt', 'visible.md')`, `DELETE FROM meta WHERE key = 'rules'`} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		e.sync()
		expect(t, search("ornithorynque"))
		f.takeReads()
		e.steps()
		expect(t, search("ornithorynque"))
		expect(t, search("tacite"), "/Cloud/2025/bail.md")
		if reads := f.takeReads(); slices.Contains(reads, "bail") {
			t.Errorf("read again: %v", reads)
		}
	})
}

// The background workers do the same without being driven by the test.
func TestCloudWorkers(t *testing.T) {
	newFakeCloud(t)
	e := setup(t)
	connectAccount(t, e, manifest.ProviderGoogleDrive)
	e.approve(cloudManifest(manifest.ProviderGoogleDrive, ""))
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { defer close(done); e.srv.Run(ctx) }()
	cs, _ := e.connect(control.Scopes...)
	deadline := time.Now().Add(20 * time.Second)
	for {
		res, _ := call[service.SearchResult](t, cs, "search", args{"query": "tacite"})
		if len(res.Results) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing indexed")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
}

// The command line does not give the alias of an account to another one either.
func TestConnectKeepsAliases(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		accounts, err := e.srv.Accounts(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		add := func(provider string) error {
			t.Helper()
			in, answer := io.Pipe()
			defer in.Close()
			_, err := accounts.Connect(t.Context(), provider, "a", cloud.OAuthClient{ID: "id", Secret: "s", Tenant: "common"}, in, writerFunc(func(p []byte) (int, error) {
				u, err := url.Parse(regexp.MustCompile(`https://login\S+`).FindString(string(p)))
				if err != nil {
					return 0, err
				}
				go fmt.Fprintf(answer, "%s?code=code&state=%s\n", u.Query().Get("redirect_uri"), u.Query().Get("state"))
				return len(p), nil
			}))
			return err
		}
		id := func() string {
			t.Helper()
			a, err := e.store.Account(t.Context(), "a")
			if err != nil {
				t.Fatal(err)
			}
			return a.ID
		}
		refused := func(provider, message string) {
			t.Helper()
			before := id()
			if err := add(provider); err == nil || !strings.Contains(err.Error(), message) {
				t.Errorf("got %v, want %q", err, message)
			}
			if id() != before {
				t.Error("the account was replaced")
			}
		}
		before := id()
		if err := add(provider); err != nil || id() == before {
			t.Errorf("the same account was not renewed: %v", err)
		}
		if provider == manifest.ProviderOneDrive {
			f.do(func() { f.drive = "d2" })
			refused(provider, "porte le même nom")
			refused(manifest.ProviderGoogleDrive, "rien n'a changé")
			return
		}
		refused(manifest.ProviderOneDrive, "rien n'a changé")
		a, err := e.store.Account(t.Context(), "a")
		if err != nil {
			t.Fatal(err)
		}
		a.Identity = "autre@example.org"
		if err := e.store.SaveAccount(t.Context(), a, a.ID); err != nil {
			t.Fatal(err)
		}
		refused(provider, "alors que autre@example.org est attendu")
	})
}

// From a terminal, a personal account is asked for again in the same command.
func TestConnectPersonalAccountInOrganization(t *testing.T) {
	f := newFakeCloud(t)
	e := setup(t)
	f.guest, f.idToken = true, idToken(args{"tid": organization, "idp": "https://sts.windows.net/9188040d-6c67-4c5b-b112-36a304b66dad/"})
	accounts, _, err := cloud.LoadAccounts(t.Context(), e.store, e.srv.cfg.KeyFile, true)
	if err != nil {
		t.Fatal(err)
	}
	in, answer := io.Pipe()
	defer in.Close()
	var asked []string
	app := cloud.OAuthClient{ID: "id", Tenant: organization}
	acc, err := accounts.Connect(t.Context(), manifest.ProviderOneDrive, "perso", app, in, writerFunc(func(p []byte) (int, error) {
		if u, _ := url.Parse(regexp.MustCompile(`https://login\S+`).FindString(string(p))); u != nil && u.Host != "" {
			asked = append(asked, u.Path)
			go fmt.Fprintf(answer, "%s?code=code&state=%s\n", u.Query().Get("redirect_uri"), u.Query().Get("state"))
		}
		return len(p), nil
	}))
	if err != nil || acc.Alias != "perso" || !slices.Equal(asked, []string{"/" + organization, "/consumers"}) {
		t.Errorf("%+v, %v after %q", acc, err, asked)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
