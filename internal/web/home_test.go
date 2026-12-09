package web_test

import (
	"regexp"
	"strings"
	"testing"
)

func TestHomeListsMountedEcosystems(t *testing.T) {
	rec := serve(t, newWeb(nil), "/", reader())
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"<h1>Packages</h1>", `href="/setup/composer"`, `<a href="/" aria-current="page">`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	// Only Composer is mounted, and the status tables stay on /status.
	for _, bad := range []string{`href="/setup/npm"`, "Moved tags", "never indexed"} {
		if strings.Contains(body, bad) {
			t.Errorf("body contains %q", bad)
		}
	}
}

func TestStatusTablesAreNamedAndHaveColumnHeaders(t *testing.T) {
	body := serve(t, newWeb(nil), "/status", reader()).Body.String()
	tables := regexp.MustCompile(`<table[^>]*>`).FindAllString(body, -1)
	if len(tables) < 3 {
		t.Fatalf("%d tables, want the sources, moved tags and conflicts tables", len(tables))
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
