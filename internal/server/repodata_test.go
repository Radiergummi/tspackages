package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/radiergummi/tspackages/internal/config"
	"github.com/radiergummi/tspackages/internal/testutil"
)

// apiLog records the requests for repository data a fake GitHub API saw.
type apiLog struct {
	mu   sync.Mutex
	seen []string // "<path> <Authorization>"
}

func (l *apiLog) requests() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.seen...)
}

// repoAPI answers for acme/schema and records everything under /repos/.
func repoAPI(l *apiLog) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.seen = append(l.seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		l.mu.Unlock()
		switch r.URL.Path {
		case "/repos/acme/schema":
			_, _ = w.Write([]byte(`{"full_name":"acme/schema","description":"Schema from GitHub","default_branch":"main"}`))
		case "/repos/acme/schema/releases", "/repos/acme/schema/contributors":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}
}

// failingGit puts a git on PATH that fails every fetch, so no test reaches
// github.com.
func failingGit(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in *\" fetch \"*|*\" ls-remote \"*|*\" clone \"*) exit 1;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestGitHubAppSourceFeedsRepositoryData(t *testing.T) {
	var api apiLog
	h, app, mints := fakeGitHubAPI(t, repoAPI(&api))
	failingGit(t)
	cfg := fsConfig(t)
	cfg.GitHubApp = app.GitHubApp
	cfg.Ecosystems["composer"] = config.Ecosystem{Sources: []config.Source{
		{Name: "repos", Type: "git", GitHubApp: true, Claims: []string{"acme/*"}, Remotes: []string{"https://github.com/acme/schema.git"}},
	}}
	handler, start, err := Build(t.Context(), cfg, testutil.NewWho(testCap, `{"read":["*"]}`), nil, quiet, h)
	if err != nil {
		t.Fatal(err)
	}
	startLoops(t, start)
	eventually(t, "repository data on the status page", func() *httptest.ResponseRecorder { return do(handler, "GET", "/status", nil) },
		func(w *httptest.ResponseRecorder) bool {
			return w.Code == http.StatusOK && strings.Contains(w.Body.String(), "GitHub data: repos") && len(api.requests()) >= 3
		})
	for _, r := range api.requests() {
		if !strings.HasPrefix(r, "/repos/acme/schema") || !strings.HasSuffix(r, " Bearer ghs_minted") {
			t.Errorf("request %q: want acme/schema only, with the installation token", r)
		}
	}
	// Every token minted is the source's: its repositories, contents read-only.
	for range len(mints) {
		if m := <-mints; strings.Join(m.Repositories, ",") != "schema" || m.Permissions["contents"] != "read" || len(m.Permissions) != 1 {
			t.Errorf("minted with %+v", m)
		}
	}
}

func TestRepositoryDataOnlyForItsSourcesRemotes(t *testing.T) {
	var api apiLog
	h, cfg, _ := fakeGitHubAPI(t, repoAPI(&api))
	app, err := newGitHubApp(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	d := &repoData{api: h.GitHubAPI, hooks: h, log: quiet}
	s := config.Source{Name: "repos", Type: "git", GitHubApp: true, Remotes: []string{"https://github.com/acme/schema.git"}}
	_, tokens, err := sourceMirrors(s, filepath.Join(t.TempDir(), "g"), t.TempDir(), mirrorSet{}, app, h, quiet)
	if err != nil || tokens == nil {
		t.Fatalf("tokens %v, %v", tokens, err)
	}
	if err := d.add(s, tokens); err != nil {
		t.Fatal(err)
	}
	// A second source with the same remote asks GitHub for nothing more.
	if err := d.add(config.Source{Name: "again", Remotes: s.Remotes}, tokens); err != nil {
		t.Fatal(err)
	}
	if len(d.stores) != 1 {
		t.Fatalf("%d stores, want one", len(d.stores))
	}
	if err := d.stores[0].Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, ok := d.lookup("https://github.com/acme/schema.git"); !ok || r.Description != "Schema from GitHub" {
		t.Errorf("lookup = %+v, %v", r, ok)
	}
	for _, remote := range []string{"https://github.com/acme/other", "https://github.com/evil/schema", "git@github.com:acme/schema.git", "https://example.com/acme/schema", ""} {
		if r, ok := d.lookup(remote); ok {
			t.Errorf("%q: data %+v for a remote no source has", remote, r)
		}
	}
}

func TestNoRepositoryStoreWithoutGitHubApp(t *testing.T) {
	var api apiLog
	h, app, mints := fakeGitHubAPI(t, repoAPI(&api))
	failingGit(t)
	cfg := fsConfig(t)
	cfg.GitHubApp = app.GitHubApp
	cfg.Ecosystems["composer"] = config.Ecosystem{Sources: []config.Source{
		{Name: "repos", Type: "git", Token: "ghp_static", Claims: []string{"acme/*"}, Remotes: []string{"https://github.com/acme/schema.git"}},
	}}
	handler, start, err := Build(t.Context(), cfg, testutil.NewWho(testCap, `{"read":["*"]}`), nil, quiet, h)
	if err != nil {
		t.Fatal(err)
	}
	startLoops(t, start)
	// The start page answers once the loops have run their first pass.
	eventually(t, "the start page", func() *httptest.ResponseRecorder { return do(handler, "GET", "/", nil) },
		func(w *httptest.ResponseRecorder) bool { return w.Code == http.StatusOK })
	if status := do(handler, "GET", "/status", nil); status.Code != http.StatusOK || strings.Contains(status.Body.String(), "GitHub data") {
		t.Error("a source without the GitHub App has repository data")
	}
	if got := api.requests(); len(got) != 0 || len(mints) != 0 {
		t.Errorf("the API was asked: %v, %d tokens minted", got, len(mints))
	}
}

// redirectedGit puts a git on PATH that reads remote from the local
// repository at dir, so a github.com remote can be mirrored offline.
func redirectedGit(t *testing.T, remote, dir string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nn=$#\nfor a in \"$@\"; do\n  [ \"$a\" = '" + remote + "' ] && a='" + dir + "'\n  set -- \"$@\" \"$a\"\ndone\nshift \"$n\"\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// The whole path: a package built from a GitHub App source's remote shows
// what GitHub says about that repository on its page.
func TestBuildShowsRepositoryDataOnThePackagePage(t *testing.T) {
	const remote = "https://github.com/acme/schema.git"
	repo := t.TempDir()
	testutil.Git(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "composer.json"), []byte(`{"name":"acme/schema"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, repo, "add", "-A")
	testutil.Git(t, repo, "commit", "-q", "-m", "c")
	testutil.Git(t, repo, "tag", "v1.0.0")

	var api apiLog
	h, app, _ := fakeGitHubAPI(t, repoAPI(&api))
	h.AllowFileRemotes = true
	redirectedGit(t, remote, repo)
	cfg := fsConfig(t)
	cfg.GitHubApp = app.GitHubApp
	cfg.Ecosystems["composer"] = config.Ecosystem{Sources: []config.Source{
		{Name: "repos", Type: "git", GitHubApp: true, Claims: []string{"acme/*"}, Remotes: []string{remote}},
	}}
	handler, start, err := Build(t.Context(), cfg, testutil.NewWho(testCap, `{"read":["*"]}`), nil, quiet, h)
	if err != nil {
		t.Fatal(err)
	}
	startLoops(t, start)
	page := eventually(t, "the repository on the package's page", func() *httptest.ResponseRecorder { return do(handler, "GET", "/packages/composer/acme/schema", nil) },
		func(w *httptest.ResponseRecorder) bool {
			return w.Code == http.StatusOK && strings.Contains(w.Body.String(), "Repository</h2>")
		})
	for _, want := range []string{"Schema from GitHub", `href="https://github.com/acme/schema"`} {
		if !strings.Contains(page.Body.String(), want) {
			t.Errorf("the package page lacks %q", want)
		}
	}
}
