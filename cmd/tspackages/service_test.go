package main

import (
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/pires/go-proxyproto"
)

// serveProxied serves h on proxied(ln) for the test and returns ln's address.
func serveProxied(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = hs.Serve(proxied(ln)) }()
	t.Cleanup(func() { hs.Close() })
	return ln.Addr().String()
}

// request sends a GET after header (nil: none) and returns the response's
// first line, or "" if the connection closed without one.
func request(t *testing.T, addr string, header *proxyproto.Header) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if header != nil {
		if _, err := header.WriteTo(c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); err != nil {
		return ""
	}
	b, _ := io.ReadAll(c)
	line, _, _ := strings.Cut(string(b), "\r\n")
	return line
}

func header(cmd proxyproto.ProtocolVersionAndCommand, src string) *proxyproto.Header {
	ap := netip.MustParseAddrPort(src)
	return &proxyproto.Header{
		Version:           2,
		Command:           cmd,
		TransportProtocol: proxyproto.TCPv4,
		SourceAddr:        net.TCPAddrFromAddrPort(ap),
		DestinationAddr:   &net.TCPAddr{IP: net.IPv4(100, 100, 1, 1), Port: 443},
	}
}

// The caller's tailnet address from the PROXY header is what the handler, and
// so the WhoIs lookup, sees as RemoteAddr.
func TestProxiedRemoteAddrIsTheCaller(t *testing.T) {
	seen := make(chan string, 1)
	addr := serveProxied(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.RemoteAddr
	}))
	if got := request(t, addr, header(proxyproto.PROXY, "100.64.0.5:41641")); got != "HTTP/1.1 200 OK" {
		t.Fatalf("response %q", got)
	}
	if got := <-seen; got != "100.64.0.5:41641" {
		t.Fatalf("RemoteAddr = %q, want the PROXY source", got)
	}
}

// Without a header, or with a LOCAL one (no caller address), no request is
// served: the connection would otherwise carry the proxy's loopback address.
func TestProxiedRefusesConnectionsWithoutACaller(t *testing.T) {
	served := make(chan struct{}, 2)
	addr := serveProxied(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served <- struct{}{}
	}))
	for name, h := range map[string]*proxyproto.Header{
		"no header":    nil,
		"LOCAL header": header(proxyproto.LOCAL, "127.0.0.1:1"),
	} {
		if got := request(t, addr, h); got != "" {
			t.Errorf("%s: response %q, want the connection closed", name, got)
		}
	}
	select {
	case <-served:
		t.Fatal("a request without a caller address reached the handler")
	default:
	}
}

// Requests through the Service arrived over TLS that tsnet terminated, so
// handlers must see them as TLS: they build client URLs with https from it.
func TestTerminatedTLSMarksRequests(t *testing.T) {
	seen := make(chan *http.Request, 1)
	addr := serveProxied(t, terminatedTLS("registry.example.ts.net", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r
	})))
	if got := request(t, addr, header(proxyproto.PROXY, "100.64.0.5:41641")); got != "HTTP/1.1 200 OK" {
		t.Fatalf("response %q", got)
	}
	r := <-seen
	if r.TLS == nil || !r.TLS.HandshakeComplete || r.TLS.ServerName != "registry.example.ts.net" {
		t.Fatalf("r.TLS = %+v, want the Service's terminated TLS", r.TLS)
	}
}
