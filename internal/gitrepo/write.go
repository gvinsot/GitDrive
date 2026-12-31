package gitrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/gvinsot/GitDrive/internal/manifest"
)

// Errors of the edits, shown to the owner.
var (
	ErrUnsupportedMove = errors.New("opération impossible pour un lien, un sous-module ou un exécutable")
	ErrConflict        = errors.New("le fichier a changé depuis son ouverture")
	ErrExists          = errors.New("un élément porte déjà ce nom")
	ErrUncommitted     = errors.New("cet élément contient des modifications non commitées sur le serveur : les commiter ou les annuler d'abord")
	ErrUnreachable     = errors.New("dépôt distant inaccessible : vérifier l'adresse, et que le dépôt est public et non vide")
)

// Sub returns a separate repository of the same workspace, stored outside of
// its working tree. id must satisfy manifest.ValidRepository.
func (r Repo) Sub(id string) Repo {
	return Repo{Dir: filepath.Join(filepath.Dir(r.Dir), ".repositories", filepath.Base(r.Dir), id)}
}

// Edit replaces, creates or deletes a file.
type Edit struct {
	Path string // Relative and slash-separated.
	// Blob is the version the edit was made from, empty for a new file.
	Blob    string
	Content []byte
	// Source is the blob that a new file is an exact copy of, instead of Content.
	Source string
	Delete bool
	Exact  bool // Require an unchanged copy even in the presence of Git filters.
	// Manifest allows the edit of the manifest, else refused as any reserved path.
	Manifest bool
}

// Apply records edits in a single commit, leaving any other change of the
// owner aside. It writes nothing if one of the files is not in its expected
// version, or has uncommitted changes.
func (r Repo) Apply(ctx context.Context, message string, edits ...Edit) (err error) {
	head, err := r.Head(ctx)
	if err != nil {
		return err
	}
	files, err := r.Files(ctx, head)
	if err != nil {
		return err
	}
	blobOf := make(map[string]string, len(files))
	for _, f := range files {
		blobOf[f.Path] = f.Blob
	}
	// os.Root confines every access to the repository, whatever the links.
	root, err := os.OpenRoot(r.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	blobs, err := r.Blobs(ctx)
	if err != nil {
		return err
	}
	defer blobs.Close()

	var changed []Edit
	for _, e := range edits {
		if err := manifest.ValidatePath("/" + e.Path); err != nil && !(e.Manifest && e.Path == manifest.FileName) {
			return err
		}
		if err := realParents(root, e.Path); err != nil {
			return err
		}
		switch current := blobOf[e.Path]; {
		case e.Blob == "" && current != "":
			return ErrExists
		case e.Blob != current:
			return ErrConflict
		}
		if e.Blob == "" {
			if _, err := root.Lstat(e.Path); err == nil {
				return ErrExists
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			changed = append(changed, e)
			continue
		}
		committed, err := blobs.Read(e.Blob)
		if err != nil {
			return err
		}
		info, err := root.Lstat(e.Path)
		if err != nil || !info.Mode().IsRegular() {
			return ErrUncommitted
		}
		if current, err := root.ReadFile(e.Path); err != nil {
			return err
		} else if !bytes.Equal(current, committed) {
			return ErrUncommitted
		}
		if e.Delete || !bytes.Equal(committed, e.Content) {
			changed = append(changed, e)
		}
	}
	if len(changed) == 0 {
		return nil
	}

	exact := map[string]Edit{}
	var all, added, existing []string
	for _, e := range changed {
		all = append(all, e.Path)
		if e.Blob == "" {
			added = append(added, e.Path)
			if e.Exact || e.Source != "" {
				exact[e.Path] = e
			}
		} else {
			existing = append(existing, e.Path)
		}
	}
	defer func() {
		if err == nil {
			return
		}
		// Every file was clean: the commit holds what must be put back, even if
		// the request was cancelled meanwhile.
		undo := context.WithoutCancel(ctx)
		if len(added) > 0 {
			_ = r.onPaths(undo, added, "rm", "-q", "-f", "--cached", "--ignore-unmatch")
			for _, p := range added {
				_ = root.Remove(p)
				prune(root, p)
			}
		}
		if len(existing) > 0 {
			err = errors.Join(err, r.onPaths(undo, existing, "restore", "--source=HEAD", "--staged", "--worktree"))
		}
	}()
	for _, e := range changed {
		if e.Delete {
			if err := root.Remove(e.Path); err != nil {
				return err
			}
			continue
		}
		if dir := path.Dir(e.Path); dir != "." {
			if err := root.MkdirAll(dir, 0o750); err != nil {
				return err
			}
		}
		content := e.Content
		if e.Source != "" { // One at a time, whatever their number.
			if content, err = blobs.Read(e.Source); err != nil {
				return err
			}
		}
		// The mode of an existing file is kept.
		if err := root.WriteFile(e.Path, content, 0o640); err != nil {
			return err
		}
	}
	if len(added) > 0 {
		// Forced: the owner asked for this file, even if it is ignored.
		if err := r.onPaths(ctx, added, "add", "-f"); err != nil {
			return err
		}
	}
	if len(exact) > 0 {
		if err := r.verifyStaged(ctx, blobs, exact); err != nil {
			return err
		}
	}
	if err := r.onPaths(ctx, all, "-c", "user.name=VDrive", "-c", "user.email=vdrive@localhost",
		"commit", "-q", "-m", message, "--only"); err != nil {
		return err
	}
	for _, e := range changed {
		if e.Delete {
			prune(root, e.Path)
		}
	}
	return nil
}

// onPaths runs a command on literal paths, whatever their number.
func (r Repo) onPaths(ctx context.Context, paths []string, args ...string) error {
	args = append(append([]string{"--literal-pathspecs"}, args...), "--pathspec-from-file=-", "--pathspec-file-nul")
	_, err := r.runInput(ctx, strings.NewReader(strings.Join(paths, "\x00")), args...)
	return err
}

// realParents refuses a path that goes through a file or a symbolic link.
func realParents(root *os.Root, name string) error {
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%q n'est pas un dossier", path.Base(dir))
		}
	}
	return nil
}

// prune removes the folders left empty by the removal of a file.
func prune(root *os.Root, name string) {
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if root.Remove(dir) != nil {
			return
		}
	}
}

// FetchOptions are added to every fetch. By default only https is allowed.
// Variable only so that tests can trust their own certificate.
var FetchOptions = []string{"-c", "protocol.allow=never", "-c", "protocol.https.allow=always"}

// Mirror brings a bare copy of the default branch of a remote repository up to
// date, creating it first if needed. Errors do not hold the address.
func (r Repo) Mirror(ctx context.Context, address string) error {
	created := false
	if _, err := os.Stat(r.Dir); errors.Is(err, fs.ErrNotExist) {
		created = true
		if err := os.MkdirAll(r.Dir, 0o750); err != nil {
			return err
		}
		if _, err := r.run(ctx, "init", "-q", "--bare", "-b", "main"); err != nil {
			return errors.Join(err, os.RemoveAll(r.Dir))
		}
	} else if err != nil {
		return err
	}
	args := append([]string{"-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=30"}, FetchOptions...)
	args = append(args, "fetch", "-q", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--",
		address, "+HEAD:refs/heads/main")
	if _, err := r.run(ctx, args...); err != nil {
		if created {
			_ = os.RemoveAll(r.Dir)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnreachable
	}
	return nil
}
