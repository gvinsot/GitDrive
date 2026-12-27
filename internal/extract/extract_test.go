package extract

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMarkdownSectionsAndLines(t *testing.T) {
	src := "intro\n# Contrat\ntexte\n## Durée\ndouze mois\n```sh\n# pas un titre\n```\n# Fin\nx"
	frags, reason := Text("a.MD", []byte(src))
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
		frags, _ := Text("a.txt", []byte(src))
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
	if _, r := Text("a.txt", []byte{0xff, 0xfe}); r != ReasonNotText {
		t.Error(r)
	}
	if Precheck("scan.PDF", 1) != ReasonUnsupported || Precheck("a.txt", MaxFileSize+1) != ReasonTooLarge || Precheck("a.txt", 1) != "" {
		t.Error("Precheck")
	}
}
