package web_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/web"
)

func TestAssetServedImmutable(t *testing.T) {
	for name, ctype := range map[string]string{
		"app.css":                          "text/css; charset=utf-8",
		"app.js":                           "text/javascript; charset=utf-8",
		"atkinson-hyperlegible-next.woff2": "font/woff2",
		"atkinson-hyperlegible-mono.woff2": "font/woff2",
	} {
		p := web.AssetPath(name)
		if !regexp.MustCompile(`^/assets/[a-z-]+\.[0-9a-f]{12}\.[a-z0-9]+$`).MatchString(p) {
			t.Fatalf("%s: path %q is not content-hashed", name, p)
		}
		rec := serve(t, newWeb(nil), p, reader())
		if rec.Code != 200 {
			t.Fatalf("%s: code %d", p, rec.Code)
		}
		h := rec.Header()
		if got := h.Get("Content-Type"); got != ctype {
			t.Errorf("%s: Content-Type %q, want %q", name, got, ctype)
		}
		if got := h.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Errorf("%s: Cache-Control %q", name, got)
		}
		if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options %q", name, got)
		}
		if rec.Body.Len() == 0 && name != "app.js" {
			t.Errorf("%s: empty body", name)
		}
	}
}

func TestStylesheetReferencesHashedFonts(t *testing.T) {
	css := serve(t, newWeb(nil), web.AssetPath("app.css"), reader()).Body.String()
	for _, font := range []string{"atkinson-hyperlegible-next.woff2", "atkinson-hyperlegible-mono.woff2"} {
		if !strings.Contains(css, `url("`+web.AssetPath(font)+`")`) {
			t.Errorf("stylesheet does not load %s by its hashed path", font)
		}
	}
	if strings.Contains(css, "@import") || strings.Contains(css, "http") {
		t.Error("stylesheet refers to another origin")
	}
}

func TestAssetUnknownOrUnhashedIs404(t *testing.T) {
	for _, p := range []string{"/assets/app.css", "/assets/app.000000000000.css", "/assets/LICENSES.txt", "/assets/OFL-next.txt", "/assets/..%2fstatus.go", "/assets/"} {
		if rec := serve(t, newWeb(nil), p, reader()); rec.Code != 404 {
			t.Errorf("%s: code %d, want 404", p, rec.Code)
		}
	}
}

func TestAssetNeedsCaller(t *testing.T) {
	if rec := serve(t, newWeb(nil), web.AssetPath("app.css"), nil); rec.Code != 403 {
		t.Errorf("no caller: %d", rec.Code)
	}
	// The 403 page itself needs its stylesheet, so an identity without rules is enough.
	if rec := serve(t, newWeb(nil), web.AssetPath("app.css"), &identity.Caller{Login: "a@b"}); rec.Code != 200 {
		t.Errorf("caller without rules: %d", rec.Code)
	}
}
