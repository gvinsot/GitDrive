package gitrepo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHistory(t *testing.T) {
	ctx := t.Context()
	const name = "é[1]*.md"
	r, err := Init(ctx, filepath.Join(t.TempDir(), "ws"), map[string]string{name: "un\n", "é1x.md": "autre"})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(r.Dir, name)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string, change error) {
		t.Helper()
		must(change)
		must(r.CommitAll(ctx, message))
	}
	commit("deux\n\ncorps", os.WriteFile(p, []byte("un\ndeux\n"), 0o600))
	commit("mode", os.Chmod(p, 0o755))
	commit("autre fichier", os.WriteFile(filepath.Join(r.Dir, "é1x.md"), []byte("x"), 0o600))
	commit("retrait", os.Remove(p))
	commit("lien", os.Symlink("é1x.md", p))
	must(os.Remove(p))
	commit("retour", os.WriteFile(p, []byte("un\n"), 0o600))
	_, err = r.run(ctx, "config", "log.follow", "true")
	must(err)

	head, err := r.Head(ctx)
	must(err)
	check := func(limit int, wantMore bool, want ...string) {
		t.Helper()
		list, more, err := r.History(ctx, head, name, limit)
		must(err)
		if len(list) != len(want) || more != wantMore {
			t.Fatalf("limit %d: %v %+v", limit, more, list)
		}
		for i, v := range list {
			if v.Message != want[i] || v.Author != "GitDrive" || v.Time.IsZero() || len(v.Commit) < 40 {
				t.Errorf("version %d: %+v", i, v)
			}
		}
	}
	// Neither other files, nor changes of mode, nor links are versions.
	check(100, false, "retour", "deux", "Initialise l'espace GitDrive")
	check(2, true, "retour")
	if list, _, err := r.History(ctx, head, "absent.md", 10); err != nil || len(list) != 0 {
		t.Errorf("%v %+v", err, list)
	}
	list, _, err := r.History(ctx, head, name, 100)
	must(err)
	if list[0].Blob != list[2].Blob || list[0].Size != 3 || list[1].Size != 8 {
		t.Errorf("%+v", list)
	}
}
