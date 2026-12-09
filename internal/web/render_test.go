package web_test

import (
	"strings"
	"testing"

	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/web"
)

func TestPageHeaders(t *testing.T) {
	h := serve(t, newWeb(nil), "/status", reader()).Header()
	for name, want := range map[string]string{
		"Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; " +
			"img-src 'self' https: data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'",
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
		"Cache-Control":          "private, no-store",
		"Content-Type":           "text/html; charset=utf-8",
	} {
		if got := h.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestPageSkeleton(t *testing.T) {
	rec := serve(t, newWeb(nil), "/status", reader())
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<html lang="en">`, `<a class="skip" href="#main">`, `<nav aria-label="Main">`, `<main id="main"`,
		`<link rel="stylesheet" href="` + web.AssetPath("app.css") + `">`,
		`<script type="module" src="` + web.AssetPath("app.js") + `"></script>`,
		`href="/access"`, "a@b",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	if n := strings.Count(body, "<h1"); n != 1 {
		t.Errorf("%d h1 elements, want 1", n)
	}
	for _, bad := range []string{"<style", "style=", "onclick", "onload"} {
		if strings.Contains(body, bad) {
			t.Errorf("body contains %q", bad)
		}
	}
	if !strings.Contains(body, `<a href="/status" aria-current="page">`) {
		t.Error("the current navigation item is not marked")
	}
}

func TestForbiddenPageNamesCapability(t *testing.T) {
	for _, c := range []*identity.Caller{nil, {Login: "a@b"}} {
		rec := serve(t, newWeb(nil), "/status", c)
		if rec.Code != 403 {
			t.Fatalf("code %d", rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "example.com/cap/tspackages") || !strings.Contains(body, "<h1") {
			t.Errorf("403 page does not name the capability: %s", body)
		}
		if strings.Contains(body, `<nav aria-label="Main">`) {
			t.Error("403 page offers navigation to pages the caller can't open")
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != web.CSP {
			t.Errorf("403 page CSP %q", got)
		}
	}
}

func TestHeaderShowsTagsForTaggedNode(t *testing.T) {
	c := reader()
	c.Login, c.Tags, c.NodeName = "", []string{"tag:ci"}, "runner-1"
	body := serve(t, newWeb(nil), "/status", c).Body.String()
	if !strings.Contains(body, "tag:ci") || !strings.Contains(body, "runner-1") {
		t.Error("header does not show the tagged node's identity")
	}
}

// The script announces what it changed through the live region and builds
// its buttons from the icon templates; without them it has nothing to show.
func TestLayoutCarriesWhatTheScriptNeeds(t *testing.T) {
	body := serve(t, newWeb(nil), "/status", reader()).Body.String()
	for _, want := range []string{
		`<div id="live" class="skip" aria-live="polite"></div>`,
		`<template id="icon-copy"><svg`, `<template id="icon-check"><svg`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
}

// The person who lands on the 403 page needs to know how to write the grant.
func TestForbiddenPageLinksToThePolicyDocs(t *testing.T) {
	body := serve(t, newWeb(nil), "/status", &identity.Caller{Login: "a@b"}).Body.String()
	if !strings.Contains(body, `href="https://github.com/radiergummi/tspackages#tailnet-policy"`) {
		t.Errorf("403 page does not link to the tailnet policy documentation:\n%s", body)
	}
}

// A page that doesn't exist and one the caller may not see must not differ.
func TestNotFoundPagesAreIdentical(t *testing.T) {
	a, b := serve(t, setupWeb(), "/setup/nope", reader()), serve(t, setupWeb(), "/setup/other", reader())
	if a.Code != 404 || b.Code != 404 {
		t.Fatalf("codes %d, %d", a.Code, b.Code)
	}
	if a.Body.String() != b.Body.String() {
		t.Error("two 404 pages differ")
	}
	if got := a.Header().Get("Content-Security-Policy"); got != web.CSP {
		t.Errorf("404 page CSP %q", got)
	}
	if got := a.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("404 page Cache-Control %q", got)
	}
}
