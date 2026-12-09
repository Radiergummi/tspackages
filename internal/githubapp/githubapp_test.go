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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/upstream"
)

func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	// GitHub hands out PKCS#1 keys ("BEGIN RSA PRIVATE KEY").
	p := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	return k, string(p)
}

type minted struct {
	Repositories []string          `json:"repositories"`
	Permissions  map[string]string `json:"permissions"`
}

// fakeGitHub answers POST /app/installations/42/access_tokens, checking the
// app JWT against pub, and records each request's body.
func fakeGitHub(t *testing.T, pub *rsa.PublicKey, ttl time.Duration) (*httptest.Server, *atomic.Int32, chan minted) {
	t.Helper()
	var n atomic.Int32
	bodies := make(chan minted, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/42/access_tokens" {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			return
		}
		if err := checkJWT(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), pub); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		var b minted
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		bodies <- b
		i := n.Add(1)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token":      fmt.Sprintf("ghs_token%d", i),
			"expires_at": time.Now().Add(ttl).UTC().Format(time.RFC3339),
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &n, bodies
}

// checkJWT verifies an RS256 app JWT: issuer the client ID, issued in the
// past, expiring within GitHub's ten minutes.
func checkJWT(tok string, pub *rsa.PublicKey) error {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return fmt.Errorf("not a JWT")
	}
	var hdr struct{ Alg, Typ string }
	if err := decodePart(parts[0], &hdr); err != nil {
		return err
	}
	if hdr.Alg != "RS256" {
		return fmt.Errorf("alg %q, want RS256", hdr.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		return err
	}
	var c struct {
		Iss      string
		Iat, Exp int64
	}
	if err := decodePart(parts[1], &c); err != nil {
		return err
	}
	now := time.Now().Unix()
	if c.Iss != "Iv1.client" || c.Iat > now || c.Exp <= now || c.Exp-c.Iat > 600 {
		return fmt.Errorf("claims %+v", c)
	}
	return nil
}

func decodePart(s string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func newApp(t *testing.T, srv *httptest.Server, pemKey string) *App {
	t.Helper()
	a, err := New(Options{
		ClientID:       "Iv1.client",
		InstallationID: 42,
		PrivateKey:     pemKey,
		BaseURL:        srv.URL,
		Client:         upstream.New(upstream.Options{FetchHosts: []string{strings.TrimPrefix(srv.URL, "http://")}, AllowPrivateForTesting: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestTokenScopedAndCached(t *testing.T) {
	k, pemKey := testKey(t)
	srv, n, bodies := fakeGitHub(t, &k.PublicKey, time.Hour)
	a := newApp(t, srv, pemKey)
	ts := a.Tokens([]string{"schema", "webhooks"}, map[string]string{"contents": "read"})

	for range 3 {
		tok, err := ts.Token(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if tok != "ghs_token1" {
			t.Fatalf("token %q, want the first one, cached", tok)
		}
	}
	if got := n.Load(); got != 1 {
		t.Fatalf("minted %d tokens, want 1", got)
	}
	b := <-bodies
	if strings.Join(b.Repositories, ",") != "schema,webhooks" || b.Permissions["contents"] != "read" || len(b.Permissions) != 1 {
		t.Fatalf("minted with %+v", b)
	}
}

// Without repositories the request names none, so GitHub doesn't narrow the
// token by repository; the permissions still do.
func TestTokenWithoutRepositories(t *testing.T) {
	k, pemKey := testKey(t)
	srv, _, bodies := fakeGitHub(t, &k.PublicKey, time.Hour)
	if _, err := newApp(t, srv, pemKey).Tokens(nil, map[string]string{"metadata": "read"}).Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b := <-bodies; b.Repositories != nil || b.Permissions["metadata"] != "read" {
		t.Fatalf("minted with %+v", b)
	}
}

// A token is replaced before it expires: within the refresh margin it counts
// as expired.
func TestTokenRefreshedBeforeExpiry(t *testing.T) {
	k, pemKey := testKey(t)
	srv, n, _ := fakeGitHub(t, &k.PublicKey, refreshMargin-time.Minute)
	ts := newApp(t, srv, pemKey).Tokens(nil, map[string]string{"metadata": "read"})
	for i := 1; i <= 2; i++ {
		tok, err := ts.Token(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("ghs_token%d", i); tok != want {
			t.Fatalf("call %d: token %q, want %q", i, tok, want)
		}
	}
	if got := n.Load(); got != 2 {
		t.Fatalf("minted %d tokens, want 2", got)
	}
}

func TestMintFailureNamesTheStatusNotTheKey(t *testing.T) {
	_, pemKey := testKey(t)
	other, _ := testKey(t)
	srv, _, _ := fakeGitHub(t, &other.PublicKey, time.Hour) // rejects our JWT
	_, err := newApp(t, srv, pemKey).Tokens(nil, map[string]string{"metadata": "read"}).Token(context.Background())
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want the 401", err)
	}
	if strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(err.Error(), "eyJ") {
		t.Fatalf("error leaks the key or the JWT: %v", err)
	}
}

func TestNewRejectsBadKeys(t *testing.T) {
	_, pkcs1 := testKey(t)
	k, _ := testKey(t)
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8 := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	for name, tt := range map[string]struct {
		key string
		ok  bool
	}{
		"PKCS#1":  {pkcs1, true},
		"PKCS#8":  {pkcs8, true},
		"not PEM": {"nope", false},
		"garbage": {"-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n", false},
	} {
		_, err := New(Options{ClientID: "Iv1.client", InstallationID: 42, PrivateKey: tt.key, Client: upstream.New(upstream.Options{})})
		if (err == nil) != tt.ok {
			t.Errorf("%s: err = %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "AAAA") {
			t.Errorf("%s: error quotes the key: %v", name, err)
		}
	}
}
