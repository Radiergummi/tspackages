package githubapp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/upstream"
)

var apiKey = func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}()

var apiKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(apiKey)}))

// apiApp is App 123's installation 7 at the API root base, reached through c.
func apiApp(t *testing.T, c *upstream.Client, base string, clk *clock) *App {
	t.Helper()
	a, err := New(Options{ClientID: "123", InstallationID: 7, PrivateKey: apiKeyPEM, BaseURL: base, Client: c, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// clientFor is an upstream client allowed to reach rawURL's host.
func clientFor(rawURL string) *upstream.Client {
	u, _ := url.Parse(rawURL)
	return upstream.New(upstream.Options{FetchHosts: []string{u.Hostname()}, AllowPrivateForTesting: true})
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClock() *clock { return &clock{t: time.Unix(1_700_000_000, 0).UTC()} }

// fakeAPI serves token POSTs and delegates everything else to h.
type fakeAPI struct {
	*httptest.Server
	mu       sync.Mutex
	posts    int
	jwts     []string
	perms    []map[string]string // each token request's permissions
	lifetime time.Duration
	clk      *clock
}

func newFakeAPI(t *testing.T, clk *clock, h http.HandlerFunc) *fakeAPI {
	t.Helper()
	f := &fakeAPI{clk: clk, lifetime: time.Hour}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens" {
			f.mu.Lock()
			f.posts++
			n := f.posts
			f.jwts = append(f.jwts, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			var body struct {
				Permissions map[string]string `json:"permissions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.perms = append(f.perms, body.Permissions)
			exp := clk.now().Add(f.lifetime)
			f.mu.Unlock()
			w.Header().Set("X-Ratelimit-Remaining", "4999")
			w.Header().Set("X-Ratelimit-Reset", "1700003600")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"token":      "tok-" + string(rune('0'+n)),
				"expires_at": exp.Format(time.RFC3339),
			})
			return
		}
		h(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAPI) postCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.posts
}

func (f *fakeAPI) app(t *testing.T, clk *clock) *App {
	t.Helper()
	return apiApp(t, clientFor(f.URL), f.URL+"/", clk)
}

func TestJWT(t *testing.T) {
	clk := newClock()
	f := newFakeAPI(t, clk, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"total_count":0,"repositories":[]}`))
	})
	a := f.app(t, clk)
	if _, err := a.Repositories(t.Context()); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(f.jwts[0], ".")
	if len(parts) != 3 {
		t.Fatalf("jwt = %q", f.jwts[0])
	}
	dec := func(s string) []byte {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if got := string(dec(parts[0])); got != `{"alg":"RS256","typ":"JWT"}` {
		t.Errorf("header = %s", got)
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(dec(parts[1]), &claims); err != nil {
		t.Fatal(err)
	}
	now := clk.now().Unix()
	if claims.Iss != "123" || claims.Iat != now-60 || claims.Exp != now+540 {
		t.Errorf("claims = %+v (now %d)", claims, now)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&apiKey.PublicKey, crypto.SHA256, sum[:], dec(parts[2])); err != nil {
		t.Errorf("signature: %v", err)
	}
}

// The listing and asset calls use tokens narrowed to what they need.
func TestAPITokensNarrowed(t *testing.T) {
	clk := newClock()
	f := newFakeAPI(t, clk, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"repositories":[]}`))
	})
	if _, err := f.app(t, clk).Repositories(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	want := map[string]string{"contents": "read", "metadata": "read"}
	if len(f.perms) != 1 || !maps.Equal(f.perms[0], want) {
		t.Fatalf("token permissions = %v, want %v", f.perms, want)
	}
}

// The token endpoint answers with rate-limit headers; recording them must not
// deadlock the renewal, and RateLimit must not wait on it.
func TestTokenFetchWithRateHeadersDoesNotDeadlock(t *testing.T) {
	clk := newClock()
	f := newFakeAPI(t, clk, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"repositories":[]}`))
	})
	a := f.app(t, clk)
	done := make(chan error, 1)
	go func() {
		_, err := a.Repositories(t.Context())
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("token fetch deadlocked")
	}
	if rem, _ := a.RateLimit(); rem != 4999 {
		t.Errorf("remaining = %d", rem)
	}
}

func TestInstallationTokenCached(t *testing.T) {
	clk := newClock()
	f := newFakeAPI(t, clk, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"repositories":[]}`))
	})
	a := f.app(t, clk)
	for range 2 {
		if _, err := a.Repositories(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.postCount(); n != 1 {
		t.Fatalf("posts = %d, want 1", n)
	}
	clk.advance(time.Hour - 4*time.Minute)
	if _, err := a.Repositories(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := f.postCount(); n != 2 {
		t.Fatalf("posts = %d, want 2", n)
	}
}

func TestTokenRenewedOnce401(t *testing.T) {
	clk := newClock()
	var mu sync.Mutex
	var seen []string
	reject := 1
	f := newFakeAPI(t, clk, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		rej := reject > 0
		if rej {
			reject--
		}
		mu.Unlock()
		if rej {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"repositories":[{"id":1,"full_name":"o/r"}]}`))
	})
	a := f.app(t, clk)
	repos, err := a.Repositories(t.Context())
	if err != nil || len(repos) != 1 {
		t.Fatalf("repos = %v, err = %v", repos, err)
	}
	mu.Lock()
	ok := f.postCount() == 2 && len(seen) == 2 && seen[0] != seen[1]
	mu.Unlock()
	if !ok {
		t.Fatalf("posts = %d, seen = %v", f.postCount(), seen)
	}
	mu.Lock()
	reject = 2
	mu.Unlock()
	clk.advance(2 * time.Hour)
	if _, err := a.Repositories(t.Context()); err == nil {
		t.Fatal("want error after a second 401")
	}
}

func TestTokenNeverInErrors(t *testing.T) {
	clk := newClock()
	f := newFakeAPI(t, clk, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom "+r.Header.Get("Authorization"), http.StatusInternalServerError)
	})
	a := f.app(t, clk)
	_, err := a.Repositories(t.Context())
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "tok-") || strings.Contains(err.Error(), "Bearer") {
		t.Errorf("error leaks the token: %v", err)
	}
	_, _, err = a.OpenAsset(t.Context(), Repo{FullName: "o/r"}, 5, 10)
	if err == nil || strings.Contains(err.Error(), "tok-") {
		t.Errorf("OpenAsset error = %v", err)
	}
	// A failing token request carries neither the JWT nor a token.
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope "+r.Header.Get("Authorization"), http.StatusForbidden)
	}))
	defer g.Close()
	b := apiApp(t, clientFor(g.URL), g.URL, clk)
	_, err = b.Repositories(t.Context())
	if err == nil || strings.Contains(err.Error(), "eyJ") || strings.Contains(err.Error(), "Bearer") {
		t.Errorf("token error = %v", err)
	}
}

// TestAuthFailedMarksTokenExchange: only a failed token exchange is
// ErrAuthFailed; a failing API call after it is not.
func TestAuthFailedMarksTokenExchange(t *testing.T) {
	clk := newClock()
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad credentials", http.StatusUnauthorized)
	}))
	defer g.Close()
	b := apiApp(t, clientFor(g.URL), g.URL, clk)
	if b.InstallationID() != 7 {
		t.Errorf("InstallationID() = %d", b.InstallationID())
	}
	if _, err := b.Repositories(t.Context()); !errors.Is(err, ErrAuthFailed) {
		t.Errorf("failed token exchange: %v", err)
	}
	f := newFakeAPI(t, clk, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	if _, err := f.app(t, clk).Repositories(t.Context()); err == nil || errors.Is(err, ErrAuthFailed) {
		t.Errorf("failed API call: %v", err)
	}
}

func TestParseKey(t *testing.T) {
	der8, err := x509.MarshalPKCS8PrivateKey(apiKey)
	if err != nil {
		t.Fatal(err)
	}
	p8 := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der8})
	for name, p := range map[string]string{"pkcs1": apiKeyPEM, "pkcs8": string(p8)} {
		k, err := parseKey(p)
		if err != nil || !k.Equal(apiKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := parseKey("not pem"); err == nil {
		t.Error("want error")
	}
}
