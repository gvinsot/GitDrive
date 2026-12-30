package extract

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"time"
)

const (
	parserTime = 60 * time.Second
	// parsers bounds the documents read at the same time, each of which may use
	// a gibibyte: the server must stay within the memory of its container.
	parsers = 2
	// maxAnswer bounds what a parser may return.
	maxAnswer = 12 * maxChars
)

var parsing = make(chan struct{}, parsers)

// program is the command that runs Serve, empty to parse in this process.
var program []string

// Isolate makes Document read DOCX and XLSX files in a separate process, by a
// command that must call Serve with the format given as last argument. A small
// file may need gigabytes once inflated and decoded: only that process fails.
// It must be called before any document is read.
func Isolate(command ...string) { program = command }

type answer struct {
	Fragments []Fragment
	Reason    string
}

// Serve extracts the document read from in, for the process that started this one.
func Serve(ctx context.Context, format string, in io.Reader, out io.Writer) error {
	data, err := io.ReadAll(io.LimitReader(in, MaxOfficeSize+1))
	if err != nil {
		return err
	}
	if len(data) > MaxOfficeSize {
		return errTooBig
	}
	var a answer
	a.Fragments, a.Reason = office(ctx, format, data)
	return gob.NewEncoder(out).Encode(a)
}

// isolated is office in a separate process.
func isolated(ctx context.Context, format string, data []byte) ([]Fragment, string, error) {
	// A killed process leaves its temporary files behind.
	dir, err := os.MkdirTemp("", "vdrive-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	// Unlike "ulimit -v", this leaves out the addresses that Go only reserves.
	raw, reason, err := bounded(ctx, data, maxAnswer, "ulimit -d 1048576", []string{"TMPDIR=" + dir, "GOMEMLIMIT=768MiB"},
		append(slices.Clip(program), format)...)
	if err != nil || reason != "" {
		return nil, reason, err
	}
	var a answer
	if gob.NewDecoder(bytes.NewReader(raw)).Decode(&a) != nil {
		return nil, ReasonInvalid, nil
	}
	return a.Fragments, a.Reason, nil
}

// bounded gives a document to a command, and returns at most limit bytes of its
// output. The command has a minute, an environment without any secret, and the
// memory that a shell command allows it. An error means that it did not start,
// which says nothing of the document.
func bounded(ctx context.Context, data []byte, limit int, memory string, env []string, command ...string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, parserTime)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", memory + ` && ulimit -t 60 && exec "$@"`, "sh"}, command...)...)
	cmd.Env = append(env, "PATH=/usr/local/bin:/usr/bin:/bin")
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = bytes.NewReader(data)
	out := &capped{max: limit}
	cmd.Stdout = out
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	if err := cmd.Wait(); err != nil {
		if errors.Is(err, errTooBig) {
			return nil, ReasonTooLarge, nil
		}
		return nil, ReasonInvalid, nil // Damaged, encrypted or too expensive.
	}
	return out.Bytes(), "", nil
}
