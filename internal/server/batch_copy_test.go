package server

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/jobs"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

func copyTo(folder string) args { return args{"type": "copy", "destination_folder_id": folder} }

// planned sums up a simulation, in order.
func planned(plan *service.Plan) (out []string) {
	for _, it := range plan.Items {
		out = append(out, strings.TrimSpace(it.Status+" "+it.Reason))
	}
	return out
}

func text(t *testing.T, cs *mcp.ClientSession, id string) string {
	t.Helper()
	doc, code := call[service.Document](t, cs, "fetch", args{"id": id})
	if code != "" {
		t.Fatal(code)
	}
	return doc.Text
}

// run starts a job and returns its outcomes once it is over.
func (e *env) run(cs *mcp.ClientSession, state string, request args) (id string, out []string, items []service.ItemResult) {
	e.t.Helper()
	id = batch(e.t, cs, "", request).JobID
	e.finish()
	out, items = e.outcomes(cs, id, state)
	return id, out, items
}

func TestBatchCopyEverywhere(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, _ := e.connect(control.Scopes...)
		r := roots(t, cs)[root].ID
		dest, dir := newFolder(t, cs, r, "Archive"), newFolder(t, cs, r, "Lot A")
		inside, empty := newFile(t, cs, dir.ID, "dedans.md"), newFolder(t, cs, dir.ID, "Vide")
		one, changed, taken := newFile(t, cs, r, "un.md"), newFile(t, cs, r, "modifié.md"), newFile(t, cs, r, "PRIS.md")
		there := newFile(t, cs, dest.ID, "pris.md")
		if f != nil {
			f.takeChanges()
			f.takeReads()
		}
		all := []service.JobItem{one, changed, taken, {ID: dir.ID}, there, {ID: "doc_missing", Version: "x"}}
		exact, plan := simulate(t, cs, copyTo(dest.ID), all...)
		// An item is not copied beside itself: its name is taken there.
		same(t, planned(plan), "ready", "ready", "failed ALREADY_EXISTS", "ready", "failed ALREADY_EXISTS", "failed NOT_FOUND")
		if _, whole := simulate(t, cs, copyTo(dest.ID), service.JobItem{ID: r}); whole.Items[0].Reason != service.CodePolicyDenied {
			t.Errorf("a root copied in itself: %+v", whole)
		}
		if _, inner := simulate(t, cs, copyTo(empty.ID), dir); inner.Items[0].Reason != service.CodeInvalidArgument {
			t.Errorf("a folder copied in itself: %+v", inner)
		}
		if f != nil {
			if c, n := f.takeChanges(), f.takeReads(); len(c)+len(n) > 0 {
				t.Errorf("a simulation asked %v %v to the provider", c, n)
			}
		}
		if _, code := call[service.WriteResult](t, cs, "update_file", args{"id": changed.ID, "version": changed.Version, "content": "autre"}); code != "" {
			t.Fatal(code)
		}
		if f != nil {
			f.takeChanges()
		}
		e.forget()
		request := args{"operation": copyTo(dest.ID), "items": exact, "idempotency_key": "k"}
		id, got, items := e.run(cs, jobs.Partial, request)
		same(t, got, "done", "failed VERSION_CONFLICT", "failed ALREADY_EXISTS", "done", "failed ALREADY_EXISTS", "failed NOT_FOUND")
		if f != nil { // A file, then a folder with a file and an empty folder: nothing is copied twice.
			if c := f.takeChanges(); len(c) != 4 {
				t.Errorf("changes %v", c)
			}
		}
		if items[0].ID != one.ID || items[0].NewID == one.ID || items[0].Path != manifest.Join(root, "Archive/un.md") {
			t.Errorf("%+v", items[0])
		}
		in := func(p string) string { return manifest.Join(root, p) }
		history := e.history("")
		for _, want := range []string{
			"start_job " + in("un.md") + " > " + in("Archive"),
			"copy_item " + in("un.md") + " > " + in("Archive"),
			"copy_item " + in("modifié.md") + " > " + in("Archive") + " ! VERSION_CONFLICT",
		} {
			if !slices.Contains(history, want) {
				t.Errorf("%q not in the history:\n  %s", want, strings.Join(history, "\n  "))
			}
		}
		e.steps()
		for range 2 { // Then after another synchronization.
			copied := moveEntry(t, cs, dest.ID, "Lot A")
			if copied.ID != items[3].NewID || moveEntry(t, cs, dest.ID, "un.md").ID != items[0].NewID {
				t.Errorf("%+v", items)
			}
			moveEntry(t, cs, copied.ID, "Vide")
			for _, doc := range []string{inside.ID, moveEntry(t, cs, copied.ID, "dedans.md").ID} {
				if got := text(t, cs, doc); got != "contenu de dedans.md" {
					t.Errorf("%q", got)
				}
			}
			if text(t, cs, one.ID) != text(t, cs, items[0].NewID) || moveEntry(t, cs, r, "Lot A").ID != dir.ID {
				t.Error("the original changed")
			}
			e.steps()
		}

		// The same request is the same job. What failed is resumed alone.
		if again := batch(t, cs, "", request); !again.Existing || again.JobID != id {
			t.Errorf("%+v", again)
		}
		if _, code := call[service.WriteResult](t, cs, "delete_file", args{"id": there.ID, "version": there.Version}); code != "" {
			t.Fatal(code)
		}
		if f != nil {
			f.takeChanges()
		}
		_, got, items = e.run(cs, jobs.Partial, args{"retry_of": id, "idempotency_key": "again"})
		same(t, got, "failed VERSION_CONFLICT", "done", "failed NOT_FOUND", "failed NOT_FOUND")
		if items[1].ID != taken.ID {
			t.Errorf("%+v", items)
		}
		if f != nil {
			if c := f.takeChanges(); len(c) != 1 {
				t.Errorf("changes %v", c)
			}
		}

		// Documents may be selected without version, and taken names left alone.
		request = args{"selection": args{"document_ids": []string{one.ID, changed.ID}}, "idempotency_key": "copie-2026-12-31-001", "dry_run": true,
			"operation": args{"type": "copy", "destination_folder_id": dest.ID, "conflict": "skip"}}
		if out := batch(t, cs, "", request); out.Plan.Ready != 1 || out.Plan.Skipped != 1 {
			t.Errorf("%+v", out.Plan)
		}
		request["dry_run"] = false
		id, got, _ = e.run(cs, jobs.Completed, request)
		slices.Sort(got)
		same(t, got, "done", "skipped ALREADY_EXISTS")
		batch(t, cs, service.CodeInvalidArgument, args{"retry_of": id, "idempotency_key": "nothing left"})
	})
}

const readOnlySources = `version: 1
workspace: atlas
share: {mcp: excerpts, write: true}
mounts:
  - {path: /Contrats, provider: git, mcp: excerpts, write: false}
  - {path: /Noms, provider: git, mcp: metadata, write: true}
  - {path: /Prive, provider: git, mcp: "off"}
  - {path: /Sub, provider: git_repository, repository: abcdefgh, url: "https://example.org/x.git", mcp: excerpts}
`

// Copying needs to read the source and to write to the destination, only.
func TestBatchCopyRights(t *testing.T) {
	e := setup(t)
	mirror := e.repo.Sub("abcdefgh").Dir
	origin, err := gitrepo.Init(t.Context(), filepath.Join(t.TempDir(), "origin"), map[string]string{"dossier/lisez-moi.md": "copie d'un dépôt distant"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(mirror), 0o750); err != nil {
		t.Fatal(err)
	}
	e.git("clone", "-q", "--bare", origin.Dir, mirror) // As a mirror is stored.
	e.approve(readOnlySources)
	e.commit("Contrats/atlas.md", "version commitée")
	e.sync()
	cs, conn := e.connect(control.Scopes...)
	rs := roots(t, cs)
	dest := newFolder(t, cs, rs["/"].ID, "Copies").ID
	// Only what is committed counts, even while the owner edits the file.
	if err := os.WriteFile(filepath.Join(e.repo.Dir, "Contrats/atlas.md"), []byte("brouillon"), 0o600); err != nil {
		t.Fatal(err)
	}
	named := moveEntry(t, cs, rs["/Noms"].ID, "reconduction.md")
	hidden := e.srv.indexes["atlas"].PathID("/Prive/journal.md", false)
	list := []service.JobItem{
		{ID: moveEntry(t, cs, rs["/Contrats"].ID, "atlas.md").ID}, {ID: moveEntry(t, cs, rs["/Sub"].ID, "dossier").ID},
		{ID: moveEntry(t, cs, rs["/"].ID, "ailleurs.md").ID}, {ID: named.ID}, {ID: hidden, Version: "x"}}
	exact, plan := simulate(t, cs, copyTo(dest), list...)
	want := []string{"ready", "ready", "ready", "failed POLICY_DENIED", "failed NOT_FOUND"}
	same(t, planned(plan), want...)
	exact[3].Version = named.Version
	_, got, items := e.run(cs, jobs.Partial, args{"operation": copyTo(dest), "items": exact, "idempotency_key": "k"})
	same(t, got, "done", "done", "done", "failed POLICY_DENIED", "failed NOT_FOUND")
	if items[4].Path != "" || text(t, cs, items[0].NewID) != "version commitée" ||
		text(t, cs, moveEntry(t, cs, items[1].NewID, "lisez-moi.md").ID) != "copie d'un dépôt distant" {
		t.Errorf("%+v", items)
	}
	// The same item could not leave its root, nor be renamed there.
	for _, op := range []args{moveTo(dest), renaming} {
		it := list[0]
		if op["type"] == "rename" {
			it.NewName = "autre.md"
		}
		if _, plan := simulate(t, cs, op, it); plan.Items[0].Reason != service.CodePolicyDenied {
			t.Errorf("%v: %+v", op, plan)
		}
	}
	batch(t, cs, service.CodePolicyDenied, args{"operation": copyTo(rs["/Contrats"].ID), "items": exact[2:3], "dry_run": true})
	reader, _ := e.connect(control.ScopeCatalog, control.ScopeContent, control.ScopeJobs)
	batch(t, reader, service.CodePolicyDenied, args{"operation": copyTo(dest), "items": exact, "dry_run": true})

	// A name that cannot be read here must not become readable there.
	blind, _ := e.connect(control.ScopeCatalog, control.ScopeWrite, control.ScopeJobs)
	if _, plan := simulate(t, blind, copyTo(rs["/"].ID), list[0]); plan.Items[0].Reason != service.CodePolicyDenied {
		t.Errorf("%+v", plan)
	}
	// Nor if the right is lost once the job is started.
	other := newFolder(t, cs, rs["/"].ID, "Tard").ID
	job := batch(t, cs, "", args{"operation": copyTo(other), "items": exact[:1], "idempotency_key": "late"})
	if _, err := e.store.SetScopes(t.Context(), conn.ID, []string{control.ScopeCatalog, control.ScopeJobs, control.ScopeWrite}); err != nil {
		t.Fatal(err)
	}
	e.finish()
	got, _ = e.outcomes(cs, job.JobID, jobs.Partial)
	same(t, got, "failed POLICY_DENIED")
	missing(t, cs, other, "atlas.md")
}

// Between storages, the originals stay. An account that only reads is enough for
// the source, and what is copied halfway is told.
func TestBatchCopyBetweenStorages(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.approve(writableManifest(provider) + strings.Split(gitWritable, "mounts:\n")[1])
		e.commitIn("/Contrats/sub/binaire.bin", "\x00\xff\x01")
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		all := roots(t, cs)
		git, drive := all["/Contrats"].ID, all["/Cloud"].ID
		sub, doc := moveEntry(t, cs, git, "sub"), moveEntry(t, cs, git, "atlas.md")
		items, _ := simulate(t, cs, copyTo(drive), service.JobItem{ID: sub.ID}, service.JobItem{ID: doc.ID})

		// The folder is created, then its second file is refused.
		f.do(func() { f.refuse, f.accept = 403, 2 })
		id, got, results := e.run(cs, jobs.Partial, args{"operation": copyTo(drive), "items": items, "idempotency_key": "partial"})
		same(t, got, "failed PARTIAL_COPY", "done")
		half := moveEntry(t, cs, drive, "sub")
		if results[0].NewID != half.ID || text(t, cs, results[1].NewID) != text(t, cs, doc.ID) {
			t.Errorf("%+v", results)
		}
		// It must be removed first: nothing is merged.
		_, got, _ = e.run(cs, jobs.Partial, args{"retry_of": id, "idempotency_key": "r1"})
		same(t, got, "failed ALREADY_EXISTS")
		if _, code := call[service.WriteResult](t, cs, "delete_folder", args{"folder_id": half.ID, "recursive": true}); code != "" {
			t.Fatal(code)
		}
		_, got, _ = e.run(cs, jobs.Completed, args{"retry_of": id, "idempotency_key": "r2"})
		same(t, got, "done")
		copied := moveEntry(t, cs, drive, "sub")
		moveEntry(t, cs, copied.ID, "scan.png")
		folder := lastID(f, "sub")
		f.do(func() {
			if n := f.nodes[lastIn(f, folder, "binaire.bin")]; n == nil || n.content != "\x00\xff\x01" {
				t.Errorf("%+v", n)
			}
		})

		e.readOnly()
		f.takeChanges()
		dest := newFolder(t, cs, git, "Copies").ID
		items, plan := simulate(t, cs, copyTo(dest), service.JobItem{ID: moveEntry(t, cs, drive, "2025").ID}, service.JobItem{ID: moveEntry(t, cs, drive, "scan.png").ID})
		same(t, planned(plan), "ready", "ready")
		_, got, results = e.run(cs, jobs.Completed, args{"operation": copyTo(dest), "items": items, "idempotency_key": "back"})
		same(t, got, "done", "done")
		if !strings.Contains(text(t, cs, moveEntry(t, cs, results[0].NewID, "bail.md").ID), "reconduction") || lastID(f, "2025") == "" {
			t.Errorf("%+v", results)
		}
		if message := e.git("log", "-1", "--format=%B"); !strings.Contains(message, "Copie des éléments par lot") {
			t.Errorf("%q", message)
		}
		// But not to write there.
		_, got, _ = e.run(cs, jobs.Partial, args{"operation": copyTo(drive), "items": []service.JobItem{{ID: results[0].NewID, Version: "x"}}, "idempotency_key": "denied"})
		same(t, got, "failed POLICY_DENIED")
		if c := f.takeChanges(); len(c) != 0 {
			t.Errorf("changes %v", c)
		}
	})
}

// Google copies by itself the files of a mount: native documents and big files too.
func TestBatchCopyInDrive(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		native := provider == manifest.ProviderGoogleDrive
		f.set("big", func(n *node) { n.parent, n.name, n.content = "f", "film.png", strings.Repeat("x", 33<<20) })
		if native {
			f.set("slides", func(n *node) {
				n.parent, n.name, n.mime = "f", "Présentation", "application/vnd.google-apps.presentation"
			})
		}
		e.approve(writableManifest(provider) + strings.Split(gitWritable, "mounts:\n")[1])
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		all := roots(t, cs)
		drive := all["/Cloud"].ID
		dest := newFolder(t, cs, drive, "Archive").ID
		big, note := moveEntry(t, cs, drive, "film.png"), moveEntry(t, cs, drive, "scan.png")
		f.takeReads()
		request := args{"operation": copyTo(dest), "items": []service.JobItem{{ID: big.ID, Version: big.Version}, {ID: note.ID, Version: note.Version}}, "idempotency_key": "k"}
		if !native {
			if _, plan := simulate(t, cs, copyTo(dest), service.JobItem{ID: big.ID}); plan.Items[0].Reason != service.CodeLimitExceeded {
				t.Errorf("%+v", plan)
			}
			_, got, _ := e.run(cs, jobs.Partial, request)
			same(t, got, "failed LIMIT_EXCEEDED", "done")
			return
		}
		_, got, _ := e.run(cs, jobs.Completed, request)
		same(t, got, "done", "done")
		if reads := f.takeReads(); slices.Contains(reads, "big") || slices.Contains(reads, "img") {
			t.Errorf("downloaded: %v", reads)
		}
		slides := moveEntry(t, cs, drive, "Présentation")
		f.takeChanges()
		_, got, _ = e.run(cs, jobs.Completed, args{"operation": copyTo(dest), "items": []service.JobItem{{ID: slides.ID, Version: slides.Version}}, "idempotency_key": "native"})
		same(t, got, "done")
		if c := f.takeChanges(); len(c) != 1 || c[0] != "POST /google/files/slides/copy" {
			t.Errorf("%v", c)
		}
		// Elsewhere, an export would lose its formatting.
		_, got, _ = e.run(cs, jobs.Partial, args{"operation": copyTo(all["/Contrats"].ID), "items": []service.JobItem{{ID: slides.ID, Version: slides.Version}}, "idempotency_key": "export"})
		same(t, got, "failed POLICY_DENIED")
		// Changed while it was copied: which version was is unknown.
		doc := newFile(t, cs, drive, "vivant.md")
		f.do(func() {
			f.duringCopy = func() { f.nodes[lastIn(f, "f", "vivant.md")].edit("autre version") }
		})
		_, got, _ = e.run(cs, jobs.Partial, args{"operation": copyTo(dest), "items": []service.JobItem{doc}, "idempotency_key": "race"})
		same(t, got, "failed WRITE_UNCONFIRMED")
	})
}

// lastIn finds an item by its parent and name. The lock must be held.
func lastIn(f *fakeCloud, parent, name string) (id string) {
	for _, n := range f.nodes {
		if n.parent == parent && n.name == name && !n.removed {
			id = n.id
		}
	}
	return id
}

// Whatever interrupts it, a copy is never made twice.
func TestBatchCopyInterrupted(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, _ := e.connect(control.Scopes...)
		r := roots(t, cs)[root].ID
		dest := newFolder(t, cs, r, "Archive").ID
		a, b := newFile(t, cs, r, "a.md"), newFile(t, cs, r, "b.md")
		// As if the server had stopped after the copy, before recording it.
		job := batch(t, cs, "", args{"operation": copyTo(dest), "items": []service.JobItem{a, b}, "idempotency_key": "k"})
		newFile(t, cs, dest, "a.md")
		e.sql(`UPDATE items SET attempted = 1`)
		e.finish()
		got, _ := e.outcomes(cs, job.JobID, jobs.Partial)
		same(t, got, "failed WRITE_UNCONFIRMED", "done")
		if f == nil {
			return
		}
		// The answer of the provider is lost, then it limits the requests.
		c, d := newFile(t, cs, r, "c.md"), newFile(t, cs, r, "d.md")
		f.takeChanges()
		f.do(func() { f.lost = true })
		id, got, _ := e.run(cs, jobs.Partial, args{"operation": copyTo(dest), "items": []service.JobItem{c, d}, "idempotency_key": "lost"})
		same(t, got, "failed WRITE_UNCONFIRMED", "done")
		_, got, _ = e.run(cs, jobs.Partial, args{"retry_of": id, "idempotency_key": "retry"})
		same(t, got, "failed WRITE_UNCONFIRMED")
		if n := len(f.takeChanges()); n != 2 {
			t.Errorf("%d changes for two copies", n)
		}
		var many []service.JobItem
		for i := range 12 {
			many = append(many, newFile(t, cs, r, fmt.Sprintf("f%02d.md", i)))
		}
		f.takeChanges()
		job = batch(t, cs, "", args{"operation": copyTo(dest), "items": many, "idempotency_key": "limited"})
		f.do(func() { f.limited = 1000 })
		e.finish()
		if st := status(t, cs, job.JobID); st.Status != jobs.Paused || st.Coverage.Remaining != 12 || len(f.takeChanges()) != 0 {
			t.Errorf("%+v", st)
		}
		f.do(func() { f.limited = 0 })
		e.sql(`UPDATE jobs SET resume = 0`)
		e.finish()
		if st := status(t, cs, job.JobID); st.Status != jobs.Completed || len(f.takeChanges()) != 12 {
			t.Errorf("%+v", st)
		}
	})
}
