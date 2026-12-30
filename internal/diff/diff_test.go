package diff

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func TestUnified(t *testing.T) {
	for _, c := range []struct{ name, before, after, want string }{
		{"same", "a\nb\n", "a\nb\n", ""},
		{"empty", "", "", ""},
		{"created", "", "a\nb\n", "@@ -0,0 +1,2 @@\n+a\n+b\n"},
		{"emptied", "a\n", "", "@@ -1,1 +0,0 @@\n-a\n"},
		{"changed", "1\n2\n3\n4\n5\n6\n7\n8\n9\n", "1\n2\n3\n4\ncinq\n6\n7\n8\n9\n",
			"@@ -2,7 +2,7 @@\n 2\n 3\n 4\n-5\n+cinq\n 6\n 7\n 8\n"},
		{"break lost", "a\nb\n", "a\nb", "@@ -1,2 +1,2 @@\n a\n-b\n+b\n\\ No newline at end of file\n"},
		{"line endings", "a\r\n", "a\n", "@@ -1,1 +1,1 @@\n-a\r\n+a\n"},
		// Six unchanged lines join two changes, seven separate them.
		{"joined", "a\n1\n2\n3\n4\n5\n6\nb\n", "A\n1\n2\n3\n4\n5\n6\nB\n",
			"@@ -1,8 +1,8 @@\n-a\n+A\n 1\n 2\n 3\n 4\n 5\n 6\n-b\n+B\n"},
		{"apart", "a\n1\n2\n3\n4\n5\n6\n7\nb\n", "A\n1\n2\n3\n4\n5\n6\n7\nB\n",
			"@@ -1,4 +1,4 @@\n-a\n+A\n 1\n 2\n 3\n@@ -6,4 +6,4 @@\n 5\n 6\n 7\n-b\n+B\n"},
	} {
		if got := Compare(c.before, c.after).String(); got != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.name, got, c.want)
		}
	}
}

// apply rebuilds the new text from the old one, checking every line shown.
func apply(before string, d Diff) (string, error) {
	lines := split(before)
	var out []string
	at, added, removed := 0, 0, 0
	for _, h := range d.Hunks {
		start := h.OldStart - 1
		if h.OldLines == 0 {
			start++
		}
		if start < at {
			return "", fmt.Errorf("hunks overlap at line %d", start)
		}
		out, at = append(out, lines[at:start]...), start
		if first := h.NewStart; h.NewLines > 0 && first != len(out)+1 || h.NewLines == 0 && first != len(out) {
			return "", fmt.Errorf("hunk starts at line %d, not %d", first, len(out))
		}
		for _, l := range h.Lines {
			text := l.Text
			if !l.Open {
				text += "\n"
			}
			if l.Op != '+' {
				if at >= len(lines) || lines[at] != text || l.Old != at+1 {
					return "", fmt.Errorf("line %d is not %q", at+1, text)
				}
				at++
			}
			if l.Op != '-' {
				if out = append(out, text); l.New != len(out) {
					return "", fmt.Errorf("line %d is numbered %d", len(out), l.New)
				}
			}
			switch l.Op {
			case '+':
				added++
			case '-':
				removed++
			}
		}
	}
	if added != d.Added || removed != d.Removed {
		return "", fmt.Errorf("+%d -%d, announced +%d -%d", added, removed, d.Added, d.Removed)
	}
	return strings.Join(append(out, lines[at:]...), ""), nil
}

func TestRandomTexts(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	text := func(words int) string {
		var b strings.Builder
		for range r.IntN(40) {
			fmt.Fprintf(&b, "%d\n", r.IntN(words))
		}
		if r.IntN(3) == 0 {
			b.WriteString("fin")
		}
		return b.String()
	}
	for range 3000 {
		words := 2 + r.IntN(30)
		before, after := text(words), text(words)
		if got, err := apply(before, Compare(before, after)); err != nil || got != after {
			t.Fatalf("%v\n%q\n%q\n%q", err, before, after, got)
		}
	}
}

// Texts too long for an exact comparison are still compared in a short time.
func TestLongTexts(t *testing.T) {
	var before, after, other strings.Builder
	for i := range 60_000 {
		fmt.Fprintf(&before, "ligne %d\n}\n", i)
		if i%1000 != 500 {
			fmt.Fprintf(&after, "ligne %d\n}\n", i)
		} else {
			fmt.Fprintf(&after, "ligne changée %d\n}\n", i)
		}
		other.WriteString("rien de commun\n")
	}
	for name, c := range map[string]struct {
		before, after string
		changed       int
	}{
		"scattered": {before.String(), after.String(), 60},
		"replaced":  {before.String(), other.String(), -1},
		"repeated":  {strings.Repeat("x\ny\n", MaxSize/4), strings.Repeat("y\nx\nx\n", MaxSize/6), -1},
	} {
		start := time.Now()
		d := Compare(c.before, c.after)
		if spent := time.Since(start); spent > 20*time.Second {
			t.Errorf("%s: %s", name, spent)
		}
		if got, err := apply(c.before, d); err != nil || got != c.after {
			t.Errorf("%s: %v", name, err)
		}
		if c.changed >= 0 && (d.Added != c.changed || d.Removed != c.changed) {
			t.Errorf("%s: +%d -%d", name, d.Added, d.Removed)
		}
	}
}
