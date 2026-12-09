package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/config"
)

type mintRequest struct {
	Repositories []string          `json:"repositories"`
	Permissions  map[string]string `json:"permissions"`
}

// fakeGitHubAPI mints "ghs_minted" for installation 7 and records each
// request. Anything else goes to other, if given.
func fakeGitHubAPI(t *testing.T, other ...http.HandlerFunc) (Hooks, *config.Config, chan mintRequest) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	reqs := make(chan mintRequest, 64)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/installations/7/access_tokens" {
			if len(other) > 0 {
				other[0](w, r)
				return
			}
			http.NotFound(w, r)
			return
		}
		var m mintRequest
		_ = json.NewDecoder(r.Body).Decode(&m)
		reqs <- m
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "ghs_minted", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	t.Cleanup(api.Close)
	cfg := &config.Config{GitHubApp: &config.GitHubApp{ClientID: "Iv1.c", InstallationID: 7, PrivateKey: key}}
	return Hooks{AllowPrivateUpstreams: true, GitHubAPI: api.URL}, cfg, reqs
}

// A git source with github_app: true fetches with an installation token
// narrowed to its own repositories, contents read-only.
func TestGitSourceUsesGitHubAppToken(t *testing.T) {
	h, cfg, reqs := fakeGitHubAPI(t)
	app, err := newGitHubApp(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	rec := filepath.Join(t.TempDir(), "rec")
	script := "#!/bin/sh\ncase \" $* \" in *\" fetch \"*|*\" ls-remote \"*)\n" +
		"  env | grep '^GIT_CONFIG_VALUE_0=' >> " + rec + "\n  exit 1;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	s := config.Source{Name: "g", Type: "git", GitHubApp: true, Remotes: []string{"https://github.com/acme/schema.git"}}
	ms, _, err := sourceMirrors(s, filepath.Join(t.TempDir(), "g"), t.TempDir(), mirrorSet{}, app, h, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	_ = ms[0].Sync(context.Background()) // the fake git fails the fetch after recording it
	b, _ := os.ReadFile(rec)
	want := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_minted"))
	if !strings.Contains(string(b), want) {
		t.Fatalf("git fetched without the minted token; env:\n%s", b)
	}
	m := <-reqs
	if strings.Join(m.Repositories, ",") != "schema" || m.Permissions["contents"] != "read" || len(m.Permissions) != 1 {
		t.Fatalf("minted with %+v", m)
	}
}

// A download credential with github_app: true sends an installation token
// that may read metadata only, so it reaches no private repository.
func TestDownloadCredentialUsesGitHubAppToken(t *testing.T) {
	h, cfg, reqs := fakeGitHubAPI(t)
	app, err := newGitHubApp(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	var auth string
	dl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
	}))
	defer dl.Close()
	host := strings.TrimPrefix(dl.URL, "http://")
	s := config.Source{
		Name: "r", Type: "registry", URL: dl.URL, FetchHosts: []string{"127.0.0.1"},
		DownloadCredentials: map[string]config.Credential{host: {GitHubApp: true}},
	}
	c, err := upstreamClient(s, app, h)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get(context.Background(), dl.URL+"/repos/a/b/zipball/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if auth != "Bearer ghs_minted" {
		t.Fatalf("Authorization %q", auth)
	}
	if m := <-reqs; m.Repositories != nil || m.Permissions["metadata"] != "read" || len(m.Permissions) != 1 {
		t.Fatalf("minted with %+v", m)
	}
}
