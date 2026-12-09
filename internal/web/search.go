package web

import (
	"cmp"
	"slices"
	"strings"
)

// maxQueryBytes is the longest search a request may carry.
const maxQueryBytes = 100

// rank says how well a package matches a search, lower is better: 0 the
// name is the query, 1 the name starts with it, 2 the name holds every
// word, 3 the description or a keyword does. ok is false when a word
// matches nothing.
func rank(p Summary, query string, words []string) (r int, ok bool) {
	name := strings.ToLower(p.Name)
	rest := strings.ToLower(p.Description + " " + strings.Join(p.Keywords, " "))
	inName := true
	for _, w := range words {
		switch {
		case strings.Contains(name, w):
		case strings.Contains(rest, w):
			inName = false
		default:
			return 0, false
		}
	}
	switch {
	case name == query:
		return 0, true
	case strings.HasPrefix(name, query):
		return 1, true
	case inName:
		return 2, true
	}
	return 3, true
}

// queryWords lowercases a search and splits it into words.
func queryWords(q string) (query string, words []string) {
	words = strings.Fields(strings.ToLower(q))
	return strings.Join(words, " "), words
}

// search returns the packages that match every word of q, best match first
// and the most recently updated first among equals.
func search(pkgs []Summary, q string) []Summary {
	query, words := queryWords(q)
	if len(words) == 0 {
		return nil
	}
	type hit struct {
		Summary
		rank int
	}
	var hits []hit
	for _, p := range pkgs {
		if r, ok := rank(p, query, words); ok {
			hits = append(hits, hit{p, r})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), b.Updated.Compare(a.Updated), strings.Compare(a.Name, b.Name))
	})
	out := make([]Summary, len(hits))
	for i, h := range hits {
		out[i] = h.Summary
	}
	return out
}
