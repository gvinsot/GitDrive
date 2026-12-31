package gitrepo

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckMoveRejectsUntrackedAndLinks(t *testing.T) {
	ctx := t.Context()
	repo, err := Init(ctx, filepath.Join(t.TempDir(), "repo"), map[string]string{"dir/file": "original"})
	if err != nil {
		t.Fatal(err)
	}
	files, err := repo.Files(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want error) {
		t.Helper()
		err := repo.CheckMove(ctx, []string{"dir"}, map[string]string{"dir/file": files[0].Blob}, true)
		if !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	check(nil)
	if err := os.Symlink("file", filepath.Join(repo.Dir, "dir/link")); err != nil {
		t.Fatal(err)
	}
	check(ErrUncommitted)
	if err := repo.CommitAll(ctx, "Ajoute un lien"); err != nil {
		t.Fatal(err)
	}
	check(ErrUnsupportedMove)
}
