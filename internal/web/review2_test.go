package web_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/metrics"
	"github.com/radiergummi/tspackages/internal/web"
)

// A page number too large to multiply must be a missing page, not a crash.
func TestHugePageNumberIsNotFound(t *testing.T) {
	w := catalogWeb(t, web.Options{}, catalogSection("composer", manyPackages(120)))
	for _, p := range []string{
		"/packages/composer?page=184467440737095518", "/packages/composer?page=9223372036854775807",
		"/search?q=acme&page=184467440737095518", "/packages/composer/acme/p001?tab=versions&page=9223372036854775807",
	} {
		if rec := serve(t, w, p, reader()); rec.Code != 404 {
			t.Errorf("%s: code %d, want 404", p, rec.Code)
		}
	}
}

// blocking is a catalog that answers only when its context ends.
type blocking struct{ fakeCatalog }

func (b *blocking) Packages(ctx context.Context) ([]web.Summary, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// One slow catalog must not take the others, or the health check, down
// with it.
func TestSlowCatalogDoesNotStarveOthers(t *testing.T) {
	src := &countingSource{rows: []metrics.Health{{Name: "store", Ecosystem: "npm", OK: true}}}
	slow := catalogSection("composer", &blocking{})
	fast := catalogSection("npm", &fakeCatalog{pkgs: []web.Package{pkg("fast", day)}})
	o := web.Options{Hostname: "h", CatalogTimeout: 50 * time.Millisecond, Sources: []web.StatusSource{healthNeedsLiveContext{src}},
		Ecosystems: ecosystems("composer", "npm"), Sections: []web.Section{slow, fast}}
	w := web.New(o)
	start := time.Now()
	w.Refresh(t.Context())
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("refresh took %v; the slow catalog's deadline is 50ms", d)
	}
	c := readerOf("*")
	if got := names(w.Readable(c, "npm")); len(got) != 1 {
		t.Errorf("the fast catalog's packages are missing: %v", got)
	}
	if w.Failing(c) {
		t.Error("the health check ran with an expired context and reports a failure")
	}
	body := serve(t, w, "/", &c).Body.String()
	if !strings.Contains(body, "The list of composer packages couldn't be refreshed") {
		t.Errorf("the start page does not say that the composer list is out of date:\n%s", body)
	}
}

// healthNeedsLiveContext reports a failure when asked with a context that
// has already ended.
type healthNeedsLiveContext struct{ inner *countingSource }

func (h healthNeedsLiveContext) Health(ctx context.Context) []metrics.Health {
	if ctx.Err() != nil {
		return []metrics.Health{{Name: "store", OK: false, Detail: "store unreachable"}}
	}
	return h.inner.Health(ctx)
}

func TestHomeSaysWhenACatalogFailed(t *testing.T) {
	cat := &fakeCatalog{pkgs: []web.Package{pkg("acme/a", day)}}
	sec := catalogSection("composer", cat)
	sec.Title = "Composer"
	w := catalogWeb(t, web.Options{}, sec)
	c := readerOf("*")
	if body := serve(t, w, "/", &c).Body.String(); strings.Contains(body, "refreshed") {
		t.Error("a notice about refreshing is shown although the catalog works")
	}
	cat.err = errors.New("open /var/secret: store down")
	w.Refresh(t.Context())
	for _, p := range []string{"/", "/packages/composer"} {
		body := serve(t, w, p, &c).Body.String()
		if !strings.Contains(body, "acme/a") {
			t.Errorf("%s: the last known packages are gone", p)
		}
		if !strings.Contains(body, "refreshed") || !strings.Contains(body, `href="/status"`) {
			t.Errorf("%s: no notice that the list may be out of date", p)
		}
		if strings.Contains(body, "secret") || strings.Contains(body, "store down") {
			t.Errorf("%s: the error text is shown", p)
		}
	}
}

func TestHomeSaysWhenACatalogIsStillLoading(t *testing.T) {
	cat := &fakeCatalog{err: fmt.Errorf("%w: the first pass hasn't finished", web.ErrNotReady)}
	sec := catalogSection("composer", cat)
	sec.Title = "Composer"
	w := catalogWeb(t, web.Options{}, sec)
	c := readerOf("*")
	for _, p := range []string{"/", "/packages/composer"} {
		body := serve(t, w, p, &c).Body.String()
		if !strings.Contains(body, "still loading") {
			t.Errorf("%s: the page does not say that the list is still loading", p)
		}
		if strings.Contains(body, "No Composer packages you can read") {
			t.Errorf("%s: the page claims there is nothing to read while the list is loading", p)
		}
	}
	// A package page asks the catalog, which isn't ready either.
	rec := serve(t, w, "/packages/composer/acme/a", &c)
	if rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("package page while loading: code %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestPackageShowsDistTags(t *testing.T) {
	p := web.Package{Name: "acme/ui", Latest: "1.1.0", Tags: map[string]string{"latest": "1.1.0", "next": "2.0.0-rc.1", "<b>": "1.0.0"},
		Versions: []web.VersionRef{{Version: "2.0.0-rc.1", Pre: true}, {Version: "1.1.0"}, {Version: "1.0.0"}}}
	w := schemaWeb(t, &fakeCatalog{pkgs: []web.Package{p}})
	body := serve(t, w, "/packages/composer/acme/ui", acme).Body.String()
	_, tags, ok := strings.Cut(body, `<h2 id="r-tags">Tags</h2>`)
	if !ok {
		t.Fatalf("no tags in the details:\n%s", body)
	}
	tags, _, _ = strings.Cut(tags, "</section>")
	for _, want := range []string{"<dt>latest</dt>", `href="/packages/composer/acme/ui?version=1.1.0">1.1.0</a>`, "<dt>next</dt>", "2.0.0-rc.1", "&lt;b&gt;"} {
		if !strings.Contains(tags, want) {
			t.Errorf("tags lack %q:\n%s", want, tags)
		}
	}
	if strings.Index(tags, "latest") > strings.Index(tags, "next") {
		t.Error("latest is not listed first")
	}
	plain := serve(t, schemaWeb(t, schemaCatalog()), "/packages/composer/acme/schema", acme).Body.String()
	if strings.Contains(plain, `id="r-tags"`) {
		t.Error("a package without dist-tags shows an empty tags block")
	}
}
