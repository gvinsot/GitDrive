package gitrepo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepository(t *testing.T) {
	ctx := t.Context()
	r, err := Init(ctx, filepath.Join(t.TempDir(), "ws"), map[string]string{
		"a.md": "un", "Été/note à lire.md": "deux\n", "empty.txt": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(r.Dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	if err := r.CommitAll(ctx, "second"); err != nil {
		t.Fatal(err)
	}
	// Uncommitted files stay invisible.
	if err := os.WriteFile(filepath.Join(r.Dir, "draft.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	head, err := r.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files, err := r.Files(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	times, err := r.ModTimes(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := r.Blobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range files {
		b, err := blobs.Read(f.Blob)
		if err != nil {
			t.Fatal(err)
		}
		got[f.Path] = string(b)
		if times[f.Path].IsZero() {
			t.Errorf("no date for %q in %v", f.Path, times)
		}
	}
	if err := blobs.Close(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["a.md"] != "un" || got["Été/note à lire.md"] != "deux\n" {
		t.Errorf("got %q", got)
	}
	if _, err := r.ReadFile(ctx, head, "a.md", 1); err == nil {
		t.Error("size limit ignored")
	}
	if _, err := Init(ctx, r.Dir, nil); err == nil {
		t.Error("existing repository overwritten")
	}
}
