package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"

	"github.com/gvinsot/GitDrive/internal/cloud"
	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/manifest"
	"github.com/gvinsot/GitDrive/internal/service"
)

func moveEntry(t *testing.T, cs *mcp.ClientSession, parent, name string) service.MoveItem {
	t.Helper()
	list, code := call[service.ListResult](t, cs, "list_files", args{"folder_id": parent, "limit": 100})
	for _, e := range list.Entries {
		if e.Name == name {
			return service.MoveItem{ID: e.ID, Version: e.Version}
		}
	}
	t.Fatalf("%q missing: %s %+v", name, code, list)
	return service.MoveItem{}
}

func move(t *testing.T, cs *mcp.ClientSession, want, dst string, items ...service.MoveItem) service.MoveResult {
	t.Helper()
	out, code := call[service.MoveResult](t, cs, "move_items", service.MoveRequest{FolderID: dst, Items: items})
	if code != want {
		t.Fatalf("move: got %q want %q: %+v", code, want, out)
	}
	if want != "" {
		return out
	}
	if len(out.Warnings) != 0 || len(out.Items) != len(items) {
		t.Fatalf("%+v", out)
	}
	for _, item := range out.Items {
		if item.Status != "moved" || item.ID == "" {
			t.Fatalf("%+v", out)
		}
	}
	return out
}

func moveFolder(t *testing.T, cs *mcp.ClientSession, parent, name string) service.MoveItem {
	t.Helper()
	r, code := call[service.WriteResult](t, cs, "create_folder", args{"folder_id": parent, "name": name})
	if code != "" {
		t.Fatal(code)
	}
	return service.MoveItem{ID: r.ID}
}

func TestMoveEverywhere(t *testing.T) {
	everyStorage(t, func(t *testing.T, e *env, root string, f *fakeCloud) {
		cs, _ := e.connect(control.Scopes...)
		r := roots(t, cs)[root].ID
		dest := moveFolder(t, cs, r, "Archive")
		dir := moveFolder(t, cs, r, "Lot A")
		empty := moveFolder(t, cs, dir.ID, "Vide")
		file := func(parent, name string) service.MoveItem {
			out, code := call[service.WriteResult](t, cs, "create_file", args{"folder_id": parent, "name": name, "content": "déplacement"})
			if code != "" {
				t.Fatal(code)
			}
			return service.MoveItem{ID: out.ID, Version: out.Version}
		}
		sub := file(dir.ID, "sous.md")
		loose := file(r, "à part.txt")
		move(t, cs, service.CodePolicyDenied, dest.ID, service.MoveItem{ID: r})
		move(t, cs, service.CodeInvalidArgument, empty.ID, dir)
		move(t, cs, service.CodeInvalidArgument, dest.ID, dir, sub)
		move(t, cs, service.CodeInvalidArgument, dest.ID, loose, loose)
		move(t, cs, service.CodeInvalidArgument, dest.ID, service.MoveItem{ID: loose.ID})
		move(t, cs, service.CodeAlreadyExists, r, loose)
		move(t, cs, service.CodeVersionConflict, dest.ID, dir, service.MoveItem{ID: loose.ID, Version: "old"})
		if f != nil {
			f.takeChanges()
			f.takeReads()
		}
		out := move(t, cs, "", dest.ID, loose, dir)
		if f != nil {
			if got := f.takeChanges(); len(got) != 2 || !strings.HasPrefix(got[0], "PATCH ") || !strings.HasPrefix(got[1], "PATCH ") {
				t.Fatalf("native moves: %v", got)
			}
			reads := f.takeReads()
			if slices.Contains(reads, lastID(f, "sous.md")) || slices.Contains(reads, lastID(f, "à part.txt")) || strings.Count(strings.Join(reads, " "), lastID(f, "Archive")) != 1 {
				t.Fatalf("unnecessary reads: %v", reads)
			}
			if out.Items[0].ID != loose.ID || out.Items[1].ID != dir.ID {
				t.Fatal("native move changed identifiers")
			}
		}
		for range 2 {
			folder := moveEntry(t, cs, dest.ID, "Lot A")
			if folder.ID != out.Items[1].ID || moveEntry(t, cs, dest.ID, "à part.txt").ID != out.Items[0].ID {
				t.Fatal(out)
			}
			moveEntry(t, cs, folder.ID, "Vide")
			child := moveEntry(t, cs, folder.ID, "sous.md")
			if doc, code := call[service.Document](t, cs, "fetch", args{"id": child.ID}); code != "" || doc.Text != "déplacement" {
				t.Fatalf("%s %+v", code, doc)
			}
			e.steps()
		}
	})
}

func TestMoveGitBatch(t *testing.T) {
	e := setup(t)
	e.approve(gitWritable)
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	root := roots(t, cs)["/Contrats"].ID
	dst := moveFolder(t, cs, root, "Archive")
	lot := moveEntry(t, cs, root, "lot")
	list, _ := call[service.ListResult](t, cs, "list_files", args{"folder_id": lot.ID, "limit": 100})
	items := []service.MoveItem{}
	for _, en := range list.Entries {
		items = append(items, service.MoveItem{ID: en.ID, Version: en.Version})
	}
	before, _ := e.repo.Head(t.Context())
	move(t, cs, "", dst.ID, items...)
	parent, err := exec.Command("git", "-C", e.repo.Dir, "rev-parse", "HEAD^").Output()
	if err != nil || strings.TrimSpace(string(parent)) != before {
		t.Fatalf("expected one commit: %v", err)
	}
	moveEntry(t, cs, root, "lot")
	if got, code := call[service.ListResult](t, cs, "list_files", args{"folder_id": dst.ID, "limit": 100, "filters": args{"extension": "txt"}}); code != "" || len(got.Entries) != 30 {
		t.Fatalf("%s %+v", code, got)
	}
}

func TestMoveGitAndDrive(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.approve(writableManifest(provider) + strings.Split(gitWritable, "mounts:\n")[1])
		e.commitIn("/Contrats/sub/binaire.bin", "\x00\xff\x01")
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		all := roots(t, cs)
		git, drive := all["/Contrats"].ID, all["/Cloud"].ID
		archive := moveFolder(t, cs, git, "Archive")
		sub, doc := moveEntry(t, cs, git, "sub"), moveEntry(t, cs, git, "atlas.md")
		moveFolder(t, cs, sub.ID, "vide")
		f.do(func() { f.refuse = 403 })
		move(t, cs, service.CodePolicyDenied, drive, sub, doc)
		moveEntry(t, cs, git, "sub")
		moveEntry(t, cs, git, "atlas.md")
		out := move(t, cs, "", drive, sub, doc)
		if _, code := call[service.Document](t, cs, "fetch", args{"id": doc.ID}); code != service.CodeNotFound {
			t.Fatal(code)
		}
		if got, code := call[service.Document](t, cs, "fetch", args{"id": out.Items[1].ID}); code != "" || !strings.Contains(got.Text, "reconduction") {
			t.Fatalf("%s %+v", code, got)
		}
		sub, doc = moveEntry(t, cs, drive, "sub"), moveEntry(t, cs, drive, "atlas.md")
		moveEntry(t, cs, sub.ID, "vide")
		move(t, cs, "", archive.ID, sub, doc, moveEntry(t, cs, drive, "2025"))
		if _, code := call[service.Document](t, cs, "fetch", args{"id": doc.ID}); code != service.CodeNotFound {
			t.Fatal(code)
		}
		for range 2 {
			moveEntry(t, cs, moveEntry(t, cs, archive.ID, "sub").ID, "vide")
			moveEntry(t, cs, moveEntry(t, cs, archive.ID, "2025").ID, "bail.md")
			data, err := os.ReadFile(filepath.Join(e.repo.Dir, "Contrats/Archive/sub/binaire.bin"))
			if err != nil || string(data) != "\x00\xff\x01" {
				t.Fatalf("%v %q", err, data)
			}
			e.steps()
		}
	})
}

func TestMoveBetweenDrives(t *testing.T) {
	google := newFakeCloud(t)
	googleEndpoint := cloud.Endpoint
	one := newFakeCloud(t)
	graphEndpoint := cloud.Endpoint
	cloud.GoogleAPI, cloud.GoogleUpload = google.api.URL+"/google", google.api.URL+"/upload"
	cloud.Endpoint = func(provider, tenant string) oauth2.Endpoint {
		if provider == manifest.ProviderGoogleDrive {
			return googleEndpoint(provider, tenant)
		}
		return graphEndpoint(provider, tenant)
	}
	e := setup(t)
	connectAccount(t, e, manifest.ProviderGoogleDrive)
	connectAccountAs(t, e, manifest.ProviderOneDrive, "b")
	e.approve(writableManifest(manifest.ProviderGoogleDrive) + "  - {path: /One, provider: onedrive, account: b, drive_id: d1, folder_id: f, index: fulltext, mcp: excerpts, write: true}\n")
	e.steps()
	cs, _ := e.connect(control.Scopes...)
	all := roots(t, cs)
	g, o := all["/Cloud"].ID, all["/One"].ID
	dst := moveFolder(t, cs, o, "Archive")
	src := moveEntry(t, cs, g, "2025")
	move(t, cs, "", dst.ID, src, moveEntry(t, cs, g, "scan.png"))
	if lastID(google, "2025") != "" || lastID(google, "scan.png") != "" {
		t.Fatal("source still present")
	}
	move(t, cs, "", g, moveEntry(t, cs, dst.ID, "2025"), moveEntry(t, cs, dst.ID, "scan.png"))
	moveEntry(t, cs, moveEntry(t, cs, g, "2025").ID, "bail.md")
	one.do(func() {
		if one.nodes["sub"].removed {
			t.Error("original destination folder removed")
		}
	})
}

func TestMoveLimits(t *testing.T) {
	e := setup(t)
	e.approve(gitWritable)
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	r := roots(t, cs)["/Contrats"].ID
	move(t, cs, service.CodeLimitExceeded, r, make([]service.MoveItem, 101)...)
	move(t, cs, service.CodeInvalidArgument, r, []service.MoveItem{}...)
	move(t, cs, service.CodeNotFound, r, service.MoveItem{ID: "fld_missing"})
}

func TestMovePermissions(t *testing.T) {
	e := setup(t)
	cs, _ := e.connect(control.Scopes...)
	former := roots(t, cs)
	hidden := former["/Contrats"].ID
	e.approve(`version: 1
workspace: atlas
share: {mcp: excerpts, write: true}
mounts:
  - {path: /Contrats, provider: git, mcp: "off"}
  - {path: /Noms, provider: git, mcp: metadata}
  - {path: /Ventes, provider: git, mcp: aggregates}
  - {path: /Prive, provider: git, mcp: excerpts, write: false}
`)
	e.sync()
	all := roots(t, cs)
	root := all["/"].ID
	file := moveEntry(t, cs, root, "ailleurs.md")
	move(t, cs, service.CodeNotFound, hidden, file)
	move(t, cs, service.CodePolicyDenied, all["/Ventes"].ID, file)
	move(t, cs, service.CodePolicyDenied, all["/Prive"].ID, file)
	move(t, cs, service.CodePolicyDenied, root, moveEntry(t, cs, all["/Noms"].ID, "reconduction.md"))
	writeOnly, _ := e.connect(control.ScopeWrite)
	move(t, writeOnly, service.CodePolicyDenied, all["/Noms"].ID, file)
	moveEntry(t, cs, root, "ailleurs.md")
}

func TestMoveChecksWholeTree(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		policy := strings.Replace(writableManifest(provider), "write: true", "write: true, exclude_folders: [{id: kept, path: /2025/Privé}]", 1)
		policy += strings.Replace(strings.Split(gitWritable, "mounts:\n")[1], "/RH/**", "/2025/bail.md", 1)
		e.approve(policy)
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		all := roots(t, cs)
		git, drive := all["/Contrats"].ID, all["/Cloud"].ID
		sub := moveEntry(t, cs, drive, "2025")
		move(t, cs, service.CodeInvalidArgument, git, sub)
		dst := moveFolder(t, cs, drive, "archive")
		f.takeChanges()
		f.set("kept", func(n *node) { n.name, n.parent, n.folder = "Privé", "sub", true })
		move(t, cs, service.CodePolicyDenied, dst.ID, sub)
		f.do(func() { f.nodes["sub"].parent = "out" })
		move(t, cs, service.CodeNotFound, dst.ID, sub)
		dir := moveEntry(t, cs, git, "sub")
		e.commitIn("/Contrats/sub/.env", "secret")
		move(t, cs, service.CodePolicyDenied, drive, moveEntry(t, cs, git, "atlas.md"), dir)
		if changes := f.takeChanges(); len(changes) != 0 {
			t.Fatal(changes)
		}
	})
}

func TestMoveKeepsChangedOriginal(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.approve(writableManifest(provider) + strings.Split(gitWritable, "mounts:\n")[1])
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		all := roots(t, cs)
		git, drive := all["/Contrats"].ID, all["/Cloud"].ID
		sub := moveEntry(t, cs, drive, "2025")
		f.do(func() {
			f.afterDownload = func() {
				f.nodes["late"] = &node{id: "late", name: "tardif.txt", parent: "sub", content: "nouveau"}
			}
		})
		partial := func(src service.MoveItem, want string) {
			t.Helper()
			out, code := call[service.MoveResult](t, cs, "move_items", service.MoveRequest{FolderID: git, Items: []service.MoveItem{src}})
			if code != "" || len(out.Items) != 1 || out.Items[0].Status != "copied" || len(out.Warnings) != 1 || out.Warnings[0].Code != want {
				t.Fatalf("%q %+v", code, out)
			}
		}
		partial(sub, service.CodeVersionConflict)
		moveEntry(t, cs, git, "2025")
		f.do(func() { f.refuse = 403 })
		partial(moveEntry(t, cs, drive, "scan.png"), service.CodePolicyDenied)
		moveEntry(t, cs, git, "scan.png")
		if changes := f.takeChanges(); len(changes) != 0 {
			t.Fatal(changes)
		}
		if lastID(f, "2025") == "" || lastID(f, "scan.png") == "" {
			t.Fatal("original lost")
		}
	})
}

func TestMoveGitDirtyAndFiltered(t *testing.T) {
	e := setup(t)
	e.approve(gitWritable)
	e.commitIn("/Contrats/sub/input.txt", "line\r\n")
	e.commitIn("/Contrats/dst/.gitattributes", "*.txt text\n")
	e.sync()
	cs, _ := e.connect(control.Scopes...)
	r := roots(t, cs)["/Contrats"].ID
	dir, dst := moveEntry(t, cs, r, "sub"), moveEntry(t, cs, r, "dst")
	input := moveEntry(t, cs, dir.ID, "input.txt")
	before, _ := e.repo.Head(t.Context())
	move(t, cs, service.CodeVersionConflict, dst.ID, input)
	if err := os.WriteFile(filepath.Join(e.repo.Dir, "Contrats/sub/input.txt"), []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	move(t, cs, service.CodeSourceUnavailable, dst.ID, dir)
	if head, _ := e.repo.Head(t.Context()); head != before {
		t.Fatal("unexpected commit")
	}
}

func TestMoveMixedSources(t *testing.T) {
	bothProviders(t, func(t *testing.T, provider string, e *env, f *fakeCloud, _ func(string) []string) {
		e.approve(writableManifest(provider) + strings.Split(gitWritable, "mounts:\n")[1])
		e.steps()
		cs, _ := e.connect(control.Scopes...)
		all := roots(t, cs)
		git, drive := all["/Contrats"].ID, all["/Cloud"].ID
		sub := moveEntry(t, cs, drive, "2025")
		doc := moveEntry(t, cs, git, "atlas.md")
		dst := moveFolder(t, cs, drive, "Archive")
		f.takeChanges()
		f.do(func() { f.lost = true })
		move(t, cs, service.CodeUnconfirmed, dst.ID, doc, sub)
		if len(f.takeChanges()) != 1 {
			t.Fatal("retried an uncertain write")
		}
		moveEntry(t, cs, git, "atlas.md")
		moveEntry(t, cs, drive, "2025")
		dst = moveFolder(t, cs, drive, "Rangement")
		move(t, cs, "", dst.ID, doc, sub)
		moveEntry(t, cs, dst.ID, "atlas.md")
		moveEntry(t, cs, moveEntry(t, cs, dst.ID, "2025").ID, "bail.md")
	})
}

func TestMoveNativeDocument(t *testing.T) {
	f := newFakeCloud(t)
	e := setup(t)
	connectAccount(t, e, manifest.ProviderGoogleDrive)
	f.set("native", func(n *node) {
		n.parent, n.name, n.mime = "f", "Présentation", "application/vnd.google-apps.presentation"
	})
	e.approve(writableManifest(manifest.ProviderGoogleDrive) + strings.Split(gitWritable, "mounts:\n")[1])
	e.steps()
	cs, _ := e.connect(control.Scopes...)
	all := roots(t, cs)
	drive := all["/Cloud"].ID
	doc := moveEntry(t, cs, drive, "Présentation")
	f.takeReads()
	move(t, cs, service.CodePolicyDenied, all["/Contrats"].ID, doc)
	dst := moveEntry(t, cs, drive, "2025")
	move(t, cs, "", dst.ID, doc)
	if slices.Contains(f.takeReads(), "native") {
		t.Fatal("exported a native document")
	}
}
