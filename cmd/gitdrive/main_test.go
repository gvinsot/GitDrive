package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gvinsot/GitDrive/internal/gitrepo"
)

// The commands run with the default, relative data directories.
func TestAdministration(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, k := range []string{"GITDRIVE_DB_DIR", "GITDRIVE_REPOS_DIR", "GITDRIVE_KEY_FILE", "GITDRIVE_GOOGLE_CLIENT_ID", "GITDRIVE_MICROSOFT_CLIENT_ID"} {
		t.Setenv(k, "")
	}
	cli := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(t.Context(), args, &out)
		return out.String(), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := cli(args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out
	}
	must("workspace", "init", "atlas")
	if out := must("workspace", "show", "atlas"); !strings.Contains(out, "identique") || strings.Contains(out, "ne voient pas tout") {
		t.Error(out)
	}
	file := filepath.Join("data", "repos", "atlas", ".gitdrive.yaml")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, bytes.Replace(raw, []byte("mcp: excerpts"), []byte("mcp: metadata"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (gitrepo.Repo{Dir: filepath.Dir(file)}).CommitAll(t.Context(), "expose"); err != nil {
		t.Fatal(err)
	}
	if out := must("workspace", "show", "atlas"); !strings.Contains(out, "en attente") {
		t.Error(out)
	}
	must("workspace", "approve", "atlas")
	out := must("token", "create", "-workspace", "atlas", "-name", "test")
	if !strings.Contains(out, "\ngd_") {
		t.Error(out)
	}
	id := strings.Fields(must("token", "list"))[0]
	must("token", "revoke", id)
	if out := must("token", "list"); !strings.Contains(out, "révoquée") {
		t.Error(out)
	}
	first := must("console", "key")
	if second := must("console", "key"); !strings.Contains(first, "\ngdc_") || first == second {
		t.Error(first, second)
	}
	for _, args := range [][]string{
		{"workspace", "init", "atlas"}, {"workspace", "init", "../x"}, {"token", "revoke", "conn_x"},
		{"account", "add", "google", "perso"}, {"account", "add", "dropbox", "perso"},
		{"account", "folders", "perso"}, {"account", "remove", "perso"},
		{"token", "create", "-workspace", "autre", "-name", "x"},
		{"token", "create", "-workspace", "atlas", "-name", "x", "-scopes", "admin"}, {"nope"},
	} {
		if _, err := cli(args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

func TestPublicURL(t *testing.T) {
	if u, err := publicURL(""); u != nil || err != nil {
		t.Error(u, err)
	}
	if u, err := publicURL("https://drive.example/"); err != nil || u.Host != "drive.example" {
		t.Error(u, err)
	}
	for _, bad := range []string{"http://drive.example", "drive.example", "https://", "https://drive.example/console", "https://a@b"} {
		if _, err := publicURL(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
