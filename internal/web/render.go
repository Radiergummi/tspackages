package web

import (
	"bytes"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"slices"

	"github.com/radiergummi/tspackages/internal/highlight"
	"github.com/radiergummi/tspackages/internal/identity"
)

// contentSecurityPolicy is sent with every HTML page: everything the page
// loads comes from this origin, except images.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; " +
	"img-src 'self' https: data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// pages holds one template set per page file: the layout, the icons and
// the page's own "content".
var pages = parsePages()

func parsePages() map[string]*template.Template {
	shared := []string{"templates/layout.html", "templates/icons.html", "templates/pkglist.html"}
	funcs := template.FuncMap{"asset": assetPath, "highlight": highlight.HTML, "plural": plural, "dict": dict}
	base := template.Must(template.New("base").Funcs(funcs).ParseFS(files, shared...))
	all, err := fs.Glob(files, "templates/*.html")
	if err != nil {
		panic(err) // the pattern is constant
	}
	out := map[string]*template.Template{}
	for _, f := range all {
		if slices.Contains(shared, f) {
			continue
		}
		out[path.Base(f)] = template.Must(template.Must(base.Clone()).ParseFS(files, f))
	}
	return out
}

// page is what a handler hands to render.
type page struct {
	Title  string
	Nav    string // "packages", "setup", "status" or ""
	Status int    // 0 means 200
	Data   any
}

// view is the layout's data.
type view struct {
	page
	Host    string
	Caller  identity.Caller
	Who     string // the caller's login or tags; "" without an identity
	Bare    bool   // no navigation: the caller can't open the pages it leads to
	Failing bool
}

// render writes the page template name inside the layout.
func (w *Web) render(rw http.ResponseWriter, r *http.Request, name string, p page) {
	c, known := identity.FromContext(r.Context())
	v := view{page: p, Host: r.Host, Caller: c, Bare: !known || !hasAnyRule(c.Rules)}
	if v.Host == "" {
		v.Host = w.hostname
	}
	if known {
		v.Who = c.String()
		v.Failing = w.failing(c)
	}
	var buf bytes.Buffer
	if err := pages[name].ExecuteTemplate(&buf, "layout", v); err != nil {
		slog.Error("render page", "page", name, "error", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	setPageHeaders(rw.Header())
	if p.Status != 0 {
		rw.WriteHeader(p.Status)
	}
	_, _ = rw.Write(buf.Bytes())
}

// dict builds a map from alternating keys and values, for a template that
// takes several arguments.
func dict(pairs ...any) map[string]any {
	m := make(map[string]any, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		m[pairs[i].(string)] = pairs[i+1]
	}
	return m
}

// fragment writes one template of a page without the layout, for the script
// to put into the page it is on.
func (w *Web) fragment(rw http.ResponseWriter, r *http.Request, name, tmpl string, p page) {
	c, _ := identity.FromContext(r.Context())
	var buf bytes.Buffer
	if err := pages[name].ExecuteTemplate(&buf, tmpl, view{page: p, Host: r.Host, Caller: c}); err != nil {
		slog.Error("render fragment", "page", name, "template", tmpl, "error", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	setPageHeaders(rw.Header())
	_, _ = rw.Write(buf.Bytes())
}

// setPageHeaders sets what every HTML response carries.
func setPageHeaders(h http.Header) {
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", contentSecurityPolicy)
}

// failure is the error page's data.
type failure struct {
	Heading    string
	Text       string // what to do; "" on the pages that have their own words
	Capability string // set on 403: the capability the tailnet policy has to grant
}

// failWith renders the error page with its own heading and text.
func (w *Web) failWith(rw http.ResponseWriter, r *http.Request, status int, heading, text string) {
	w.render(rw, r, "error.html", page{Title: heading, Status: status, Data: failure{Heading: heading, Text: text}})
}

// fail renders the error page for status. Every 404 has the same body, so a
// package the caller may not read is indistinguishable from a missing one.
func (w *Web) fail(rw http.ResponseWriter, r *http.Request, status int) {
	f := failure{Heading: http.StatusText(status)}
	switch status {
	case http.StatusForbidden:
		f.Heading, f.Capability = "No access to this registry", w.capability
	case http.StatusNotFound:
		f.Heading = "Page not found"
	}
	w.render(rw, r, "error.html", page{Title: f.Heading, Status: status, Data: f})
}

// page admits callers with at least one capability rule and answers anyone
// else with the 403 page.
func (w *Web) page(h func(http.ResponseWriter, *http.Request, identity.Caller)) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		c, ok := identity.FromContext(r.Context())
		if !ok || !hasAnyRule(c.Rules) {
			w.fail(rw, r, http.StatusForbidden)
			return
		}
		h(rw, r, c)
	}
}
