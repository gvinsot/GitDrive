package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/control"
	"github.com/gvinsot/GitDrive/internal/gitrepo"
	"github.com/gvinsot/GitDrive/internal/manifest"
)

// byFolder is a manifest written before Share existed.
const byFolder = `version: 1
workspace: atlas # espace de travail
mounts:
  - path: /Documents
    provider: git
    index: fulltext
    mcp: "off"
outputs:
  - path: /Rapports
    formats: [md, csv, json]
    index: fulltext
    mcp: "off"
`

func setup(t *testing.T) (*Manager, *control.Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := control.Open(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	m := New(filepath.Join(dir, "repos"), store)
	if err := m.Init(t.Context(), "atlas"); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "repos", "atlas")
	if err := os.WriteFile(filepath.Join(repo, manifest.FileName), []byte(byFolder), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (gitrepo.Repo{Dir: repo}).CommitAll(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Approve(t.Context(), "atlas", ""); err != nil {
		t.Fatal(err)
	}
	return m, store, repo
}

func TestEditThenApprove(t *testing.T) {
	m, store, _ := setup(t)
	ctx := t.Context()
	mount := manifest.Mount{Path: "/Contrats", Provider: manifest.ProviderOneDrive, Account: "a", DriveID: "0123", FolderID: "1e5",
		Index: "fulltext", MCP: "off", Exclude: []string{"/RH/**"}}
	if err := m.AddMount(ctx, "atlas", mount); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateRoot(ctx, "atlas", "/Documents", "fulltext", "excerpts", true, []string{"**/*.zip"}); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateRoot(ctx, "atlas", "/Rapports", "fulltext", "metadata", false, nil); err != nil {
		t.Fatal(err)
	}
	raw, head, err := m.Committed(ctx, "atlas")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "# espace de travail") {
		t.Errorf("comment lost:\n%s", raw)
	}
	got := head.Mounts[1]
	if got.DriveID != "0123" || got.FolderID != "1e5" || got.MCP != "off" || !got.Excluded("/Contrats/RH/x") {
		t.Errorf("%+v", got)
	}
	if head.Mounts[0].MCP != "excerpts" || !head.Roots()[0].Writable() || head.Roots()[1].Writable() || !head.Mounts[0].Excluded("/Documents/a/b.zip") || head.Outputs[0].MCP != "metadata" {
		t.Errorf("%+v", head)
	}
	// Editing grants nothing.
	if active, _ := store.Policy(ctx, "atlas"); len(active.Mounts) != 1 || active.Mounts[0].MCP != "off" {
		t.Errorf("active without approval: %+v", active)
	}
	reviewed := head.Hash()
	for _, p := range []string{"/Documents", "/Contrats"} {
		if err := m.RemoveRoot(ctx, "atlas", p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Approve(ctx, "atlas", reviewed); !errors.Is(err, ErrChanged) {
		t.Errorf("stale review approved: %v", err)
	}
	if err := m.AddMount(ctx, "atlas", manifest.Mount{Path: "/Notes", Provider: "git", Index: "fulltext", MCP: "excerpts"}); err != nil {
		t.Fatal(err)
	}
	_, head, _ = m.Committed(ctx, "atlas")
	if active, err := m.Approve(ctx, "atlas", head.Hash()); err != nil || len(active.Mounts) != 1 || active.Mounts[0].Path != "/Notes" {
		t.Errorf("%v %+v", err, active)
	}
}

func TestExcludeFolders(t *testing.T) {
	m, store, _ := setup(t)
	ctx := t.Context()
	folders := []manifest.Folder{{ID: "0123", Path: "/2024 [Famille] #1"}, {ID: "1e5", Path: "/a: b"}}
	mount := manifest.Mount{Path: "/Drive", Provider: manifest.ProviderGoogleDrive, Account: "a", FolderID: "root", Index: "fulltext", MCP: "excerpts", ExcludeFolders: folders}
	if err := m.AddMount(ctx, "atlas", mount); err != nil {
		t.Fatal(err)
	}
	check := func(want ...manifest.Folder) {
		t.Helper()
		_, head, err := m.Committed(ctx, "atlas")
		if err != nil {
			t.Fatal(err)
		}
		if got := head.Mounts[1].ExcludeFolders; !slices.Equal(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
	check(folders...)
	for _, want := range [][]manifest.Folder{folders[1:], folders, nil, folders[:1]} {
		if err := m.ExcludeFolders(ctx, "atlas", "/Drive", want); err != nil {
			t.Fatal(err)
		}
		check(want...)
	}
	// What the manifest refuses is not committed, nor is anything approved.
	for path, refused := range map[string][]manifest.Folder{"/Drive": {{ID: "root"}}, "/Documents": folders, "/Absent": folders} {
		if err := m.ExcludeFolders(ctx, "atlas", path, refused); err == nil {
			t.Errorf("%s: %+v accepted", path, refused)
		}
	}
	check(folders[:1]...)
	if active, _ := store.Policy(ctx, "atlas"); len(active.Mounts) != 1 {
		t.Errorf("active without approval: %+v", active)
	}
}

// Folders shared one by one are offered as a whole, which only an approval
// makes true.
func TestOpenWholeSpace(t *testing.T) {
	m, store, dir := setup(t)
	ctx := t.Context()
	file := filepath.Join(dir, manifest.FileName)
	old := strings.Replace(byFolder, "outputs:", "  - {path: /Notes, provider: git, index: fulltext, mcp: metadata, write: true, exclude: [\"*.zip\"]}\noutputs:", 1)
	if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (gitrepo.Repo{Dir: dir}).CommitAll(ctx, "test"); err != nil {
		t.Fatal(err)
	}
	// Without a reviewed hash, nothing more than the committed manifest is approved.
	if active, err := m.Approve(ctx, "atlas", ""); err != nil || active.Share != nil || len(active.Mounts) != 2 {
		t.Fatalf("%v %+v", err, active)
	}
	target, err := m.Target(ctx, "atlas")
	if err != nil {
		t.Fatal(err)
	}
	if raw, _, _ := m.Committed(ctx, "atlas"); string(raw) != old {
		t.Errorf("committed without approval:\n%s", raw)
	}
	for _, p := range []string{"/", "/Documents", "/Notes", "/Rapports"} {
		// Seeing everything does not extend the right to write.
		if r, _ := manifest.Find(target.Roots(), p); r.Path != p || r.MCP != manifest.MCPExcerpts || r.Writable() != (p == "/Notes") {
			t.Errorf("%s: %+v, writable: %v", p, r, r.Writable())
		}
	}
	if !target.Mounts[1].Excluded("/Notes/a.zip") {
		t.Error("exclusion lost")
	}
	if _, err := m.Approve(ctx, "atlas", target.Hash()); err != nil {
		t.Fatal(err)
	}
	_, head, err := m.Committed(ctx, "atlas")
	if active, _ := store.Policy(ctx, "atlas"); err != nil || active.Share == nil || active.Hash() != head.Hash() || active.Hash() != target.Hash() {
		t.Errorf("%v %+v", err, active)
	}
	if again, err := m.Target(ctx, "atlas"); err != nil || again.Hash() != head.Hash() {
		t.Errorf("%v: still something to approve", err)
	}
}

func TestEditRefusals(t *testing.T) {
	m, _, dir := setup(t)
	ctx := t.Context()
	for _, mt := range []manifest.Mount{
		{Path: "/Documents/x", Provider: "git"}, {Path: "/.git", Provider: "git"},
		{Path: "/A", Provider: "git", Index: "metadata", MCP: "excerpts"}, {Path: "/A", Provider: "google_drive"},
	} {
		if err := m.AddMount(ctx, "atlas", mt); err == nil {
			t.Errorf("%+v accepted", mt)
		}
	}
	if err := m.RemoveRoot(ctx, "atlas", "/Absent"); err == nil {
		t.Error("unknown root removed")
	}
	if _, _, err := m.Committed(ctx, "../atlas"); err == nil {
		t.Error("path traversal")
	}
	// Work in progress of the owner is neither lost nor committed.
	draft := filepath.Join(dir, "Documents", "brouillon.md")
	if err := os.WriteFile(draft, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.UpdateRoot(ctx, "atlas", "/Documents", "fulltext", "metadata", false, nil); err != nil {
		t.Fatal(err)
	}
	repo, _ := m.Repo("atlas")
	head, _ := repo.Head(ctx)
	if _, err := repo.ReadFile(ctx, head, "Documents/brouillon.md", 10); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("draft committed: %v", err)
	}
	file := filepath.Join(dir, manifest.FileName)
	if err := os.WriteFile(file, []byte("en cours"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveRoot(ctx, "atlas", "/Documents"); err == nil {
		t.Error("uncommitted manifest overwritten")
	}
	if raw, _ := os.ReadFile(file); string(raw) != "en cours" {
		t.Error("uncommitted manifest lost")
	}
}
