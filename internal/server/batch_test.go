package server

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/jobs"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

func moveTo(folder string) args { return args{"type": "move", "destination_folder_id": folder} }

var deletion = args{"type": "delete"}

// batch asks for a job that changes files.
func batch(t *testing.T, cs *mcp.ClientSession, want string, request args) service.StartResult {
	t.Helper()
	out, code := call[service.StartResult](t, cs, "start_job", request)
	if code != want {
		t.Fatalf("start_job %v: %q, want %q", request, code, want)
	}
	return out
}

// simulate returns the items with the versions that a simulation gives.
func simulate(t *testing.T, cs *mcp.ClientSession, operation args, items ...service.JobItem) ([]service.JobItem, *service.Plan) {
	t.Helper()
	out := batch(t, cs, "", args{"operation": operation, "items": items, "dry_run": true})
	if !out.DryRun || out.JobID != "" || out.Plan == nil || len(out.Plan.Items) != len(items) {
		t.Fatalf("%+v", out)
	}
	exact := make([]service.JobItem, len(items))
	for i, it := range out.Plan.Items {
		if it.ID != items[i].ID {
			t.Fatalf("plan out of order: %+v", out.Plan)
		}
		exact[i] = service.JobItem{ID: it.ID, Version: it.Version, Kind: it.Kind, NewName: items[i].NewName}
	}
	return exact, out.Plan
}

// outcomes sums up the items of a job, in order.
func (e *env) outcomes(cs *mcp.ClientSession, id, state string) (out []string, items []service.ItemResult) {
	e.t.Helper()
	res := e.result(cs, args{"job_id": id, "limit": 100})
	if res.Status != state || res.View != service.ViewItems || res.Complete != (state == jobs.Completed) {
		e.t.Fatalf("%s, want %s: %+v", res.Status, state, res)
	}
	c := res.Coverage
	if c.Selected != len(res.Items) || c.Selected != c.Processed+c.Failed+c.Skipped+c.Remaining {
		e.t.Errorf("coverage %+v of %d items", c, len(res.Items))
	}
	for _, it := range res.Items {
		out = append(out, strings.TrimSpace(it.Status+" "+it.Reason))
	}
	return out, res.Items
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// jobFile gives access to what the server records about jobs.
func (e *env) jobFile() *sql.DB {
	e.t.Helper()
	db, err := control.OpenSQLite(filepath.Join(e.srv.cfg.DBDir, "jobs-atlas.db"))
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = db.Close() })
	return db
}

func (e *env) sql(query string, args ...any) {
	e.t.Helper()
	if _, err := e.jobFile().Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func newFile(t *testing.T, cs *mcp.ClientSession, parent, name string) service.JobItem {
	t.Helper()
	out, code := call[service.WriteResult](t, cs, "create_file", args{"folder_id": parent, "name": name, "content": "contenu de " + name})
	if code != "" {
		t.Fatal(code)
	}
	return service.JobItem{ID: out.ID, Version: out.Version, Kind: "file"}
}

func newFolder(t *testing.T, cs *mcp.ClientSession, parent, name string) service.JobItem {
	t.Helper()
	return service.JobItem{ID: moveFolder(t, cs, parent, name).ID, Kind: "folder"}
}

func missing(t *testing.T, cs *mcp.ClientSession, parent string, names ...string) {
	t.Helper()
	list, code := call[service.ListResult](t, cs, "list_files", args{"folder_id": parent, "limit": 100})
	if code != "" {
		t.Fatal(code)
	}
	for _, en := range list.Entries {
		if slices.Contains(names, en.Name) {
			t.Errorf("%s is still there", en.Name)
		}
	}
}

// The same job has the same outcomes whatever the storage: what can be moved or
// deleted is, the rest tells why and can be resumed alone.
func TestBatchEverywhere(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, _ := e.connect(control.Scopes...)
		r := roots(t, cs)[root].ID
		dest := newFolder(t, cs, r, "Archive")
		dir := newFolder(t, cs, r, "Lot A")
		inside := newFile(t, cs, dir.ID, "dedans.md")
		one, changed, taken := newFile(t, cs, r, "un.md"), newFile(t, cs, r, "modifié.md"), newFile(t, cs, r, "PRIS.md")
		there := newFile(t, cs, dest.ID, "pris.md")

		// A simulation changes nothing, and gives the versions to ask for.
		if f != nil {
			f.takeChanges()
			f.takeReads()
		}
		all := []service.JobItem{one, changed, taken, {ID: dir.ID}, there, {ID: "doc_missing", Version: "x"}}
		exact, plan := simulate(t, cs, moveTo(dest.ID), all...)
		var got []string
		for _, it := range plan.Items {
			got = append(got, strings.TrimSpace(it.Status+" "+it.Reason))
		}
		same(t, got, "ready", "ready", "failed ALREADY_EXISTS", "ready", "skipped ALREADY_IN_PLACE", "failed NOT_FOUND")
		if plan.Ready != 3 || plan.Failed != 2 || plan.Skipped != 1 || exact[0].Version != one.Version || !strings.HasPrefix(exact[3].Version, "tree_") ||
			plan.Items[0].Path != manifest.Join(root, "un.md") {
			t.Errorf("%+v", plan)
		}
		if f != nil {
			if c, n := f.takeChanges(), f.takeReads(); len(c)+len(n) > 0 {
				t.Errorf("a simulation asked %v %v to the provider", c, n)
			}
		}

		// Modified since: this one is kept, the others move.
		if _, code := call[service.WriteResult](t, cs, "update_file", args{"id": changed.ID, "version": changed.Version, "content": "autre"}); code != "" {
			t.Fatal(code)
		}
		e.forget()
		request := args{"operation": moveTo(dest.ID), "items": exact, "idempotency_key": "k"}
		job := batch(t, cs, "", request)
		if st := status(t, cs, job.JobID); st.Status != jobs.Queued || st.Coverage.Remaining != 6 || st.PollAfter == 0 || st.Coverage.IndexAsOf != "" {
			t.Errorf("%+v", st)
		}
		e.finish()
		got, items := e.outcomes(cs, job.JobID, jobs.Partial)
		same(t, got, "done", "failed VERSION_CONFLICT", "failed ALREADY_EXISTS", "done", "skipped ALREADY_IN_PLACE", "failed NOT_FOUND")
		if items[0].NewID != moveEntry(t, cs, dest.ID, "un.md").ID || items[3].NewID != moveEntry(t, cs, dest.ID, "Lot A").ID ||
			items[0].Path != manifest.Join(root, "Archive/un.md") || items[1].Path != manifest.Join(root, "modifié.md") {
			t.Errorf("%+v", items)
		}
		moveEntry(t, cs, items[3].NewID, "dedans.md")
		missing(t, cs, r, "un.md", "Lot A")
		if errs := e.result(cs, args{"job_id": job.JobID, "view": "errors"}); len(errs.Items) != 4 || warned(errs.Warnings, "SKIPPED") != 1 || warned(errs.Warnings, service.CodeVersionConflict) != 1 {
			t.Errorf("%+v", errs)
		}
		in := func(p string) string { return manifest.Join(root, p) }
		history := e.history("")
		for _, want := range []string{
			"start_job " + in("un.md") + " > " + in("Archive"),
			"move_items " + in("un.md") + " > " + in("Archive"),
			"move_items " + in("modifié.md") + " > " + in("Archive") + " ! VERSION_CONFLICT",
			"move_items " + in("Archive/pris.md") + " > " + in("Archive") + " ! ALREADY_IN_PLACE",
		} {
			if !slices.Contains(history, want) {
				t.Errorf("%q not in the history:\n  %s", want, strings.Join(history, "\n  "))
			}
		}

		// The same request again is the same job, and changes nothing more.
		if f != nil {
			f.takeChanges()
		}
		if again := batch(t, cs, "", request); !again.Existing || again.JobID != job.JobID || again.Status != jobs.Partial {
			t.Errorf("%+v", again)
		}
		batch(t, cs, service.CodeIdempotency, args{"operation": moveTo(r), "items": exact, "idempotency_key": "k"})

		// Once the name is free, only what was not done is tried again.
		if _, code := call[service.WriteResult](t, cs, "delete_file", args{"id": there.ID, "version": there.Version}); code != "" {
			t.Fatal(code)
		}
		if f != nil {
			f.takeChanges()
		}
		retry := batch(t, cs, "", args{"retry_of": job.JobID, "idempotency_key": "again"})
		e.finish()
		got, items = e.outcomes(cs, retry.JobID, jobs.Partial)
		same(t, got, "failed VERSION_CONFLICT", "done", "failed NOT_FOUND")
		if items[1].ID != taken.ID || items[1].NewID == "" {
			t.Errorf("%+v", items)
		}
		if f != nil {
			if c := f.takeChanges(); len(c) != 1 {
				t.Errorf("changes %v", c)
			}
		}

		// Deletions need the consent, and the version of all that a folder holds.
		moved := moveEntry(t, cs, dest.ID, "Lot A")
		doomed, _ := simulate(t, cs, deletion, service.JobItem{ID: moved.ID}, service.JobItem{ID: moveEntry(t, cs, dest.ID, "un.md").ID})
		batch(t, cs, service.CodeInvalidArgument, args{"operation": deletion, "items": doomed, "idempotency_key": "d"})
		newFile(t, cs, moved.ID, "tardif.md")
		job = batch(t, cs, "", args{"operation": deletion, "items": doomed, "idempotency_key": "d", "confirm": true})
		e.finish()
		got, _ = e.outcomes(cs, job.JobID, jobs.Partial)
		same(t, got, "failed VERSION_CONFLICT", "done")
		moveEntry(t, cs, moved.ID, "tardif.md")
		missing(t, cs, dest.ID, "un.md")

		doomed, _ = simulate(t, cs, deletion, service.JobItem{ID: moved.ID}, service.JobItem{ID: moveEntry(t, cs, dest.ID, "PRIS.md").ID})
		job = batch(t, cs, "", args{"operation": deletion, "items": doomed, "idempotency_key": "e", "confirm": true})
		e.finish()
		got, items = e.outcomes(cs, job.JobID, jobs.Completed)
		same(t, got, "done", "done")
		if items[0].Path != "" {
			t.Errorf("%+v", items)
		}
		// A root cannot be deleted, even if a request ignores its simulation.
		if _, plan := simulate(t, cs, deletion, service.JobItem{ID: r}); plan.Items[0].Reason != service.CodePolicyDenied {
			t.Errorf("%+v", plan)
		}
		job = batch(t, cs, "", args{"operation": deletion, "items": []service.JobItem{{ID: r, Version: "x"}}, "idempotency_key": "root", "confirm": true})
		e.finish()
		got, _ = e.outcomes(cs, job.JobID, jobs.Partial)
		same(t, got, "failed POLICY_DENIED")
		for range 2 { // At once, and after a synchronization. An emptied folder remains.
			missing(t, cs, dest.ID, "Lot A", "PRIS.md")
			if _, code := call[service.Document](t, cs, "fetch", args{"id": inside.ID}); code != service.CodeNotFound {
				t.Error(code)
			}
			e.steps()
		}
	})
}

// Documents may be selected without version: the current one is then frozen.
func TestBatchSelection(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, _ := e.connect(control.Scopes...)
		r := roots(t, cs)[root].ID
		dest := newFolder(t, cs, r, "Archive")
		a, b := newFile(t, cs, r, "a.md"), newFile(t, cs, r, "b.md")
		newFile(t, cs, dest.ID, "c.md")
		c := newFile(t, cs, r, "c.md")
		request := args{"selection": args{"document_ids": []string{a.ID, b.ID, c.ID}},
			"operation": args{"type": "move", "destination_folder_id": dest.ID, "conflict": "skip"}, "idempotency_key": "deplacement-001", "dry_run": true}
		if out := batch(t, cs, "", request); out.Plan == nil || out.Plan.Ready != 2 || out.Plan.Skipped != 1 {
			t.Errorf("%+v", out.Plan)
		}
		request["dry_run"] = false
		job := batch(t, cs, "", request)
		if _, code := call[service.WriteResult](t, cs, "update_file", args{"id": b.ID, "version": b.Version, "content": "modifié après le lancement"}); code != "" {
			t.Fatal(code)
		}
		e.finish()
		_, items := e.outcomes(cs, job.JobID, jobs.Partial)
		got := map[string]string{}
		for _, it := range items {
			got[it.ID] = strings.TrimSpace(it.Status + " " + it.Reason)
		}
		if got[a.ID] != "done" || got[b.ID] != "failed VERSION_CONFLICT" || got[c.ID] != "skipped ALREADY_EXISTS" {
			t.Errorf("%v", got)
		}
		// A name left as asked is not to be resumed.
		retry := batch(t, cs, "", args{"retry_of": job.JobID, "idempotency_key": "r"})
		if st := status(t, cs, retry.JobID); st.Coverage.Selected != 1 {
			t.Errorf("%+v", st)
		}
	})
}

func TestInvalidBatches(t *testing.T) {
	e := setup(t)
	e.approve(gitWritable)
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	rs := roots(t, cs)
	r := rs["/Contrats"].ID
	dest := newFolder(t, cs, r, "Archive").ID
	file, lot := moveEntry(t, cs, r, "atlas.md"), moveEntry(t, cs, r, "lot")
	in := moveEntry(t, cs, lot.ID, "f00.txt")
	ok := []args{{"id": file.ID, "version": file.Version}}
	ids := args{"document_ids": []string{file.ID}}
	renamed := func(name string) []args {
		return []args{{"id": file.ID, "version": file.Version, "new_name": name}}
	}
	reading := batch(t, cs, "", args{"selection": ids, "operation": inventory, "idempotency_key": "reading"}).JobID
	running := batch(t, cs, "", args{"items": []args{{"id": in.ID, "version": in.Version}}, "operation": moveTo(dest), "idempotency_key": "running"}).JobID
	for i, c := range []struct {
		want    string
		request args
	}{
		{service.CodeInvalidArgument, args{"operation": moveTo(dest)}},
		{service.CodeInvalidArgument, args{"operation": moveTo(""), "items": ok}},
		{service.CodeInvalidArgument, args{"operation": moveTo(dest), "items": ok, "selection": ids}},
		{service.CodeInvalidArgument, args{"operation": moveTo(dest), "selection": args{"folder_ids": []string{lot.ID}}}},
		{service.CodeInvalidArgument, args{"operation": moveTo(dest), "selection": args{"document_ids": []string{lot.ID}}}},
		{service.CodeInvalidArgument, args{"operation": moveTo(dest), "items": []args{{"id": file.ID}}}},
		{service.CodeInvalidArgument, args{"operation": moveTo(dest), "items": []args{{"id": lot.ID}}}},
		{service.CodeInvalidArgument, args{"operation": moveTo(dest), "items": []args{ok[0], ok[0]}}},
		{service.CodeInvalidArgument, args{"operation": moveTo(dest), "items": []args{{"id": file.ID, "version": file.Version, "kind": "folder"}}}},
		{service.CodeInvalidArgument, args{"operation": moveTo(dest), "items": []args{{"id": lot.ID, "version": "x"}, {"id": in.ID, "version": in.Version}}}},
		{service.CodeInvalidArgument, args{"operation": args{"type": "move", "destination_folder_id": dest, "conflict": "replace"}, "items": ok}},
		{service.CodeInvalidArgument, args{"operation": args{"type": "move", "destination_folder_id": dest, "terms": []string{"x"}}, "items": ok}},
		{service.CodeInvalidArgument, args{"operation": args{"type": "delete", "destination_folder_id": dest}, "items": ok, "confirm": true}},
		{service.CodeInvalidArgument, args{"operation": deletion, "items": ok}},
		{service.CodeInvalidArgument, args{"operation": deletion, "selection": ids, "confirm": true}},
		{service.CodeInvalidArgument, args{"operation": inventory, "items": ok}},
		{service.CodeInvalidArgument, args{"operation": args{"type": "copy"}, "items": ok}},
		{service.CodeInvalidArgument, args{"operation": copyTo(dest), "items": []args{{"id": file.ID}}}},
		{service.CodeInvalidArgument, args{"operation": copyTo(dest), "selection": args{"folder_ids": []string{lot.ID}}}},
		{service.CodeInvalidArgument, args{"operation": copyTo(dest), "items": []args{{"id": file.ID, "version": file.Version, "new_name": "x.md"}}}},
		{service.CodeInvalidArgument, args{"operation": args{"type": "copy", "destination_folder_id": dest, "conflict": "replace"}, "items": ok}},
		{service.CodeInvalidArgument, args{"operation": copyTo(dest), "items": ok, "idempotency_key": ""}},
		{service.CodePolicyDenied, args{"operation": copyTo(rs["/Noms"].ID), "items": ok}},
		{service.CodeNotFound, args{"operation": copyTo("fld_x"), "items": ok}},
		{service.CodeInvalidArgument, args{"operation": renaming, "items": ok}},
		{service.CodeInvalidArgument, args{"operation": renaming, "selection": ids}},
		{service.CodeInvalidArgument, args{"operation": renaming, "items": []args{{"id": file.ID, "new_name": "x.md"}}}},
		{service.CodeInvalidArgument, args{"operation": args{"type": "rename", "destination_folder_id": dest}, "items": renamed("x.md")}},
		{service.CodeInvalidArgument, args{"operation": args{"type": "rename", "conflict": "replace"}, "items": renamed("x.md")}},
		{service.CodeInvalidArgument, args{"operation": renaming, "items": renamed("a/b.md")}},
		{service.CodeInvalidArgument, args{"operation": renaming, "items": renamed("..")}},
		{service.CodeInvalidArgument, args{"operation": renaming, "items": renamed("fin.")}},
		{service.CodeInvalidArgument, args{"operation": renaming, "items": renamed(".gitkeep")}},
		{service.CodeInvalidArgument, args{"operation": renaming, "items": renamed(".gitdrive.yaml")}},
		{service.CodeInvalidArgument, args{"operation": renaming, "items": renamed("x.md"), "idempotency_key": ""}},
		{service.CodeInvalidArgument, args{"operation": renaming, "items": []args{
			{"id": lot.ID, "version": "x", "new_name": "a"}, {"id": in.ID, "version": in.Version, "new_name": "b"}}}},
		{service.CodeInvalidArgument, args{"operation": inventory, "selection": ids, "confirm": true}},
		{service.CodeInvalidArgument, args{"operation": moveTo(dest), "items": ok, "idempotency_key": " "}},
		{service.CodeInvalidArgument, args{"retry_of": reading}},
		{service.CodeInvalidArgument, args{"retry_of": running}},
		{service.CodeInvalidArgument, args{"retry_of": running, "items": ok}},
		{service.CodeNotFound, args{"retry_of": "job_x"}},
		{service.CodeLimitExceeded, args{"operation": moveTo(dest), "items": func() (out []args) {
			for i := range service.MaxItems + 1 {
				out = append(out, args{"id": fmt.Sprint("doc_", i), "version": "x"})
			}
			return out
		}()}},
		{service.CodeNotFound, args{"operation": moveTo("fld_x"), "items": ok}},
		{service.CodePolicyDenied, args{"operation": moveTo(rs["/Noms"].ID), "items": ok}},
	} {
		if _, set := c.request["idempotency_key"]; !set {
			c.request["idempotency_key"] = "k"
		}
		if _, code := call[service.StartResult](t, cs, "start_job", c.request); code != c.want {
			t.Errorf("case %d: %q, want %q", i, code, c.want)
		}
	}
	// Reading jobs keep their views, and those that change files have theirs.
	e.finish()
	for id, view := range map[string]string{reading: "items", running: "sources"} {
		if _, code := call[service.Result](t, cs, "read_result", args{"job_id": id, "view": view}); code != service.CodeInvalidArgument {
			t.Errorf("%s: %q", view, code)
		}
	}
	batch(t, cs, service.CodeInvalidArgument, args{"retry_of": running, "idempotency_key": "nothing left"})
}

func TestBatchRights(t *testing.T) {
	e := setup(t)
	e.approve(`version: 1
workspace: atlas
share: {mcp: excerpts, write: true}
mounts:
  - {path: /Contrats, provider: git, mcp: "off"}
  - {path: /Noms, provider: git, mcp: metadata, write: true}
  - {path: /Prive, provider: git, mcp: excerpts, write: false}
`)
	e.sync()
	cs, conn := e.connect(control.Scopes...)
	rs := roots(t, cs)
	root := rs["/"].ID
	dest := newFolder(t, cs, root, "Archive").ID
	named, private := moveEntry(t, cs, rs["/Noms"].ID, "reconduction.md"), moveEntry(t, cs, rs["/Prive"].ID, "journal.md")
	free := moveEntry(t, cs, root, "ailleurs.md")
	list := []service.JobItem{{ID: named.ID, Version: named.Version}, {ID: private.ID, Version: private.Version},
		{ID: e.srv.indexes["atlas"].PathID("/Contrats/atlas.md", false), Version: "x"}, {ID: free.ID, Version: free.Version}}
	// A text limited to its name must not become readable elsewhere.
	want := []string{"failed POLICY_DENIED", "failed POLICY_DENIED", "failed NOT_FOUND"}
	_, plan := simulate(t, cs, moveTo(dest), list...)
	for i, w := range want {
		if got := plan.Items[i].Status + " " + plan.Items[i].Reason; got != w {
			t.Errorf("%d: %s", i, got)
		}
	}
	job := batch(t, cs, "", args{"operation": moveTo(dest), "items": list, "idempotency_key": "k"})
	e.finish()
	got, items := e.outcomes(cs, job.JobID, jobs.Partial)
	same(t, got, append(want, "done")...)
	if items[2].Path != "" {
		t.Errorf("hidden path: %+v", items[2])
	}

	// Without content.write, neither a job nor what offers one.
	reader, _ := e.connect(control.ScopeCatalog, control.ScopeContent, control.ScopeJobs)
	batch(t, reader, service.CodePolicyDenied, args{"operation": moveTo(dest), "items": list, "dry_run": true})
	for c, destructive := range map[*mcp.ClientSession]bool{reader: false, cs: true} {
		tools, err := c.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range tools.Tools {
			if tool.Name == "start_job" && (*tool.Annotations.DestructiveHint != destructive || strings.Contains(tool.Description, "confirm") != destructive) {
				t.Errorf("%+v", tool)
			}
		}
	}

	// A right withdrawn meanwhile stops the job before anything is changed.
	file := newFile(t, cs, root, "reste.md")
	pending := batch(t, cs, "", args{"operation": deletion, "items": []service.JobItem{file}, "idempotency_key": "late", "confirm": true})
	if _, err := e.store.SetScopes(t.Context(), conn.ID, []string{control.ScopeCatalog, control.ScopeJobs}); err != nil {
		t.Fatal(err)
	}
	e.finish()
	if st := status(t, cs, pending.JobID); st.Status != jobs.Cancelled || st.Reason != service.CodePolicyDenied {
		t.Errorf("%+v", st)
	}
	got, _ = e.outcomes(cs, pending.JobID, jobs.Cancelled)
	same(t, got, "skipped POLICY_DENIED")
	moveEntry(t, cs, root, "reste.md")
}

// Git items share a commit, which one of them does not prevent.
func TestBatchCommits(t *testing.T) {
	e := setup(t)
	e.approve(gitWritable)
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	r := roots(t, cs)["/Contrats"].ID
	dest, lot := newFolder(t, cs, r, "Archive").ID, moveEntry(t, cs, r, "lot").ID
	collect := func(folder string) (out []service.JobItem) {
		list, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": folder, "limit": 100, "filters": args{"extension": "txt"}})
		for _, en := range list.Entries {
			out = append(out, service.JobItem{ID: en.ID, Version: en.Version})
		}
		return out
	}
	commits := func(since string) int {
		out, err := exec.Command("git", "-C", e.repo.Dir, "rev-list", "--count", since+"..HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		var n int
		_, _ = fmt.Sscan(string(out), &n)
		return n
	}
	run := func(key string, request args, failed int) {
		t.Helper()
		request["idempotency_key"] = key
		job := batch(t, cs, "", request)
		e.finish()
		st := status(t, cs, job.JobID)
		if st.Coverage.Failed != failed || st.Coverage.Processed != st.Coverage.Selected-failed || st.PollAfter != 0 {
			t.Errorf("%s: %+v", key, st)
		}
	}
	items := collect(lot)
	if len(items) != 30 {
		t.Fatal(len(items))
	}
	items[17].Version = "former"
	head, _ := e.repo.Head(t.Context())
	run("move", args{"operation": moveTo(dest), "items": items}, 1)
	if n := commits(head); n > 6 {
		t.Errorf("%d commits to move 29 files", n)
	}
	// Not committed on the server: the owner is working on it.
	items = collect(dest)
	if err := os.WriteFile(filepath.Join(e.repo.Dir, "Contrats/Archive/f03.txt"), []byte("en cours"), 0o600); err != nil {
		t.Fatal(err)
	}
	items[10].Version = "former"
	run("dirty", args{"operation": deletion, "items": items, "confirm": true}, 2)
	if data, err := os.ReadFile(filepath.Join(e.repo.Dir, "Contrats/Archive/f03.txt")); err != nil || string(data) != "en cours" {
		t.Errorf("%v %q", err, data)
	}
	e.git("checkout", "--", ".")
	head, _ = e.repo.Head(t.Context())
	run("rest", args{"operation": deletion, "items": collect(dest), "confirm": true}, 0)
	if n := commits(head); n != 1 {
		t.Errorf("%d commits for one deletion", n)
	}
	moveEntry(t, cs, r, "Archive") // Emptied, not lost.
	if message := e.git("log", "-1", "--format=%B"); !strings.Contains(message, "Supprime 2 éléments par lot") || !strings.Contains(message, "Connexion : conn_") {
		t.Errorf("%q", message)
	}
}

// Each item is confirmed apart when it goes from a storage to another one.
func TestBatchBetweenStorages(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.approve(writableManifest(provider) + strings.Split(gitWritable, "mounts:\n")[1])
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		all := roots(t, cs)
		git, drive := all["/Contrats"].ID, all["/Cloud"].ID
		sub, scan := moveEntry(t, cs, drive, "2025"), moveEntry(t, cs, drive, "scan.png")
		items, plan := simulate(t, cs, moveTo(git), service.JobItem{ID: sub.ID}, service.JobItem{ID: scan.ID})
		if plan.Ready != 2 {
			t.Fatalf("%+v", plan)
		}
		// A file added during the copy keeps the original of its folder only.
		f.do(func() {
			f.afterDownload = func() {
				f.nodes["late"] = &node{id: "late", name: "tardif.txt", parent: "sub", content: "nouveau"}
			}
		})
		job := batch(t, cs, "", args{"operation": moveTo(git), "items": items, "idempotency_key": "k"})
		e.finish()
		got, results := e.outcomes(cs, job.JobID, jobs.Partial)
		same(t, got, "failed ORIGINAL_KEPT", "done")
		if results[0].NewID != moveEntry(t, cs, git, "2025").ID || lastID(f, "2025") == "" || lastID(f, "scan.png") != "" {
			t.Errorf("%+v", results)
		}
		// From both storages at once, each with its own rhythm.
		doc := moveEntry(t, cs, git, "atlas.md")
		dest := newFolder(t, cs, drive, "Rangement").ID
		note := moveEntry(t, cs, drive, "2025")
		items, _ = simulate(t, cs, moveTo(dest), service.JobItem{ID: doc.ID}, service.JobItem{ID: note.ID})
		job = batch(t, cs, "", args{"operation": moveTo(dest), "items": items, "idempotency_key": "both"})
		e.finish()
		got, _ = e.outcomes(cs, job.JobID, jobs.Partial)
		same(t, got, "done", "failed VERSION_CONFLICT") // The late file is not indexed yet.
		e.steps()
	})
}

// A provider that limits requests, or does not answer, makes the job wait.
func TestBatchWaitsForProvider(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.approve(writableManifest(provider))
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		drive := roots(t, cs)["/Cloud"].ID
		var files []service.JobItem
		for i := range 12 {
			files = append(files, newFile(t, cs, drive, fmt.Sprintf("f%02d.md", i)))
		}
		f.takeChanges()
		job := batch(t, cs, "", args{"operation": deletion, "items": files, "idempotency_key": "k", "confirm": true})
		f.do(func() { f.limited = 1000 })
		e.finish()
		st := status(t, cs, job.JobID)
		if st.Status != jobs.Paused || st.Reason != service.CodeRateLimited && st.Reason != service.CodeSourceUnavailable || st.PollAfter < 5 || st.Coverage.Remaining != 12 {
			t.Fatalf("%+v", st)
		}
		f.do(func() { f.limited = 0 })
		e.finish() // Not before the delay.
		if c := f.takeChanges(); len(c) != 0 {
			t.Errorf("the delay was not respected: %v", c)
		}
		e.sql(`UPDATE jobs SET resume = 0`)
		if !e.step() || status(t, cs, job.JobID).Coverage.Processed != 10 {
			t.Errorf("%+v", status(t, cs, job.JobID)) // A small group at a time.
		}
		// What is not done yet is not once the job is stopped.
		if st, code := call[service.JobStatus](t, cs, "cancel_job", args{"job_id": job.JobID}); code != "" || st.Coverage.Skipped != 2 || st.Status != jobs.Cancelled {
			t.Errorf("%s %+v", code, st)
		}
		e.finish()
		if c := f.takeChanges(); len(c) != 10 {
			t.Errorf("%d changes", len(c))
		}
		// A new job may take over. One that waits too long gives up.
		retry := batch(t, cs, "", args{"retry_of": job.JobID, "idempotency_key": "r", "confirm": true})
		f.do(func() { f.limited = 1000 })
		for range 6 {
			e.sql(`UPDATE jobs SET resume = 0`)
			e.finish()
		}
		e.sql(`UPDATE jobs SET resume = 0`)
		e.finish()
		if st := status(t, cs, retry.JobID); st.Status != jobs.Partial || st.Coverage.Failed != 2 {
			t.Errorf("%+v", st)
		}
	})
}

// A write whose outcome is unknown is never repeated by itself.
func TestBatchUnconfirmed(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.approve(writableManifest(provider))
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		drive := roots(t, cs)["/Cloud"].ID
		dest := newFolder(t, cs, drive, "Archive").ID
		a, b := newFile(t, cs, drive, "a.md"), newFile(t, cs, drive, "b.md")
		f.takeChanges()
		f.do(func() { f.lost = true })
		job := batch(t, cs, "", args{"operation": moveTo(dest), "items": []service.JobItem{a, b}, "idempotency_key": "k"})
		e.finish()
		got, _ := e.outcomes(cs, job.JobID, jobs.Partial)
		same(t, got, "failed WRITE_UNCONFIRMED", "done")
		if c := f.takeChanges(); len(c) != 2 {
			t.Errorf("changes %v", c)
		}
		// It was made. Resuming finds it, without another change.
		e.steps()
		retry := batch(t, cs, "", args{"retry_of": job.JobID, "idempotency_key": "r"})
		e.finish()
		got, items := e.outcomes(cs, retry.JobID, jobs.Completed)
		same(t, got, "done")
		if items[0].NewID != a.ID || len(f.takeChanges()) != 0 {
			t.Errorf("%+v", items)
		}
	})
}

// The server may stop between a change and the record of its outcome.
func TestBatchInterrupted(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, _ := e.connect(control.Scopes...)
		r := roots(t, cs)[root].ID
		gone, left := newFile(t, cs, r, "partie.md"), newFile(t, cs, r, "reste.md")
		job := batch(t, cs, "", args{"operation": deletion, "items": []service.JobItem{gone, left}, "idempotency_key": "k", "confirm": true})
		stopped := batch(t, cs, "", args{"operation": deletion, "items": []service.JobItem{gone, left}, "idempotency_key": "stopped", "confirm": true})
		if _, code := call[service.WriteResult](t, cs, "delete_file", args{"id": gone.ID, "version": gone.Version}); code != "" {
			t.Fatal(code)
		}
		e.sql(`UPDATE items SET attempted = 1`)
		e.sql(`UPDATE jobs SET state = 'cancelled', reason = 'CANCELLED_BY_CLIENT' WHERE id = ?`, stopped.JobID)
		e.sql(`UPDATE items SET attempted = 0 WHERE job_id = ? AND seq = 1`, stopped.JobID)
		if err := e.srv.Close(); err != nil {
			t.Fatal(err)
		}
		e.sync()
		e.steps()
		e.finish()
		got, _ := e.outcomes(cs, job.JobID, jobs.Partial)
		same(t, got, "failed WRITE_UNCONFIRMED", "done")
		got, _ = e.outcomes(cs, stopped.JobID, jobs.Cancelled)
		if got[0] != "failed WRITE_UNCONFIRMED" {
			t.Errorf("%q", got)
		}
	})
}

// The background task does it all, and stops once the change in progress ends.
func TestBatchWorker(t *testing.T) {
	e := setup(t)
	e.approve(gitWritable)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan struct{})
	go func() { defer close(stopped); e.srv.Run(ctx) }()
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	r := roots(t, cs)["/Contrats"].ID
	job := batch(t, cs, "", args{"operation": deletion, "items": []service.JobItem{newFile(t, cs, r, "a.md")}, "idempotency_key": "k", "confirm": true})
	deadline := time.Now().Add(20 * time.Second)
	for status(t, cs, job.JobID).PollAfter != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the job does not end")
		}
		time.Sleep(20 * time.Millisecond)
	}
	got, _ := e.outcomes(cs, job.JobID, jobs.Completed)
	same(t, got, "done")
	cancel()
	<-stopped
}

// Neither names nor texts reach the job file, and nothing remains once expired.
func TestBatchFile(t *testing.T) {
	e := setup(t)
	e.approve(gitWritable)
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	r := roots(t, cs)["/Contrats"].ID
	request := args{"operation": deletion, "items": []service.JobItem{newFile(t, cs, r, "confidentiel.md")}, "idempotency_key": "k", "confirm": true}
	job := batch(t, cs, "", request)
	e.finish()
	db := e.jobFile()
	var all string
	if err := db.QueryRow(`SELECT group_concat(j.request || j.reason || i.item_id || i.reason || i.new_id) FROM jobs j JOIN items i ON i.job_id = j.id`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	if all == "" || strings.Contains(all, "confidentiel") || strings.Contains(all, "Contrats") {
		t.Errorf("unexpected content in the job file: %s", all)
	}
	e.sql(`UPDATE jobs SET expires = 1`)
	batch(t, cs, service.CodeResultExpired, args{"retry_of": job.JobID, "idempotency_key": "r", "confirm": true})
	e.sql(`UPDATE jobs SET expires = ?`, time.Now().Add(-time.Hour).Unix())
	e.step()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM items`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%v: %d items", err, n)
	}
}
