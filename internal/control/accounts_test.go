package control

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestSaveAccountReplacesOnlyTheExpectedOne(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	save := func(id, previous string) error {
		return s.SaveAccount(t.Context(), &Account{Alias: "perso", ID: id, Provider: "onedrive", Identity: "Moi", Sealed: []byte(id)}, previous)
	}
	for _, step := range []struct {
		id, previous string
		want         error
	}{
		{"1", "", nil}, {"2", "", ErrAccountChanged}, {"2", "0", ErrAccountChanged}, {"2", "1", nil}, {"3", "1", ErrAccountChanged},
	} {
		if err := save(step.id, step.previous); !errors.Is(err, step.want) {
			t.Errorf("%+v: %v", step, err)
		}
	}
	if a, err := s.Account(t.Context(), "perso"); err != nil || a.ID != "2" || string(a.Sealed) != "2" {
		t.Errorf("%+v, %v", a, err)
	}
}
