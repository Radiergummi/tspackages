package web_test

import (
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/ecosystem"
	"github.com/radiergummi/tspackages/internal/ecosystem/composer"
	"github.com/radiergummi/tspackages/internal/ecosystem/maven"
	"github.com/radiergummi/tspackages/internal/ecosystem/npm"
	"github.com/radiergummi/tspackages/internal/ecosystem/pypi"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/web"
)

// previewWeb has every ecosystem whose section the web tests can import.
func previewWeb() *web.Web {
	return web.New(web.Options{
		Hostname:   "preview",
		Capability: "example.com/cap/tspackages",
		Ecosystems: []ecosystem.Ecosystem{named("composer"), named("pypi"), named("npm"), named("maven")},
		Sources: []web.StatusSource{fakeSource{
			{Name: "repos https://github.com/acme/schema.git", Ecosystem: "composer", OK: true, Detail: "last sync 2026-12-09T07:29:43Z"},
			{Name: "packagist", Ecosystem: "composer", OK: true, Detail: "no upstream fetch has failed"},
			{Name: "hosted", Ecosystem: "npm", OK: false, Detail: "store unreachable"},
		}},
		Sections: []web.Section{
			withCatalog(composer.StatusSection(nil, nil, nil), previewComposer), pypi.StatusSection(nil, nil),
			withCatalog(npm.StatusSection(nil), previewNPM), maven.StatusSection(nil),
		},
	})
}

func withCatalog(s web.Section, c web.Catalog) web.Section {
	s.Catalog = c
	return s
}

func ago(d time.Duration) time.Time { return time.Now().Add(-d) }

var previewComposer = &fakeCatalog{pkgs: []web.Package{
	{Name: "acme/schema", Description: "Shared schema definitions for Acme services.", Latest: "2.4.1", Updated: ago(3 * 24 * time.Hour), Source: "repos", SourceType: "git"},
	{Name: "acme/webhooks", Description: "Signed webhook delivery and verification.", Latest: "1.2.0", Updated: ago(15 * 24 * time.Hour), Source: "repos", SourceType: "git"},
	{Name: "acme/laravel-audit", Description: "Audit log middleware for Laravel applications.", Latest: "0.9.3", Updated: ago(50 * 24 * time.Hour), Source: "hosted", SourceType: "storage"},
	{Name: "acme/twice", Withheld: "declared by several remotes"},
}}

var previewNPM = &fakeCatalog{pkgs: []web.Package{
	{Name: "@acme/ui", Description: "Vue components and design tokens.", Latest: "5.1.0", Updated: ago(20 * time.Hour), Keywords: []string{"vue", "schema"}},
	{Name: "@acme/eslint-config", Description: "Lint rules shared by the front-end repositories.", Latest: "3.0.2", Updated: ago(5 * 24 * time.Hour)},
	{Name: "@acme/api-client", Latest: "2.8.0"},
}}

// TestPreview serves the pages with fake data for a browser. It runs only
// when TSP_WEB_PREVIEW holds a listen address:
//
//	TSP_WEB_PREVIEW=127.0.0.1:8377 go test ./internal/web -run '^TestPreview$' -timeout 0
func TestPreview(t *testing.T) {
	addr := os.Getenv("TSP_WEB_PREVIEW")
	if addr == "" {
		t.Skip("TSP_WEB_PREVIEW is not set")
	}
	mux := http.NewServeMux()
	w := previewWeb()
	w.Mount(mux)
	w.Refresh(t.Context())
	caller := reader()
	caller.NodeName = "preview"
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("serving on http://%s", ln.Addr())
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(rw, r.WithContext(identity.WithCaller(r.Context(), *caller)))
	})}
	t.Fatal(srv.Serve(ln))
}
