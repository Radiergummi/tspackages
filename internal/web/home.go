package web

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/radiergummi/tspackages/internal/identity"
)

// homeEcosystem is one mounted ecosystem on the home page.
type homeEcosystem struct {
	Name                string // as in URLs: "composer"
	Title, Client, Noun string
	Count               int    // packages the caller may read
	Stale               string // staleLoading, staleFailed or ""
	Rows                []row  // the most recently updated of them
}

type homeData struct {
	Total      int
	Ecosystems []homeEcosystem
}

// home is the catalog's front: the packages the caller may read, the newest
// of each ecosystem first.
func (w *Web) home(rw http.ResponseWriter, r *http.Request, c identity.Caller) {
	if !w.loaded() {
		w.notReady(rw, r)
		return
	}
	var d homeData
	now := time.Now()
	for _, s := range w.mounted() {
		pkgs := w.readable(c, s.Ecosystem)
		e := homeEcosystem{Name: s.Ecosystem, Title: s.Title, Client: s.Client, Noun: s.Noun, Count: len(pkgs), Stale: w.stale(s.Ecosystem)}
		for _, p := range pkgs[:min(len(pkgs), homePerEcosystem)] {
			e.Rows = append(e.Rows, rowOf(s, p, now, false))
		}
		d.Total += len(pkgs)
		d.Ecosystems = append(d.Ecosystems, e)
	}
	w.render(rw, r, "home.html", page{Title: "Packages", Nav: "packages", Data: d})
}

// scope is one choice of where a search looks, with its number of results.
type scope struct {
	Title, URL string
	Count      int
	Current    bool
}

type searchData struct {
	Query, Ecosystem string
	Scopes           []scope
	Count            int
	Rows             []row
	Pager            pager
}

// search lists the packages the caller may read that match the query, in
// every ecosystem or in one.
func (w *Web) search(rw http.ResponseWriter, r *http.Request, c identity.Caller) {
	q := r.URL.Query().Get("q")
	if len(q) > maxQueryBytes {
		w.failWith(rw, r, http.StatusBadRequest, "That search is too long", "A search can have 100 characters at most.")
		return
	}
	query, words := queryWords(q)
	if len(words) == 0 {
		http.Redirect(rw, r, "/", http.StatusSeeOther)
		return
	}
	eco := r.URL.Query().Get("eco")
	if _, ok := w.section(eco); eco != "" && !ok {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	if !w.loaded() {
		w.notReady(rw, r)
		return
	}
	type hit struct {
		row
		rank    int
		updated time.Time
	}
	var hits []hit
	now := time.Now()
	base := "/search?q=" + url.QueryEscape(q)
	d := searchData{Query: q, Ecosystem: eco, Scopes: []scope{{Title: "All", URL: base, Current: eco == ""}}}
	for _, s := range w.mounted() {
		n := 0
		for _, p := range w.readable(c, s.Ecosystem) {
			rk, ok := rank(p, query, words)
			if !ok {
				continue
			}
			n++
			if eco == "" || eco == s.Ecosystem {
				hits = append(hits, hit{rowOf(s, p, now, eco == ""), rk, p.Updated})
			}
		}
		d.Scopes[0].Count += n
		d.Scopes = append(d.Scopes, scope{Title: s.Title, URL: base + "&eco=" + url.QueryEscape(s.Ecosystem), Count: n, Current: eco == s.Ecosystem})
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), b.updated.Compare(a.updated), strings.Compare(a.Name, b.Name))
	})
	if eco != "" {
		base += "&eco=" + url.QueryEscape(eco)
	}
	start, end, pg, ok := paginate(r, len(hits), perPage, base)
	if !ok {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	d.Count, d.Pager = len(hits), pg
	for _, h := range hits[start:end] {
		d.Rows = append(d.Rows, h.row)
	}
	p := page{Title: "Search: " + q, Nav: "packages", Data: d}
	if r.URL.Query().Get("fragment") == "1" {
		w.fragment(rw, r, "search.html", "results", p)
		return
	}
	w.render(rw, r, "search.html", p)
}
