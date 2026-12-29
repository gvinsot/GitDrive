package service

import (
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// flat is a text prepared for literal searches: compatibility forms such as
// ligatures are decomposed, any run of spaces and line breaks is one space,
// typographic apostrophes are straight and, unless the case matters, letters
// are folded. An expression cut by a line break is thus found.
type flat struct {
	strings.Builder
	fold  bool
	space bool // The last character is a space.
	marks []mark
}

// mark gives the position in the document of a text offset.
type mark struct{ offset, line, page int }

func (f *flat) write(s string) {
	for _, r := range norm.NFKC.String(s) {
		switch {
		case unicode.IsSpace(r):
			if !f.space {
				f.WriteByte(' ')
			}
			f.space = true
			continue
		case r == '’' || r == 'ʼ':
			r = '\''
		case r == '\u00ad': // Soft hyphen, invisible.
			continue
		case f.fold:
			r = foldRune(r)
		}
		f.space = false
		f.WriteRune(r)
	}
}

// foldRune returns the same rune for all case variants of a letter.
func foldRune(r rune) rune {
	if r < 0x80 {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}
	least := r
	for v := unicode.SimpleFold(r); v != r; v = unicode.SimpleFold(v) {
		least = min(least, v)
	}
	return least
}

// line adds a line of the document, or a part of a long one.
func (f *flat) line(text string, line, page int) {
	if n := len(f.marks); n == 0 || f.marks[n-1].line != line || f.marks[n-1].page != page {
		f.marks = append(f.marks, mark{f.Len(), line, page})
	}
	f.write(text)
}

func (f *flat) at(offset int) mark {
	i := sort.Search(len(f.marks), func(i int) bool { return f.marks[i].offset > offset })
	return f.marks[max(i-1, 0)]
}

// normalizeTerm prepares an expression as the texts are.
func normalizeTerm(term string, caseSensitive bool) string {
	f := flat{fold: !caseSensitive}
	f.write(term)
	return strings.TrimSpace(f.String())
}

// find returns the number of occurrences of a normalized term, and the
// positions of the first ones.
func (f *flat) find(term string, keep int) (n int, first []Locator) {
	text, from := f.String(), 0
	for {
		i := strings.Index(text[from:], term)
		if i < 0 {
			return n, first
		}
		start := from + i
		from = start + len(term)
		if n++; n <= keep {
			a, b := f.at(start), f.at(from-1)
			first = append(first, Locator{LineStart: a.line, LineEnd: b.line, Page: a.page})
		}
	}
}
