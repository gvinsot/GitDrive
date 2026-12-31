package server

import (
	"context"
	"database/sql"
	"fmt"
	"os"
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

// step advances the jobs once, as the background task does.
func (e *env) step() bool {
	e.t.Helper()
	reading, err := e.srv.service.StepJobs(e.t.Context(), "atlas")
	if err != nil {
		e.t.Fatal(err)
	}
	writing, err := e.srv.service.StepWrites(e.t.Context(), "atlas")
	if err != nil {
		e.t.Fatal(err)
	}
	return reading || writing
}

func (e *env) finish() {
	e.t.Helper()
	for range 100 {
		if !e.step() {
			return
		}
	}
	e.t.Fatal("the jobs do not end")
}

func start(t *testing.T, cs *mcp.ClientSession, key string, selection, operation args) (service.StartResult, string) {
	t.Helper()
	return call[service.StartResult](t, cs, "start_job", args{"selection": selection, "operation": operation, "idempotency_key": key})
}

func (e *env) result(cs *mcp.ClientSession, request args) service.Result {
	e.t.Helper()
	res, code := call[service.Result](e.t, cs, "read_result", request)
	if code != "" {
		e.t.Fatal(code)
	}
	return res
}

func status(t *testing.T, cs *mcp.ClientSession, id string) service.JobStatus {
	t.Helper()
	st, code := call[service.JobStatus](t, cs, "get_job", args{"job_id": id})
	if code != "" {
		t.Fatal(code)
	}
	return st
}

var (
	inventory = args{"type": "inventory", "group_by": []string{"extension"}}
	findTerms = args{"type": "find_terms", "terms": []string{"TACITE reconduction", "prix"}}
)

func warned(list []service.JobWarning, code string) int {
	for _, w := range list {
		if w.Code == code {
			return max(w.Files, 1)
		}
	}
	return 0
}

func TestInventoryJob(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	rs := roots(t, cs)
	sel := args{"folder_ids": []string{rs["/Contrats"].ID, rs["/Noms"].ID}}
	est, code := call[service.StartResult](t, cs, "start_job", args{"selection": sel, "operation": inventory, "dry_run": true})
	if code != "" || !est.DryRun || est.JobID != "" || est.Estimate.Candidates != 34 || est.Estimate.WithoutText != 1 || !est.Estimate.WithinLimit {
		t.Fatalf("%s %+v %+v", code, est, est.Estimate)
	}
	job, code := start(t, cs, "k", sel, inventory)
	if code != "" || job.Status != jobs.Queued {
		t.Fatalf("%s %+v", code, job)
	}
	if st := status(t, cs, job.JobID); st.PollAfter == 0 || warned(st.Warnings, "NOT_FINISHED") == 0 {
		t.Errorf("%+v", st)
	}
	e.finish()
	res := e.result(cs, args{"job_id": job.JobID, "limit": 2})
	if !res.Complete || res.Status != jobs.Completed || res.Coverage.Selected != 34 || res.Coverage.Processed != 34 ||
		len(res.Groups) != 2 || *res.Groups[0].Extension != "md" || res.Groups[0].Files != 2 || *res.Groups[1].Extension != "png" || res.NextCursor == nil {
		t.Fatalf("%+v", res)
	}
	res = e.result(cs, args{"job_id": job.JobID, "limit": 2, "cursor": *res.NextCursor})
	if len(res.Groups) != 1 || res.Groups[0].Files != 31 || res.Groups[0].Provider != nil || res.NextCursor != nil {
		t.Fatalf("%+v", res)
	}
	src := e.result(cs, args{"job_id": job.JobID, "view": "sources", "group_id": res.Groups[0].ID, "limit": 100})
	if len(src.Documents) != 31 || !strings.HasSuffix(src.Documents[0].Path, ".txt") {
		t.Errorf("%d sources", len(src.Documents))
	}
	if _, code := call[service.Result](t, cs, "read_result", args{"job_id": job.JobID, "view": "sources", "group_id": "grp_x"}); code != service.CodeNotFound {
		t.Error(code)
	}

	// The same request gives the same job, another one needs another key.
	reversed := args{"folder_ids": []string{rs["/Noms"].ID, rs["/Contrats"].ID, rs["/Noms"].ID}}
	if again, code := start(t, cs, "k", reversed, inventory); code != "" || !again.Existing || again.JobID != job.JobID {
		t.Errorf("%s %+v", code, again)
	}
	if _, code := start(t, cs, "k", sel, findTerms); code != service.CodePolicyDenied { // /Noms has no readable text.
		t.Error(code)
	}
	if _, code := start(t, cs, "k", args{"folder_ids": []string{rs["/Noms"].ID}}, inventory); code != service.CodeIdempotency {
		t.Error(code)
	}
	// An empty but up-to-date selection is a success.
	empty, _ := start(t, cs, "empty", args{"folder_ids": []string{rs["/Noms"].ID}, "filters": args{"extension": "zip"}}, inventory)
	e.finish()
	if res := e.result(cs, args{"job_id": empty.JobID}); !res.Complete || res.Coverage.Selected != 0 || len(res.Warnings) != 0 {
		t.Errorf("%+v", res)
	}
	// Jobs belong to one connection.
	other, _ := e.connect(control.Scopes...)
	for _, tool := range []string{"get_job", "read_result", "cancel_job"} {
		if _, code := call[args](t, other, tool, args{"job_id": job.JobID}); code != service.CodeNotFound {
			t.Errorf("%s: %s", tool, code)
		}
	}
}

func TestFindTermsJob(t *testing.T) {
	e := setup(t)
	e.commit("Contrats/bail.txt", "Prix, prix, PRIX, prix, prix et prix.\nTacite\nreconduction\n")
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	sel := args{"folder_ids": []string{roots(t, cs)["/Contrats"].ID}}
	job, code := start(t, cs, "any", sel, findTerms)
	if code != "" {
		t.Fatal(code)
	}
	e.finish()
	res := e.result(cs, args{"job_id": job.JobID})
	// The scan has no text: the result says that it is not complete.
	if res.Complete || res.Status != jobs.Partial || res.Coverage.Failed != 1 || warned(res.Warnings, "UNSUPPORTED_FORMAT") != 1 ||
		res.Matches.Examined != 33 || res.Matches.Matched != 2 || res.Matches.Occurrences != 9 || len(res.Documents) != 2 {
		t.Fatalf("%+v %+v", res, res.Matches)
	}
	d := res.Documents[0]
	if d.Title != "bail.txt" || d.Terms[0].Passages[0] != (service.Locator{LineStart: 2, LineEnd: 3}) ||
		d.Terms[1].Occurrences != 6 || len(d.Terms[1].Passages) != 5 || !d.Terms[1].Truncated {
		t.Errorf("%+v", d)
	}
	// A reference leads to the passage.
	doc, code := call[service.Document](t, cs, "fetch", args{"id": d.ID, "version": d.Version, "locator": d.Terms[0].Passages[0]})
	if code != "" || doc.Text != "Tacite\nreconduction\n" {
		t.Errorf("%s %q", code, doc.Text)
	}
	errs := e.result(cs, args{"job_id": job.JobID, "view": "errors"})
	if len(errs.Documents) != 1 || errs.Documents[0].Title != "scan.png" || errs.Documents[0].Reason != "UNSUPPORTED_FORMAT" {
		t.Errorf("%+v", errs.Documents)
	}
	exact, _ := start(t, cs, "all", args{"document_ids": []string{d.ID, res.Documents[1].ID}},
		args{"type": "find_terms", "terms": []string{"tacite", "Prix"}, "match": "all", "case_sensitive": true})
	e.finish()
	if res := e.result(cs, args{"job_id": exact.JobID}); !res.Complete || len(res.Documents) != 1 || res.Documents[0].Title != "atlas.md" {
		t.Errorf("%+v", res)
	}
	// After a change, the examined version is still the one announced.
	e.commit("Contrats/bail.txt", "autre")
	e.sync()
	if d := e.result(cs, args{"job_id": job.JobID}).Documents[0]; !d.Outdated || d.Version != res.Documents[0].Version {
		t.Errorf("%+v", d)
	}
}

func TestJobRights(t *testing.T) {
	e := setup(t)
	full, _ := e.connect(control.Scopes...)
	rs := roots(t, full)
	x := e.srv.indexes["atlas"]
	tx, err := x.View(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var private string
	err = tx.QueryRow(`SELECT id FROM folders WHERE path = '/Prive'`).Scan(&private)
	_ = tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	catalog, _ := e.connect(control.ScopeCatalog, control.ScopeJobs)
	content, _ := e.connect(control.ScopeContent, control.ScopeJobs)
	for i, c := range []struct {
		cs        *mcp.ClientSession
		folder    string
		operation args
		want      string
	}{
		{full, rs["/Ventes"].ID, inventory, service.CodePolicyDenied},
		{full, rs["/Ventes"].ID, findTerms, service.CodePolicyDenied},
		{full, rs["/Noms"].ID, findTerms, service.CodePolicyDenied},
		{full, private, inventory, service.CodeNotFound},
		{full, "fld_x", inventory, service.CodeNotFound},
		{full, rs["/Cloud"].ID, inventory, service.CodeSourceUnavailable},
		{catalog, rs["/Contrats"].ID, findTerms, service.CodePolicyDenied},
		{catalog, rs["/Contrats"].ID, inventory, ""},
		{content, rs["/Contrats"].ID, inventory, service.CodePolicyDenied},
		{content, rs["/Contrats"].ID, findTerms, ""},
	} {
		if _, code := start(t, c.cs, fmt.Sprint(i), args{"folder_ids": []string{c.folder}}, c.operation); code != c.want {
			t.Errorf("case %d: %q, want %q", i, code, c.want)
		}
	}
	reader, _ := e.connect(control.ScopeCatalog, control.ScopeContent)
	if tools, err := reader.ListTools(t.Context(), nil); err != nil || len(tools.Tools) != 6 {
		t.Errorf("job tools offered without jobs.run: %v", err)
	}
}

func TestInvalidJobs(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	sel := args{"folder_ids": []string{roots(t, cs)["/Contrats"].ID}}
	for i, c := range []struct {
		key       string
		selection args
		operation args
	}{
		{"", sel, inventory},
		{"k", args{}, inventory},
		{"k", args{"folder_ids": []string{"a"}, "document_ids": []string{"b"}}, inventory},
		{"k", args{"document_ids": []string{"b"}, "filters": args{"extension": "md"}}, inventory},
		{"k", args{"folder_ids": sel["folder_ids"], "filters": args{"modified_from": "hier"}}, inventory},
		{"k", sel, args{"type": "sql"}},
		{"k", sel, args{"type": "inventory"}},
		{"k", sel, args{"type": "inventory", "group_by": []string{"path"}}},
		{"k", sel, args{"type": "inventory", "group_by": []string{"provider", "provider"}}},
		{"k", sel, args{"type": "inventory", "group_by": []string{"provider"}, "terms": []string{"x"}}},
		{"k", sel, args{"type": "find_terms"}},
		{"k", sel, args{"type": "find_terms", "terms": []string{" \n"}}},
		{"k", sel, args{"type": "find_terms", "terms": []string{"a", "A"}}},
		{"k", sel, args{"type": "find_terms", "terms": []string{strings.Repeat("a", 201)}}},
		{"k", sel, args{"type": "find_terms", "terms": []string{"a"}, "match": "some"}},
	} {
		if _, code := start(t, cs, c.key, c.selection, c.operation); code != service.CodeInvalidArgument {
			t.Errorf("case %d: %q", i, code)
		}
	}
	for i := range service.MaxActiveJobs {
		if _, code := start(t, cs, fmt.Sprint(i), sel, inventory); code != "" {
			t.Fatal(code)
		}
	}
	if _, code := start(t, cs, "more", sel, inventory); code != service.CodeLimitExceeded {
		t.Error(code)
	}
}

// many commits files that all match, more than one step can process.
func (e *env) many(n int) {
	e.t.Helper()
	for i := range n {
		name := filepath.Join(e.repo.Dir, "Contrats", "lot", fmt.Sprintf("m%03d.txt", i))
		if err := os.WriteFile(name, []byte("Le prix.\n"), 0o600); err != nil {
			e.t.Fatal(err)
		}
	}
	e.commit("Contrats/last.txt", "sans")
	e.sync()
}

func TestJobResumesAfterRestart(t *testing.T) {
	e := setup(t)
	e.many(250)
	cs, _ := e.connect(control.Scopes...)
	sel := args{"folder_ids": []string{roots(t, cs)["/Contrats"].ID}}
	job, _ := start(t, cs, "k", sel, findTerms)
	e.step() // Freezes the selection.
	e.step()
	st := status(t, cs, job.JobID)
	if st.Status != jobs.Running || st.Coverage.Processed == 0 || st.Coverage.Remaining == 0 {
		t.Fatalf("%+v", st)
	}
	partial := e.result(cs, args{"job_id": job.JobID, "limit": 1})
	if partial.Complete || warned(partial.Warnings, "NOT_FINISHED") == 0 || partial.NextCursor == nil {
		t.Errorf("%+v", partial)
	}

	e.http.Close()
	if err := e.srv.Close(); err != nil {
		t.Fatal(err)
	}
	e.srv = New(e.srv.cfg, e.store)
	t.Cleanup(func() { _ = e.srv.Close() })
	e.sync()
	e.finish()
	c, err := e.store.Connections(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Same connection. The test server is closed: call the service directly.
	seen := map[string]bool{}
	req := service.ResultRequest{JobID: job.JobID, Limit: 100}
	for {
		res, err := e.srv.service.Result(t.Context(), c[0], req)
		if err != nil {
			t.Fatal(err)
		}
		if res.Matches.Matched != 251 || res.Matches.Occurrences != 252 || res.Coverage.Processed != 283 || res.Coverage.Remaining != 0 {
			t.Fatalf("%+v %+v", res.Matches, res.Coverage)
		}
		for _, d := range res.Documents {
			if seen[d.ID] {
				t.Errorf("%s returned twice", d.Path)
			}
			seen[d.ID] = true
		}
		if res.NextCursor == nil {
			break
		}
		req.Cursor = *res.NextCursor
	}
	if len(seen) != 251 {
		t.Errorf("%d documents", len(seen))
	}
}

func TestJobFollowsAccessChanges(t *testing.T) {
	e := setup(t)
	e.many(150)
	cs, conn := e.connect(control.Scopes...)
	sel := args{"folder_ids": []string{roots(t, cs)["/Contrats"].ID}}
	done, _ := start(t, cs, "done", sel, args{"type": "find_terms", "terms": []string{"prix"}})
	counted, _ := start(t, cs, "counted", sel, inventory)
	e.finish()
	first := e.result(cs, args{"job_id": done.JobID})
	files := e.result(cs, args{"job_id": counted.JobID}).Coverage.Processed

	// A new exclusion hides documents, including from former results.
	e.approve(strings.Replace(testManifest, "'/RH/**'", "'/lot/**'", 1))
	if _, code := call[service.Result](t, cs, "read_result", args{"job_id": done.JobID}); code != service.CodeIndexIncomplete {
		t.Error(code)
	}
	e.sync()
	running, _ := start(t, cs, "running", sel, findTerms)
	if _, code := call[service.Result](t, cs, "read_result", args{"job_id": done.JobID, "cursor": *first.NextCursor}); code != service.CodeCursorExpired {
		t.Error(code)
	}
	res := e.result(cs, args{"job_id": done.JobID})
	if res.Complete || res.Coverage.Withdrawn != 180 || warned(res.Warnings, "WITHDRAWN") != 180 || len(res.Documents) != 1 || res.Matches.Matched != 1 {
		t.Errorf("%+v %+v", res, res.Matches)
	}
	if res := e.result(cs, args{"job_id": counted.JobID}); res.Status != jobs.Partial || res.Coverage.Processed != files-180 {
		t.Errorf("%+v", res)
	}
	// Withdrawing the text withdraws the results, not the inventory.
	e.step()
	e.approve(strings.Replace(testManifest, "mcp: excerpts, exclude", "mcp: metadata, exclude", 1))
	e.sync()
	e.finish()
	for _, id := range []string{done.JobID, running.JobID} {
		if res := e.result(cs, args{"job_id": id}); res.Complete || res.Matches.Matched != 0 || len(res.Documents) != 0 {
			t.Errorf("%+v", res)
		}
	}
	if res := e.result(cs, args{"job_id": counted.JobID}); res.Coverage.Processed == 0 {
		t.Errorf("%+v", res)
	}
	// Revoking the connection interrupts its jobs.
	last, _ := start(t, cs, "last", sel, inventory)
	if err := e.store.Revoke(t.Context(), conn.ID); err != nil {
		t.Fatal(err)
	}
	e.finish()
	j, err := e.srv.jobStore("atlas").Get(t.Context(), conn.ID, last.JobID)
	if err != nil || j.State != jobs.Cancelled || j.Reason != service.ReasonConnectionClosed {
		t.Errorf("%v %+v", err, j)
	}
}

// The rights of a connection may change while it has jobs.
func TestJobFollowsConnectionRights(t *testing.T) {
	e := setup(t)
	cs, conn := e.connect(control.Scopes...)
	sel := args{"folder_ids": []string{roots(t, cs)["/Contrats"].ID}}
	done, _ := start(t, cs, "done", sel, findTerms)
	e.finish()
	if res := e.result(cs, args{"job_id": done.JobID}); res.Matches.Matched == 0 {
		t.Fatalf("%+v", res)
	}
	set := func(scopes ...string) {
		t.Helper()
		if _, err := e.store.SetScopes(t.Context(), conn.ID, scopes); err != nil {
			t.Fatal(err)
		}
	}
	set(control.ScopeCatalog, control.ScopeJobs)
	if res := e.result(cs, args{"job_id": done.JobID}); res.Complete || res.Matches.Matched != 0 || len(res.Documents) != 0 {
		t.Errorf("results on texts that may no longer be read: %+v", res)
	}
	running, _ := start(t, cs, "running", sel, inventory)
	set(control.ScopeCatalog)
	e.finish()
	j, err := e.srv.jobStore("atlas").Get(t.Context(), conn.ID, running.JobID)
	if err != nil || j.State != jobs.Cancelled || j.Reason != service.CodePolicyDenied {
		t.Errorf("%v %+v", err, j)
	}
}

func TestJobVersionChangeAndCancel(t *testing.T) {
	e := setup(t)
	e.many(150)
	cs, _ := e.connect(control.Scopes...)
	sel := args{"folder_ids": []string{roots(t, cs)["/Contrats"].ID}}
	job, _ := start(t, cs, "k", sel, findTerms)
	e.step()
	e.commit("Contrats/atlas.md", "prix prix prix")
	e.sync()
	e.finish()
	// The frozen version is gone: the new one is not counted in its place.
	res := e.result(cs, args{"job_id": job.JobID})
	if res.Status != jobs.Partial || warned(res.Warnings, service.ReasonVersionChanged) != 1 || res.Matches.Matched != 150 {
		t.Errorf("%+v %+v", res, res.Matches)
	}
	stopped, _ := start(t, cs, "stop", sel, findTerms)
	e.step()
	e.step()
	st, code := call[service.JobStatus](t, cs, "cancel_job", args{"job_id": stopped.JobID})
	if code != "" || st.Status != jobs.Cancelled || st.Coverage.Processed == 0 || st.PollAfter != 0 {
		t.Errorf("%s %+v", code, st)
	}
	e.finish()
	if again := status(t, cs, stopped.JobID); again.Status != jobs.Cancelled || again.Coverage != st.Coverage {
		t.Errorf("%+v", again)
	}
	if st, _ := call[service.JobStatus](t, cs, "cancel_job", args{"job_id": job.JobID}); st.Status != jobs.Partial {
		t.Errorf("%+v", st)
	}
}

func TestJobExpires(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	sel := args{"folder_ids": []string{roots(t, cs)["/Contrats"].ID}}
	job, _ := start(t, cs, "k", sel, findTerms)
	e.finish()
	db, err := control.OpenSQLite(filepath.Join(e.srv.cfg.DBDir, "jobs-atlas.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE jobs SET expires = 1`); err != nil {
		t.Fatal(err)
	}
	for range 2 { // Before, then after the purge.
		if _, code := call[service.Result](t, cs, "read_result", args{"job_id": job.JobID}); code != service.CodeResultExpired {
			t.Error(code)
		}
		if _, err := db.Exec(`UPDATE jobs SET expires = ?`, time.Now().Add(-time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
		e.step()
	}
	var left int
	var request string
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM documents), request FROM jobs`).Scan(&left, &request); err != nil || left != 0 || request != "" {
		t.Errorf("%v: %d documents, request %q", err, left, request)
	}
	// The key can be used again.
	if again, code := start(t, cs, "k", sel, findTerms); code != "" || again.Existing || again.JobID == job.JobID {
		t.Errorf("%s %+v", code, again)
	}
}

func TestCloudJob(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		// The same folder mounted twice through nested folders: files count once.
		drive := ""
		if provider == manifest.ProviderOneDrive {
			drive = "drive_id: d1, "
		}
		e.approve(strings.Replace(cloudManifest(provider, "'/RH/**'"), "mounts:\n", "mounts:\n  - {path: /Alias, provider: "+provider+
			", account: a, "+drive+"folder_id: sub, index: fulltext, mcp: excerpts}\n", 1))
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		rs := roots(t, cs)
		sel := args{"folder_ids": []string{rs["/Alias"].ID, rs["/Cloud"].ID}}
		job, code := start(t, cs, "k", sel, args{"type": "find_terms", "terms": []string{"tacite", "homonyme"}})
		if code != "" {
			t.Fatal(code)
		}
		e.step()
		// While the access is not confirmed, the job waits and shows nothing.
		f.do(func() { f.revoked = true })
		e.steps()
		e.finish()
		if st := status(t, cs, job.JobID); st.Status != jobs.Paused || st.Reason != service.CodeSourceUnavailable || st.PollAfter == 0 {
			t.Errorf("%+v", st)
		}
		if _, code := call[service.Result](t, cs, "read_result", args{"job_id": job.JobID}); code != service.CodeSourceUnavailable {
			t.Error(code)
		}
		f.do(func() { f.revoked = false })
		connectAccount(t, e, provider)
		e.steps()
		e.finish()
		res := e.result(cs, args{"job_id": job.JobID})
		if res.Coverage.Selected != 4 || res.Matches.Matched != 3 || res.Coverage.IndexAsOf == "" {
			t.Errorf("%+v %+v", res.Coverage, res.Matches)
		}
		f.set("dup1", func(n *node) { n.parent = "out" })
		e.steps()
		if res := e.result(cs, args{"job_id": job.JobID}); res.Coverage.Withdrawn != 1 || res.Matches.Matched != 2 {
			t.Errorf("%+v", res)
		}
		if err := e.store.RemoveAccount(t.Context(), "a"); err != nil {
			t.Fatal(err)
		}
		e.steps()
		if _, code := call[service.Result](t, cs, "read_result", args{"job_id": job.JobID}); code != service.CodeSourceUnavailable {
			t.Error(code)
		}
	})
}

// The background task processes jobs without being driven by the test.
func TestJobWorker(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan struct{})
	go func() { defer close(stopped); e.srv.Run(ctx) }()
	cs, _ := e.connect(control.Scopes...)
	job, _ := start(t, cs, "k", args{"folder_ids": []string{roots(t, cs)["/Contrats"].ID}}, findTerms)
	deadline := time.Now().Add(20 * time.Second)
	for status(t, cs, job.JobID).PollAfter != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the job does not end")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if res := e.result(cs, args{"job_id": job.JobID}); res.Matches.Matched != 1 {
		t.Errorf("%+v", res.Matches)
	}
	cancel()
	<-stopped
}

// Job files must not hold any name or text of a document.
func TestJobFileHoldsNoDocumentText(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	start(t, cs, "k", args{"folder_ids": []string{roots(t, cs)["/Contrats"].ID}}, args{"type": "find_terms", "terms": []string{"prix"}})
	e.finish()
	db, err := control.OpenSQLite(filepath.Join(e.srv.cfg.DBDir, "jobs-atlas.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var all sql.NullString
	if err := db.QueryRow(`SELECT group_concat(object || root || detail || doc_id) FROM documents`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(all.String, `"n":1`) || slices.ContainsFunc([]string{"atlas.md", "euros", "Prix"}, func(s string) bool { return strings.Contains(all.String, s) }) {
		t.Error("unexpected content in the job file")
	}
}
