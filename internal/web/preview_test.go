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

// named is a mounted ecosystem that serves nothing.
type named string

func (n named) Name() string       { return string(n) }
func (named) Mount(*http.ServeMux) {}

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
			composer.StatusSection(nil, nil, nil), pypi.StatusSection(nil, nil), npm.StatusSection(nil), maven.StatusSection(nil),
		},
	})
}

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
	previewWeb().Mount(mux)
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
