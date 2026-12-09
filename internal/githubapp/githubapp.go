// Package githubapp acts as one installation of a GitHub App. It mints
// installation tokens, short-lived (one hour) and each narrowed to the
// repositories and permissions it is minted for, and it lists repositories,
// releases and release assets through the REST API. It is the only code that
// mints GitHub App tokens or talks to the GitHub API as an App.
package githubapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/radiergummi/tspackages/internal/upstream"
)

// API is GitHub's REST API, where installation tokens are minted.
const API = "https://api.github.com"

// refreshMargin is how long before its expiry a token is replaced, so no
// request starts with a token about to lapse (git fetches can run long).
const refreshMargin = 10 * time.Minute

// apiPermissions are what the listing and asset calls need, and all their
// tokens are minted with.
var apiPermissions = map[string]string{"contents": "read", "metadata": "read"}

type Options struct {
	// ClientID is the App's client ID (or its numeric App ID), the JWT issuer.
	ClientID       string
	InstallationID int64
	// PrivateKey is the App's PEM private key, PKCS#1 or PKCS#8.
	PrivateKey string
	// BaseURL is the REST API root, such as a GitHub Enterprise Server's
	// https://<host>/api/v3/; empty means API.
	BaseURL string
	// Client makes every request; its allowlist must cover BaseURL.
	Client *upstream.Client
	// Now is the clock; nil means time.Now. Tests set it.
	Now func() time.Time
}

// App is one installation of a GitHub App. It is safe for concurrent use.
type App struct {
	clientID string
	install  int64
	api      *url.URL
	key      *rsa.PrivateKey
	client   *upstream.Client
	now      func() time.Time
	// apiTokens are the tokens of the listing and asset calls.
	apiTokens *TokenSource

	mu        sync.Mutex // guards remaining, reset and pages
	remaining int
	reset     time.Time
	pages     map[string]cachedPage

	onResponse atomic.Pointer[func(status int)]
}

func New(o Options) (*App, error) {
	if o.ClientID == "" || o.InstallationID <= 0 {
		return nil, errors.New("githubapp: client_id and installation_id are required")
	}
	key, err := parseKey(o.PrivateKey)
	if err != nil {
		return nil, err
	}
	base := o.BaseURL
	if base == "" {
		base = API
	}
	api, err := url.Parse(base)
	if err != nil || (api.Scheme != "https" && api.Scheme != "http") || api.Host == "" {
		return nil, errors.New("githubapp: the API URL is not an http(s) URL with a host")
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	a := &App{
		clientID: o.ClientID, install: o.InstallationID, api: api, key: key, client: o.Client, now: now,
		remaining: -1, pages: map[string]cachedPage{},
	}
	a.apiTokens = a.Tokens(nil, apiPermissions)
	return a, nil
}

// InstallationID is the installation the App mints tokens for.
func (a *App) InstallationID() int64 { return a.install }

// parseKey reads an RSA key from PEM. Errors never quote the input.
func parseKey(s string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return nil, errors.New("githubapp: private_key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("githubapp: private_key is not an RSA private key")
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("githubapp: private_key is not an RSA private key")
	}
	return rk, nil
}

// Tokens returns a source of installation tokens narrowed to repositories
// (names without the owner; none means no narrowing by repository) and
// permissions (such as {"contents": "read"}).
func (a *App) Tokens(repositories []string, permissions map[string]string) *TokenSource {
	return &TokenSource{app: a, repos: repositories, perms: permissions}
}

// TokenSource hands out one installation token until it nears its expiry,
// then mints the next. It is safe for concurrent use.
type TokenSource struct {
	app   *App
	repos []string
	perms map[string]string

	mu      sync.Mutex
	token   string
	expires time.Time
}

// Token returns a token valid for at least refreshMargin.
func (s *TokenSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && s.expires.Sub(s.app.now()) > refreshMargin {
		return s.token, nil
	}
	s.token = ""
	tok, exp, err := s.app.mint(ctx, s.repos, s.perms)
	if err != nil {
		return "", err
	}
	s.token, s.expires = tok, exp
	return tok, nil
}

// forget drops tok, which GitHub refused, if it is still the one handed out.
func (s *TokenSource) forget(tok string) {
	s.mu.Lock()
	if s.token == tok {
		s.token = ""
	}
	s.mu.Unlock()
}

func (a *App) mint(ctx context.Context, repos []string, perms map[string]string) (string, time.Time, error) {
	jwt, err := a.jwt(a.now())
	if err != nil {
		return "", time.Time{}, err
	}
	body, err := json.Marshal(struct {
		Repositories []string          `json:"repositories,omitempty"`
		Permissions  map[string]string `json:"permissions,omitempty"`
	}{repos, perms})
	if err != nil {
		return "", time.Time{}, err
	}
	target, err := a.apiURL("/app/installations/"+strconv.FormatInt(a.install, 10)+"/access_tokens", "")
	if err != nil {
		return "", time.Time{}, err
	}
	resp, err := a.client.Post(ctx, target, http.Header{
		"Authorization":        {"Bearer " + jwt},
		"Accept":               {"application/vnd.github+json"},
		"Content-Type":         {"application/json"},
		"X-Github-Api-Version": {"2022-11-28"},
	}, body)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("githubapp: mint installation token: %w", err)
	}
	defer resp.Body.Close()
	a.observe(resp.StatusCode)
	a.noteRate(resp.Header)
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("githubapp: mint installation token: %w", err)
	}
	if resp.StatusCode != http.StatusCreated {
		// GitHub's message names the problem (a missing permission, an
		// unknown repository); it carries no secret.
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		return "", time.Time{}, fmt.Errorf("githubapp: mint installation token: %s: %s", resp.Status, e.Message)
	}
	var r struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(b, &r); err != nil || r.Token == "" {
		return "", time.Time{}, errors.New("githubapp: mint installation token: malformed response")
	}
	return r.Token, r.ExpiresAt, nil
}

// jwt signs the App's JWT (RS256): issued a minute in the past against clock
// drift, expiring after GitHub's maximum of ten minutes.
func (a *App) jwt(now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}{a.clientID, now.Add(-time.Minute).Unix(), now.Add(9 * time.Minute).Unix()})
	if err != nil {
		return "", err
	}
	signing := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("githubapp: sign JWT: %w", err)
	}
	return signing + "." + enc.EncodeToString(sig), nil
}
