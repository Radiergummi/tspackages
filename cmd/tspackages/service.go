package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/pires/go-proxyproto"
	"github.com/radiergummi/tspackages/internal/config"
	"tailscale.com/tsnet"
)

// listen returns the registry's HTTPS listener and the name it serves:
// the node's own :443, or, with tailscale.service set, the Service's :443.
//
// tsnet serves a Service through a loopback listener, so a connection's own
// remote address is tsnet's. It sends a PROXY protocol header with the
// caller's tailnet address first, which proxied makes the connection's
// RemoteAddr: the WhoIs lookup then runs on that address against this node,
// as it does without a Service.
func listen(srv *tsnet.Server, cfg *config.Config) (net.Listener, string, error) {
	if cfg.Tailscale.Service == "" {
		ln, err := srv.ListenTLS("tcp", ":443")
		return ln, cfg.Tailscale.Hostname, err
	}
	sl, err := srv.ListenService(cfg.Tailscale.Service, tsnet.ServiceModeTCP{
		Port:                 443,
		TerminateTLS:         true,
		PROXYProtocolVersion: 2,
	})
	if err != nil {
		return nil, "", fmt.Errorf("serve %s: %w", cfg.Tailscale.Service, err)
	}
	return proxied(sl), sl.FQDN, nil
}

// proxied requires every connection on ln to open with a PROXY protocol
// header naming a TCP caller, and reports that caller as its RemoteAddr. A
// connection without one fails its first read, so it is never served with
// the proxy's own address.
func proxied(ln net.Listener) net.Listener {
	return &proxyproto.Listener{
		Listener: ln,
		ConnPolicy: func(proxyproto.ConnPolicyOptions) (proxyproto.Policy, error) {
			return proxyproto.REQUIRE, nil
		},
		ValidateHeader:    requireCaller,
		ReadHeaderTimeout: 10 * time.Second,
	}
}

var errNoCaller = errors.New("PROXY header names no TCP caller")

func requireCaller(h *proxyproto.Header) error {
	if !h.Command.IsProxy() || !h.TransportProtocol.IsStream() || h.SourceAddr == nil {
		return errNoCaller
	}
	return nil
}

// terminatedTLS marks every request as received over TLS for name, as it was:
// tsnet terminated it before the Service's loopback listener. Handlers build
// client URLs from r.TLS, and would otherwise hand out http:// URLs that
// nothing serves.
func terminatedTLS(name string, h http.Handler) http.Handler {
	state := &tls.ConnectionState{HandshakeComplete: true, ServerName: name}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.TLS = state
		h.ServeHTTP(w, r)
	})
}
