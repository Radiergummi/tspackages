package web_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/ecosystem"
	"github.com/radiergummi/tspackages/internal/ecosystem/composer"
	"github.com/radiergummi/tspackages/internal/ecosystem/pypi"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/metrics"
	"github.com/radiergummi/tspackages/internal/pins"
	"github.com/radiergummi/tspackages/internal/web"
)

type fakeEco struct{}

func (fakeEco) Name() string         { return "composer" }
func (fakeEco) Mount(*http.ServeMux) {}

var _ ecosystem.Ecosystem = fakeEco{}

type fakeSource []metrics.Health

func (f fakeSource) Health(context.Context) []metrics.Health { return f }

func serve(t *testing.T, w *web.Web, path string, c *identity.Caller) *httptest.ResponseRecorder {
	t.Helper()
	return serveHost(t, w, "pkgs.tail.ts.net", c, path)
}

func serveHost(t *testing.T, w *web.Web, host string, c *identity.Caller, path ...string) *httptest.ResponseRecorder {
	t.Helper()
	p := "/status"
	if len(path) > 0 {
		p = path[0]
	}
	mux := http.NewServeMux()
	w.Mount(mux)
	r := httptest.NewRequest("GET", p, nil)
	r.Host = host
	if c != nil {
		r = r.WithContext(identity.WithCaller(r.Context(), *c))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	return rec
}

func reader() *identity.Caller {
	return &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"*"}}}}
}

// movedPkg maps remotes containing "other" to b/x, all others to a/x.
func movedPkg(m pins.MovedTag) string {
	if strings.Contains(m.Remote, "other") {
		return "b/x"
	}
	return "a/x"
}

func newWeb(ready func(context.Context) error) *web.Web {
	return web.New(web.Options{
		Hostname:   "fallback",
		Capability: "example.com/cap/tspackages",
		Ecosystems: []ecosystem.Ecosystem{fakeEco{}},
		Sources:    []web.StatusSource{fakeSource{{Name: "main", Ecosystem: "composer", OK: true, Detail: "fine"}, {Name: "<b>bad</b>", Ecosystem: "composer", OK: false, Detail: "never indexed"}}},
		Moved: func() []pins.MovedTag {
			return []pins.MovedTag{{Ecosystem: "composer", Source: "git", Remote: "https://x/y.git", Tag: "v1.0.0<script>", Pinned: "aaa", Seen: "bbb"}}
		},
		Sections: []web.Section{composer.StatusSection(func() []composer.Conflict {
			return []composer.Conflict{{Package: "a/b", Remotes: []string{"r1", "r2"}}}
		}, nil, movedPkg)},
		Ready: ready,
	})
}

func TestStatusShowsMovedTag(t *testing.T) {
	rec := serve(t, newWeb(nil), "/status", reader())
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"v1.0.0&lt;script&gt;", "never indexed", "&lt;b&gt;bad&lt;/b&gt;", "a/b", "r2",
		`{"repositories":[{"type":"composer","url":"https://pkgs.tail.ts.net/composer"},{"packagist.org":false}]}`,
		"curl -fT pkg.zip https://pkgs.tail.ts.net/composer/upload/",
	} {
		if !strings.Contains(strings.ReplaceAll(body, "&#34;", `"`), want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, "<b>bad") {
		t.Error("unescaped attacker-influenced text")
	}
}

func TestStatusForbiddenWithoutRules(t *testing.T) {
	if rec := serve(t, newWeb(nil), "/status", &identity.Caller{Login: "a@b"}); rec.Code != 403 {
		t.Fatalf("no rules: %d", rec.Code)
	}
	if rec := serve(t, newWeb(nil), "/status", nil); rec.Code != 403 {
		t.Fatalf("no caller: %d", rec.Code)
	}
	empty := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{}, {Read: []string{}}}}
	for _, p := range []string{"/", "/status", "/readyz", "/metrics"} {
		if rec := serve(t, newWeb(nil), p, empty); rec.Code != 403 {
			t.Fatalf("%s with empty rules: %d", p, rec.Code)
		}
	}
}

func TestProbeAccess(t *testing.T) {
	bare := &identity.Caller{Login: "a@b"}
	// /healthz needs only an identity.
	if rec := serve(t, newWeb(nil), "/healthz", bare); rec.Code != 200 || rec.Body.String() != "ok" {
		t.Errorf("/healthz with bare caller: %d %q", rec.Code, rec.Body.String())
	}
	// /readyz and /metrics need at least one rule, like /.
	for _, p := range []string{"/readyz", "/metrics"} {
		if rec := serve(t, newWeb(nil), p, bare); rec.Code != 403 {
			t.Errorf("%s with bare caller: %d", p, rec.Code)
		}
		if rec := serve(t, newWeb(nil), p, reader()); rec.Code != 200 {
			t.Errorf("%s with reader: %d", p, rec.Code)
		}
	}
	for _, p := range []string{"/healthz", "/readyz", "/metrics"} {
		if rec := serve(t, newWeb(nil), p, nil); rec.Code != 403 {
			t.Errorf("%s without caller: %d", p, rec.Code)
		}
	}
}

func TestStatusFiltersScopedHealthRows(t *testing.T) {
	w := web.New(web.Options{Hostname: "h", Ecosystems: []ecosystem.Ecosystem{fakeEco{}}, Sources: []web.StatusSource{fakeSource{
		{Name: "store", Ecosystem: "composer", OK: true, Detail: "fine"},
		{Name: "git https://h/a.git", Ecosystem: "composer", Scoped: true, Packages: []string{"a/x"}, OK: true, Detail: "x"},
		{Name: "git https://h/b.git", Ecosystem: "composer", Scoped: true, Packages: []string{"b/x"}, OK: true, Detail: "x"},
		{Name: "git https://h/unknown.git", Ecosystem: "composer", Scoped: true, OK: false, Detail: "never indexed"},
	}}, Sections: []web.Section{composer.StatusSection(nil, nil, nil)}})
	c := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"composer:a/*"}}}}
	body := serve(t, w, "/status", c).Body.String()
	for _, want := range []string{"store", "h/a.git"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	for _, bad := range []string{"h/b.git", "unknown.git"} {
		if strings.Contains(body, bad) {
			t.Errorf("body leaks %q", bad)
		}
	}
}

func TestReadyz(t *testing.T) {
	w := newWeb(func(context.Context) error { return errors.New("store down") })
	rec := serve(t, w, "/readyz", reader())
	if rec.Code != 503 || rec.Body.String() != "not ready: unavailable" {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestReadyzDoesNotLeakErrorText(t *testing.T) {
	w := newWeb(func(context.Context) error { return errors.New("open /var/secret/path: denied") })
	rec := serve(t, w, "/readyz", reader())
	if rec.Code != 503 || strings.Contains(rec.Body.String(), "/var/secret") {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestReadyzTimesOut(t *testing.T) {
	w := newWeb(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	w.SetReadyTimeout(20 * time.Millisecond)
	rec := serve(t, w, "/readyz", reader())
	if rec.Code != 503 || rec.Body.String() != "not ready: timeout" {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestReadyzClientCancelled(t *testing.T) {
	w := newWeb(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	mux := http.NewServeMux()
	w.Mount(mux)
	ctx, cancel := context.WithCancel(identity.WithCaller(context.Background(), *reader()))
	r := httptest.NewRequest("GET", "/readyz", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	time.AfterFunc(20*time.Millisecond, cancel)
	mux.ServeHTTP(rec, r)
	if rec.Code != 503 || rec.Body.String() != "not ready: cancelled" {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestStatusFiltersByReadRules(t *testing.T) {
	newW := func(movedPkg func(pins.MovedTag) string) *web.Web {
		return web.New(web.Options{Hostname: "h", Ecosystems: []ecosystem.Ecosystem{fakeEco{}},
			Moved: func() []pins.MovedTag {
				return []pins.MovedTag{
					{Ecosystem: "composer", Source: "git", Remote: "https://tok@h/a.git", Tag: "v-a", Pinned: "1", Seen: "2"},
					{Ecosystem: "composer", Source: "git", Remote: "https://h/other.git", Tag: "v-b", Pinned: "1", Seen: "2"},
				}
			},
			Sections: []web.Section{composer.StatusSection(func() []composer.Conflict {
				return []composer.Conflict{{Package: "a/x", Remotes: []string{"https://tok@h/1.git", "r2"}}, {Package: "b/x", Remotes: []string{"r3", "r4"}}}
			}, nil, movedPkg)},
		})
	}
	w := newW(movedPkg)
	c := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"composer:a/*"}}}}
	body := serve(t, w, "/status", c).Body.String()
	for _, want := range []string{"v-a", "a/x"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	for _, bad := range []string{"v-b", "b/x", "r3", "tok@"} {
		if strings.Contains(body, bad) {
			t.Errorf("body leaks %q", bad)
		}
	}
	// No movedPackage mapping: moved tags are hidden (fail closed).
	if body := serve(t, newW(nil), "/status", c).Body.String(); strings.Contains(body, "v-a") {
		t.Error("moved tag shown without package mapping")
	}
}

func TestMetricsExposed(t *testing.T) {
	metrics.ObserveRequest("composer", "main", 200)
	metrics.ObserveCacheHit("composer", "main")
	metrics.ObserveUpstream("main", time.Second)
	metrics.SetGitLastSync("composer", "git", time.Unix(1700000000, 0))
	w := newWeb(nil)
	metrics.SetRejected(func() uint64 { return 7 })
	rec := serve(t, w, "/metrics", reader())
	body := rec.Body.String()
	for _, want := range []string{
		`tspackages_requests_total{code="200",ecosystem="composer",source="main"}`,
		"tspackages_cache_hits_total",
		"tspackages_upstream_request_duration_seconds_bucket",
		`tspackages_git_last_sync_timestamp_seconds{ecosystem="composer",source="git"} 1.7e+09`,
		"tspackages_rate_limited_total 7",
		"go_goroutines",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
}

func TestStatusShowsChangedDistsByReadRules(t *testing.T) {
	w := web.New(web.Options{Hostname: "h", Ecosystems: []ecosystem.Ecosystem{fakeEco{}},
		Sections: []web.Section{composer.StatusSection(nil, func() []composer.ChangedDist {
			return []composer.ChangedDist{
				{Source: "packagist", Package: "a/x", Version: "1.0.0<i>", Reference: "ref-a", Pinned: "p-a", Seen: "s-a"},
				{Source: "packagist", Package: "b/x", Version: "2.0.0", Reference: "ref-b", Pinned: "p-b", Seen: "s-b"},
			}
		}, nil)},
	})
	c := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"composer:a/*"}}}}
	body := serve(t, w, "/status", c).Body.String()
	for _, want := range []string{"Changed archives", "packagist", "a/x", "1.0.0&lt;i&gt;", "ref-a", "p-a", "s-a"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if strings.Contains(body, "b/x") || strings.Contains(body, "ref-b") {
		t.Error("dist the caller may not read is shown")
	}
}

type pypiEco struct{}

func (pypiEco) Name() string             { return "pypi" }
func (pypiEco) Mount(mux *http.ServeMux) {}

func TestStatusShowsPyPIByReadRules(t *testing.T) {
	w := web.New(web.Options{Hostname: "h", Ecosystems: []ecosystem.Ecosystem{pypiEco{}},
		Sections: []web.Section{pypi.StatusSection(func() []pypi.Conflict {
			return []pypi.Conflict{
				{Package: "acme-core", Version: "1.0.0", Kind: pypi.ConflictNoBump, Tags: []string{"api@<2>"}},
				{Package: "other-x", Version: "1.0", Kind: pypi.ConflictDivergent, Tags: []string{"secret-tag"}},
			}
		}, func() []pypi.Skipped {
			return []pypi.Skipped{
				{Remote: "https://h/mono.git", Tag: "v1", Dir: "packages/dyn", Package: "acme-dyn", Reason: "version is dynamic"},
				{Remote: "https://h/x.git", Tag: "v1", Dir: "", Package: "", Reason: "name missing or invalid"},
			}
		})},
	})
	c := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"pypi:acme-*"}}}}
	body := serve(t, w, "/status", c).Body.String()
	for _, want := range []string{"PyPI", "index-url = https://pkgs.tail.ts.net/pypi/simple/", "acme-core", "changed without a version bump", "api@&lt;2&gt;", "acme-dyn", "version is dynamic"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	for _, hidden := range []string{"other-x", "secret-tag", "name missing or invalid"} {
		if strings.Contains(body, hidden) {
			t.Errorf("body shows %q to a caller who may not read it", hidden)
		}
	}
}
