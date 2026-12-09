package web_test

import (
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/identity"
)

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
	newWeb(nil).Mount(mux)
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
