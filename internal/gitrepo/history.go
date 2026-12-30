package gitrepo

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Version is a content that a file had, as of the commit that introduced it.
type Version struct {
	Commit, Blob    string
	Size            int64
	Time            time.Time
	Author, Message string // Message is the first line only.
}

// History lists the contents that a path had up to a commit, newest first, as
// ModTimes dates them. Renames are not followed: the former path may be out of
// reach of the reader. more is true if limit commits were not enough.
func (r Repo) History(ctx context.Context, commit, path string, limit int) (out []Version, more bool, err error) {
	raw, err := r.run(ctx, "--literal-pathspecs", "-c", "log.follow=false", "log", "-m", "--first-parent", "--no-renames", "--root",
		"--raw", "--no-abbrev", "-z", "--encoding=UTF-8", "--max-count="+strconv.Itoa(limit+1),
		"--format=%x01%H%x00%cI%x00%an%x00%s", commit, "--", path)
	if err != nil {
		return nil, false, err
	}
	commits := 0
	var cur Version
	for tokens := strings.Split(string(raw), "\x00"); len(tokens) > 0; tokens = tokens[1:] {
		if hash, ok := strings.CutPrefix(tokens[0], "\x01"); ok && len(tokens) > 3 {
			if commits++; commits > limit {
				return out, true, r.sizes(ctx, out)
			}
			cur = Version{Commit: hash, Author: tokens[2], Message: tokens[3]}
			if cur.Time, err = time.Parse(time.RFC3339, tokens[1]); err != nil {
				return nil, false, err
			}
			cur.Time = cur.Time.UTC()
			tokens = tokens[3:]
			continue
		}
		// ":old-mode new-mode old-blob new-blob status", then the path.
		change, ok := strings.CutPrefix(strings.TrimSpace(tokens[0]), ":")
		if !ok {
			continue
		}
		f := strings.Fields(change)
		if len(f) != 5 || len(tokens) < 2 {
			return nil, false, fmt.Errorf("unexpected log record %q", change)
		}
		tokens = tokens[1:]
		if f[1] != "100644" && f[1] != "100755" {
			continue // Deleted, or not a regular file.
		}
		cur.Blob = f[3]
		if n := len(out); n > 0 && out[n-1].Blob == cur.Blob {
			out[n-1] = cur // Only its mode changed since, or it was restored.
		} else {
			out = append(out, cur)
		}
	}
	return out, false, r.sizes(ctx, out)
}

// sizes completes the versions with the size of their blobs.
func (r Repo) sizes(ctx context.Context, versions []Version) error {
	if len(versions) == 0 {
		return nil
	}
	var in strings.Builder
	for _, v := range versions {
		in.WriteString(v.Blob + "\n")
	}
	raw, err := r.runInput(ctx, strings.NewReader(in.String()), "cat-file", "--batch-check=%(objectsize)")
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != len(versions) {
		return fmt.Errorf("sizes of %d blobs out of %d", len(lines), len(versions))
	}
	for i, l := range lines {
		if versions[i].Size, err = strconv.ParseInt(l, 10, 64); err != nil {
			return fmt.Errorf("unexpected size %q", l)
		}
	}
	return nil
}
