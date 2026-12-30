package control

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// list sums up a page of the history.
func (s *Store) list(t *testing.T, workspace, folder string, from EventPosition, limit int) (out []string, more bool, next EventPosition) {
	t.Helper()
	events, more, err := s.Events(t.Context(), workspace, folder, from, limit)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		out = append(out, fmt.Sprintf("%s %s×%d", e.Action, e.Path, e.Count))
		next = e.Position()
	}
	return out, more, next
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEventsOfFolder(t *testing.T) {
	s := openStore(t)
	// Neither the case, nor a common prefix, nor a pattern makes a descendant.
	for _, e := range []Event{
		{Path: "/a_b"}, {Path: "/a_b/x"}, {Path: "/a_b/c/y"}, {Path: "/a_b.md"}, {Path: "/a_bc"}, {Path: "/A_B/x"}, {Path: "/axb/x"},
		{Path: "/z", Target: "/a_b"}, {Path: "/z", Target: "/a_b/c"}, {Path: "/a_b/x", Workspace: "other"}, {Path: "/"}, {},
	} {
		e.Action = "fetch" + e.Target
		if e.Workspace == "" {
			e.Workspace = "atlas"
		}
		if err := s.Record(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Record(t.Context(), Event{Action: "connect"}); err != nil { // Concerns all workspaces.
		t.Fatal(err)
	}
	got, _, _ := s.list(t, "atlas", "/a_b", EventPosition{}, 100)
	same(t, got, "fetch/a_b/c /z×1", "fetch/a_b /z×1", "fetch /a_b/c/y×1", "fetch /a_b/x×1", "fetch /a_b×1")
	got, _, _ = s.list(t, "atlas", "/a_b/c", EventPosition{}, 100)
	same(t, got, "fetch/a_b/c /z×1", "fetch /a_b/c/y×1")
	for _, all := range []string{"", "/"} {
		if got, _, _ = s.list(t, "atlas", all, EventPosition{}, 100); len(got) != 12 || got[0] != "connect ×1" {
			t.Errorf("%q: %q", all, got)
		}
	}
	got, _, _ = s.list(t, "other", "", EventPosition{}, 100)
	same(t, got, "connect ×1", "fetch /a_b/x×1")
}

func TestEventsCountedTogether(t *testing.T) {
	s := openStore(t)
	hour := time.Now().Truncate(time.Hour)
	read := Event{Workspace: "atlas", Connection: "c", Action: "fetch", Path: "/a", Repeats: true}
	other := read
	other.Connection = "d"
	refused := read
	refused.Result = "NOT_FOUND"
	write := Event{Workspace: "atlas", Connection: "c", Action: "update_file", Path: "/a"}
	for i, e := range []Event{read, write, read, other, refused, write, read} {
		if err := s.recordAt(t.Context(), hour.Add(time.Duration(i-10)*time.Second), []Event{e}); err != nil {
			t.Fatal(err)
		}
	}
	got, _, _ := s.list(t, "atlas", "", EventPosition{}, 100) // Changes are never merged.
	same(t, got, "fetch /a×3", "update_file /a×1", "fetch /a×1", "fetch /a×1", "update_file /a×1")
	if err := s.recordAt(t.Context(), hour, []Event{read}); err != nil { // The next hour.
		t.Fatal(err)
	}
	got, _, _ = s.list(t, "atlas", "", EventPosition{}, 2)
	same(t, got, "fetch /a×1", "fetch /a×3")
}

func TestEventsPagesAndRetention(t *testing.T) {
	s := openStore(t)
	now := time.Now()
	for i := range 7 { // Two of them at the same time.
		if err := s.recordAt(t.Context(), now.Add(-time.Duration(i/2)*time.Minute), []Event{{Workspace: "atlas", Action: "a", Path: fmt.Sprint("/", i)}}); err != nil {
			t.Fatal(err)
		}
	}
	var all []string
	for from, more := (EventPosition{}), true; more; {
		var page []string
		page, more, from = s.list(t, "atlas", "", from, 3)
		if len(all)+len(page) != min(len(all)+3, 7) {
			t.Errorf("page of %d events", len(page))
		}
		all = append(all, page...)
	}
	same(t, all, "a /1×1", "a /0×1", "a /3×1", "a /2×1", "a /5×1", "a /4×1", "a /6×1")

	old := []Event{{Workspace: "atlas", Action: "old"}}
	if err := s.recordAt(t.Context(), now.AddDate(0, 0, -HistoryDays).Add(-time.Minute), old); err != nil {
		t.Fatal(err)
	}
	if err := s.recordAt(t.Context(), now, []Event{{Workspace: "other", Action: "b"}}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.list(t, "atlas", "", EventPosition{}, 100); len(got) != 7 { // Even before the purge.
		t.Error(got)
	}
	count := func() (n int) {
		if err := s.db.QueryRow(`SELECT count(*) FROM events`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := s.PurgeEvents(t.Context()); err != nil || count() != 8 {
		t.Errorf("%d events left, %v", count(), err)
	}
	if err := s.purgeEvents(t.Context(), now, 2); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.list(t, "atlas", "", EventPosition{}, 100)
	same(t, got, "a /1×1", "a /0×1")
	got, _, _ = s.list(t, "other", "", EventPosition{}, 100)
	same(t, got, "b ×1")
}

func TestPrintable(t *testing.T) {
	for in, want := range map[string]string{" Claude 1.0\n": "Claude 1.0", "a\u202eb\x00c": "abc", "é · 日本": "é · 日本"} {
		if got := printable(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if got := []rune(printable(string(make([]byte, 5)) + fmt.Sprintf("%0200d", 0))); len(got) != maxDetail+1 {
		t.Errorf("%d characters", len(got))
	}
}
