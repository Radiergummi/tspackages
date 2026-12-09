package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/radiergummi/tspackages/internal/identity"
)

const (
	homePerEcosystem = 5  // packages per ecosystem on the home page
	perPage          = 50 // rows per page of a list or of search results
)

// packageURL is the page of a package, or of one version of it. Names keep
// their slashes; a version travels in the query, so one that holds a slash
// can't be mistaken for part of the name.
func packageURL(eco, name, version string) string {
	segments := strings.Split(name, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	u := "/packages/" + url.PathEscape(eco) + "/" + strings.Join(segments, "/")
	if version != "" {
		u += "?version=" + url.QueryEscape(version)
	}
	return u
}

// relTime says how long before now t was, the way a list shows it: a phrase
// for the last five weeks, the date before that and for a time ahead of
// now. A zero time has no phrase.
func relTime(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := now.Sub(t)
	unit := func(n int, name string) string {
		if n == 1 {
			return "1 " + name + " ago"
		}
		return strconv.Itoa(n) + " " + name + "s ago"
	}
	switch {
	case d < -time.Minute, d >= 35*24*time.Hour:
		return t.UTC().Format("2 Jan 2006")
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return unit(int(d/time.Minute), "minute")
	case d < 24*time.Hour:
		return unit(int(d/time.Hour), "hour")
	case d < 7*24*time.Hour:
		return unit(int(d/(24*time.Hour)), "day")
	}
	return unit(int(d/(7*24*time.Hour)), "week")
}

// plural is "1 package" or "3 packages".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// row is a package in a list.
type row struct {
	URL, Name, Description, Latest string
	When, ISO                      string // the date as a phrase and as RFC 3339; "" without one
	In                             string // the ecosystem's title, where a list mixes ecosystems
	Withheld                       bool
}

func rowOf(s Section, p Summary, now time.Time, mixed bool) row {
	r := row{URL: packageURL(s.Ecosystem, p.Name, ""), Name: p.Name, Description: p.Description, Latest: p.Latest, Withheld: p.Withheld != ""}
	if !p.Updated.IsZero() {
		r.When, r.ISO = relTime(p.Updated, now), p.Updated.UTC().Format(time.RFC3339)
	}
	if mixed {
		r.In = s.Title
	}
	return r
}

// pager is the previous and next page of a list; "" where there is none.
type pager struct{ Prev, Next string }

// paginate returns the bounds of the requested page of n rows, per to a
// page, and the links around it. base is the list's address without a page;
// ok is false for a page that doesn't exist.
func paginate(r *http.Request, n, per int, base string) (start, end int, p pager, ok bool) {
	page := 1
	if v := r.URL.Query().Get("page"); v != "" {
		var err error
		// Compared before it is multiplied: a huge number must not wrap.
		if page, err = strconv.Atoi(v); err != nil || page < 1 || page > (max(n, 1)-1)/per+1 {
			return 0, 0, p, false
		}
	}
	start = (page - 1) * per
	if start > 0 && start >= n {
		return 0, 0, p, false
	}
	end = min(start+per, n)
	link := func(page int) string {
		if page == 1 {
			return base
		}
		sep := "?"
		if strings.Contains(base, "?") {
			sep = "&"
		}
		return base + sep + "page=" + strconv.Itoa(page)
	}
	if page > 1 {
		p.Prev = link(page - 1)
	}
	if end < n {
		p.Next = link(page + 1)
	}
	return start, end, p, true
}

// notReady answers a page that needs the snapshot before the first one
// exists.
func (w *Web) notReady(rw http.ResponseWriter, r *http.Request) {
	rw.Header().Set("Retry-After", "5")
	w.failWith(rw, r, http.StatusServiceUnavailable, "Not ready yet", "The catalog is still loading. Reload in a few seconds.")
}

type listData struct {
	Stale                          string // staleLoading, staleFailed or ""
	Ecosystem, Title, Noun, Client string
	Count                          int
	Rows                           []row
	Pager                          pager
}

// packages lists every package of one ecosystem the caller may read.
func (w *Web) packages(rw http.ResponseWriter, r *http.Request, c identity.Caller) {
	s, ok := w.section(r.PathValue("eco"))
	if !ok {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	if !w.loaded() {
		w.notReady(rw, r)
		return
	}
	pkgs := w.readable(c, s.Ecosystem)
	start, end, pg, ok := paginate(r, len(pkgs), perPage, "/packages/"+s.Ecosystem)
	if !ok {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	d := listData{Stale: w.stale(s.Ecosystem), Ecosystem: s.Ecosystem, Title: s.Title, Noun: s.Noun, Client: s.Client, Count: len(pkgs), Pager: pg}
	now := time.Now()
	for _, p := range pkgs[start:end] {
		d.Rows = append(d.Rows, rowOf(s, p, now, false))
	}
	w.render(rw, r, "packages.html", page{Title: fmt.Sprintf("%s %ss", s.Title, s.Noun), Nav: "packages", Data: d})
}
