// Package diff compares two texts line by line.
package diff

import (
	"fmt"
	"slices"
	"strings"
)

// MaxSize bounds the texts that callers should compare: all their lines are
// held in memory.
const MaxSize = 2 << 20

const (
	context = 3 // Unchanged lines shown around a change.
	// maxTable bounds the memory of an exact comparison, maxWork the total work
	// of one call. Beyond them the result is still right, but less detailed.
	maxTable = 1 << 22
	maxWork  = 1 << 26
)

// Line is a line of a comparison, without its line break.
type Line struct {
	Op       byte // ' ' if unchanged, '-' if removed, '+' if added.
	Old, New int  // Its numbers in the texts, from 1, or 0 where it is not.
	Text     string
	Open     bool // It has no line break: it ends its text.
}

// Hunk is a run of changes with the lines around them. As in the unified
// format, the start of an empty side is the line before it.
type Hunk struct {
	OldStart, OldLines, NewStart, NewLines int
	Lines                                  []Line
}

// Diff is what turns a text into another. It has no hunk if they are the same.
type Diff struct {
	Hunks          []Hunk
	Added, Removed int
}

// Compare returns what turns before into after.
func Compare(before, after string) Diff {
	a, b := split(before), split(after)
	ids := make(map[string]int32)
	m := matcher{a: number(a, ids), b: number(b, ids), work: maxWork}
	m.match(0, len(a), 0, len(b))

	var d Diff
	var cur *Hunk
	i, j, quiet := 0, 0, 0 // quiet counts the unchanged lines since the last change.
	line := func(op byte, text string) Line {
		l := Line{Op: op, Text: strings.TrimSuffix(text, "\n"), Open: !strings.HasSuffix(text, "\n")}
		if op != '+' {
			l.Old = i + 1
		}
		if op != '-' {
			l.New = j + 1
		}
		return l
	}
	change := func(op byte, text string) {
		if cur == nil {
			n := min(context, i, quiet)
			d.Hunks = append(d.Hunks, Hunk{OldStart: i - n + 1, NewStart: j - n + 1})
			cur = &d.Hunks[len(d.Hunks)-1]
			i, j = i-n, j-n
			for range n {
				cur.Lines = append(cur.Lines, line(' ', a[i]))
				i, j = i+1, j+1
			}
		}
		cur.Lines = append(cur.Lines, line(op, text))
		quiet = 0
	}
	for _, p := range append(m.pairs, [2]int{len(a), len(b)}) {
		for i < p[0] {
			change('-', a[i])
			d.Removed++
			i++
		}
		for j < p[1] {
			change('+', b[j])
			d.Added++
			j++
		}
		if i == len(a) { // The pair that ends the list, or the texts.
			break
		}
		if cur != nil {
			cur.Lines = append(cur.Lines, line(' ', a[i]))
		}
		i, j = i+1, j+1
		// Hunks that would touch are joined.
		if quiet++; cur != nil && quiet > 2*context {
			cur.Lines, quiet = cur.Lines[:len(cur.Lines)-quiet+context], quiet-context
			cur = nil
		}
	}
	if cur != nil && quiet > context {
		cur.Lines = cur.Lines[:len(cur.Lines)-quiet+context]
	}
	for i := range d.Hunks {
		d.Hunks[i].count()
	}
	return d
}

func (h *Hunk) count() {
	for _, l := range h.Lines {
		if l.Op != '+' {
			h.OldLines++
		}
		if l.Op != '-' {
			h.NewLines++
		}
	}
	if h.OldLines == 0 {
		h.OldStart--
	}
	if h.NewLines == 0 {
		h.NewStart--
	}
}

// String gives the unified format, without file names.
func (d Diff) String() string {
	var out strings.Builder
	for _, h := range d.Hunks {
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", h.OldStart, h.OldLines, h.NewStart, h.NewLines)
		for _, l := range h.Lines {
			out.WriteByte(l.Op)
			out.WriteString(l.Text)
			out.WriteByte('\n')
			if l.Open {
				out.WriteString("\\ No newline at end of file\n")
			}
		}
	}
	return out.String()
}

// split cuts a text after each line break.
func split(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// number replaces lines by numbers, the same for equal lines.
func number(lines []string, ids map[string]int32) []int32 {
	out := make([]int32, len(lines))
	for i, l := range lines {
		id, ok := ids[l]
		if !ok {
			id = int32(len(ids))
			ids[l] = id
		}
		out[i] = id
	}
	return out
}

// matcher finds the lines to consider unchanged, as increasing pairs of
// positions.
type matcher struct {
	a, b  []int32
	pairs [][2]int
	work  int
}

func (m *matcher) match(a0, a1, b0, b1 int) {
	for a0 < a1 && b0 < b1 && m.a[a0] == m.b[b0] {
		m.pairs = append(m.pairs, [2]int{a0, b0})
		a0, b0 = a0+1, b0+1
	}
	same := 0
	for a0 < a1 && b0 < b1 && m.a[a1-1] == m.b[b1-1] {
		a1, b1, same = a1-1, b1-1, same+1
	}
	if n, k := a1-a0, b1-b0; n > 0 && k > 0 {
		if size := (n + 1) * (k + 1); size <= maxTable && size <= m.work {
			m.work -= size
			m.exact(a0, a1, b0, b1)
		} else if n+k <= m.work {
			m.work -= n + k
			// Without anchor, all of it is considered replaced.
			anchors := m.anchors(a0, a1, b0, b1)
			for _, p := range anchors {
				m.match(a0, p[0], b0, p[1])
				m.pairs = append(m.pairs, p)
				a0, b0 = p[0]+1, p[1]+1
			}
			if len(anchors) > 0 {
				m.match(a0, a1, b0, b1)
			}
		}
	}
	for i := range same {
		m.pairs = append(m.pairs, [2]int{a1 + i, b1 + i})
	}
}

// exact finds a longest common subsequence.
func (m *matcher) exact(a0, a1, b0, b1 int) {
	n, k := a1-a0, b1-b0
	// Length of the best match of what follows each pair of positions.
	best := make([]int32, (n+1)*(k+1))
	at := func(i, j int) *int32 { return &best[i*(k+1)+j] }
	for i := n - 1; i >= 0; i-- {
		for j := k - 1; j >= 0; j-- {
			if m.a[a0+i] == m.b[b0+j] {
				*at(i, j) = *at(i+1, j+1) + 1
			} else {
				*at(i, j) = max(*at(i+1, j), *at(i, j+1))
			}
		}
	}
	for i, j := 0, 0; i < n && j < k; {
		switch {
		case m.a[a0+i] == m.b[b0+j]:
			m.pairs = append(m.pairs, [2]int{a0 + i, b0 + j})
			i, j = i+1, j+1
		case *at(i+1, j) >= *at(i, j+1):
			i++
		default:
			j++
		}
	}
}

// anchors pairs the lines found once on each side, in the same order: the
// longest increasing sequence of them.
func (m *matcher) anchors(a0, a1, b0, b1 int) [][2]int {
	type seen struct{ a, b, i, j int }
	lines := make(map[int32]seen)
	for i := a0; i < a1; i++ {
		s := lines[m.a[i]]
		s.a, s.i = s.a+1, i
		lines[m.a[i]] = s
	}
	for j := b0; j < b1; j++ {
		if s, ok := lines[m.b[j]]; ok {
			s.b, s.j = s.b+1, j
			lines[m.b[j]] = s
		}
	}
	var unique [][2]int
	for i := a0; i < a1; i++ {
		if s := lines[m.a[i]]; s.a == 1 && s.b == 1 {
			unique = append(unique, [2]int{i, s.j})
		}
	}
	var ends []int // For each length, the sequence that ends the earliest.
	previous := make([]int, len(unique))
	for i, p := range unique {
		n, _ := slices.BinarySearchFunc(ends, p[1], func(e, j int) int { return unique[e][1] - j })
		if previous[i] = -1; n > 0 {
			previous[i] = ends[n-1]
		}
		if n == len(ends) {
			ends = append(ends, i)
		} else {
			ends[n] = i
		}
	}
	out := make([][2]int, len(ends))
	if len(ends) > 0 {
		for i, at := len(ends)-1, ends[len(ends)-1]; i >= 0; i, at = i-1, previous[at] {
			out[i] = unique[at]
		}
	}
	return out
}
