package web_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/web"
)

// Sources are cards: an icon says whether the source is fine, with the same
// in words for people who don't see the icon.
func TestStatusSourcesAreCards(t *testing.T) {
	body := serve(t, newWeb(nil), "/status", reader()).Body.String()
	_, rest, ok := strings.Cut(body, `<ul class="cards" aria-labelledby="t-sources">`)
	if !ok {
		t.Fatalf("sources are not a card list:\n%s", body)
	}
	list, _, _ := strings.Cut(rest, "</ul>")
	cards := strings.Split(list, "<li ")[1:]
	if len(cards) != 2 {
		t.Fatalf("%d cards, want 2", len(cards))
	}
	fine, failing := cards[0], cards[1]
	for _, want := range []string{`class="card"`, "main", "fine", `<span class="skip">Working: </span>`, "<svg"} {
		if !strings.Contains(fine, want) {
			t.Errorf("working source's card lacks %q:\n%s", want, fine)
		}
	}
	for _, want := range []string{`class="card failing"`, "&lt;b&gt;bad&lt;/b&gt;", "never indexed", `<span class="skip">Failing: </span>`, "<svg"} {
		if !strings.Contains(failing, want) {
			t.Errorf("failing source's card lacks %q:\n%s", want, failing)
		}
	}
	if strings.Contains(fine, "failing") {
		t.Error("a working source is marked as failing")
	}
	if strings.Contains(body, "Ecosystems:") {
		t.Error("the status page still opens with the bare list of ecosystem names")
	}
}

func TestStatusTablesAreNamedAndHaveColumnHeaders(t *testing.T) {
	body := serve(t, newWeb(nil), "/status", reader()).Body.String()
	tables := regexp.MustCompile(`<table[^>]*>`).FindAllString(body, -1)
	if len(tables) < 2 {
		t.Fatalf("%d tables, want the moved tags and conflicts tables", len(tables))
	}
	for _, tag := range tables {
		m := regexp.MustCompile(`aria-labelledby="([^"]+)"`).FindStringSubmatch(tag)
		if m == nil {
			t.Errorf("%s has no accessible name", tag)
			continue
		}
		if !strings.Contains(body, ` id="`+m[1]+`"`) {
			t.Errorf("%s is named by a missing element", tag)
		}
	}
	if strings.Contains(body, "<th>") || !strings.Contains(body, `<th scope="col">`) {
		t.Error("column headers lack scope")
	}
	if n, ids := strings.Count(body, ` id="t-`), map[string]bool{}; n > 0 {
		for _, m := range regexp.MustCompile(` id="(t-[^"]+)"`).FindAllStringSubmatch(body, -1) {
			if ids[m[1]] {
				t.Errorf("duplicate id %q", m[1])
			}
			ids[m[1]] = true
		}
	}
}

func homeWeb(t *testing.T, o web.Options) *web.Web {
	t.Helper()
	composer := catalogSection("composer", &fakeCatalog{pkgs: []web.Package{
		{Name: "acme/a", Description: "First", Latest: "1.2.0", Updated: time.Now().Add(-3 * 24 * time.Hour)},
		{Name: "acme/b", Description: "Second schema", Latest: "0.1.0", Updated: time.Now().Add(-time.Hour)},
		{Name: "other/c", Description: "Hidden schema", Latest: "9.9.9", Updated: time.Now()},
	}})
	composer.Title, composer.Client = "Composer", "Composer"
	npm := catalogSection("npm", &fakeCatalog{pkgs: []web.Package{
		{Name: "@other/ui", Description: "npm schema thing", Latest: "5.0.0"},
	}})
	npm.Title, npm.Client = "npm", "npm and pnpm"
	return catalogWeb(t, o, composer, npm)
}

var acme = &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"composer:acme/*"}}}}

func TestHomeShowsReadablePackagesAndCount(t *testing.T) {
	rec := serve(t, homeWeb(t, web.Options{}), "/", acme)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<h1>Packages</h1>", "2 private packages you can read", `<form class="search" role="search" action="/search"`,
		`<a class="name" href="/packages/composer/acme/a">acme/a</a>`, "First", "1.2.0", "3 days ago",
		`<a class="name" href="/packages/composer/acme/b">acme/b</a>`, "1 hour ago", `<div id="results">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	for _, bad := range []string{"other/c", "Hidden", "9.9.9", "@other/ui"} {
		if strings.Contains(body, bad) {
			t.Errorf("body shows %q to a caller who may not read it", bad)
		}
	}
	if strings.Index(body, "acme/b") > strings.Index(body, "acme/a") {
		t.Error("the newer package is not listed first")
	}
	if !regexp.MustCompile(`<time class="when" datetime="20\d\d-\d\d-\d\dT[^"]+Z">3 days ago</time>`).MatchString(body) {
		t.Error("the date is not a <time> element with a machine-readable value")
	}
}

func TestHomeCountSingularAndZero(t *testing.T) {
	one := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"composer:acme/a"}}}}
	if body := serve(t, homeWeb(t, web.Options{}), "/", one).Body.String(); !strings.Contains(body, "1 private package you can read") {
		t.Error("singular count is wrong")
	}
	none := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"composer:nobody/*"}}}}
	if body := serve(t, homeWeb(t, web.Options{}), "/", none).Body.String(); !strings.Contains(body, "No private packages you can read") {
		t.Error("the page does not say that nothing is readable")
	}
}

func TestHomeLimitsPerEcosystemAndLinksToAll(t *testing.T) {
	cat := &fakeCatalog{}
	for i := range 7 {
		cat.pkgs = append(cat.pkgs, pkg(fmt.Sprintf("acme/p%d", i), day.Add(time.Duration(i)*time.Hour)))
	}
	sec := catalogSection("composer", cat)
	sec.Title = "Composer"
	body := serve(t, catalogWeb(t, web.Options{}, sec), "/", reader()).Body.String()
	if n := strings.Count(body, `<a class="name"`); n != 5 {
		t.Errorf("%d rows, want 5", n)
	}
	if !strings.Contains(body, `<a class="more" href="/packages/composer">All 7 Composer packages</a>`) {
		t.Errorf("no link to the full list:\n%s", body)
	}
	if !strings.Contains(body, "acme/p6") || strings.Contains(body, "acme/p1<") {
		t.Error("the five shown are not the newest five")
	}
}

func TestHomeEmptyEcosystemShowsSetupLink(t *testing.T) {
	body := serve(t, homeWeb(t, web.Options{}), "/", acme).Body.String()
	_, npm, ok := strings.Cut(body, `<h2 id="eco-npm">npm</h2>`)
	if !ok {
		t.Fatalf("no npm section:\n%s", body)
	}
	if strings.Contains(npm, `<ul class="pkgs">`) {
		t.Error("an ecosystem with nothing readable renders a list")
	}
	for _, want := range []string{`href="/setup/npm"`, "Set up npm and pnpm", "No npm packages you can read"} {
		if !strings.Contains(npm, want) {
			t.Errorf("npm section lacks %q", want)
		}
	}
}

func TestHomeNoticeOnlyWhenFailing(t *testing.T) {
	if body := serve(t, homeWeb(t, web.Options{}), "/", acme).Body.String(); strings.Contains(body, `class="notice"`) {
		t.Error("a notice is shown although nothing is wrong")
	}
	failing := web.Options{Sources: []web.StatusSource{fakeSource{{Name: "store", Ecosystem: "composer", OK: false, Detail: "store unreachable"}}}}
	body := serve(t, homeWeb(t, failing), "/", acme).Body.String()
	_, notice, ok := strings.Cut(body, `<p class="notice">`)
	if !ok {
		t.Fatal("no notice although a source is failing")
	}
	notice, _, _ = strings.Cut(notice, "</p>")
	if !strings.Contains(notice, `href="/status"`) {
		t.Errorf("the notice does not link to the status page: %s", notice)
	}
}

func TestHomeBeforeFirstSnapshot(t *testing.T) {
	w := web.New(web.Options{Hostname: "h", Ecosystems: ecosystems("composer"), Sections: []web.Section{catalogSection("composer", &fakeCatalog{})}})
	for _, p := range []string{"/", "/packages/composer", "/search?q=x"} {
		rec := serve(t, w, p, reader())
		if rec.Code != 503 || rec.Header().Get("Retry-After") != "5" || !strings.Contains(rec.Body.String(), "The catalog is still loading.") {
			t.Errorf("%s: code %d, Retry-After %q", p, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
}

func TestHomeSparseSummary(t *testing.T) {
	sec := catalogSection("composer", &fakeCatalog{pkgs: []web.Package{{Name: "x/y"}}})
	body := serve(t, catalogWeb(t, web.Options{}, sec), "/", reader()).Body.String()
	for _, bad := range []string{"0001", " ago", `<p class="desc"></p>`, `<span class="ver"></span>`, "<time"} {
		if strings.Contains(body, bad) {
			t.Errorf("a summary without details renders %q", bad)
		}
	}
	if !strings.Contains(body, ">x/y</a>") {
		t.Error("the package is missing")
	}
}

func TestHomeEscapesPackageFields(t *testing.T) {
	sec := catalogSection("composer", &fakeCatalog{pkgs: []web.Package{{
		Name: `x/<i>y`, Description: `<img src=x onerror=alert(1)>`, Latest: `<b>1</b>`, Keywords: []string{"<b>"}, Withheld: "<u>why</u>",
	}}})
	for _, p := range []string{"/", "/packages/composer", "/search?q=x", "/search?q=x&fragment=1"} {
		body := serve(t, catalogWeb(t, web.Options{}, sec), p, reader()).Body.String()
		for _, bad := range []string{"<img", "<b>", "<i>", "<u>"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: %q is not escaped", p, bad)
			}
		}
	}
}

func TestHomeWithheldPackageIsMarked(t *testing.T) {
	sec := catalogSection("composer", &fakeCatalog{pkgs: []web.Package{{Name: "a/b", Withheld: "declared by several remotes"}}})
	if body := serve(t, catalogWeb(t, web.Options{}, sec), "/", reader()).Body.String(); !strings.Contains(body, "not served") {
		t.Error("a withheld package is listed like a served one")
	}
}

func manyPackages(n int) *fakeCatalog {
	cat := &fakeCatalog{}
	for i := range n {
		cat.pkgs = append(cat.pkgs, pkg(fmt.Sprintf("acme/p%03d", i), day.Add(time.Duration(i)*time.Hour)))
	}
	return cat
}

func TestListPaginates(t *testing.T) {
	sec := catalogSection("composer", manyPackages(120))
	sec.Title = "Composer"
	w := catalogWeb(t, web.Options{}, sec)
	rows := func(body string) int { return strings.Count(body, `<a class="name"`) }
	one := serve(t, w, "/packages/composer", reader())
	if one.Code != 200 {
		t.Fatalf("code %d", one.Code)
	}
	body := one.Body.String()
	if rows(body) != 50 || !strings.Contains(body, `rel="next" href="/packages/composer?page=2"`) || strings.Contains(body, `rel="prev"`) {
		t.Errorf("page 1: %d rows", rows(body))
	}
	for _, want := range []string{"<h1>Composer packages</h1>", "120 packages", "acme/p119", `<a href="/" aria-current="page">Packages</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("page 1 lacks %q", want)
		}
	}
	if strings.Contains(body, `class="crumbs"`) {
		t.Error("a list one level below the start page has a breadcrumb")
	}
	three := serve(t, w, "/packages/composer?page=3", reader()).Body.String()
	if rows(three) != 20 || strings.Contains(three, `rel="next"`) || !strings.Contains(three, `rel="prev" href="/packages/composer?page=2"`) {
		t.Errorf("page 3: %d rows", rows(three))
	}
	if two := serve(t, w, "/packages/composer?page=2", reader()).Body.String(); !strings.Contains(two, `rel="prev" href="/packages/composer"`) {
		t.Error("page 2 does not link back to the first page by its plain address")
	}
	for _, p := range []string{"/packages/composer?page=4", "/packages/composer?page=0", "/packages/composer?page=x", "/packages/composer?page=-1", "/packages/nope"} {
		if rec := serve(t, w, p, reader()); rec.Code != 404 {
			t.Errorf("%s: code %d, want 404", p, rec.Code)
		}
	}
}

func TestListOfEmptyEcosystem(t *testing.T) {
	rec := serve(t, homeWeb(t, web.Options{}), "/packages/npm", acme)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "@other/ui") || !strings.Contains(rec.Body.String(), "No npm packages you can read") {
		t.Errorf("code %d:\n%s", rec.Code, rec.Body.String())
	}
}

func TestSearchPageFiltersBeforeCounting(t *testing.T) {
	rec := serve(t, homeWeb(t, web.Options{}), "/search?q=schema", acme)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<p id="count">1 result</p>`) || !strings.Contains(body, "acme/b") {
		t.Errorf("the readable match is not the one result:\n%s", body)
	}
	for _, bad := range []string{"other/c", "@other/ui", "Hidden"} {
		if strings.Contains(body, bad) {
			t.Errorf("search shows %q to a caller who may not read it", bad)
		}
	}
	if !strings.Contains(body, `value="schema"`) {
		t.Error("the form does not keep the query")
	}
	if none := serve(t, homeWeb(t, web.Options{}), "/search?q=zzz", acme).Body.String(); !strings.Contains(none, `<p id="count">No results</p>`) {
		t.Error("an empty result does not say so")
	}
}

func TestSearchAcrossEcosystemsNamesEach(t *testing.T) {
	body := serve(t, homeWeb(t, web.Options{}), "/search?q=schema", reader()).Body.String()
	if !strings.Contains(body, `<p id="count">3 results</p>`) {
		t.Fatalf("count:\n%s", body)
	}
	if strings.Count(body, `<span class="in">`) != 3 {
		t.Error("results from several ecosystems do not each name theirs")
	}
}

func TestSearchEcoFilterAndUnknownEco(t *testing.T) {
	w := homeWeb(t, web.Options{})
	body := serve(t, w, "/search?q=schema&eco=npm", reader()).Body.String()
	if !strings.Contains(body, "@other/ui") || strings.Contains(body, "acme/b") || !strings.Contains(body, `<p id="count">1 result</p>`) {
		t.Errorf("eco=npm:\n%s", body)
	}
	if rec := serve(t, w, "/search?q=schema&eco=nope", reader()); rec.Code != 404 {
		t.Errorf("unknown ecosystem: code %d", rec.Code)
	}
}

func TestSearchQueryTooLong(t *testing.T) {
	w := homeWeb(t, web.Options{})
	if rec := serve(t, w, "/search?q="+strings.Repeat("a", 101), reader()); rec.Code != 400 || !strings.Contains(rec.Body.String(), "<h1") {
		t.Errorf("101 bytes: code %d", rec.Code)
	}
	if rec := serve(t, w, "/search?q="+strings.Repeat("a", 100), reader()); rec.Code != 200 {
		t.Errorf("100 bytes: code %d", rec.Code)
	}
}

func TestSearchFragment(t *testing.T) {
	rec := serve(t, homeWeb(t, web.Options{}), "/search?q=schema&fragment=1", acme)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(body, `<p id="count">1 result</p>`) || strings.Contains(body, "<html") || strings.Contains(body, "<nav") {
		t.Errorf("code %d:\n%s", rec.Code, body)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != web.CSP {
		t.Errorf("fragment CSP %q", got)
	}
	// The fragment replaces the whole result region, so it carries the
	// per-ecosystem links with this query's counts.
	if !strings.Contains(body, `<ul class="filter"`) || !strings.Contains(body, `href="/search?q=schema&amp;eco=composer"`) {
		t.Error("the fragment lacks the links that limit the search to one ecosystem")
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("fragment Cache-Control %q", got)
	}
}

func TestSearchEmptyQueryGoesHome(t *testing.T) {
	for _, p := range []string{"/search", "/search?q=", "/search?q=+++"} {
		rec := serve(t, homeWeb(t, web.Options{}), p, acme)
		if rec.Code != 303 || rec.Header().Get("Location") != "/" {
			t.Errorf("%s: code %d, Location %q", p, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestSearchPaginates(t *testing.T) {
	sec := catalogSection("composer", manyPackages(120))
	w := catalogWeb(t, web.Options{}, sec)
	body := serve(t, w, "/search?q=acme", reader()).Body.String()
	if strings.Count(body, `<a class="name"`) != 50 || !strings.Contains(body, `rel="next" href="/search?q=acme&amp;page=2"`) {
		t.Errorf("page 1 of search:\n%.600s", body)
	}
	if rec := serve(t, w, "/search?q=acme&page=4", reader()); rec.Code != 404 {
		t.Errorf("page past the end: code %d", rec.Code)
	}
}
