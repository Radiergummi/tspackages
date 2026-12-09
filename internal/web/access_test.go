package web_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/identity"
)

// section returns the part of body under the h2 with the given text, up to
// the next h2.
func section(t *testing.T, body, heading string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, "<h2>"+heading+"</h2>")
	if !ok {
		t.Fatalf("no section %q in:\n%s", heading, body)
	}
	rest, _, _ = strings.Cut(rest, "<h2>")
	return rest
}

func TestAccessShowsIdentityAndRules(t *testing.T) {
	c := &identity.Caller{Login: "a@b", NodeName: "laptop", Rules: []authz.Rule{
		{Read: []string{"composer:acme/*", "npm:@acme/*"}, Write: []string{"composer:acme/app"}},
		{Read: []string{"composer:other/lib"}},
	}}
	rec := serve(t, setupWeb(), "/access", c)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	// The opening line is for the person debugging a refusal.
	if !strings.Contains(body, "A client that gets a 403") || strings.Contains(body, "knows this device by its tailnet identity") {
		t.Error("the opening line does not say what to do about a 403")
	}
	for _, want := range []string{"<h1>Your access</h1>", "a@b", "laptop"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	composer := section(t, body, "Composer")
	read, publish, ok := strings.Cut(composer, "May publish")
	if !ok || !strings.Contains(read, "May read") {
		t.Fatalf("Composer section lacks its two lists:\n%s", composer)
	}
	for _, want := range []string{"<code>acme/*</code>", "<code>other/lib</code>"} {
		if !strings.Contains(read, want) {
			t.Errorf("read list lacks %q", want)
		}
	}
	if !strings.Contains(publish, "<code>acme/app</code>") || strings.Contains(read, "acme/app") {
		t.Errorf("the write rule is not listed under publishing only:\n%s", composer)
	}
	npm := section(t, body, "npm")
	if !strings.Contains(npm, "<code>@acme/*</code>") || strings.Contains(npm, "May publish") {
		t.Errorf("npm section should list the read rule and no publish list:\n%s", npm)
	}
}

func TestAccessOmitsEcosystemsWithoutRules(t *testing.T) {
	c := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"composer:acme/*"}}}}
	if body := serve(t, setupWeb(), "/access", c).Body.String(); strings.Contains(body, "<h2>npm</h2>") {
		t.Error("an ecosystem without a rule is listed")
	}
}

func TestAccessTaggedNode(t *testing.T) {
	c := &identity.Caller{Tags: []string{"tag:ci", "tag:build"}, NodeName: "runner-1", Rules: []authz.Rule{{Read: []string{"*"}}}}
	body := serve(t, setupWeb(), "/access", c).Body.String()
	for _, want := range []string{"tag:ci", "tag:build", "runner-1"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if regexp.MustCompile(`<dt>Login</dt>`).MatchString(body) {
		t.Error("a tagged node has no login, but a login row is shown")
	}
}

func TestAccessEscapesPatterns(t *testing.T) {
	c := &identity.Caller{Login: "<i>x</i>", Rules: []authz.Rule{{Read: []string{"composer:<b>", "<script>"}}}}
	body := serve(t, setupWeb(), "/access", c).Body.String()
	if strings.Contains(body, "<b>") || strings.Contains(body, "<script>") || strings.Contains(body, "<i>x") {
		t.Errorf("a rule or the login is not escaped:\n%s", body)
	}
	if !strings.Contains(body, "&lt;b&gt;") {
		t.Error("the escaped pattern is missing")
	}
}

func TestAccessWildcardRule(t *testing.T) {
	c := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"*", "composer:acme/*"}, Write: []string{"npm:@acme/ui"}}}}
	body := serve(t, setupWeb(), "/access", c).Body.String()
	if !strings.Contains(body, "May read everything, in every ecosystem.") {
		t.Error("the wildcard read rule is not stated")
	}
	if strings.Contains(body, "May publish everything") {
		t.Error("the page claims a wildcard write rule")
	}
	// The narrower read rule adds nothing; the write rule still shows.
	if strings.Contains(body, "<h2>Composer</h2>") {
		t.Error("a read rule that the wildcard already covers is listed")
	}
	if npm := section(t, body, "npm"); !strings.Contains(npm, "<code>@acme/ui</code>") || strings.Contains(npm, "May read") {
		t.Errorf("npm section:\n%s", npm)
	}
}

func TestAccessUnknownEcosystemEntry(t *testing.T) {
	c := &identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: []string{"oci:x/*", "nocolon", "composer:acme/*"}}}}
	other := section(t, serve(t, setupWeb(), "/access", c).Body.String(), "Other entries")
	for _, want := range []string{"<code>oci:x/*</code>", "<code>nocolon</code>"} {
		if !strings.Contains(other, want) {
			t.Errorf("other entries lack %q:\n%s", want, other)
		}
	}
	if strings.Contains(other, "acme") {
		t.Error("an entry of a mounted ecosystem is listed under other entries")
	}
}

func TestAccessNeedsARule(t *testing.T) {
	if rec := serve(t, setupWeb(), "/access", &identity.Caller{Login: "a@b"}); rec.Code != 403 {
		t.Errorf("code %d", rec.Code)
	}
}
