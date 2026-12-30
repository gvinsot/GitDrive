// Package gitrepo reads and initializes workspace repositories with the
// native git executable. Only committed content is ever read, never the
// working tree, so symbolic links on the host cannot be followed.
package gitrepo

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Repo is a local repository.
type Repo struct{ Dir string }

// File is a regular file of a commit. Path is relative and slash-separated.
type File struct {
	Path string
	Blob string
	Size int64
}

// command builds a git invocation isolated from user and system settings,
// hooks and prompts.
func (r Repo) command(ctx context.Context, args ...string) *exec.Cmd {
	abs, err := filepath.Abs(r.Dir)
	if err != nil {
		abs = r.Dir
	}
	base := []string{"-c", "safe.directory=" + abs, "-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false", "-c", "gc.autoDetach=false", "-c", "maintenance.autoDetach=false",
		"-c", "commit.gpgSign=false", "-C", abs}
	cmd := exec.CommandContext(ctx, "git", append(base, args...)...)
	for _, kv := range os.Environ() {
		// GIT_DIR and friends would redirect the command to another repository.
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	// A helper process may outlive git and keep its output open.
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func (r Repo) run(ctx context.Context, args ...string) ([]byte, error) {
	return r.runInput(ctx, nil, args...)
}

func (r Repo) runInput(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := r.command(ctx, args...)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// Init creates a repository whose first commit holds the given files.
func Init(ctx context.Context, dir string, files map[string]string) (Repo, error) {
	r := Repo{Dir: dir}
	if _, err := os.Stat(dir); err == nil {
		return r, fmt.Errorf("%s already exists", dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return r, err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return r, err
	}
	if _, err := r.run(ctx, "init", "-q", "-b", "main"); err != nil {
		return r, err
	}
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			return r, err
		}
		if err := os.WriteFile(p, []byte(content), 0o640); err != nil {
			return r, err
		}
	}
	return r, r.CommitAll(ctx, "Initialise l'espace VDrive")
}

// CommitAll records the whole working tree under the VDrive identity.
func (r Repo) CommitAll(ctx context.Context, message string) error {
	if _, err := r.run(ctx, "add", "-A"); err != nil {
		return err
	}
	_, err := r.run(ctx, "-c", "user.name=VDrive", "-c", "user.email=vdrive@localhost",
		"commit", "-q", "-m", message)
	return err
}

// CommitFile replaces a top-level file and commits it alone, leaving any other
// change of the owner aside. It fails if the file is not the expected one.
func (r Repo) CommitFile(ctx context.Context, name string, expected, content []byte, message string) error {
	p := filepath.Join(r.Dir, name)
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s n'est pas un fichier ordinaire", name)
	}
	current, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, expected) {
		return fmt.Errorf("%s contient des modifications non commitées : les commiter ou les annuler d'abord", name)
	}
	if bytes.Equal(content, expected) {
		return nil
	}
	if err := os.WriteFile(p, content, info.Mode().Perm()); err != nil {
		return errors.Join(err, os.WriteFile(p, expected, info.Mode().Perm()))
	}
	if _, err := r.run(ctx, "-c", "user.name=VDrive", "-c", "user.email=vdrive@localhost",
		"commit", "-q", "-m", message, "--only", "--", name); err != nil {
		return errors.Join(err, os.WriteFile(p, expected, info.Mode().Perm()))
	}
	return nil
}

// Head returns the current commit identifier.
func (r Repo) Head(ctx context.Context) (string, error) {
	out, err := r.run(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	return strings.TrimSpace(string(out)), err
}

// Files lists the regular files of a commit. Symbolic links and submodules
// are ignored, as are the paths that Git itself would refuse to check out: a
// copied repository is untrusted, and "../a" would designate another folder.
func (r Repo) Files(ctx context.Context, commit string) ([]File, error) {
	out, err := r.run(ctx, "ls-tree", "-r", "-z", "-l", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	var files []File
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, p, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 4 {
			return nil, fmt.Errorf("unexpected ls-tree record %q", rec)
		}
		if f[0] != "100644" && f[0] != "100755" {
			continue
		}
		if path.Clean("/"+p) != "/"+p {
			continue
		}
		size, err := strconv.ParseInt(f[3], 10, 64)
		if err != nil {
			return nil, err
		}
		files = append(files, File{Path: p, Blob: f[2], Size: size})
	}
	return files, nil
}

// ModTimes returns, for each path, the date of the last commit touching it.
func (r Repo) ModTimes(ctx context.Context, commit string) (map[string]time.Time, error) {
	cmd := r.command(ctx, "log", "-m", "--first-parent", "--no-renames", "--root",
		"--format=%x01%cI", "--name-only", "-z", commit)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	times := map[string]time.Time{}
	var current time.Time
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	var parseErr error
	for sc.Scan() {
		tok := strings.TrimPrefix(sc.Text(), "\n")
		if d, ok := strings.CutPrefix(tok, "\x01"); ok {
			if current, parseErr = time.Parse(time.RFC3339, strings.TrimSpace(d)); parseErr != nil {
				break
			}
			continue
		}
		if _, seen := times[tok]; tok != "" && !seen {
			times[tok] = current.UTC()
		}
	}
	if err := errors.Join(parseErr, sc.Err()); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	return times, cmd.Wait()
}

// ReadFile returns a file of a commit, bounded to limit bytes.
func (r Repo) ReadFile(ctx context.Context, commit, path string, limit int64) ([]byte, error) {
	files, err := r.Files(ctx, commit)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.Path != path {
			continue
		}
		if f.Size > limit {
			return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
		}
		return r.run(ctx, "cat-file", "blob", f.Blob)
	}
	return nil, fmt.Errorf("%s: %w", path, os.ErrNotExist)
}

// Stream returns the content of a blob from an offset, whatever its size. The
// caller must close it.
func (r Repo) Stream(ctx context.Context, blob string, offset int64) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd := r.command(ctx, "cat-file", "blob", blob)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		return nil, err
	}
	s := &blobStream{out, cmd, cancel}
	if _, err := io.CopyN(io.Discard, out, offset); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

type blobStream struct {
	io.Reader
	cmd  *exec.Cmd
	stop context.CancelFunc
}

// Close stops the git process, even if the blob is not read to its end.
func (s *blobStream) Close() error {
	s.stop()
	_ = s.cmd.Wait()
	return nil
}

// BlobReader streams blobs through a single git process.
type BlobReader struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

// Blobs starts a BlobReader. The caller must Close it.
func (r Repo) Blobs(ctx context.Context) (*BlobReader, error) {
	cmd := r.command(ctx, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &BlobReader{cmd: cmd, in: in, out: bufio.NewReaderSize(out, 64<<10)}, nil
}

// Read returns the content of a blob. Callers check the size beforehand.
func (b *BlobReader) Read(blob string) ([]byte, error) {
	if _, err := io.WriteString(b.in, blob+"\n"); err != nil {
		return nil, err
	}
	head, err := b.out.ReadString('\n')
	if err != nil {
		return nil, err
	}
	f := strings.Fields(head)
	if len(f) != 3 || f[1] != "blob" {
		return nil, fmt.Errorf("unexpected object header %q", strings.TrimSpace(head))
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return nil, err
	}
	data := make([]byte, size+1) // The object is followed by a newline.
	if _, err := io.ReadFull(b.out, data); err != nil {
		return nil, err
	}
	return data[:size], nil
}

// Close stops the git process.
func (b *BlobReader) Close() error {
	_ = b.in.Close()
	return b.cmd.Wait()
}
