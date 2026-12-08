//go:build tailnet

package testutil

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tailcfg/nodecap"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

// StartControl runs an in-process control server with its own DERP and STUN
// servers and returns it, stopped at the end of the test.
func StartControl(t *testing.T) *testcontrol.Server {
	t.Helper()
	netns.SetEnabled(false) // as tsnet's own tests do
	t.Cleanup(func() { netns.SetEnabled(true) })
	control := &testcontrol.Server{
		DERPMap:        integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain: "tail-scale.ts.net",
		Logf:           logger.Discard,
	}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)
	return control
}

// Node returns an ephemeral tsnet server for control, keeping its state in
// memory and in dir.
func Node(control *testcontrol.Server, hostname, dir string) *tsnet.Server {
	return &tsnet.Server{
		Dir:        dir,
		ControlURL: control.HTTPTestServer.URL,
		Hostname:   hostname,
		Store:      new(mem.Store),
		Ephemeral:  true,
		Logf:       logger.Discard,
	}
}

// StartNode brings a Node up and closes it at the end of the test.
func StartNode(ctx context.Context, t *testing.T, control *testcontrol.Server, hostname string) *tsnet.Server {
	t.Helper()
	s := Node(control, hostname, filepath.Join(t.TempDir(), hostname))
	t.Cleanup(func() { s.Close() })
	if _, err := s.Up(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

// HostService lets host serve the Tailscale Service name (svc:<name>) at the
// address vip, and clients reach it by name, as tsnet's own tests set it up
// through control: the service-host node capability, a route for vip, a tag
// on host, clients accepting routes, and a DNS record for the Service. It
// returns once host sees its tag and capability, so ListenService may run.
// It returns errors rather than failing the test, so it may run on any
// goroutine.
func HostService(ctx context.Context, control *testcontrol.Server, host *tsnet.Server, name, vip string, clients ...*tsnet.Server) error {
	lc, err := host.LocalClient()
	if err != nil {
		return err
	}
	st, err := lc.StatusWithoutPeers(ctx)
	if err != nil {
		return err
	}
	nodeKey := st.Self.PublicKey
	svc := tailcfg.ServiceName(name)
	ips, err := json.Marshal(tailcfg.ServiceIPMappings{svc: {netip.MustParseAddr(vip)}})
	if err != nil {
		return err
	}
	caps := tailcfg.NodeCapMap{}
	for k, v := range st.Self.CapMap {
		caps[k] = v
	}
	caps[nodecap.ServiceHost] = []tailcfg.RawMessage{tailcfg.RawMessage(ips)}
	control.SetNodeCapMap(nodeKey, caps)
	control.SetSubnetRoutes(nodeKey, []netip.Prefix{netip.MustParsePrefix(vip + "/32")})
	n := control.Node(nodeKey)
	n.Tags = append(n.Tags, "tag:registry")
	control.UpdateNode(n)
	for _, c := range clients {
		clc, err := c.LocalClient()
		if err != nil {
			return err
		}
		if _, err := clc.EditPrefs(ctx, &ipn.MaskedPrefs{RouteAllSet: true, Prefs: ipn.Prefs{RouteAll: true}}); err != nil {
			return err
		}
	}
	control.AddDNSRecords(tailcfg.DNSRecord{Name: svc.WithoutPrefix() + "." + control.MagicDNSDomain, Value: vip})

	for {
		st, err := lc.StatusWithoutPeers(ctx)
		if err != nil {
			return err
		}
		if st.Self.Tags != nil && st.Self.Tags.Len() > 0 && st.Self.CapMap.Contains(nodecap.ServiceHost) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("host never saw its tag and service-host capability: %w", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}
