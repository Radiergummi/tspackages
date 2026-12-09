package web_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/web"
)

// readmeCatalog is a fake catalog whose versions have readmes and files.
type readmeCatalog struct {
	*fakeCatalog
	readmes map[string]web.Readme // by name + "@" + version
	files   map[string][]byte     // by name + "@" + version + ":" + path
	failing error                 // returned by Readme when set
	calls   struct{ readme, file atomic.Int64 }
}

func (r *readmeCatalog) Readme(_ context.Context, name, version string) (web.Readme, error) {
	r.calls.readme.Add(1)
	if r.failing != nil {
		return web.Readme{}, r.failing
	}
	if rd, ok := r.readmes[name+"@"+version]; ok {
		return rd, nil
	}
	return web.Readme{}, fmt.Errorf("%w: no readme", resolve.ErrNotFound)
}

func (r *readmeCatalog) ReadmeFile(_ context.Context, name, version, path string) (io.ReadCloser, int64, error) {
	r.calls.file.Add(1)
	if b, ok := r.files[name+"@"+version+":"+path]; ok {
		return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
	}
	return nil, 0, fmt.Errorf("%w: %s", resolve.ErrNotFound, path)
}

var png = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}

func readmeWeb(t *testing.T) (*web.Web, *readmeCatalog) {
	t.Helper()
	cat := &readmeCatalog{fakeCatalog: schemaCatalog(),
		readmes: map[string]web.Readme{
			"acme/schema@2.4.1": {Name: "README.md", Body: []byte("# Schema\n\n![logo](img/a.png) ![evil](x.html) [guide](docs/guide.md)\n\n<script>alert(1)</script>\n\n" +
				"![svg](img/a.svg) ![jpeg](img/b.JPEG) ![spaced](<a b/c d.png>) ![huge](huge.png) ![noext](noext) ![gone](img/missing.png)\n")},
			"acme/schema@2.4.0": {Name: "README.md", Body: []byte("# Older\n")},
			"acme/app@1.0.0":    {Name: "README.rst", Body: []byte("App\n===\n<b>")},
		},
		files: map[string][]byte{
			"acme/schema@2.4.1:img/a.png":   png,
			"acme/schema@2.4.1:img/a.svg":   []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
			"acme/schema@2.4.1:x.html":      []byte("<script>alert(1)</script>"),
			"acme/schema@2.4.1:huge.png":    bytes.Repeat([]byte{1}, 5<<20+1),
			"other/secret@9.0.0:img/a.png":  png,
			"acme/schema@2.4.1:noext":       png,
			"acme/schema@2.4.1:img/b.JPEG":  png,
			"acme/schema@2.4.1:a b/c d.png": png,
			// In the package, but not in its readme.
			"acme/schema@2.4.1:img/unlisted.png": png,
		},
	}
	sec := catalogSection("composer", cat)
	sec.Title, sec.Client, sec.Use = "Composer", "Composer", composerUse
	return catalogWeb(t, web.Options{}, sec), cat
}

func TestPackageShowsReadme(t *testing.T) {
	w, _ := readmeWeb(t)
	rec := serve(t, w, "/packages/composer/acme/schema", acme)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	_, article, ok := strings.Cut(body, `<article class="readme">`)
	if !ok {
		t.Fatalf("no readme:\n%s", body)
	}
	article, _, _ = strings.Cut(article, "</article>")
	for _, want := range []string{"<h2>Schema</h2>", `src="/packages/composer/acme/schema?version=2.4.1&amp;file=img%2Fa.png"`, "guide"} {
		if !strings.Contains(article, want) {
			t.Errorf("readme lacks %q:\n%s", want, article)
		}
	}
	for _, bad := range []string{"<script", "x.html", `href="docs/guide.md"`} {
		if strings.Contains(article, bad) {
			t.Errorf("readme contains %q:\n%s", bad, article)
		}
	}
	// The readme's own top heading moves down: the page keeps one h1.
	if n := strings.Count(body, "<h1"); n != 1 {
		t.Errorf("%d h1 elements on the page", n)
	}
	if !strings.Contains(body, `<a href="/packages/composer/acme/schema" aria-current="true">`) || !strings.Contains(body, "Readme") {
		t.Error("readme is not the default tab")
	}
	if !strings.Contains(body, `href="/packages/composer/acme/schema?tab=versions"`) {
		t.Error("the versions tab has no address of its own")
	}
	versions := serve(t, w, "/packages/composer/acme/schema?tab=versions", acme).Body.String()
	if strings.Contains(versions, `<article class="readme">`) || !strings.Contains(versions, `<ul class="versions all">`) {
		t.Error("the versions tab shows the readme, or no versions")
	}
}

func TestVersionShowsItsOwnReadme(t *testing.T) {
	w, _ := readmeWeb(t)
	body := serve(t, w, "/packages/composer/acme/schema?version=2.4.0", acme).Body.String()
	if !strings.Contains(body, "<h3>Older</h3>") || strings.Contains(body, "Schema</h3>") || strings.Count(body, "<h1") != 1 {
		t.Errorf("the version page does not show that version's readme:\n%s", body)
	}
	rst := serve(t, w, "/packages/composer/acme/app?version=1.0.0", acme).Body.String()
	if !strings.Contains(rst, "<pre>App\n===\n&lt;b&gt;</pre>") {
		t.Errorf("a readme that isn't Markdown is not shown as text:\n%s", rst)
	}
}

func TestReadmeRenderedOncePerVersion(t *testing.T) {
	w, cat := readmeWeb(t)
	for range 3 {
		serve(t, w, "/packages/composer/acme/schema", acme)
	}
	if n := cat.calls.readme.Load(); n != 1 {
		t.Errorf("the readme was read %d times for three views", n)
	}
	// A package without one isn't asked again either.
	for range 3 {
		serve(t, w, "/packages/composer/acme/webhooks", acme)
	}
	if n := cat.calls.readme.Load(); n != 2 {
		t.Errorf("a missing readme was looked up %d times", n-1)
	}
}

func TestReadmeMissingShowsVersions(t *testing.T) {
	w, _ := readmeWeb(t)
	rec := serve(t, w, "/packages/composer/acme/webhooks", acme)
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, `<article class="readme">`) || strings.Contains(body, ">Readme") {
		t.Errorf("code %d; a package without a readme shows a readme tab or article", rec.Code)
	}
	if !strings.Contains(body, `<ul class="versions all">`) {
		t.Error("without a readme the versions are not the default tab")
	}
}

func TestReadmeImageServed(t *testing.T) {
	w, _ := readmeWeb(t)
	for path, ctype := range map[string]string{"img/a.png": "image/png", "img/a.svg": "image/svg+xml", "img/b.JPEG": "image/jpeg", "a b/c d.png": "image/png"} {
		rec := serve(t, w, "/packages/composer/acme/schema?version=2.4.1&file="+strings.ReplaceAll(strings.ReplaceAll(path, "/", "%2F"), " ", "%20"), acme)
		if rec.Code != 200 {
			t.Errorf("%s: code %d", path, rec.Code)
			continue
		}
		h := rec.Header()
		if h.Get("Content-Type") != ctype || h.Get("Content-Security-Policy") != "default-src 'none'; sandbox" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "private, max-age=3600" {
			t.Errorf("%s: headers %v", path, h)
		}
		if rec.Body.Len() == 0 {
			t.Errorf("%s: empty body", path)
		}
	}
}

func TestReadmeImageRules(t *testing.T) {
	w, cat := readmeWeb(t)
	missing := serve(t, w, "/packages/composer/other/nope", acme).Body.String()
	for _, q := range []string{
		"version=2.4.1&file=x.html", "version=2.4.1&file=noext", "version=2.4.1&file=..%2Fx.png", "version=2.4.1&file=%2Fetc%2Fx.png",
		"version=2.4.1&file=img%2F..%2F..%2Fx.png", "version=2.4.1&file=huge.png", "version=9.9.9&file=img%2Fa.png", "version=2.4.1&file=img%2Fmissing.png",
		"version=2.4.1&file=img%2Fa.png%00.html", "version=2.4.1&file=.png",
	} {
		rec := serve(t, w, "/packages/composer/acme/schema?"+q, acme)
		if rec.Code != 404 {
			t.Errorf("%s: code %d, want 404", q, rec.Code)
		}
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "image/") {
			t.Errorf("%s: served as an image", q)
		}
	}
	// A file without a version names no image: it is the package's page.
	if rec := serve(t, w, "/packages/composer/acme/schema?file=img%2Fa.png", acme); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("file without a version: code %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	before := cat.calls.file.Load()
	rec := serve(t, w, "/packages/composer/other/secret?version=9.0.0&file=img%2Fa.png", acme)
	if rec.Code != 404 || rec.Body.String() != missing {
		t.Errorf("an image of a package the caller may not read: code %d, or a body unlike the plain 404", rec.Code)
	}
	if cat.calls.file.Load() != before {
		t.Error("the catalog was asked for a file of a package the caller may not read")
	}
}

func TestCatalogWithoutReadmes(t *testing.T) {
	rec := serve(t, schemaWeb(t, schemaCatalog()), "/packages/composer/acme/schema", acme)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), ">Readme") || !strings.Contains(rec.Body.String(), `<ul class="versions all">`) {
		t.Errorf("code %d; a catalog without readmes should default to the versions tab", rec.Code)
	}
	if rec := serve(t, schemaWeb(t, schemaCatalog()), "/packages/composer/acme/schema?version=2.4.1&file=img%2Fa.png", acme); rec.Code != 404 {
		t.Errorf("image from a catalog without readmes: code %d", rec.Code)
	}
}
