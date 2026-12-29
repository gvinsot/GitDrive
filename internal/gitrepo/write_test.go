package gitrepo

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestApply(t *testing.T) {
	ctx := t.Context()
	r, err := Init(ctx, filepath.Join(t.TempDir(), "ws"), map[string]string{"a.md": "un", "dir/b.md": "deux", ".gitignore": "*.log\n"})
	if err != nil {
		t.Fatal(err)
	}
	blobs := func() map[string]string {
		head, err := r.Head(ctx)
		if err != nil {
			t.Fatal(err)
		}
		files, err := r.Files(ctx, head)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, f := range files {
			out[f.Path] = f.Blob
		}
		return out
	}
	status := func() string {
		out, err := exec.Command("git", "-C", r.Dir, "status", "--porcelain").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(r.Dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Names are literal, and the drafts of the owner are left alone.
	write("brouillon.md", "x")
	before := blobs()
	if err := r.Apply(ctx, "édite", Edit{Path: "a.md", Blob: before["a.md"], Content: []byte("UN")}, Edit{Path: "n/*é.log", Content: []byte("n")},
		Edit{Path: "dir/b.md", Blob: before["dir/b.md"], Delete: true}); err != nil {
		t.Fatal(err)
	}
	after := blobs()
	if len(after) != 3 || after["n/*é.log"] == "" || after["a.md"] == before["a.md"] || status() != "?? brouillon.md\n" {
		t.Errorf("%v %q", after, status())
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "dir")); err == nil {
		t.Error("empty folder left")
	}

	write("a.md", "en cours")
	if err := os.Symlink(t.TempDir(), filepath.Join(r.Dir, "lien")); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		edit Edit
		want error
	}{
		"stale":       {Edit{Path: "a.md", Blob: before["a.md"], Content: []byte("x")}, ErrConflict},
		"uncommitted": {Edit{Path: "a.md", Blob: after["a.md"], Content: []byte("x")}, ErrUncommitted},
		"known":       {Edit{Path: "a.md"}, ErrExists},
		"draft":       {Edit{Path: "brouillon.md"}, ErrExists},
		"link":        {Edit{Path: "lien/x"}, nil},
		"git":         {Edit{Path: ".git/hooks/x"}, nil},
		"manifest":    {Edit{Path: ".gitdrive.yaml"}, nil},
		"outside":     {Edit{Path: "../x"}, nil},
		"below file":  {Edit{Path: "a.md/x"}, nil},
	} {
		// The first edit is valid: nothing of it may remain.
		err := r.Apply(ctx, "refus", Edit{Path: "neuf/ok.md"}, c.edit)
		if err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A refused commit is undone.
	if out, err := exec.Command("git", "-C", r.Dir, "checkout", "-q", "a.md").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	lock := filepath.Join(r.Dir, ".git", "refs", "heads", "main.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, "échoue", Edit{Path: "a.md", Blob: after["a.md"], Content: []byte("x")}, Edit{Path: "neuf/ok.md"}); err == nil {
		t.Error("committed")
	}
	if s := status(); strings.Contains(s, "a.md") || strings.Contains(s, "neuf") {
		t.Errorf("not undone: %q", s)
	}
}
