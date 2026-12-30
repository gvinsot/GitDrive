package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// secretsDir is where Docker mounts the secrets of a Swarm service.
const secretsDir = "/run/secrets"

// loadSecrets copies each GITDRIVE_* file of dir to the environment variable
// of the same name. A variable that already has a value takes precedence.
func loadSecrets(dir string) error {
	files, err := filepath.Glob(filepath.Join(dir, "GITDRIVE_*"))
	if err != nil {
		return err
	}
	for _, file := range files {
		name := filepath.Base(file)
		if os.Getenv(name) != "" {
			continue
		}
		raw, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.Setenv(name, strings.TrimSpace(string(raw))); err != nil {
			return err
		}
	}
	return nil
}
