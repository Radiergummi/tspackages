package web_test

import (
	"errors"
	"fmt"
	"html"
	"html/template"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/records"
	"github.com/radiergummi/tspackages/internal/web"
)

func composerUse(name, version string) []web.Code {
	return []web.Code{
		{Label: "Command", Lang: "bash", Text: "composer require " + name + ":^" + version},
		{Label: "composer.json", File: "composer.json", Lang: "json", Text: `"` + name + `": "^` + version + `"`},
	}
}

// schemaCatalog has acme/schema (three versions, requiring acme/webhooks,
// other/secret and php), acme/webhooks, acme/app and other/dependent (both
// requiring acme/schema) and other/secret.
func schemaCatalog() *fakeCatalog {
	v := func(ver string, d time.Duration, notes ...string) web.VersionRef {
		return web.VersionRef{Version: ver, Time: time.Now().Add(-d), Notes: notes}
	}
	schema := web.Package{
		Name: "acme/schema", Description: "Shared <schema> definitions.", Latest: "2.4.1", Updated: time.Now().Add(-72 * time.Hour),
		Source: "repos", SourceType: "git", Requires: []string{"acme/webhooks", "other/secret", "php"},
		Versions: []web.VersionRef{v("2.4.1", 72*time.Hour), v("2.4.0", 15*24*time.Hour), v("2.3.0", 44*24*time.Hour, "tag moved"),
			{Version: "dev-feature/x", Pre: true}, {Version: "1.0.0+build.1"}, {Version: "1.0#2"}},
	}
	version := func(ver string) web.Version {
		return web.Version{
			Name: "acme/schema", Version: ver, Time: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC),
			Description: "Shared <schema> definitions.", License: "MIT", Runtime: "PHP >=8.3",
			Homepage: "https://example.com/schema", Repository: "https://github.com/acme/schema",
			Requires: []web.Dependency{{Name: "acme/webhooks", Constraint: "^1.2"}, {Name: "other/secret", Constraint: "^9"}, {Name: "php", Constraint: ">=8.3"}, {Name: "phpunit/phpunit", Constraint: "^12", Kind: "dev"}},
			Files:    []web.File{{Name: "acme-schema-" + ver + ".zip", Size: 1536, Digests: []web.Digest{{Label: "sha256", Value: strings.Repeat("ab", 32)}, {Label: "shasum", Value: strings.Repeat("cd", 20)}}}},
			Origin:   web.Origin{Remote: "https://user:secret@github.com/acme/schema.git", Tag: "v" + ver, Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"},
		}
	}
	cat := &fakeCatalog{vers: map[string]web.Version{}, pkgs: []web.Package{
		schema,
		{Name: "acme/webhooks", Latest: "1.2.0", Versions: []web.VersionRef{{Version: "1.2.0"}}},
		{Name: "acme/app", Latest: "1.0.0", Requires: []string{"acme/schema"}, Versions: []web.VersionRef{{Version: "1.0.0"}}},
		{Name: "other/dependent", Latest: "1.0.0", Requires: []string{"acme/schema"}},
		{Name: "other/secret", Latest: "9.0.0", Versions: []web.VersionRef{{Version: "9.0.0"}}},
	}}
	for _, ref := range schema.Versions {
		cat.vers["acme/schema@"+ref.Version] = version(ref.Version)
	}
	cat.vers["acme/app@1.0.0"] = web.Version{Name: "acme/app", Version: "1.0.0",
		Files:  []web.File{{Name: "app.zip", Size: 10, Digests: []web.Digest{{Label: "sha256", Value: "ff"}}}},
		Origin: web.Origin{Uploader: &records.Uploader{Login: "dev@acme", NodeName: "ci-runner", Tags: []string{"tag:ci"}}, Attestation: "https://github.com/acme/app/.github/workflows/release.yml"}}
	return cat
}

func schemaWeb(t *testing.T, cat *fakeCatalog, edit ...func(*web.Section)) *web.Web {
	t.Helper()
	sec := catalogSection("composer", cat)
	sec.Title, sec.Client, sec.Use = "Composer", "Composer", composerUse
	for _, e := range edit {
		e(&sec)
	}
	return catalogWeb(t, web.Options{}, sec)
}

// pageEscape is s as html/template writes it into a page's text: it also
// escapes "+".
func pageEscape(s string) string {
	return strings.ReplaceAll(template.HTMLEscapeString(s), "+", "&#43;")
}

func text(body string) string {
	return html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, ""))
}

func TestPackagePage(t *testing.T) {
	rec := serve(t, schemaWeb(t, schemaCatalog()), "/packages/composer/acme/schema", acme)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<h1>acme/schema</h1>", "Shared &lt;schema&gt; definitions.", "<pre data-copy><code>", `href="/setup/composer"`,
		`<a href="/">Packages</a>`, `<a href="/packages/composer">Composer</a>`,
		`href="/packages/composer/acme/schema?version=2.4.1"`, "3 days ago", "MIT", "PHP &gt;=8.3",
		`<a href="/" aria-current="page">Packages</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if !strings.Contains(text(body), "composer require acme/schema:^2.4.1") {
		t.Error("the page does not show how to add the latest version")
	}
	if strings.Index(body, "version=2.4.1") > strings.Index(body, "version=2.4.0") {
		t.Error("versions are not newest first")
	}
	if n := strings.Count(body, "<h1"); n != 1 {
		t.Errorf("%d h1 elements", n)
	}
	if !regexp.MustCompile(`<dt>Your access</dt>\s*<dd>Read</dd>`).MatchString(body) {
		t.Error("the page does not say the caller may read")
	}
	writer := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"composer:acme/*"}, Write: []string{"composer:acme/schema"}}}}
	if b := serve(t, schemaWeb(t, schemaCatalog()), "/packages/composer/acme/schema", writer).Body.String(); !regexp.MustCompile(`<dt>Your access</dt>\s*<dd>Read and publish</dd>`).MatchString(b) {
		t.Error("the page does not say the caller may publish")
	}
}

func TestPackageUnreadableEqualsMissing(t *testing.T) {
	cat := schemaCatalog()
	w := schemaWeb(t, cat)
	secret, missing := serve(t, w, "/packages/composer/other/secret", acme), serve(t, w, "/packages/composer/other/nope", acme)
	if secret.Code != 404 || missing.Code != 404 {
		t.Fatalf("codes %d and %d, want 404 for both", secret.Code, missing.Code)
	}
	if secret.Body.String() != missing.Body.String() {
		t.Error("an unreadable package answers differently from a missing one")
	}
	if n := cat.calls.pkg.Load() + cat.calls.ver.Load(); n != 0 {
		t.Errorf("the catalog was asked %d times about names the caller may not read", n)
	}
	// The same for a version, a tab and an unknown ecosystem.
	for _, p := range []string{"/packages/composer/other/secret?version=9.0.0", "/packages/composer/other/secret?tab=requires", "/packages/nope/x", "/packages/composer/"} {
		if rec := serve(t, w, p, acme); rec.Code != 404 || rec.Body.String() != missing.Body.String() {
			t.Errorf("%s: code %d, or a body unlike the plain 404", p, rec.Code)
		}
	}
	if n := cat.calls.pkg.Load() + cat.calls.ver.Load(); n != 0 {
		t.Errorf("the catalog was asked %d times", n)
	}
	// A readable name that doesn't exist is the same 404, after asking.
	if rec := serve(t, w, "/packages/composer/acme/nope", acme); rec.Code != 404 || rec.Body.String() != missing.Body.String() {
		t.Errorf("readable but missing: code %d", rec.Code)
	}
}

func TestPackageDependencyLinksOnlyReadable(t *testing.T) {
	body := serve(t, schemaWeb(t, schemaCatalog()), "/packages/composer/acme/schema?tab=requires", acme).Body.String()
	if !strings.Contains(body, `<a href="/packages/composer/acme/webhooks">acme/webhooks</a>`) {
		t.Error("a readable private dependency is not linked")
	}
	for _, name := range []string{"other/secret", "php", "phpunit/phpunit"} {
		if !strings.Contains(body, name) {
			t.Errorf("dependency %s is not listed", name)
		}
		if strings.Contains(body, `">`+name+"</a>") {
			t.Errorf("dependency %s is linked although the caller may not read it or it isn't here", name)
		}
	}
	for _, want := range []string{"^1.2", "&gt;=8.3", "dev"} {
		if !strings.Contains(body, want) {
			t.Errorf("requires tab lacks %q", want)
		}
	}
}

func TestPackageUsedByFiltered(t *testing.T) {
	w := schemaWeb(t, schemaCatalog())
	body := serve(t, w, "/packages/composer/acme/schema?tab=usedby", acme).Body.String()
	if !strings.Contains(body, `href="/packages/composer/acme/app"`) || strings.Contains(body, "other/dependent") {
		t.Errorf("used by should list acme/app only:\n%s", body)
	}
	if !regexp.MustCompile(`Used by <span class="count">1</span>`).MatchString(body) {
		t.Error("the tab's count includes a dependent the caller may not read")
	}
	all := serve(t, w, "/packages/composer/acme/schema?tab=usedby", reader()).Body.String()
	if !strings.Contains(all, "other/dependent") || !regexp.MustCompile(`Used by <span class="count">2</span>`).MatchString(all) {
		t.Error("a caller who may read everything does not see both dependents")
	}
}

func TestPackageTabs(t *testing.T) {
	w := schemaWeb(t, schemaCatalog())
	def := serve(t, w, "/packages/composer/acme/schema", acme).Body.String()
	if !regexp.MustCompile(`<a href="/packages/composer/acme/schema" aria-current="true">[^<]*(<svg.*?</svg>)?Versions`).MatchString(def) {
		t.Error("versions is not the default tab")
	}
	if rec := serve(t, w, "/packages/composer/acme/schema?tab=nope", acme); rec.Code != 404 {
		t.Errorf("unknown tab: code %d", rec.Code)
	}
}

func TestPackageShadowNotice(t *testing.T) {
	plain := serve(t, schemaWeb(t, schemaCatalog()), "/packages/composer/acme/schema", acme).Body.String()
	if strings.Contains(plain, `class="notice"`) {
		t.Error("a notice is shown although nothing is unusual")
	}
	shadowed := schemaWeb(t, schemaCatalog(), func(s *web.Section) {
		s.Shadowed = func(key string) string {
			if key == "acme/schema" {
				return "mirror<b>"
			}
			return ""
		}
	})
	body := serve(t, shadowed, "/packages/composer/acme/schema", acme).Body.String()
	_, notice, ok := strings.Cut(body, `<p class="notice">`)
	if !ok {
		t.Fatal("no notice for a shadowed name")
	}
	notice, _, _ = strings.Cut(notice, "</p>")
	if !strings.Contains(notice, "mirror&lt;b&gt;") || !strings.Contains(notice, "asked first") {
		t.Errorf("notice: %s", notice)
	}
}

func TestPackageNotesAreNotices(t *testing.T) {
	body := serve(t, schemaWeb(t, schemaCatalog()), "/packages/composer/acme/schema", acme).Body.String()
	if n := strings.Count(body, `<span class="flag">tag moved</span>`); n < 1 {
		t.Fatal("the moved tag is not marked on its version")
	}
	for _, row := range strings.Split(body, "<li")[1:] {
		if strings.Contains(row, "version=2.4.1") && strings.Contains(row, `class="flag"`) && !strings.Contains(row, "version=2.3.0") {
			t.Error("a version without notes carries a badge")
		}
	}
	if !strings.Contains(body, `<span class="flag">pre-release</span>`) {
		t.Error("a dev version is not marked")
	}
}

func TestPackageWithheld(t *testing.T) {
	cat := &fakeCatalog{pkgs: []web.Package{{Name: "acme/twice", Withheld: "declared by several remotes"}}}
	rec := serve(t, schemaWeb(t, cat), "/packages/composer/acme/twice", acme)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<p class="notice">`) || !strings.Contains(body, "declared by several remotes") {
		t.Error("no notice with the reason")
	}
	for _, bad := range []string{"<pre", "composer require", `class="versions"`} {
		if strings.Contains(body, bad) {
			t.Errorf("a withheld package shows %q", bad)
		}
	}
}

func TestPackageSparse(t *testing.T) {
	cat := &fakeCatalog{vers: map[string]web.Version{"acme/bare@1.0.0": {Name: "acme/bare", Version: "1.0.0"}},
		pkgs: []web.Package{{Name: "acme/bare", Latest: "1.0.0", Versions: []web.VersionRef{{Version: "1.0.0"}}}}}
	w := schemaWeb(t, cat)
	for _, p := range []string{"/packages/composer/acme/bare", "/packages/composer/acme/bare?version=1.0.0", "/packages/composer/acme/bare?tab=requires", "/packages/composer/acme/bare?tab=usedby"} {
		rec := serve(t, w, p, acme)
		if rec.Code != 200 {
			t.Fatalf("%s: code %d", p, rec.Code)
		}
		body := rec.Body.String()
		for _, bad := range []string{"0001", " ago", "<dd></dd>", `<p class="lede"></p>`, "<time", "<table"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: a package without details renders %q", p, bad)
			}
		}
	}
}

func TestPackageNamesRoundTrip(t *testing.T) {
	for eco, name := range map[string]string{"npm": "@acme/ui", "maven": "com.acme:lib", "go": "github.com/Acme/Kit/v2", "pypi": "a b?c#d%e"} {
		cat := &fakeCatalog{pkgs: []web.Package{{Name: name, Latest: "1.0.0", Versions: []web.VersionRef{{Version: "1.0.0"}}}}}
		w := catalogWeb(t, web.Options{}, catalogSection(eco, cat))
		home := serve(t, w, "/", reader()).Body.String()
		m := regexp.MustCompile(`<a class="name" href="([^"]+)">`).FindStringSubmatch(home)
		if m == nil {
			t.Fatalf("%s: no link on the home page", eco)
		}
		rec := serve(t, w, html.UnescapeString(m[1]), reader())
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<h1>"+html.EscapeString(name)+"</h1>") {
			t.Errorf("%s: following %s gives %d without the name in the heading", eco, m[1], rec.Code)
		}
	}
}

// A version published in suites lists them in its details; one without
// suites shows no such entry.
func TestVersionPageSuites(t *testing.T) {
	cat := schemaCatalog()
	app := cat.vers["acme/app@1.0.0"]
	app.Suites = []string{"stable/main", "testing/main (arm64)"}
	cat.vers["acme/app@1.0.0"] = app
	w := schemaWeb(t, cat)
	body := serve(t, w, "/packages/composer/acme/app?version=1.0.0", acme).Body.String()
	if !strings.Contains(body, "<dt>Suites</dt><dd>stable/main<br>testing/main (arm64)</dd>") {
		t.Errorf("version page lacks its suites:\n%s", body)
	}
	if body := serve(t, w, "/packages/composer/acme/schema?version=2.4.1", acme).Body.String(); strings.Contains(body, "<dt>Suites</dt>") {
		t.Error("a version without suites shows a Suites entry")
	}
}

func TestVersionPage(t *testing.T) {
	w := schemaWeb(t, schemaCatalog())
	rec := serve(t, w, "/packages/composer/acme/schema?version=2.4.1", acme)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<h1>acme/schema <span class="version">2.4.1</span></h1>`, `<a href="/packages/composer/acme/schema">acme/schema</a>`,
		"acme-schema-2.4.1.zip", "1.5 kB", `<code data-copy>` + strings.Repeat("ab", 32) + `</code>`, "shasum",
		"https://github.com/acme/schema.git", "v2.4.1", `<code data-copy="a1b2c3d4e5f60718293a4b5c6d7e8f9012345678">a1b2c3d4e5f6</code>`,
		`<time datetime="2026-12-06T10:00:00Z">`, "MIT", `<a href="/packages/composer/acme/webhooks">acme/webhooks</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if strings.Contains(body, "secret@") || strings.Contains(body, "user:") {
		t.Error("the remote's credentials are shown")
	}
	if !strings.Contains(text(body), "composer require acme/schema:^2.4.1") {
		t.Error("the version page does not show how to add this version")
	}
	upload := serve(t, w, "/packages/composer/acme/app?version=1.0.0", acme).Body.String()
	for _, want := range []string{"dev@acme", "ci-runner", "tag:ci", "release.yml"} {
		if !strings.Contains(upload, want) {
			t.Errorf("an uploaded version's page lacks %q", want)
		}
	}
}

func TestVersionQueryEscaping(t *testing.T) {
	w := schemaWeb(t, schemaCatalog())
	list := serve(t, w, "/packages/composer/acme/schema", acme).Body.String()
	for _, version := range []string{"dev-feature/x", "1.0.0+build.1", "1.0#2"} {
		m := regexp.MustCompile(`href="([^"]+)">` + regexp.QuoteMeta(pageEscape(version)) + `</a>`).FindStringSubmatch(list)
		if m == nil {
			t.Fatalf("no link for version %q", version)
		}
		rec := serve(t, w, html.UnescapeString(m[1]), acme)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `<span class="version">`+pageEscape(version)+`</span>`) {
			t.Errorf("following %s for %q gives %d", m[1], version, rec.Code)
		}
	}
}

func TestVersionUnknown404(t *testing.T) {
	w := schemaWeb(t, schemaCatalog())
	missing := serve(t, w, "/packages/composer/other/nope", acme)
	if rec := serve(t, w, "/packages/composer/acme/schema?version=9.9.9", acme); rec.Code != 404 || rec.Body.String() != missing.Body.String() {
		t.Errorf("code %d", rec.Code)
	}
}

func TestVersionsTabPaginates(t *testing.T) {
	p := web.Package{Name: "acme/many", Latest: "1.0.1999"}
	for i := 1999; i >= 0; i-- {
		p.Versions = append(p.Versions, web.VersionRef{Version: fmt.Sprintf("1.0.%d", i)})
	}
	w := schemaWeb(t, &fakeCatalog{pkgs: []web.Package{p}})
	body := serve(t, w, "/packages/composer/acme/many", acme).Body.String()
	_, list, _ := strings.Cut(body, `<ul class="versions all">`)
	list, _, _ = strings.Cut(list, "</ul>")
	if n := strings.Count(list, "<li"); n != 200 {
		t.Errorf("%d rows on the first page, want 200", n)
	}
	if !strings.Contains(body, `rel="next" href="/packages/composer/acme/many?tab=versions&amp;page=2"`) {
		t.Error("no link to the next page of versions")
	}
	if !strings.Contains(body, "All 2000 versions") {
		t.Error("the rail does not say how many versions there are")
	}
	last := serve(t, w, "/packages/composer/acme/many?tab=versions&page=10", acme).Body.String()
	if !strings.Contains(last, ">1.0.0</a>") || strings.Contains(last, `rel="next"`) {
		t.Error("the last page of versions is wrong")
	}
	if rec := serve(t, w, "/packages/composer/acme/many?tab=versions&page=11", acme); rec.Code != 404 {
		t.Errorf("page past the end: %d", rec.Code)
	}
}

func TestCatalogErrorIs502Page(t *testing.T) {
	cat := schemaCatalog()
	w := schemaWeb(t, cat)
	cat.err = errors.New("open /var/secret/path: store down")
	for _, p := range []string{"/packages/composer/acme/schema", "/packages/composer/acme/schema?version=2.4.1"} {
		rec := serve(t, w, p, acme)
		if rec.Code != 502 || !strings.Contains(rec.Body.String(), "<h1") {
			t.Errorf("%s: code %d", p, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "store down") {
			t.Errorf("%s: the error text is shown", p)
		}
	}
}

func TestManifestRepositoryIsPlainLink(t *testing.T) {
	for repo, linked := range map[string]bool{
		"https://github.com/x/y": true, "http://git.internal/x": true,
		"javascript:alert(1)": false, "git@host:x/y.git": false, "//evil.example/x": false, "data:text/html,x": false,
	} {
		cat := &fakeCatalog{vers: map[string]web.Version{"acme/r@1.0.0": {Name: "acme/r", Version: "1.0.0", Repository: repo}},
			pkgs: []web.Package{{Name: "acme/r", Latest: "1.0.0", Versions: []web.VersionRef{{Version: "1.0.0"}}}}}
		body := serve(t, schemaWeb(t, cat), "/packages/composer/acme/r?version=1.0.0", acme).Body.String()
		isLink := strings.Contains(body, `<a href="`+html.EscapeString(repo)+`" rel="noopener noreferrer">`)
		if isLink != linked {
			t.Errorf("repository %q: linked = %v, want %v", repo, isLink, linked)
		}
		if !linked && strings.Contains(body, `href="`+html.EscapeString(repo)) {
			t.Errorf("repository %q reached an href", repo)
		}
		if !strings.Contains(body, html.EscapeString(repo)) && !linked {
			t.Errorf("repository %q is not shown as text", repo)
		}
	}
}

func TestPackagePageBeforeFirstSnapshot(t *testing.T) {
	sec := catalogSection("composer", schemaCatalog())
	w := web.New(web.Options{Hostname: "h", Ecosystems: ecosystems("composer"), Sections: []web.Section{sec}})
	for _, p := range []string{"/packages/composer/acme/schema", "/packages/composer/other/secret"} {
		if rec := serve(t, w, p, acme); rec.Code != 503 {
			t.Errorf("%s: code %d, want 503 for readable and unreadable alike", p, rec.Code)
		}
	}
}
