package web_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/metrics"
	"github.com/radiergummi/tspackages/internal/web"
)

func pkg(name string, updated time.Time) web.Package {
	return web.Package{Name: name, Latest: "1.0.0", Updated: updated, Source: "s", SourceType: "git"}
}

func readerOf(patterns ...string) identity.Caller {
	return identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: patterns}}}
}

func names(pkgs []web.Summary) []string {
	out := make([]string, len(pkgs))
	for i, p := range pkgs {
		out[i] = p.Name
	}
	return out
}

var day = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func TestSnapshotFiltersByReadRules(t *testing.T) {
	cat := &fakeCatalog{pkgs: []web.Package{pkg("acme/a", day), pkg("other/b", day)}}
	w := catalogWeb(t, web.Options{}, catalogSection("composer", cat))
	if got := names(w.Readable(readerOf("composer:acme/*"), "composer")); !slices.Equal(got, []string{"acme/a"}) {
		t.Errorf("readable = %v", got)
	}
	if got := w.Readable(readerOf("npm:acme/*"), "composer"); len(got) != 0 {
		t.Errorf("a rule for another ecosystem reads %v", names(got))
	}
	if got := w.Readable(readerOf("*"), "nope"); len(got) != 0 {
		t.Errorf("unknown ecosystem lists %v", names(got))
	}
}

func TestSnapshotUsesSectionKey(t *testing.T) {
	sec := catalogSection("maven", &fakeCatalog{pkgs: []web.Package{pkg("Com.Acme:Lib", day)}})
	sec.Key = strings.ToLower
	w := catalogWeb(t, web.Options{}, sec)
	if got := names(w.Readable(readerOf("maven:com.acme:*"), "maven")); !slices.Equal(got, []string{"Com.Acme:Lib"}) {
		t.Errorf("readable = %v; the rule should match the lowercased key and the name keep its case", got)
	}
	// Without a Key the default lowercases too.
	sec.Key = nil
	w = catalogWeb(t, web.Options{}, sec)
	if got := w.Readable(readerOf("maven:com.acme:*"), "maven"); len(got) != 1 {
		t.Errorf("default key: readable = %v", names(got))
	}
}

func TestSnapshotOrdersNewestFirst(t *testing.T) {
	cat := &fakeCatalog{pkgs: []web.Package{pkg("b/old", day), pkg("z/none", time.Time{}), pkg("a/new", day.Add(time.Hour)), pkg("a/old", day)}}
	w := catalogWeb(t, web.Options{}, catalogSection("composer", cat))
	if got, want := names(w.Readable(readerOf("*"), "composer")), []string{"a/new", "a/old", "b/old", "z/none"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestSnapshotKeepsLastOnError(t *testing.T) {
	cat := &fakeCatalog{pkgs: []web.Package{pkg("acme/a", day)}}
	w := catalogWeb(t, web.Options{}, catalogSection("composer", cat))
	cat.err = errors.New("store down")
	w.Refresh(t.Context())
	if got := names(w.Readable(readerOf("*"), "composer")); !slices.Equal(got, []string{"acme/a"}) {
		t.Errorf("after a failed refresh: %v", got)
	}
}

func TestSnapshotNotLoadedUntilFirstRefresh(t *testing.T) {
	cat := &fakeCatalog{err: errors.New("store down")}
	sec := catalogSection("composer", cat)
	w := web.New(web.Options{Hostname: "h", Sections: []web.Section{sec}})
	if w.Loaded() {
		t.Error("loaded before the first refresh")
	}
	w.Refresh(t.Context())
	if !w.Loaded() {
		t.Error("not loaded after a refresh, although the pass ran (a failing catalog must not block the pages)")
	}
}

type countingSource struct {
	rows  []metrics.Health
	calls atomic.Int64
}

func (c *countingSource) Health(context.Context) []metrics.Health {
	c.calls.Add(1)
	return c.rows
}

func TestFailingOnlyForVisibleRows(t *testing.T) {
	src := &countingSource{rows: []metrics.Health{
		{Name: "store", Ecosystem: "composer", OK: true},
		{Name: "git other", Ecosystem: "composer", Scoped: true, Packages: []string{"other/b"}, OK: false},
	}}
	w := catalogWeb(t, web.Options{Sources: []web.StatusSource{src}}, catalogSection("composer", &fakeCatalog{}))
	if w.Failing(readerOf("composer:acme/*")) {
		t.Error("a failing row of a package the caller may not read marks the status")
	}
	if !w.Failing(readerOf("*")) {
		t.Error("a failing row the caller may read does not mark the status")
	}
	src.rows[1].OK = true
	src.rows[0].OK = false // not scoped: everyone sees it
	w.Refresh(t.Context())
	if !w.Failing(readerOf("composer:acme/*")) {
		t.Error("a failing unscoped row does not mark the status")
	}
}

func TestPagesNeverCallHealth(t *testing.T) {
	src := &countingSource{rows: []metrics.Health{{Name: "store", Ecosystem: "composer", OK: false}}}
	w := catalogWeb(t, web.Options{Sources: []web.StatusSource{src}}, catalogSection("composer", &fakeCatalog{}))
	after := src.calls.Load()
	if after == 0 {
		t.Fatal("the refresh did not collect health")
	}
	c := readerOf("*")
	for _, p := range []string{"/", "/packages/composer", "/search?q=x", "/setup", "/setup/composer", "/access"} {
		rec := serve(t, w, p, &c)
		if rec.Code != 200 {
			t.Fatalf("%s: code %d", p, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "has problems") {
			t.Errorf("%s: the failing source does not mark Status in the navigation", p)
		}
	}
	if got := src.calls.Load(); got != after {
		t.Errorf("pages called Health %d times", got-after)
	}
}

func TestStatusNavNotMarkedWhenHealthy(t *testing.T) {
	src := &countingSource{rows: []metrics.Health{{Name: "store", Ecosystem: "composer", OK: true}}}
	w := catalogWeb(t, web.Options{Sources: []web.StatusSource{src}}, catalogSection("composer", &fakeCatalog{}))
	c := readerOf("*")
	if body := serve(t, w, "/setup", &c).Body.String(); strings.Contains(body, "has problems") {
		t.Error("Status is marked although every source is fine")
	}
}

func TestRunRefreshesUntilCancelled(t *testing.T) {
	cat := &fakeCatalog{}
	w := web.New(web.Options{Hostname: "h", RefreshInterval: 5 * time.Millisecond,
		Ecosystems: ecosystems("composer"), Sections: []web.Section{catalogSection("composer", cat)}})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for cat.calls.list.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d refreshes", cat.calls.list.Load())
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestSnapshotHandles5000Packages(t *testing.T) {
	cat := &fakeCatalog{}
	for i := range 5000 {
		cat.pkgs = append(cat.pkgs, pkg(fmt.Sprintf("acme/p%04d", i), day.Add(time.Duration(i)*time.Minute)))
	}
	start := time.Now()
	w := catalogWeb(t, web.Options{}, catalogSection("composer", cat))
	got := w.Readable(readerOf("composer:acme/p49*"), "composer")
	if len(got) != 100 || got[0].Name != "acme/p4999" {
		t.Fatalf("%d readable, first %v", len(got), got[:1])
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("refresh and one listing took %v", d)
	}
}
