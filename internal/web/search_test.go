package web

import (
	"slices"
	"testing"
	"time"
)

func searchNames(pkgs []Summary, q string) []string {
	var out []string
	for _, p := range search(pkgs, q) {
		out = append(out, p.Name)
	}
	return out
}

func TestSearchOrder(t *testing.T) {
	pkgs := []Summary{
		{Name: "other", Description: "JSON schema helpers"},
		{Name: "acme/schema"},
		{Name: "schema-tools"},
		{Name: "schema"},
		{Name: "unrelated", Description: "nothing"},
	}
	if got, want := searchNames(pkgs, "schema"), []string{"schema", "schema-tools", "acme/schema", "other"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSearchAllWordsMustMatch(t *testing.T) {
	pkgs := []Summary{{Name: "acme/schema"}, {Name: "acme/webhooks"}, {Name: "other/schema", Description: "for acme"}}
	if got, want := searchNames(pkgs, "  acme   schema "), []string{"acme/schema", "other/schema"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSearchIsCaseInsensitive(t *testing.T) {
	pkgs := []Summary{{Name: "Com.Acme:Lib", Description: "HTTP Client"}}
	for _, q := range []string{"com.acme:lib", "COM.ACME", "http client", "Client"} {
		if got := searchNames(pkgs, q); len(got) != 1 {
			t.Errorf("%q found %v", q, got)
		}
	}
}

func TestSearchMatchesKeywords(t *testing.T) {
	pkgs := []Summary{{Name: "acme/a", Keywords: []string{"Billing", "invoices"}}, {Name: "acme/b"}}
	if got := searchNames(pkgs, "billing"); !slices.Equal(got, []string{"acme/a"}) {
		t.Errorf("got %v", got)
	}
}

func TestSearchTiesByNewest(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	pkgs := []Summary{
		{Name: "acme/lib-b", Updated: day},
		{Name: "acme/lib-c"},
		{Name: "acme/lib-a", Updated: day.Add(time.Hour)},
		{Name: "acme/lib-d", Updated: day},
	}
	if got, want := searchNames(pkgs, "lib"), []string{"acme/lib-a", "acme/lib-b", "acme/lib-d", "acme/lib-c"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSearchNothingForBlankQuery(t *testing.T) {
	if got := search([]Summary{{Name: "a"}}, "   "); len(got) != 0 {
		t.Errorf("a blank query found %v", got)
	}
}

func TestRelTime(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for ago, want := range map[time.Duration]string{
		20 * time.Second:         "just now",
		90 * time.Second:         "1 minute ago",
		45 * time.Minute:         "45 minutes ago",
		90 * time.Minute:         "1 hour ago",
		23 * time.Hour:           "23 hours ago",
		36 * time.Hour:           "1 day ago",
		6 * 24 * time.Hour:       "6 days ago",
		20 * 24 * time.Hour:      "2 weeks ago",
		70 * 24 * time.Hour:      "30 Sep 2026",
		-48 * time.Hour:          "11 Dec 2026", // a clock ahead of ours: the date, not "ago"
		400 * 24 * time.Hour:     "4 Nov 2025",
		34*24*time.Hour + 1:      "4 weeks ago",
		35*24*time.Hour + 1:      "4 Nov 2026",
		-10 * time.Second:        "just now",
		59*time.Second + 999_999: "just now",
	} {
		if got := relTime(now.Add(-ago), now); got != want {
			t.Errorf("%v ago: %q, want %q", ago, got, want)
		}
	}
	if got := relTime(time.Time{}, now); got != "" {
		t.Errorf("zero time: %q", got)
	}
}

func TestPackageURL(t *testing.T) {
	for _, c := range []struct{ eco, name, version, want string }{
		{"composer", "acme/schema", "", "/packages/composer/acme/schema"},
		{"npm", "@acme/ui", "", "/packages/npm/@acme/ui"},
		{"maven", "com.acme:lib", "1.0", "/packages/maven/com.acme:lib?version=1.0"},
		{"go", "github.com/Acme/Kit/v2", "v2.0.0", "/packages/go/github.com/Acme/Kit/v2?version=v2.0.0"},
		{"composer", "a/b", "dev-feature/x", "/packages/composer/a/b?version=dev-feature%2Fx"},
		{"npm", "x", "1.0.0+build.1", "/packages/npm/x?version=1.0.0%2Bbuild.1"},
		{"npm", "a b/c?d#e%", "1 #2", "/packages/npm/a%20b/c%3Fd%23e%25?version=1+%232"},
	} {
		if got := packageURL(c.eco, c.name, c.version); got != c.want {
			t.Errorf("packageURL(%q, %q, %q) = %q, want %q", c.eco, c.name, c.version, got, c.want)
		}
	}
}
