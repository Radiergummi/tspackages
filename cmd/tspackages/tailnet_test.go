//go:build tailnet

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/config"
	"github.com/radiergummi/tspackages/internal/testutil"
	"github.com/radiergummi/tspackages/internal/workdir"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
)

// TestRunOverTailnet runs the real startup and shutdown path against an
// in-process control server: credentials leave the environment once they are
// used, the registry listens on :443 while holding the work_dir lock, and a
// cancelled run stops and releases the lock.
func TestRunOverTailnet(t *testing.T) {
	control := testutil.StartControl(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	laptop := testutil.StartNode(ctx, t, control, "laptop")

	root := t.TempDir()
	p := writeConfig(t, root, `      - name: upstream
        type: registry
        url: https://packagist.invalid
        fetch_hosts: [packagist.invalid]
        download_credentials:
          packagist.invalid: {bearer: "${env:TSP_TEST_TOKEN}"}
`)
	t.Setenv("TSP_TEST_TOKEN", "secret")
	t.Setenv("TS_AUTHKEY", "tskey-test")

	nodes := make(chan *tsnet.Server, 1)
	node := func(cfg *config.Config, _ *slog.Logger) *tsnet.Server {
		s := testutil.Node(control, cfg.Tailscale.Hostname, cfg.Tailscale.StateDir)
		nodes <- s
		return s
	}
	runCtx, stopRun := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- run(runCtx, p, quiet, node) }()

	var srv *tsnet.Server
	select {
	case srv = <-nodes:
	case err := <-done:
		t.Fatalf("run stopped before joining the tailnet: %v", err)
	}
	// Up waits for the node run is starting; it is safe to call twice.
	if _, err := srv.Up(ctx); err != nil {
		t.Fatal(err)
	}
	ip4, _ := srv.TailscaleIPs()
	// Serving once a peer can connect to :443.
	for {
		if c, err := laptop.Dial(ctx, "tcp", ip4.String()+":443"); err == nil {
			c.Close()
			break
		}
		select {
		case err := <-done:
			t.Fatalf("run stopped before serving: %v", err)
		case <-ctx.Done():
			t.Fatal("registry never listened on :443")
		case <-time.After(100 * time.Millisecond):
		}
	}

	for _, k := range []string{"TS_AUTHKEY", "TSP_TEST_TOKEN"} {
		if _, ok := os.LookupEnv(k); ok {
			t.Errorf("%s still set while serving", k)
		}
	}
	work := filepath.Join(root, "work")
	if unlock, err := workdir.Lock(ctx, work, 0, quiet); err == nil {
		unlock()
		t.Error("work_dir not locked while serving")
	}

	stopRun()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run after cancel = %v", err)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("run did not stop after cancel")
	}
	unlock, err := workdir.Lock(ctx, work, 0, quiet)
	if err != nil {
		t.Fatalf("work_dir still locked after run returned: %v", err)
	}
	unlock()
}

// TestServiceIdentityOverTailnet checks the assumption the Service listener
// rests on: behind a Tailscale Service, the PROXY header carries the caller's
// tailnet address, and WhoIs on it, against the host's own node, names the
// caller with its app capabilities. Plain TCP: the test control server can't
// issue the Service's TLS certificate.
func TestServiceIdentityOverTailnet(t *testing.T) {
	control := testutil.StartControl(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	const capName = "example.com/cap/tspackages"
	control.SetGlobalAppCaps(tailcfg.PeerCapMap{capName: {`{"read":["*"]}`}})
	host := testutil.StartNode(ctx, t, control, "host")
	laptop := testutil.StartNode(ctx, t, control, "laptop")
	if err := testutil.HostService(ctx, control, host, "svc:registry", "100.100.0.10", laptop); err != nil {
		t.Fatal(err)
	}
	sl, err := host.ListenService("svc:registry", tsnet.ServiceModeTCP{Port: 80, PROXYProtocolVersion: 2})
	if err != nil {
		t.Fatal(err)
	}
	lc, err := host.LocalClient()
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who, err := lc.WhoIs(r.Context(), r.RemoteAddr)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, "%s %v", who.Node.ComputedName, who.CapMap.HasCapability(capName))
	})}
	go func() { _ = hs.Serve(proxied(sl)) }()
	defer hs.Close()

	client := laptop.HTTPClient()
	for {
		resp, err := client.Get("http://" + sl.FQDN + "/")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if got := string(b); resp.StatusCode != http.StatusOK || got != "laptop true" {
				t.Fatalf("status %d, body %q; want the caller laptop with its capability", resp.StatusCode, got)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("Service never answered: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// TestRunServesService runs the real startup path with tailscale.service set:
// the registry advertises the Service and accepts connections on its :443.
func TestRunServesService(t *testing.T) {
	control := testutil.StartControl(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	laptop := testutil.StartNode(ctx, t, control, "laptop")

	root := t.TempDir()
	p := writeConfig(t, root, "")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// The node needs a name of its own: MagicDNS would resolve a node called
	// registry for the Service's name.
	cfg := strings.Replace(string(b), "hostname: registry", "hostname: registry-host", 1)
	b = []byte(strings.Replace(cfg, "capability: example.com/cap/tspackages", "capability: example.com/cap/tspackages\n  service: svc:registry", 1))
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TS_AUTHKEY", "tskey-test")

	// The Service is set up in control once the node is up, before run asks
	// to serve it.
	node := func(cfg *config.Config, _ *slog.Logger) *tsnet.Server {
		s := testutil.Node(control, cfg.Tailscale.Hostname, cfg.Tailscale.StateDir)
		if _, err := s.Up(ctx); err != nil {
			t.Error(err)
			return s
		}
		if err := testutil.HostService(ctx, control, s, "svc:registry", "100.100.0.10", laptop); err != nil {
			t.Error(err)
		}
		return s
	}
	runCtx, stopRun := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- run(runCtx, p, quiet, node) }()

	for {
		if c, err := laptop.Dial(ctx, "tcp", "registry."+control.MagicDNSDomain+":443"); err == nil {
			c.Close()
			break
		}
		select {
		case err := <-done:
			t.Fatalf("run stopped before serving: %v", err)
		case <-ctx.Done():
			t.Fatal("registry never served svc:registry:443")
		case <-time.After(100 * time.Millisecond):
		}
	}
	stopRun()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run after cancel = %v", err)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("run did not stop after cancel")
	}
}
