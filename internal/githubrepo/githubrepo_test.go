package githubrepo

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/upstream"
)

type fixedToken string

func (f fixedToken) Token(context.Context) (string, error) { return string(f), nil }

// answer is what the fake API returns for one path.
type answer struct {
	status int // 0 = 200
	body   string
	etag   string
	header http.Header
	wait   time.Duration
}

// fakeAPI serves answers by request URI and records every request.
type fakeAPI struct {
	mu      sync.Mutex
	answers map[string]answer
	seen    []*http.Request
	url     string
}

func newAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{answers: map[string]answer{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.Clone(context.Background()))
		a, ok := f.answers[r.URL.RequestURI()]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		if a.wait > 0 {
			select {
			case <-time.After(a.wait):
			case <-r.Context().Done():
				return
			}
		}
		maps.Copy(w.Header(), a.header)
		if a.etag != "" {
			w.Header().Set("ETag", a.etag)
			if r.Header.Get("If-None-Match") == a.etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		if a.status != 0 {
			w.WriteHeader(a.status)
		}
		_, _ = w.Write([]byte(a.body))
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fakeAPI) set(uri string, a answer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[uri] = a
}

func (f *fakeAPI) requests() []*http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seen)
}

const (
	repoURI         = "/repos/acme/lib"
	releasesURI     = "/repos/acme/lib/releases?per_page=100"
	contributorsURI = "/repos/acme/lib/contributors?per_page=5"

	repoJSON = `{"full_name":"acme/lib","description":"A library","homepage":"https://lib.example.com","default_branch":"main",
		"license":{"spdx_id":"MIT"},"topics":["php","schema"],"pushed_at":"2026-12-01T10:00:00Z","archived":true,"open_issues_count":4,"private":true}`
	releasesJSON = `[{"tag_name":"v1.1.0","name":"One one","body":"## Fixed\n- a bug","draft":false,"published_at":"2026-11-30T09:00:00Z"},
		{"tag_name":"v1.2.0","name":"Draft","body":"soon","draft":true,"published_at":null},
		{"tag_name":"v1.0.0","name":"","body":"","draft":false,"prerelease":true,"published_at":"2026-10-01T09:00:00Z"}]`
	contributorsJSON = `[{"login":"ada","avatar_url":"https://avatars.githubusercontent.com/u/1?v=4"},{"login":"bob","avatar_url":"https://avatars.githubusercontent.com/u/2?v=4"}]`
)

// seeded is an API that has acme/lib.
func seeded(t *testing.T) *fakeAPI {
	t.Helper()
	f := newAPI(t)
	f.set(repoURI, answer{body: repoJSON, etag: `"r1"`})
	f.set(releasesURI, answer{body: releasesJSON, etag: `"l1"`})
	f.set(contributorsURI, answer{body: contributorsJSON, etag: `"c1"`})
	return f
}

func storeFor(t *testing.T, f *fakeAPI, repos ...string) *Store {
	t.Helper()
	host := strings.TrimPrefix(f.url, "http://")
	client := upstream.New(upstream.Options{
		FetchHosts: []string{host}, TokenSources: map[string]upstream.TokenSource{host: fixedToken("ghs_test")},
		Timeout: 300 * time.Millisecond, AllowPrivateForTesting: true,
	})
	return New(client, f.url, repos, time.Hour, slog.New(slog.DiscardHandler))
}

func TestRefreshFetchesRepo(t *testing.T) {
	f := seeded(t)
	s := storeFor(t, f, "acme/lib")
	if _, ok := s.Repo("acme/lib"); ok {
		t.Fatal("a repository before the first pass")
	}
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, ok := s.Repo("Acme/LIB")
	if !ok {
		t.Fatal("no repository after a pass")
	}
	pushed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if r.FullName != "acme/lib" || r.Description != "A library" || r.Homepage != "https://lib.example.com" || r.DefaultBranch != "main" ||
		r.License != "MIT" || !slices.Equal(r.Topics, []string{"php", "schema"}) || !r.PushedAt.Equal(pushed) || !r.Archived || r.OpenIssues != 4 {
		t.Errorf("repo = %+v", r)
	}
	if !slices.Equal(r.Contributors, []Contributor{{"ada", "https://avatars.githubusercontent.com/u/1?v=4"}, {"bob", "https://avatars.githubusercontent.com/u/2?v=4"}}) {
		t.Errorf("contributors = %+v", r.Contributors)
	}
	if len(r.Releases) != 2 {
		t.Fatalf("releases = %+v, want the two published ones", r.Releases)
	}
	if rel := r.Releases["v1.1.0"]; rel.Name != "One one" || rel.Body != "## Fixed\n- a bug" || !rel.PublishedAt.Equal(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("release = %+v", rel)
	}
	if _, draft := r.Releases["v1.2.0"]; draft {
		t.Error("a draft release is kept")
	}
	reqs := f.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(reqs))
	}
	for _, q := range reqs {
		if q.Header.Get("Authorization") != "Bearer ghs_test" || q.Header.Get("X-Github-Api-Version") == "" || q.Header.Get("Accept") != "application/vnd.github+json" {
			t.Errorf("%s: headers %v", q.URL, q.Header)
		}
	}
}

func TestRefreshUsesETags(t *testing.T) {
	f := seeded(t)
	s := storeFor(t, f, "acme/lib")
	ctx := context.Background()
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	// Only the releases change.
	f.set(releasesURI, answer{body: `[{"tag_name":"v2.0.0","name":"Two","body":"new","published_at":"2026-12-02T09:00:00Z"}]`, etag: `"l2"`})
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	second := f.requests()[3:]
	if len(second) != 3 {
		t.Fatalf("%d requests in the second pass", len(second))
	}
	for i, etag := range []string{`"r1"`, `"l1"`, `"c1"`} {
		if got := second[i].Header.Get("If-None-Match"); got != etag {
			t.Errorf("%s: If-None-Match %q, want %q", second[i].URL, got, etag)
		}
	}
	r, _ := s.Repo("acme/lib")
	if r.Description != "A library" || len(r.Contributors) != 2 {
		t.Errorf("unchanged parts were lost: %+v", r)
	}
	if len(r.Releases) != 1 || r.Releases["v2.0.0"].Name != "Two" {
		t.Errorf("releases = %+v", r.Releases)
	}
}

func TestRefreshKeepsDataOnFailure(t *testing.T) {
	for name, broken := range map[string]answer{
		"server error": {status: http.StatusInternalServerError, body: "boom"},
		"rate limit":   {status: http.StatusForbidden, body: `{"message":"API rate limit exceeded"}`, header: http.Header{"X-Ratelimit-Remaining": {"0"}}},
		"timeout":      {wait: 2 * time.Second, body: repoJSON},
		"not json":     {body: "<html>"},
	} {
		t.Run(name, func(t *testing.T) {
			f := seeded(t)
			s := storeFor(t, f, "acme/lib")
			ctx := context.Background()
			if err := s.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			f.set(repoURI, broken)
			err := s.Refresh(ctx)
			if err == nil {
				t.Fatal("a failed pass returned no error")
			}
			if !strings.Contains(err.Error(), "acme/lib") || strings.Contains(err.Error(), "ghs_test") || strings.Contains(err.Error(), "boom") {
				t.Errorf("error %q: want the repository named, no token and no response body", err)
			}
			if r, ok := s.Repo("acme/lib"); !ok || r.Description != "A library" || len(r.Releases) != 2 {
				t.Errorf("earlier data was lost: %+v, %v", r, ok)
			}
		})
	}
}

func TestRepoGoneIsDropped(t *testing.T) {
	f := seeded(t)
	s := storeFor(t, f, "acme/lib")
	ctx := context.Background()
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	f.set(repoURI, answer{status: http.StatusNotFound, body: `{"message":"Not Found"}`})
	if err := s.Refresh(ctx); err == nil {
		t.Error("a repository that is gone is not reported")
	}
	if r, ok := s.Repo("acme/lib"); ok {
		t.Errorf("a repository that is gone is still shown: %+v", r)
	}
}

func TestRefreshBoundsResponses(t *testing.T) {
	f := seeded(t)
	s := storeFor(t, f, "acme/lib")
	ctx := context.Background()
	// Notes of 1MiB are cut at 64KiB, on a character boundary.
	long := strings.Repeat("é", 512<<10)
	f.set(releasesURI, answer{body: `[{"tag_name":"v1.0.0","name":"n","body":"` + long + `","published_at":"2026-12-02T09:00:00Z"}]`})
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	r, _ := s.Repo("acme/lib")
	if body := r.Releases["v1.0.0"].Body; len(body) > 64<<10 || len(body) < 63<<10 || !strings.HasPrefix(long, body) {
		t.Errorf("notes of %d bytes, want at most 64KiB of the original", len(body))
	}
	// A body over the endpoint's cap fails the repository and keeps what was there.
	f.set(releasesURI, answer{body: "[" + strings.Repeat(`{"tag_name":"x","body":"`+strings.Repeat("a", 1<<20)+`"},`, 50) + `{}]`})
	if err := s.Refresh(ctx); err == nil {
		t.Error("an oversized response was accepted")
	}
	if r, _ := s.Repo("acme/lib"); len(r.Releases) != 1 {
		t.Errorf("releases after an oversized response: %d", len(r.Releases))
	}
}

func TestOnlyConfiguredReposAreRequested(t *testing.T) {
	f := seeded(t)
	// A repository that names another one in its own data is not followed.
	f.set(repoURI, answer{body: `{"full_name":"evil/other","description":"d","parent":{"full_name":"evil/parent"},"url":"` + f.url + `/repos/evil/other"}`})
	s := storeFor(t, f, "acme/lib", "not a repo", "../etc", "acme/lib/extra", "acme/..")
	_ = s.Refresh(context.Background())
	for _, q := range f.requests() {
		if !strings.HasPrefix(q.URL.Path, "/repos/acme/lib") {
			t.Errorf("requested %s", q.URL.Path)
		}
	}
	if r, ok := s.Repo("acme/lib"); !ok || r.FullName != "acme/lib" {
		t.Errorf("repo = %+v, %v: want it under its configured name", r, ok)
	}
	if _, ok := s.Repo("evil/other"); ok {
		t.Error("a repository is known under a name the API gave")
	}
}

func TestHealthAfterRepeatedFailures(t *testing.T) {
	f := seeded(t)
	s := storeFor(t, f, "acme/lib")
	ctx := context.Background()
	before := len(f.requests())
	if h := s.Health(ctx); len(h) != 1 || !h[0].OK || h[0].Scoped {
		t.Errorf("health before a pass = %+v", h)
	}
	if len(f.requests()) != before {
		t.Error("Health called the API")
	}
	f.set(repoURI, answer{status: http.StatusInternalServerError})
	for i := range 3 {
		if h := s.Health(ctx); !h[0].OK {
			t.Errorf("not ok after %d failed passes", i)
		}
		_ = s.Refresh(ctx)
	}
	h := s.Health(ctx)
	if h[0].OK || !strings.Contains(h[0].Detail, "status 500") || strings.Contains(h[0].Detail, "ghs_test") {
		t.Errorf("health after three failed passes = %+v", h)
	}
	// The row is shown to callers who may not know the repository exists.
	if strings.Contains(h[0].Detail, "acme") || strings.Contains(h[0].Detail, "lib") {
		t.Errorf("health names the repository: %q", h[0].Detail)
	}
	f.set(repoURI, answer{body: repoJSON})
	if err := s.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if h := s.Health(ctx); !h[0].OK {
		t.Errorf("health after a good pass = %+v", h)
	}
}

func TestHostileFieldsArePlainStrings(t *testing.T) {
	f := seeded(t)
	f.set(repoURI, answer{body: `{"full_name":"acme/lib","description":"<script>alert(1)</script>","homepage":"javascript:alert(1)","license":{"spdx_id":"NOASSERTION"},"topics":["<b>"]}`})
	avatars := []string{"https://avatars.githubusercontent.com/u/1", "http://avatars.githubusercontent.com/u/2", "https://evil.example/a.png", "https://avatars.githubusercontent.com.evil.example/u/3", "javascript:alert(1)", ""}
	var list []string
	for i, a := range avatars {
		list = append(list, fmt.Sprintf(`{"login":"u%d","avatar_url":%q}`, i, a))
	}
	f.set(contributorsURI, answer{body: "[" + strings.Join(list, ",") + "]"})
	s := storeFor(t, f, "acme/lib")
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, _ := s.Repo("acme/lib")
	if r.Description != "<script>alert(1)</script>" || !slices.Equal(r.Topics, []string{"<b>"}) {
		t.Errorf("fields were changed: %+v", r)
	}
	if r.Homepage != "" || r.License != "" {
		t.Errorf("homepage %q, license %q: want neither", r.Homepage, r.License)
	}
	if len(r.Contributors) != 5 {
		t.Fatalf("%d contributors, want at most 5", len(r.Contributors))
	}
	for i, c := range r.Contributors {
		want := ""
		if i == 0 {
			want = avatars[0]
		}
		if c.AvatarURL != want {
			t.Errorf("%s: avatar %q, want %q", c.Login, c.AvatarURL, want)
		}
	}
}

func TestRunRefreshesAtOnce(t *testing.T) {
	f := seeded(t)
	s := storeFor(t, f, "acme/lib")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := s.Repo("acme/lib"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no repository after Run started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
}
