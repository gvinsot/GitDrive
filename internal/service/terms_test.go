package service

import (
	"slices"
	"testing"
)

func TestFindLiteralTerms(t *testing.T) {
	f := flat{fold: true}
	f.line("L’ACCORD est renouvelé par tacite\n", 1, 1)
	f.line("  reconduction. La ﬁn du co\u00adntrat.\n", 2, 1)
	f.line("Accord e\u0301crit, accordéon", 1, 2)
	for term, want := range map[string]struct {
		n     int
		first Locator
	}{
		"l'accord":              {1, Locator{LineStart: 1, LineEnd: 1, Page: 1}},
		"accord":                {3, Locator{LineStart: 1, LineEnd: 1, Page: 1}},
		"tacite   Reconduction": {1, Locator{LineStart: 1, LineEnd: 2, Page: 1}},
		"fin du contrat":        {1, Locator{LineStart: 2, LineEnd: 2, Page: 1}},
		"ÉCRIT":                 {1, Locator{LineStart: 1, LineEnd: 1, Page: 2}},
		"ecrit":                 {0, Locator{}}, // Accents matter.
	} {
		n, first := f.find(normalizeTerm(term, false), 5)
		if n != want.n || n > 0 && first[0] != want.first {
			t.Errorf("%q: %d %+v", term, n, first)
		}
	}
	exact := flat{}
	exact.line("Accord accord ACCORD", 1, 0)
	if n, first := exact.find(normalizeTerm("accord", true), 5); n != 1 || len(first) != 1 {
		t.Errorf("case ignored: %d", n)
	}
	// Positions are bounded, the count is not.
	if n, first := f.find("a", 2); n < 5 || len(first) != 2 || !slices.IsSortedFunc(first, func(a, b Locator) int { return a.Page - b.Page }) {
		t.Errorf("%d %v", n, first)
	}
}
