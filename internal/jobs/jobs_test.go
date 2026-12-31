package jobs

import (
	"path/filepath"
	"testing"

	"github.com/gvinsot/GitDrive/internal/control"
)

// The jobs recorded before items existed remain, with their keys.
func TestOpenVersion1(t *testing.T) {
	file := filepath.Join(t.TempDir(), "jobs.db")
	db, err := control.OpenSQLite(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schema + `PRAGMA user_version = 1;
INSERT INTO jobs (id, connection, idem_key, body_hash, operation, request, state, created, updated, expires)
VALUES ('job_1', 'conn', 'key', 'hash', 'inventory', '{}', 'completed', 1, 1, 99999999999)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 { // Then as a file of the current version.
		s, err := Open(file)
		if err != nil {
			t.Fatal(err)
		}
		j, created, err := s.Create(t.Context(), "conn", "key", "hash", "inventory", nil, 1)
		if err != nil || created || j.ID != "job_1" || j.Unsynced {
			t.Errorf("%v %v %+v", err, created, j)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
