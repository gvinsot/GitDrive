package server

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/jobs"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

var renaming = args{"type": "rename"}

func as(it service.JobItem, name string) service.JobItem {
	it.NewName = name
	return it
}

func TestBatchRenameEverywhere(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, _ := e.connect(control.Scopes...)
		r := roots(t, cs)[root].ID
		dir := newFolder(t, cs, r, "Lot A")
		inside, empty := newFile(t, cs, dir.ID, "dedans.md"), newFolder(t, cs, dir.ID, "Vide")
		one, changed, blocked := newFile(t, cs, r, "un.md"), newFile(t, cs, r, "modifié.md"), newFile(t, cs, r, "bloqué.md")
		newFile(t, cs, r, "Pris.md")
		freed, next, upper := newFile(t, cs, r, "libéré.md"), newFile(t, cs, r, "suivant.md"), newFile(t, cs, r, "casse.md")
		if f != nil {
			f.takeChanges()
			f.takeReads()
		}
		all := []service.JobItem{as(one, "premier.txt"), as(changed, "x.md"), as(blocked, "pris.MD"), as(service.JobItem{ID: dir.ID}, "Lot B"),
			as(freed, "ancien.md"), as(next, "libéré.md"), as(upper, "CASSE.md"), as(service.JobItem{ID: empty.ID}, "Vide"), as(inside, ".env"),
			as(service.JobItem{ID: "doc_missing", Version: "x"}, "y.md")}
		// Within another item of the request: what it is once renamed is not known yet.
		batch(t, cs, service.CodeInvalidArgument, args{"operation": renaming, "items": all, "dry_run": true})
		outer := slices.Delete(slices.Clone(all), 7, 9)
		if _, whole := simulate(t, cs, renaming, as(service.JobItem{ID: r}, "racine")); whole.Items[0].Reason != service.CodePolicyDenied {
			t.Errorf("a root renamed: %+v", whole)
		}
		exact, plan := simulate(t, cs, renaming, outer...)
		want := []string{"ready", "ready", "failed ALREADY_EXISTS", "ready", "ready", "ready", "ready", "failed NOT_FOUND"}
		same(t, planned(plan), want...)
		_, plan = simulate(t, cs, renaming, all[7:9]...)
		same(t, planned(plan), "skipped ALREADY_NAMED", "failed INVALID_ARGUMENT")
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
		request := args{"operation": renaming, "items": exact, "idempotency_key": "renommage-2026-12-31-001"}
		id, got, items := e.run(cs, jobs.Partial, request)
		same(t, got, "done", "failed VERSION_CONFLICT", "failed ALREADY_EXISTS", "done", "done", "done", "done", "failed NOT_FOUND")
		if f != nil { // One request each, and the same identifiers.
			if c := f.takeChanges(); len(c) != 5 || !strings.HasPrefix(c[0], "PATCH ") || items[0].NewID != one.ID || items[3].NewID != dir.ID {
				t.Errorf("changes %v: %+v", c, items)
			}
		}
		in := func(p string) string { return manifest.Join(root, p) }
		history := e.history("")
		for _, want := range []string{
			"start_job " + in("un.md") + " > " + in("premier.txt"),
			"rename_item " + in("un.md") + " > " + in("premier.txt"),
			"rename_item " + in("Lot A") + " > " + in("Lot B"),
			"rename_item " + in("bloqué.md") + " > " + in("pris.MD") + " ! ALREADY_EXISTS",
		} {
			if !slices.Contains(history, want) {
				t.Errorf("%q not in the history:\n  %s", want, strings.Join(history, "\n  "))
			}
		}
		e.steps()
		for range 2 { // Then after another synchronization.
			missing(t, cs, r, "un.md", "Lot A", "suivant.md", "casse.md")
			for name, want := range map[string]string{"premier.txt": "un.md", "ancien.md": "libéré.md", "libéré.md": "suivant.md", "CASSE.md": "casse.md", "bloqué.md": "bloqué.md"} {
				if got := text(t, cs, moveEntry(t, cs, r, name).ID); got != "contenu de "+want {
					t.Errorf("%s: %q", name, got)
				}
			}
			moved := moveEntry(t, cs, r, "Lot B")
			if moved.ID != items[3].NewID || items[0].NewID != moveEntry(t, cs, r, "premier.txt").ID || items[0].Path != in("premier.txt") {
				t.Errorf("%+v", items)
			}
			moveEntry(t, cs, moved.ID, "Vide")
			if got := text(t, cs, moveEntry(t, cs, moved.ID, "dedans.md").ID); got != "contenu de dedans.md" {
				t.Errorf("%q", got)
			}
			if found, code := call[service.SearchResult](t, cs, "search", args{"query": "premier"}); code != "" || len(found.Results) != 1 {
				t.Errorf("%s %+v", code, found)
			}
			e.steps()
		}

		// The new names are part of the request, and of what is resumed.
		if again := batch(t, cs, "", request); !again.Existing || again.JobID != id {
			t.Errorf("%+v", again)
		}
		exact[0].NewName = "autre.txt"
		batch(t, cs, service.CodeIdempotency, args{"operation": renaming, "items": exact, "idempotency_key": "renommage-2026-12-31-001"})
		busy := moveEntry(t, cs, r, "Pris.md")
		if _, code := call[service.WriteResult](t, cs, "delete_file", args{"id": busy.ID, "version": busy.Version}); code != "" {
			t.Fatal(code)
		}
		for i, key := range []string{"again", "and again"} { // Also from a job that already resumed another one.
			id, got, items = e.run(cs, jobs.Partial, args{"retry_of": id, "idempotency_key": key})
			if i == 0 {
				same(t, got, "failed VERSION_CONFLICT", "done", "failed NOT_FOUND")
				if items[1].Path != in("pris.MD") {
					t.Errorf("%+v", items)
				}
			} else {
				same(t, got, "failed VERSION_CONFLICT", "failed NOT_FOUND")
			}
		}
		var last []service.JobItem
		for name, to := range map[string]string{"CASSE.md": "Libéré.md", "modifié.md": "modifié.md"} {
			en := moveEntry(t, cs, r, name)
			last = append(last, service.JobItem{ID: en.ID, Version: en.Version, NewName: to})
		}
		_, got, _ = e.run(cs, jobs.Completed, args{"operation": args{"type": "rename", "conflict": "skip"}, "idempotency_key": "skip", "items": last})
		slices.Sort(got)
		same(t, got, "skipped ALREADY_EXISTS", "skipped ALREADY_NAMED")
	})
}

// Exclusions apply to paths: a new name must neither reveal nor hide anything.
func TestBatchRenameKeepsExclusions(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		if root == "/" { // Its exclusions are those of its mounts.
			t.Skip()
		}
		cs, _ := e.connect(control.Scopes...)
		policy := map[string]string{
			"/Contrats": gitWritable,
			"/Sub":      "version: 1\nworkspace: atlas\nmounts:\n  - {path: /Sub, provider: git_repository, repository: abcdefgh, index: fulltext, mcp: excerpts, write: true, exclude: ['/RH/**']}\n",
		}[root]
		if f != nil {
			_, provider, _ := strings.Cut(t.Name(), "/")
			policy = writableManifest(provider)
		}
		policy = strings.ReplaceAll(policy, "'/RH/**'", "'/RH/**', '/B/secret.md', '/B/RH/**', '/C/caché.md'")
		r := roots(t, cs)[root].ID
		hides, holds, plain, staff := newFolder(t, cs, r, "A"), newFolder(t, cs, r, "C"), newFolder(t, cs, r, "D"), newFolder(t, cs, r, "F")
		newFile(t, cs, hides.ID, "secret.md")
		newFile(t, cs, holds.ID, "caché.md")
		deep := newFolder(t, cs, plain.ID, "RH")
		newFile(t, cs, deep.ID, "paie.md")
		e.approve(policy)
		e.sync()
		e.steps()
		r = roots(t, cs)[root].ID
		holds = service.JobItem{ID: moveEntry(t, cs, r, "C").ID}
		items, _ := simulate(t, cs, renaming, as(hides, "B"), as(holds, "E"), as(plain, "B"), as(staff, "RH"))
		if f != nil {
			f.takeChanges()
		}
		_, got, _ := e.run(cs, jobs.Partial, args{"operation": renaming, "items": items, "idempotency_key": "k"})
		same(t, got, "failed INVALID_ARGUMENT", "failed POLICY_DENIED", "failed INVALID_ARGUMENT", "failed INVALID_ARGUMENT")
		if f != nil {
			if c := f.takeChanges(); len(c) != 0 {
				t.Errorf("changes %v", c)
			}
		}
	})
}

// In Git, a job is one commit if possible, and the owner's work is left alone.
func TestBatchRenameCommits(t *testing.T) {
	e := setup(t)
	e.approve(gitWritable)
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	r := roots(t, cs)["/Contrats"].ID
	lot := moveEntry(t, cs, r, "lot").ID
	list, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": lot, "limit": 100})
	var items []service.JobItem
	for i, en := range list.Entries {
		items = append(items, service.JobItem{ID: en.ID, Version: en.Version, NewName: fmt.Sprintf("avenant %02d.txt", i)})
	}
	head, _ := e.repo.Head(t.Context())
	_, got, _ := e.run(cs, jobs.Completed, args{"operation": renaming, "items": items, "idempotency_key": "k"})
	if n := strings.TrimSpace(e.git("rev-list", "--count", head+"..HEAD")); len(got) != 30 || n != "1" {
		t.Errorf("%d items, %s commits", len(got), n)
	}
	if message := e.git("log", "-1", "--format=%B"); !strings.Contains(message, "Renomme 30 éléments par lot") || !strings.Contains(message, "Connexion : conn_") {
		t.Errorf("%q", message)
	}
	if files := e.git("ls-tree", "--name-only", "HEAD", "Contrats/lot/"); strings.Contains(files, "gitkeep") || strings.Count(files, "\n") != 30 {
		t.Errorf("%s", files)
	}
	// Uncommitted, or not a regular file: refused, without preventing the others.
	e.commitIn("/Contrats/liens/a.md", "a")
	if err := os.Symlink("a.md", filepath.Join(e.repo.Dir, "Contrats/liens/lien.md")); err != nil {
		t.Fatal(err)
	}
	e.git("add", "Contrats/liens")
	e.git("-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-q", "-m", "lien", "--", "Contrats/liens")
	if err := os.WriteFile(filepath.Join(e.repo.Dir, "Contrats/lot/avenant 03.txt"), []byte("en cours"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.sync()
	var next []service.JobItem
	for _, name := range []string{"avenant 02.txt", "avenant 03.txt", "avenant 04.txt"} {
		it := moveEntry(t, cs, lot, name)
		next = append(next, service.JobItem{ID: it.ID, Version: it.Version, NewName: "suite" + name[7:]})
	}
	next = append(next, service.JobItem{ID: moveEntry(t, cs, r, "liens").ID, NewName: "Liens"})
	next, _ = simulate(t, cs, renaming, next...)
	_, got, _ = e.run(cs, jobs.Partial, args{"operation": renaming, "items": next, "idempotency_key": "dirty"})
	same(t, got, "done", "failed SOURCE_UNAVAILABLE", "done", "failed POLICY_DENIED")
	if data, err := os.ReadFile(filepath.Join(e.repo.Dir, "Contrats/lot/avenant 03.txt")); err != nil || string(data) != "en cours" {
		t.Errorf("%v %q", err, data)
	}
}

// What happened to a drive since the index was read is checked with the provider.
func TestBatchRenameChecksTheDrive(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		// Names that other systems refuse are common in Google Drive.
		f.set("odd", func(n *node) { n.parent, n.name, n.content = "f", "Bilan 01/2026 : v1.md", "bilan" })
		e.approve(writableManifest(provider))
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		drive := roots(t, cs)["/Cloud"].ID
		sub := service.JobItem{ID: moveEntry(t, cs, drive, "2025").ID, NewName: "2026"}
		scan, a := moveEntry(t, cs, drive, "scan.png"), newFile(t, cs, drive, "a.md")
		found, _ := call[service.SearchResult](t, cs, "search", args{"query": "bilan"})
		if len(found.Results) != 1 {
			t.Fatalf("%+v", found)
		}
		odd := found.Results[0]
		items, plan := simulate(t, cs, renaming, sub, as(service.JobItem{ID: scan.ID}, "image.png"), as(a, "b.md"), as(service.JobItem{ID: odd.ID}, "Bilan 2026-01.md"))
		same(t, planned(plan), "ready", "ready", "ready", "ready")
		f.takeChanges()
		f.do(func() {
			f.nodes["late"] = &node{id: "late", name: "tardif.txt", parent: "sub", content: "nouveau"}
			f.nodes["img"].parent = "out"
			f.nodes["twin"] = &node{id: "twin", name: "B.md", parent: "f", content: "homonyme"}
		})
		_, got, _ := e.run(cs, jobs.Partial, args{"operation": renaming, "items": items, "idempotency_key": "k"})
		same(t, got, "failed VERSION_CONFLICT", "failed NOT_FOUND", "failed ALREADY_EXISTS", "done")
		if c := f.takeChanges(); len(c) != 1 {
			t.Errorf("changes %v", c)
		}

		// The answer is lost: resuming finds the new name, and changes nothing more.
		f.do(func() { delete(f.nodes, "twin"); f.lost = true })
		id, got, _ := e.run(cs, jobs.Partial, args{"operation": renaming, "items": items[2:3], "idempotency_key": "lost"})
		same(t, got, "failed WRITE_UNCONFIRMED")
		_, got, results := e.run(cs, jobs.Completed, args{"retry_of": id, "idempotency_key": "found"})
		same(t, got, "done")
		if c := f.takeChanges(); len(c) != 1 || results[0].NewID != a.ID {
			t.Errorf("changes %v: %+v", c, results)
		}
		e.steps()
		moveEntry(t, cs, drive, "b.md")
	})
}

// The new names are erased with the request, as the other results.
func TestBatchRenameForgets(t *testing.T) {
	e := setup(t)
	e.approve(gitWritable)
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	file := newFile(t, cs, roots(t, cs)["/Contrats"].ID, "a.md")
	e.run(cs, jobs.Completed, args{"operation": renaming, "items": []service.JobItem{as(file, "confidentiel.md")}, "idempotency_key": "k"})
	dump := func() (all string) {
		if err := e.jobFile().QueryRow(`SELECT coalesce(group_concat(request || reason), '') ||
(SELECT coalesce(group_concat(item_id || reason || new_id), '') FROM items) FROM jobs`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	if all := dump(); strings.Count(all, "confidentiel") != 1 || strings.Contains(all, "Contrats") {
		t.Errorf("%s", all)
	}
	e.sql(`UPDATE jobs SET expires = 1700000000`)
	e.step()
	if all := dump(); strings.Contains(all, "confidentiel") {
		t.Errorf("%s", all)
	}
}

// Rights belong to paths: nothing takes the place of a declared root, even if its
// folder does not exist, and one that is hidden is not revealed.
func TestBatchKeepsRoots(t *testing.T) {
	e := setup(t)
	for _, p := range []string{"/A/sub/note.md", "/D/note.md", "/E/note.md", "/F/B/sub/note.md", "/F/Privé/note.md", "/F/Noms/note.md"} {
		e.commitIn(p, "x")
	}
	e.approve("version: 1\nworkspace: atlas\nshare: {mcp: excerpts, write: true}\nmounts:\n" +
		"  - {path: /B/sub, provider: git, mcp: \"off\"}\n  - {path: /Privé, provider: git, mcp: \"off\"}\n  - {path: /Noms, provider: git, index: fulltext, mcp: excerpts}\n")
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	r := roots(t, cs)["/"].ID
	from := moveEntry(t, cs, r, "F").ID
	head := e.git("rev-parse", "HEAD")
	entry := func(folder, name string) service.JobItem {
		return service.JobItem{ID: moveEntry(t, cs, folder, name).ID}
	}
	for key, try := range map[string]struct {
		operation args
		items     []service.JobItem
		last      string
	}{
		"rename": {renaming, []service.JobItem{as(entry(r, "A"), "B"), as(entry(r, "D"), "Privé"), as(entry(r, "E"), "noms")}, "failed ALREADY_EXISTS"},
		"copy":   {copyTo(r), []service.JobItem{entry(from, "B"), entry(from, "Privé"), entry(from, "Noms")}, "failed INVALID_ARGUMENT"},
	} {
		items, _ := simulate(t, cs, try.operation, try.items...)
		_, got, _ := e.run(cs, jobs.Partial, args{"operation": try.operation, "items": items, "idempotency_key": key})
		same(t, got, "failed INVALID_ARGUMENT", "failed INVALID_ARGUMENT", try.last)
	}
	if e.git("rev-parse", "HEAD") != head {
		t.Error("something was changed")
	}
}
