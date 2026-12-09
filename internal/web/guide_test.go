package web_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/radiergummi/tspackages/internal/ecosystem"
	"github.com/radiergummi/tspackages/internal/ecosystem/composer"
	"github.com/radiergummi/tspackages/internal/ecosystem/npm"
	"github.com/radiergummi/tspackages/internal/web"
)

type npmEco struct{}

func (npmEco) Name() string         { return "npm" }
func (npmEco) Mount(*http.ServeMux) {}

func setupWeb() *web.Web {
	return web.New(web.Options{
		Hostname:   "fallback",
		Ecosystems: []ecosystem.Ecosystem{fakeEco{}, npmEco{}},
		Sections:   []web.Section{composer.StatusSection(nil, nil, nil), npm.StatusSection(nil)},
	})
}

func TestSetupRendersStepsWithHost(t *testing.T) {
	rec := serve(t, setupWeb(), "/setup/composer", reader())
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<h1>Set up Composer</h1>", `<ol class="steps" role="list">`, "https://pkgs.tail.ts.net/composer", "<pre data-copy><code>",
		"composer.json", `<a href="/setup" aria-current="page">`,
		`<p class="lede">Install and publish private PHP packages with Composer, without an auth.json.</p>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if strings.Contains(body, "{{host}}") {
		t.Error("a host placeholder was not replaced")
	}
	if n := strings.Count(body, "<h1"); n != 1 {
		t.Errorf("%d h1 elements", n)
	}
	// A breadcrumb with one level says nothing the navigation doesn't, and
	// the old opening line described the mechanism, not the reader's gain.
	for _, bad := range []string{`class="crumbs"`, "No password or token is needed"} {
		if strings.Contains(body, bad) {
			t.Errorf("body contains %q", bad)
		}
	}
}

func TestSetupHostEscaped(t *testing.T) {
	sec := goSection(nil,
		web.Step{Title: "Point Go at this registry", Intro: "Set <code>GOPROXY</code>:", Code: []web.Code{{Text: "GOPROXY=https://{{host}}/go"}}},
		web.Step{Title: "Only an intro", Intro: "Nothing to copy."})
	w := web.New(web.Options{Hostname: "h", Ecosystems: []ecosystem.Ecosystem{goEco{}}, Sections: []web.Section{sec}})
	body := serveHost(t, w, "a<b", goReader("*"), "/setup/go").Body.String()
	for _, want := range []string{"GOPROXY=https://a&lt;b/go", "Set <code>GOPROXY</code>:", "<p>Nothing to copy.</p>"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if strings.Contains(body, "a<b") {
		t.Error("host not escaped")
	}
	if strings.Count(body, "<pre") != 1 {
		t.Error("a step without code rendered a pre block")
	}
}

func TestSetupVariantsStackedWithLabels(t *testing.T) {
	body := serve(t, setupWeb(), "/setup/npm", reader()).Body.String()
	if !strings.Contains(body, "<h1>Set up npm and pnpm</h1>") {
		t.Error("heading does not name both clients")
	}
	group := strings.Index(body, "<div data-variants>")
	if group < 0 {
		t.Fatal("no variant group")
	}
	rest := body[group:]
	for _, label := range []string{"npm", "pnpm"} {
		if !strings.Contains(rest, `<section data-variant="`+label+`">`) || !strings.Contains(rest, "<h3>"+label+"</h3>") {
			t.Errorf("variant %q is not rendered under its label", label)
		}
	}
	if !strings.Contains(rest, "pnpm add") || !strings.Contains(rest, "npm install") {
		t.Error("the add-a-package commands are missing")
	}
}

func TestSetupSingleBlockIsNotAVariantGroup(t *testing.T) {
	if body := serve(t, setupWeb(), "/setup/composer", reader()).Body.String(); strings.Contains(body, `data-variant=""`) {
		t.Error("an unlabelled block is rendered as a variant")
	}
}

func TestSetupUnknownOrUnmounted404(t *testing.T) {
	w := web.New(web.Options{Hostname: "h", Ecosystems: []ecosystem.Ecosystem{fakeEco{}},
		Sections: []web.Section{composer.StatusSection(nil, nil, nil), npm.StatusSection(nil)}})
	for _, p := range []string{"/setup/nope", "/setup/npm"} {
		if rec := serve(t, w, p, reader()); rec.Code != 404 || !strings.Contains(rec.Body.String(), "<h1>Page not found</h1>") {
			t.Errorf("%s: code %d", p, rec.Code)
		}
	}
}

func TestSetupExplainsErrors(t *testing.T) {
	body := serve(t, setupWeb(), "/setup/composer", reader()).Body.String()
	for _, want := range []string{`href="/access"`, "403", "404"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
}

func TestSetupIndexIsCards(t *testing.T) {
	body := serve(t, setupWeb(), "/setup", reader()).Body.String()
	if !strings.Contains(body, "<h1>Setup</h1>") || !strings.Contains(body, `<ul class="cards guides">`) {
		t.Fatalf("no card list:\n%s", body)
	}
	_, rest, _ := strings.Cut(body, `<ul class="cards guides">`)
	list, _, _ := strings.Cut(rest, "</ul>")
	cards := strings.Split(list, "<li ")[1:]
	if len(cards) != 2 {
		t.Fatalf("%d cards, want one per mounted ecosystem", len(cards))
	}
	for i, want := range [][]string{
		{`href="/setup/composer"`, `<svg class="logo"`, "Composer", "PHP", "Install and publish private PHP packages with Composer, without an auth.json."},
		{`href="/setup/npm"`, `<svg class="logo"`, "npm and pnpm", "JavaScript", "Install and publish private npm packages"},
	} {
		for _, w := range want {
			if !strings.Contains(cards[i], w) {
				t.Errorf("card %d lacks %q:\n%.300s", i, w, cards[i])
			}
		}
	}
	if n := strings.Count(list, "<a "); n != 2 {
		t.Errorf("%d links in the cards, want one each", n)
	}
}

func TestStatusNoLongerShowsGuides(t *testing.T) {
	if body := serve(t, setupWeb(), "/status", reader()).Body.String(); strings.Contains(body, "repositories") {
		t.Error("the status page still carries client configuration")
	}
}

func TestSetupNeedsARule(t *testing.T) {
	if rec := serve(t, setupWeb(), "/setup/composer", nil); rec.Code != 403 {
		t.Errorf("code %d", rec.Code)
	}
}

func TestSetupCodeIsHighlighted(t *testing.T) {
	body := serve(t, setupWeb(), "/setup/composer", reader()).Body.String()
	_, rest, ok := strings.Cut(body, `<p class="file">composer.json</p>`)
	if !ok {
		t.Fatal("no composer.json block")
	}
	block, _, _ := strings.Cut(rest, "</pre>")
	for _, want := range []string{"<pre data-copy><code>", `<span class="nt">&#34;repositories&#34;</span>`, "https://pkgs.tail.ts.net/composer"} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	if strings.Contains(body, "style=") {
		t.Error("highlighting added a style attribute")
	}
}

func TestSetupPlainCodeStaysPlain(t *testing.T) {
	sec := goSection(nil, web.Step{Title: "One", Code: []web.Code{{Text: `{"a": "<b>"}`}}})
	w := web.New(web.Options{Hostname: "h", Ecosystems: []ecosystem.Ecosystem{goEco{}}, Sections: []web.Section{sec}})
	body := serve(t, w, "/setup/go", goReader("*")).Body.String()
	if !strings.Contains(body, "<pre data-copy><code>{&#34;a&#34;: &#34;&lt;b&gt;&#34;}</code></pre>") {
		t.Errorf("a block without a language is not plain escaped text:\n%s", body)
	}
}

func TestSetupHostIsEscapedInHighlightedCode(t *testing.T) {
	sec := goSection(nil, web.Step{Title: "One", Code: []web.Code{{Lang: "bash", Text: "export GOPROXY=https://{{host}}/go"}}})
	w := web.New(web.Options{Hostname: "h", Ecosystems: []ecosystem.Ecosystem{goEco{}}, Sections: []web.Section{sec}})
	body := serveHost(t, w, `a"><script>x</script>`, goReader("*"), "/setup/go").Body.String()
	if strings.Contains(body, "<script>x") {
		t.Error("the host reached a highlighted block unescaped")
	}
}
