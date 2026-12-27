package secret

import (
	"path/filepath"
	"testing"
)

func TestSeal(t *testing.T) {
	dir := t.TempDir()
	box := func(name string) *Box {
		f := filepath.Join(dir, name, "key")
		if err := Create(f); err != nil {
			t.Fatal(err)
		}
		if Create(f) == nil {
			t.Error("existing key replaced")
		}
		b, err := Load(f)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	a, b := box("a"), box("b")
	sealed := a.Seal([]byte("jeton"), "compte1")
	if got, err := a.Open(sealed, "compte1"); err != nil || string(got) != "jeton" {
		t.Error(err)
	}
	if _, err := a.Open(sealed, "compte2"); err == nil {
		t.Error("value moved to another record")
	}
	if _, err := b.Open(sealed, "compte1"); err == nil {
		t.Error("opened with another key")
	}
}
