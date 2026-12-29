package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

func TestLoadSecrets(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string]string{
		"GITDRIVE_GOOGLE_CLIENT_SECRET": "from-file\n", "GITDRIVE_GOOGLE_CLIENT_ID": "ignored", "OTHER_SECRET": "x",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	// PulsarCD leaves a variable without value in the environment.
	t.Setenv("GITDRIVE_GOOGLE_CLIENT_SECRET", "")
	t.Setenv("GITDRIVE_GOOGLE_CLIENT_ID", "from-env")
	t.Setenv("OTHER_SECRET", "")
	if err := loadSecrets(dir); err != nil {
		t.Fatal(err)
	}
	c, err := oauthClient(manifest.ProviderGoogleDrive)
	if err != nil || c.Secret != "from-file" || c.ID != "from-env" {
		t.Errorf("unexpected client, error %v", err)
	}
	if os.Getenv("OTHER_SECRET") != "" {
		t.Error("foreign secret loaded")
	}
	if err := loadSecrets(filepath.Join(dir, "missing")); err != nil {
		t.Error(err)
	}
}
