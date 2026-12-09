// Package upstream is the only way the server fetches from upstream
// registries. It is the SSRF and credential-leak boundary: requests go only to
// allowlisted hosts, never to internal addresses, and credentials are sent
// only to the exact host they were configured for.
package upstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/radiergummi/tspackages/internal/config"
	"github.com/radiergummi/tspackages/internal/digest"
	"github.com/radiergummi/tspackages/internal/resolve"
)

var (
	ErrHostNotAllowed   = errors.New("upstream host not allowed")
	ErrForbiddenAddress = errors.New("upstream address forbidden")
	ErrTooLarge         = errors.New("upstream response too large")
	ErrDigestMismatch   = errors.New("upstream digest mismatch")
	ErrUserinfo         = errors.New("upstream url must not contain userinfo")
	ErrSchemeNotAllowed = errors.New("upstream scheme not allowed")
	ErrTailnetDialer    = errors.New("upstream tailnet host has no tailnet dialer")
)

const (
	defaultTimeout = 30 * time.Second
	maxRedirects   = 5
)

// redactURL drops query, fragment and userinfo so errors and logs cannot leak
// tokens carried in them.
func redactURL(u *url.URL) string {
	c := *u
	c.RawQuery, c.ForceQuery, c.Fragment, c.RawFragment, c.User = "", false, "", "", nil
	return c.String()
}

// StatusError is returned for non-2xx responses. A 404 also matches
// resolve.ErrNotFound via errors.Is.
type StatusError struct {
	Code int
	URL  string // query string stripped
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("upstream returned status %d for %s", e.Code, e.URL)
}

func (e *StatusError) Is(target error) bool {
	return e.Code == http.StatusNotFound && target == resolve.ErrNotFound
}

type Options struct {
	// FetchHosts is the allowlist. An entry is compared with the URL's
	// hostname, case-insensitively and exactly (no wildcards). An entry
	// written as host:port additionally requires that port.
	FetchHosts []string
	// Credentials are keyed by the exact URL host as configured, including
	// the port if one is part of the URL ("host" or "host:port").
	Credentials map[string]config.Credential
	// TokenSources are keyed like Credentials: each request to the host
	// carries the source's current token as a bearer.
	TokenSources map[string]TokenSource
	// Timeout (default 30s) bounds dialing, the TLS handshake and waiting
	// for response headers. It does not bound the body read: that is limited
	// by the caller's context and, in FetchVerified, by maxBytes.
	Timeout time.Duration
	// AllowPrivateForTesting permits the http scheme and loopback/private
	// addresses. For tests only; never set it from configuration.
	AllowPrivateForTesting bool
	// TailnetHosts are dialled through TailnetDial instead of the system
	// network. Entries match like FetchHosts. The connection's remote address
	// must be in a Tailscale range, else it is closed and refused.
	TailnetHosts []string
	TailnetDial  func(ctx context.Context, network, addr string) (net.Conn, error)
}

// TokenSource returns a bearer token that may change between calls, such as
// a GitHub App installation token.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

type Client struct {
	hosts        []string
	creds        map[string]config.Credential
	tokens       map[string]TokenSource
	allowPrivate bool
	tailnetHosts []string
	tailnetDial  func(ctx context.Context, network, addr string) (net.Conn, error)
	http         *http.Client
}

func New(o Options) *Client {
	c := &Client{
		hosts:        o.FetchHosts,
		allowPrivate: o.AllowPrivateForTesting,
		tailnetHosts: o.TailnetHosts,
		tailnetDial:  o.TailnetDial,
	}
	c.creds = make(map[string]config.Credential, len(o.Credentials))
	for h, cr := range o.Credentials {
		c.creds[strings.ToLower(h)] = cr
	}
	c.tokens = make(map[string]TokenSource, len(o.TokenSources))
	for h, ts := range o.TokenSources {
		c.tokens[strings.ToLower(h)] = ts
	}
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	dialer := &net.Dialer{Timeout: timeout, Control: c.control}
	c.http = &http.Client{
		Transport: &http.Transport{
			// No proxy: it would connect on our behalf and bypass the
			// dial-time address check.
			Proxy:                 nil,
			DialContext:           c.dialContext(dialer),
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   timeout,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          20,
			IdleConnTimeout:       90 * time.Second,
		},
		CheckRedirect: c.checkRedirect,
	}
	return c
}

// dialContext sends tailnet hosts through TailnetDial and everything else
// through dialer, whose control hook checks the resolved address.
func (c *Client) dialContext(dialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !c.isTailnetHost(addr) {
			return dialer.DialContext(ctx, network, addr)
		}
		if c.tailnetDial == nil {
			return nil, fmt.Errorf("%w: %s", ErrTailnetDialer, addr)
		}
		conn, err := c.tailnetDial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		// A tsnet dial bypasses net.Dialer.Control, so check the connection
		// that was actually established.
		// A connection without a remote address is refused.
		remote := conn.RemoteAddr()
		if remote == nil {
			conn.Close()
			return nil, fmt.Errorf("%w: %s has no remote address", ErrForbiddenAddress, addr)
		}
		ap, perr := netip.ParseAddrPort(remote.String())
		if perr != nil || !tailscaleAddr(ap.Addr()) {
			conn.Close()
			return nil, fmt.Errorf("%w: %s", ErrForbiddenAddress, remote)
		}
		return conn, nil
	}
}

// isTailnetHost reports whether addr (host:port) is listed in TailnetHosts,
// by host or by host:port.
func (c *Client) isTailnetHost(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(c.tailnetHosts, func(h string) bool {
		return strings.EqualFold(h, host) || strings.EqualFold(h, addr)
	})
}

// tailscaleAddr reports a Tailscale node address. 4via6 addresses are not
// nodes: they reach the IPv4 networks behind subnet routers.
func tailscaleAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	return cgnat.Contains(a) || (tailscaleV6.Contains(a) && !tailscale4via6.Contains(a))
}

// control runs on the resolved IP right before connecting, so a hostname that
// resolves (or rebinds) to an internal address is refused.
func (c *Client) control(_, address string, _ syscall.RawConn) error {
	if c.allowPrivate {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %q", ErrForbiddenAddress, address)
	}
	if forbiddenAddr(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrForbiddenAddress, ap.Addr())
	}
	return nil
}

func forbiddenAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return forbiddenV4(a)
	}
	b := a.As16()
	switch {
	case nat64LocalUse.Contains(a):
		return true // embedding position varies; block the whole range
	case nat64.Contains(a):
		return forbiddenV4(netip.AddrFrom4([4]byte(b[12:])))
	case sixToFour.Contains(a):
		return forbiddenV4(netip.AddrFrom4([4]byte(b[2:6])))
	case v4Translated.Contains(a):
		return forbiddenV4(netip.AddrFrom4([4]byte(b[12:])))
	case v4Compat.Contains(a) && !a.IsUnspecified():
		if forbiddenV4(netip.AddrFrom4([4]byte(b[12:]))) {
			return true
		}
	}
	return documentation6.Contains(a) || documentation6b.Contains(a) || teredo.Contains(a) ||
		discard6.Contains(a) || siteLocal.Contains(a) || nonUnicast(a)
}

func forbiddenV4(a netip.Addr) bool {
	return nonUnicast(a) || thisNetwork.Contains(a) ||
		cgnat.Contains(a) || benchmark.Contains(a) || reserved.Contains(a) ||
		ietfProtocol.Contains(a) || testNet1.Contains(a) || testNet2.Contains(a) ||
		testNet3.Contains(a) || relay6to4.Contains(a)
}

// nonUnicast reports loopback, private, link-local, multicast (which includes
// link- and interface-local multicast) and unspecified addresses.
func nonUnicast(a netip.Addr) bool {
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsMulticast() || a.IsUnspecified()
}

var (
	tailscaleV6     = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	tailscale4via6  = netip.MustParsePrefix("fd7a:115c:a1e0:b1a::/64")
	cgnat           = netip.MustParsePrefix("100.64.0.0/10")
	thisNetwork     = netip.MustParsePrefix("0.0.0.0/8")
	benchmark       = netip.MustParsePrefix("198.18.0.0/15")
	reserved        = netip.MustParsePrefix("240.0.0.0/4") // incl. 255.255.255.255
	ietfProtocol    = netip.MustParsePrefix("192.0.0.0/24")
	testNet1        = netip.MustParsePrefix("192.0.2.0/24")
	testNet2        = netip.MustParsePrefix("198.51.100.0/24")
	testNet3        = netip.MustParsePrefix("203.0.113.0/24")
	relay6to4       = netip.MustParsePrefix("192.88.99.0/24")
	documentation6  = netip.MustParsePrefix("2001:db8::/32")
	documentation6b = netip.MustParsePrefix("3fff::/20")
	siteLocal       = netip.MustParsePrefix("fec0::/10")       // deprecated, but still routable on some networks
	v4Translated    = netip.MustParsePrefix("::ffff:0:0:0/96") // SIIT
	teredo          = netip.MustParsePrefix("2001::/32")
	discard6        = netip.MustParsePrefix("100::/64")
	nat64           = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalUse   = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour       = netip.MustParsePrefix("2002::/16")
	v4Compat        = netip.MustParsePrefix("::/96")
)

func (c *Client) checkURL(u *url.URL) error {
	if u.Scheme != "https" && (u.Scheme != "http" || !c.allowPrivate) {
		return fmt.Errorf("%w: %q", ErrSchemeNotAllowed, u.Scheme)
	}
	if u.User != nil {
		return ErrUserinfo
	}
	if !config.HostAllowed(c.hosts, u) {
		return fmt.Errorf("%w: %s", ErrHostNotAllowed, u.Host)
	}
	return nil
}

func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	if err := c.checkURL(req.URL); err != nil {
		return err
	}
	req.Header.Del("Authorization")
	req.Header.Del("Referer")
	return nil
}

// Allowed reports whether rawURL may be fetched: an allowed scheme, a host in
// FetchHosts and no userinfo. Addresses are still checked when dialling.
func (c *Client) Allowed(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && c.checkURL(u) == nil
}

// Post sends body to rawURL, checked like Get, with header and nothing else:
// the host's credentials and token source are not used. The caller must
// close the response body.
func (c *Client) Post(ctx context.Context, rawURL string, header http.Header, body []byte) (*http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return nil, fmt.Errorf("parse upstream url: %w", err)
	}
	if err := c.checkURL(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, header)
	resp, err := c.http.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			ue.URL = redactURL(u)
		}
		return nil, err
	}
	return resp, nil
}

// Get fetches rawURL. The caller must close the response body.
func (c *Client) Get(ctx context.Context, rawURL string) (*http.Response, error) {
	return c.GetAccept(ctx, rawURL, "")
}

// GetAccept is Get with an Accept header ("" sends none). It adds the
// credentials configured for the URL's exact host.
func (c *Client) GetAccept(ctx context.Context, rawURL, accept string) (*http.Response, error) {
	if accept == "" {
		return c.GetWith(ctx, rawURL, nil)
	}
	return c.GetWith(ctx, rawURL, http.Header{"Accept": {accept}})
}

// GetWith is Get with request headers, such as If-None-Match. An
// Authorization among them is not sent: only the client's own credentials
// for the host are.
func (c *Client) GetWith(ctx context.Context, rawURL string, header http.Header) (*http.Response, error) {
	req, err := c.newGet(ctx, rawURL, header)
	if err != nil {
		return nil, err
	}
	return c.Do(req)
}

// newGet builds a checked GET request with header, less any Authorization,
// carrying the host's configured credentials.
func (c *Client) newGet(ctx context.Context, rawURL string, header http.Header) (*http.Request, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		// The parse error quotes the whole URL; keep only its cause.
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return nil, fmt.Errorf("parse upstream url: %w", err)
	}
	if err := c.checkURL(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, header)
	req.Header.Del("Authorization")
	if ts, ok := c.tokens[strings.ToLower(u.Host)]; ok {
		tok, err := ts.Token(ctx)
		if err != nil {
			return nil, fmt.Errorf("token for %s: %w", u.Host, err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	} else if cr, ok := c.creds[strings.ToLower(u.Host)]; ok {
		switch {
		case cr.Bearer != "":
			req.Header.Set("Authorization", "Bearer "+cr.Bearer)
		case cr.Username != "" || cr.Password != "":
			req.SetBasicAuth(cr.Username, cr.Password)
		}
	}
	return req, nil
}

// Do sends req as built: the caller sets its own headers, and the static
// per-host credentials are not added. The URL must pass the scheme, allowlist
// and userinfo checks, and redirects drop Authorization. The caller must close
// the response body.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	if err := c.checkURL(req.URL); err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			// Keep the cause (errors.Is/As) but drop query/userinfo from the text.
			if pu, perr := url.Parse(ue.URL); perr == nil {
				ue.URL = redactURL(pu)
			} else {
				ue.URL = "(unparseable)"
			}
		}
		return nil, err
	}
	return resp, nil
}

// Open fetches rawURL and returns its body as it arrives, with the declared
// size (-1 if unknown). A non-2xx answer is a *StatusError. A declared size
// above maxBytes is ErrTooLarge before anything is read; a body that grows
// beyond maxBytes fails with ErrTooLarge from Read. The caller must close the
// body.
func (c *Client) Open(ctx context.Context, rawURL string, maxBytes int64) (io.ReadCloser, int64, error) {
	body, size, _, err := c.OpenWithHeader(ctx, rawURL, maxBytes)
	return body, size, err
}

// OpenWithHeader is Open that also returns the response headers.
func (c *Client) OpenWithHeader(ctx context.Context, rawURL string, maxBytes int64) (io.ReadCloser, int64, http.Header, error) {
	if maxBytes <= 0 {
		return nil, 0, nil, fmt.Errorf("maxBytes must be positive, got %d", maxBytes)
	}
	req, err := c.newGet(ctx, rawURL, nil)
	if err != nil {
		return nil, 0, nil, err
	}
	return c.OpenRequest(req, maxBytes)
}

// OpenRequest is Do with the status and size handling of Open: a non-2xx
// answer is a *StatusError, a declared size above maxBytes is ErrTooLarge, and
// the body fails with ErrTooLarge from Read once it exceeds maxBytes. It
// returns the declared size and the response headers.
func (c *Client) OpenRequest(req *http.Request, maxBytes int64) (io.ReadCloser, int64, http.Header, error) {
	if maxBytes <= 0 {
		return nil, 0, nil, fmt.Errorf("maxBytes must be positive, got %d", maxBytes)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, 0, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		resp.Body.Close()
		return nil, 0, nil, &StatusError{Code: resp.StatusCode, URL: redactURL(resp.Request.URL)}
	}
	if resp.ContentLength > maxBytes {
		resp.Body.Close()
		return nil, 0, nil, ErrTooLarge
	}
	return &cappedBody{rc: resp.Body, left: maxBytes}, resp.ContentLength, resp.Header, nil
}

// cappedBody fails with ErrTooLarge once more than its limit has been read.
type cappedBody struct {
	rc   io.ReadCloser
	left int64
}

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.left < 0 {
		return 0, ErrTooLarge
	}
	if b.left < math.MaxInt64 && int64(len(p)) > b.left+1 {
		p = p[:b.left+1] // one byte more than allowed detects overflow
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	if b.left < 0 {
		return n + int(b.left), ErrTooLarge
	}
	return n, err
}

func (b *cappedBody) Close() error { return b.rc.Close() }

// FetchVerified downloads at most maxBytes and returns the body with its
// SHA-1 and SHA-256. If wantSHA1 is set and differs (case-insensitively), it
// returns ErrDigestMismatch and no body.
func (c *Client) FetchVerified(ctx context.Context, rawURL, wantSHA1 string, maxBytes int64) (body []byte, sha1Hex, sha256Hex string, err error) {
	rc, _, err := c.Open(ctx, rawURL, maxBytes)
	if err != nil {
		return nil, "", "", err
	}
	defer rc.Close()
	body, err = io.ReadAll(rc)
	if err != nil {
		return nil, "", "", err
	}
	sha1Hex, sha256Hex = digest.Of(body)
	if wantSHA1 != "" && !strings.EqualFold(sha1Hex, wantSHA1) {
		return nil, "", "", fmt.Errorf("%w: sha1 want %s, got %s", ErrDigestMismatch, wantSHA1, sha1Hex)
	}
	return body, sha1Hex, sha256Hex, nil
}
