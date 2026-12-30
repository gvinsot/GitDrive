package extract

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMarkdownSectionsAndLines(t *testing.T) {
	src := "intro\n# Contrat\ntexte\n## Durée\ndouze mois\n```sh\n# pas un titre\n```\n# Fin\nx"
	frags, reason := Text("md", []byte(src))
	if reason != "" {
		t.Fatal(reason)
	}
	want := []struct {
		section    string
		start, end int
	}{{"", 1, 1}, {"Contrat", 2, 3}, {"Contrat > Durée", 4, 8}, {"Fin", 9, 10}}
	if len(frags) != len(want) {
		t.Fatalf("got %+v", frags)
	}
	for i, w := range want {
		if f := frags[i]; f.Section != w.section || f.LineStart != w.start || f.LineEnd != w.end {
			t.Errorf("fragment %d = %+v, want %+v", i, f, w)
		}
	}
}

func TestFragmentsAreLossless(t *testing.T) {
	for _, src := range []string{
		"", "\n", "a\r\nb", strings.Repeat("é", 5000), strings.Repeat("ligne accentuée é\n", 900),
		"x\n" + strings.Repeat("y", 3000) + "\nz\n",
	} {
		frags, _ := Text("txt", []byte(src))
		var b strings.Builder
		pos := 0
		for _, f := range frags {
			if f.Pos != pos || f.Len != utf8.RuneCountInString(f.Text) || f.Len > maxFragmentRunes || f.Len == 0 {
				t.Fatalf("bad fragment %d+%d at %d", f.Pos, f.Len, pos)
			}
			if lines := strings.Count(strings.TrimSuffix(f.Text, "\n"), "\n"); f.LineEnd-f.LineStart != lines {
				t.Fatalf("lines %d-%d for %d breaks", f.LineStart, f.LineEnd, lines)
			}
			pos += f.Len
			b.WriteString(f.Text)
		}
		if b.String() != src {
			t.Errorf("text altered (%d bytes)", len(src))
		}
	}
}

func TestUnreadable(t *testing.T) {
	if _, r := Text("txt", []byte{0xff, 0xfe}); r != ReasonNotText {
		t.Error(r)
	}
	if Precheck("png", 1) != ReasonUnsupported || Precheck("txt", MaxFileSize+1) != ReasonTooLarge || Precheck("txt", 1) != "" {
		t.Error("Precheck")
	}
}

func TestTooManyFragments(t *testing.T) {
	titles := func(n int) []byte { return []byte(strings.Repeat("# a\n", n)) }
	if frags, reason := Text("md", titles(maxFragments)); reason != "" || len(frags) != maxFragments {
		t.Errorf("%q, %d fragments", reason, len(frags))
	}
	if frags, reason := Text("md", titles(maxFragments+2)); reason != ReasonTooLarge || frags != nil {
		t.Errorf("%q, %d fragments", reason, len(frags))
	}
	// The longest text is far from the limit.
	if _, reason := Text("txt", bytes.Repeat([]byte("mot "), MaxFileSize/4)); reason != "" {
		t.Error(reason)
	}
}
