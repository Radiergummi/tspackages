package web

import (
	"bytes"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"path"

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
	shared := []string{"templates/layout.html", "templates/icons.html"}
	base := template.Must(template.New("base").Funcs(template.FuncMap{"asset": assetPath, "highlight": highlight.HTML}).ParseFS(files, shared...))
	all, err := fs.Glob(files, "templates/*.html")
	if err != nil {
		panic(err) // the pattern is constant
	}
	out := map[string]*template.Template{}
	for _, f := range all {
		if f == shared[0] || f == shared[1] {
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
	h := rw.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	if p.Status != 0 {
		rw.WriteHeader(p.Status)
	}
	_, _ = rw.Write(buf.Bytes())
}

// failure is the error page's data.
type failure struct {
	Heading    string
	Capability string // set on 403: the capability the tailnet policy has to grant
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
