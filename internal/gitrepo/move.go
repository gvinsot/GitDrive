package gitrepo

import (
	"bytes"
	"context"
	"strings"
)

// CheckMove verifies all selected trees in two Git calls. Files normally
// omits links and submodules. Leaving those behind, or silently stripping an
// executable bit during a transfer, would not be a complete move. clean also
// refuses what has uncommitted changes, which a mere copy leaves in place.
func (r Repo) CheckMove(ctx context.Context, selected []string, expected map[string]string, clean bool) error {
	args := []string{"--literal-pathspecs", "ls-tree", "-r", "-z", "HEAD", "--"}
	entries, err := r.run(ctx, append(args, selected...)...)
	if err != nil {
		return err
	}
	count := 0
	for line := range strings.SplitSeq(string(entries), "\x00") {
		if line == "" {
			continue
		}
		meta, p, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(meta, "100644 blob ") {
			return ErrUnsupportedMove
		}
		if meta != "100644 blob "+expected[p] {
			return ErrConflict
		}
		count++
	}
	if count != len(expected) {
		return ErrConflict
	}
	if !clean {
		return nil
	}
	args = []string{"--literal-pathspecs", "status", "--porcelain", "-z", "--"}
	status, err := r.run(ctx, append(args, selected...)...)
	if err != nil {
		return err
	}
	if len(status) > 0 {
		return ErrUncommitted
	}
	return nil
}

// verifyStaged catches conversions by Git attributes before a source is
// removed. Use the existing batch reader, never one git process per file.
func (r Repo) verifyStaged(ctx context.Context, blobs *BlobReader, expected map[string]Edit) error {
	entries, err := r.run(ctx, "ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(entries), "\x00") {
		meta, p, ok := strings.Cut(line, "\t")
		want, check := expected[p]
		if !ok || !check {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[0] != "100644" || fields[2] != "0" {
			return ErrConflict
		}
		if want.Source != "" {
			if fields[1] != want.Source {
				return ErrConflict
			}
			delete(expected, p)
			continue
		}
		data, err := blobs.Read(fields[1])
		if err != nil {
			return err
		}
		if !bytes.Equal(data, want.Content) {
			return ErrConflict
		}
		delete(expected, p)
	}
	if len(expected) != 0 {
		return ErrConflict
	}
	return nil
}
