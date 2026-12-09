package web_test

import (
	"regexp"
	"strings"
	"testing"
)

// Until the catalog exists, the start page has nothing of its own to show:
// it leads to the setup guides and the navigation offers no "Packages".
func TestRootLeadsToSetup(t *testing.T) {
	rec := serve(t, newWeb(nil), "/", reader())
	if rec.Code != 303 || rec.Header().Get("Location") != "/setup" {
		t.Fatalf("code %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	if body := serve(t, newWeb(nil), "/setup", reader()).Body.String(); strings.Contains(body, ">Packages</a>") {
		t.Error("the navigation offers a Packages page that doesn't exist yet")
	}
}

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
