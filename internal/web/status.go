// Package web serves the web interface, health probes and metrics.
package web

import (
	"cmp"
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/singleflight"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/ecosystem"
	"github.com/radiergummi/tspackages/internal/githubrepo"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/lru"
	"github.com/radiergummi/tspackages/internal/metrics"
	"github.com/radiergummi/tspackages/internal/pins"
)

type (
	Health       = metrics.Health
	StatusSource = metrics.StatusSource
)

// Web serves the pages, their assets, /healthz, /readyz and /metrics.
type Web struct {
	hostname   string
	capability string
	eco        []ecosystem.Ecosystem
	sources    []StatusSource
	moved      func() []pins.MovedTag
	sections   []Section
	ready      func(ctx context.Context) error
	refresh    time.Duration
	// catalogTimeout bounds one catalog's part of a refresh.
	catalogTimeout time.Duration
	snap           atomic.Pointer[snapshot]
	// readmes holds rendered readmes by ecosystem, package, version and
	// that version's content, and rendered release notes by their content;
	// readmeFiles the images each readme shows.
	readmes      *lru.Cache[template.HTML]
	readmeFiles  *lru.Cache[map[string]bool]
	rendering    singleflight.Group
	renderSlot   chan struct{}
	fileSlot     chan struct{}
	renderBudget time.Duration
	repo         func(remote string) (githubrepo.Repo, bool)

	readyTimeout time.Duration
}

// Options configures the pages and probes. Nil functions report nothing,
// and a nil Ready is always ready.
type Options struct {
	Hostname   string // fallback host for client snippets when a request carries none
	Capability string // the app capability; the 403 page names it
	// RefreshInterval is how often Run takes a new snapshot of the catalogs
	// and the sources' health; 0 means 30 seconds.
	RefreshInterval time.Duration
	// CatalogTimeout bounds one ecosystem's catalog in a refresh; 0 means 25
	// seconds. Each catalog keeps what it read, so a store too slow for one
	// refresh is finished by the next ones.
	CatalogTimeout time.Duration
	Ecosystems     []ecosystem.Ecosystem
	Sources        []StatusSource
	Moved          func() []pins.MovedTag
	// Sections describe the ecosystems' parts of the page, in display order.
	Sections []Section
	Ready    func(ctx context.Context) error
	// Repo returns what GitHub says about the repository behind a git
	// source's remote, from memory. It is asked only for remotes the
	// catalogs name as a package's origin; nil means no repository data.
	Repo func(remote string) (githubrepo.Repo, bool)
}

// New returns the pages and probes.
func New(o Options) *Web {
	w := &Web{hostname: o.Hostname, capability: o.Capability, eco: o.Ecosystems, sources: o.Sources, moved: o.Moved, sections: o.Sections,
		ready: o.Ready, repo: o.Repo, refresh: cmp.Or(o.RefreshInterval, 30*time.Second), catalogTimeout: cmp.Or(o.CatalogTimeout, 25*time.Second), readyTimeout: 5 * time.Second}
	w.readmes = lru.New(32<<20, func(h template.HTML) int64 { return int64(len(h)) + 128 })
	w.readmeFiles = lru.New(4<<20, func(files map[string]bool) int64 {
		n := int64(128)
		for f := range files {
			n += int64(len(f)) + 48
		}
		return n
	})
	w.renderSlot, w.fileSlot, w.renderBudget = make(chan struct{}, renderSlots), make(chan struct{}, fileSlots), defaultRenderBudget
	if w.moved == nil {
		w.moved = func() []pins.MovedTag { return nil }
	}
	if w.ready == nil {
		w.ready = func(context.Context) error { return nil }
	}
	return w
}

// Mount registers the routes on mux.
func (w *Web) Mount(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", w.page(w.home))
	mux.HandleFunc("GET /search", w.page(w.search))
	mux.HandleFunc("GET /packages/{eco}", w.page(w.packages))
	mux.HandleFunc("GET /packages/{eco}/{name...}", w.page(w.pkg))
	mux.HandleFunc("GET /status", w.page(w.status))
	mux.HandleFunc("GET /access", w.page(w.access))
	mux.HandleFunc("GET /setup", w.page(w.setupIndex))
	mux.HandleFunc("GET /setup/{eco}", w.page(w.setup))
	mux.HandleFunc("GET /assets/{file}", w.requireCaller(w.asset))
	mux.HandleFunc("GET /healthz", w.requireCaller(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = rw.Write([]byte("ok"))
	}))
	mux.HandleFunc("GET /readyz", w.requireRule(w.readyz))
	metricsHandler := promhttp.HandlerFor(metrics.Registry(), promhttp.HandlerOpts{})
	mux.HandleFunc("GET /metrics", w.requireRule(metricsHandler.ServeHTTP))
}

// requireCaller admits any request with a tailnet identity.
func (w *Web) requireCaller(h http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if _, ok := identity.FromContext(r.Context()); !ok {
			http.Error(rw, "forbidden", http.StatusForbidden)
			return
		}
		h(rw, r)
	}
}

// requireRule admits only callers with at least one capability rule entry.
func (w *Web) requireRule(h http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if c, ok := identity.FromContext(r.Context()); !ok || !hasAnyRule(c.Rules) {
			http.Error(rw, "forbidden", http.StatusForbidden)
			return
		}
		h(rw, r)
	}
}

func (w *Web) readyz(rw http.ResponseWriter, r *http.Request) {
	rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
	ctx, cancel := context.WithTimeout(r.Context(), w.readyTimeout)
	defer cancel()
	if err := w.ready(ctx); err != nil {
		category := "unavailable"
		switch {
		case r.Context().Err() != nil:
			category = "cancelled"
		case ctx.Err() != nil:
			category = "timeout"
		}
		slog.Warn("not ready", "category", category, "error", err)
		rw.WriteHeader(http.StatusServiceUnavailable)
		_, _ = rw.Write([]byte("not ready: " + category))
		return
	}
	_, _ = rw.Write([]byte("ok"))
}

type statusData struct {
	Health   []Health // Ecosystem holds the ecosystem's title, "" when it isn't mounted
	Moved    []pins.MovedTag
	Shared   []tableView // level 2 tables of the mounted sections
	Sections []sectionView
}

func (w *Web) status(rw http.ResponseWriter, r *http.Request, caller identity.Caller) {
	var d statusData
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	shown := map[string]Section{}
	for _, s := range w.mounted() {
		shown[s.Ecosystem] = s
		d.Sections = append(d.Sections, s.view(caller))
		for i, t := range s.Tables {
			if t.Level == 2 {
				d.Shared = append(d.Shared, s.tableView(caller, i))
			}
		}
	}
	for _, src := range w.sources {
		for _, h := range src.Health(ctx) {
			if s, ok := shown[h.Ecosystem]; !h.Scoped || (ok && s.readable(caller, h.Packages)) {
				h.Ecosystem = s.Title
				d.Health = append(d.Health, h)
			}
		}
	}
	for _, m := range w.moved() {
		if s, ok := shown[m.Ecosystem]; ok && s.MovedPackage != nil && s.readable(caller, []string{s.MovedPackage(m)}) {
			m.Remote = metrics.RedactRemote(m.Remote)
			d.Moved = append(d.Moved, m)
		}
	}
	w.render(rw, r, "status.html", page{Title: "Status", Nav: "status", Data: d})
}

// hasAnyRule reports whether the rules hold at least one read or write entry.
func hasAnyRule(rules []authz.Rule) bool {
	return slices.ContainsFunc(rules, func(r authz.Rule) bool { return len(r.Read)+len(r.Write) > 0 })
}
