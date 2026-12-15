// Package server assembles tspackages' components into one HTTP handler.
package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/radiergummi/tspackages/internal/archive"
	"github.com/radiergummi/tspackages/internal/config"
	"github.com/radiergummi/tspackages/internal/ecosystem"
	"github.com/radiergummi/tspackages/internal/ecosystem/maven"
	"github.com/radiergummi/tspackages/internal/githubapp"
	"github.com/radiergummi/tspackages/internal/githubrepo"
	"github.com/radiergummi/tspackages/internal/gitmirror"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/limits"
	"github.com/radiergummi/tspackages/internal/metrics"
	"github.com/radiergummi/tspackages/internal/pins"
	"github.com/radiergummi/tspackages/internal/records"
	"github.com/radiergummi/tspackages/internal/relay"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/upstream"
	"github.com/radiergummi/tspackages/internal/web"
	"github.com/radiergummi/tspackages/internal/workdir"
	"tailscale.com/tailcfg/peercap"
)

// Hooks are test-only escape hatches. main passes the zero value.
type Hooks struct {
	AllowPrivateUpstreams bool   // upstream.Options.AllowPrivateForTesting
	AllowFileRemotes      bool   // gitmirror.Options.AllowFileRemotesForTesting
	GitHubAPI             string // replaces githubapp.API, where installation tokens are minted
	GoSumDB               GoSumDB
}

// GoSumDB replaces sum.golang.org's URL and verifier key. Test-only.
type GoSumDB struct{ URL, Key string }

// Dialer dials over the tailnet; main passes the tsnet server's Dial.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// shared holds what every ecosystem builder may use.
type shared struct {
	cfg                        *config.Config
	stores                     *openedStores
	cache                      *storage.Cache
	relay                      *relay.Relay
	pins                       *pins.Store
	records                    *records.Store
	archive                    archive.Limits
	keyDir, uploadDir, workDir string
	// mirrors writes s's key material to keyPrefix.{key,known_hosts} and
	// returns one mirror per remote, shared across sources by mirrorSet.
	mirrors  func(s config.Source, keyPrefix string, remotes []string) ([]*gitmirror.Mirror, error)
	upstream func(s config.Source) (*upstream.Client, error)
	dial     Dialer // nil: tailnet hosts are unreachable
	hooks    Hooks
	log      *slog.Logger
}

// built is one ecosystem's endpoint, status sources, background loops and
// status page section.
type built struct {
	eco     ecosystem.Ecosystem
	status  []web.StatusSource
	loops   []func(context.Context)
	section web.Section
}

// builders lists the ecosystems the server can build, in mount order.
var builders = []struct {
	name  string
	build func(sh *shared, e config.Ecosystem) (built, error)
}{{"composer", buildComposer}, {"pypi", buildPyPI}, {"go", buildGo}, {"npm", buildNPM}, {"maven", buildMaven}, {"apt", buildAPT}}

// onMirror is called for every mirror Build creates. Replaced in tests.
var onMirror = func(*gitmirror.Mirror) {}

// Build validates cfg, opens and probes every store, builds the sources in
// config order and returns the handler (identity → rate limits → routes) and a
// function that runs the background loops until its ctx ends and returns once
// they have stopped (run it in a goroutine). Git mirrors live in
// <work_dir>/git, and directories there that belong to no configured mirror
// are removed; SSH key material is rewritten to <work_dir>/keys
// (<source>.key, <source>.known_hosts; pypi/<source>.* for PyPI sources,
// go/<source>.* for Go sources) at every start. dial reaches tailnet hosts
// (GitHub Enterprise Server); a source that needs it fails Build when it is
// nil.
func Build(ctx context.Context, cfg *config.Config, who identity.Whoiser, dial Dialer, log *slog.Logger, h Hooks) (http.Handler, func(context.Context), error) {
	config.ApplyDefaults(cfg)
	if err := config.ValidateWith(cfg, config.ValidateOptions{
		AllowFileRemotes:   h.AllowFileRemotes,
		AllowHTTPUpstreams: h.AllowPrivateUpstreams,
	}); err != nil {
		return nil, nil, err
	}
	gitDir, keyDir, uploadDir, err := prepareWorkDir(cfg.Storage.WorkDir)
	if err != nil {
		return nil, nil, err
	}

	stores, err := openStores(ctx, cfg.Storage)
	if err != nil {
		return nil, nil, err
	}
	if err := stores.ready(ctx); err != nil {
		return nil, nil, fmt.Errorf("store unreachable: %w", err)
	}
	cache, err := storage.NewCache(ctx, stores.cache, int64(cfg.Storage.Cache.MaxSize), log)
	if err != nil {
		return nil, nil, fmt.Errorf("storage.cache: %w", err)
	}
	// Downloads in progress live in work_dir/relay; the relay empties it.
	rl, err := relay.New(cache, filepath.Join(cfg.Storage.WorkDir, "relay"), log)
	if err != nil {
		return nil, nil, fmt.Errorf("relay: %w", err)
	}
	pinStore := pins.New(stores.state)
	rec := records.New(stores.state)

	l := cfg.Limits
	archiveLimits := archive.Limits{
		MaxBytes:        int64(l.MaxUploadBytes),
		MaxDecompressed: int64(l.MaxDecompressedBytes),
		MaxEntries:      l.MaxArchiveEntries,
	}

	app, err := newGitHubApp(cfg, h)
	if err != nil {
		return nil, nil, err
	}
	mirrors := mirrorSet{}
	repos := &repoData{api: cmp.Or(h.GitHubAPI, githubapp.API), hooks: h, log: log}
	sh := &shared{
		cfg: cfg, stores: stores, cache: cache, relay: rl, pins: pinStore, records: rec,
		archive: archiveLimits, keyDir: keyDir, uploadDir: uploadDir, workDir: cfg.Storage.WorkDir,
		mirrors: func(s config.Source, keyPrefix string, remotes []string) ([]*gitmirror.Mirror, error) {
			s.Remotes = remotes
			ms, tokens, err := sourceMirrors(s, keyPrefix, gitDir, mirrors, app, h, log)
			if err == nil && tokens != nil {
				err = repos.add(s, tokens)
			}
			return ms, err
		},
		upstream: func(s config.Source) (*upstream.Client, error) { return upstreamClient(s, app, h) },
		dial:     dial,
		hooks:    h,
		log:      log,
	}
	var (
		ecos     []ecosystem.Ecosystem
		status   []web.StatusSource
		loops    []func(context.Context)
		sections []web.Section
	)
	for _, b := range builders {
		e, ok := cfg.Ecosystems[b.name]
		if !ok {
			continue
		}
		out, err := b.build(sh, e)
		if err != nil {
			return nil, nil, err
		}
		ecos, status, loops = append(ecos, out.eco), append(status, out.status...), append(loops, out.loops...)
		sections = append(sections, out.section)
	}

	if err := pruneMirrorDirs(gitDir, mirrors); err != nil {
		return nil, nil, err
	}

	// Repository data from GitHub, for the git sources that use the App.
	var repoOf func(string) (githubrepo.Repo, bool)
	for _, st := range repos.stores {
		status, loops = append(status, st), append(loops, st.Run)
		repoOf = repos.lookup
	}

	limiter := limits.New(cfg.Limits)
	mux := http.NewServeMux()
	for _, e := range ecos {
		e.Mount(mux)
	}
	metrics.SetRejected(limiter.Rejected)
	pages := web.New(web.Options{
		Hostname: cfg.Tailscale.Hostname, Capability: cfg.Tailscale.Capability, Ecosystems: ecos, Sources: status,
		Moved: pinStore.Moved, Sections: sections, Ready: stores.ready, Repo: repoOf,
	})
	pages.Mount(mux)
	loops = append(loops, pages.Run)

	handler := identity.Middleware(who, peercap.Cap(cfg.Tailscale.Capability), log)(limiter.Middleware()(maven.CollapseSlashes(mux)))
	start := func(ctx context.Context) {
		var wg sync.WaitGroup
		for _, run := range loops {
			wg.Go(func() { run(ctx) })
		}
		<-ctx.Done()
		wg.Wait()
		limiter.Close()
		// Downloads outlive their requests; let their cache writes finish
		// before work_dir is unlocked, within the shutdown's own bound.
		dctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		defer cancel()
		if err := rl.Drain(dctx); err != nil {
			log.Warn("relay: downloads still running at shutdown; abandoning them", "error", err)
		}
	}
	return handler, start, nil
}

// drainTimeout bounds the wait for relay downloads at shutdown.
const drainTimeout = 30 * time.Second

type openedStores struct {
	cache, state storage.Driver
	hosted       map[string]storage.Driver // by name in storage.stores
	all          []openedStore             // in config.Storage.Named order
}

type openedStore struct {
	path string
	d    storage.Driver
}

// openStores opens every configured store.
func openStores(ctx context.Context, s config.Storage) (*openedStores, error) {
	out := &openedStores{hosted: map[string]storage.Driver{}}
	for _, n := range s.Named() {
		d, err := storage.Open(ctx, n.Config)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n.Path, err)
		}
		switch n.Path {
		case "storage.cache":
			out.cache = d
		case "storage.state":
			out.state = d
		default:
			out.hosted[n.Name] = d
		}
		out.all = append(out.all, openedStore{n.Path, d})
	}
	return out, nil
}

// ready probes every store concurrently and returns the first failure in
// store order.
func (s *openedStores) ready(ctx context.Context) error {
	errs := make([]error, len(s.all))
	var wg sync.WaitGroup
	for i, o := range s.all {
		wg.Go(func() {
			if err := storage.Reachable(ctx, o.d); err != nil {
				errs[i] = fmt.Errorf("%s: %w", o.path, err)
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// mirrorSet shares one Mirror per mirror directory, which gitmirror derives
// from the remote and the credential (token, token source or SSH key path).
type mirrorSet map[[4]string]*gitmirror.Mirror

func (s mirrorSet) get(o gitmirror.Options) (*gitmirror.Mirror, error) {
	k := [4]string{o.Remote, o.Token, o.TokenSourceID, o.SSHKeyPath}
	if m, ok := s[k]; ok {
		return m, nil
	}
	m, err := gitmirror.New(o)
	if err != nil {
		return nil, err
	}
	onMirror(m)
	s[k] = m
	return m, nil
}

// pruneMirrorDirs removes everything in gitDir that is not the directory of a
// configured mirror (old remotes, credentials or scratch dirs). It runs before
// any Sync.
func pruneMirrorDirs(gitDir string, mirrors mirrorSet) error {
	keep := map[string]bool{}
	for _, m := range mirrors {
		keep[filepath.Base(m.Dir())] = true
	}
	entries, err := os.ReadDir(gitDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(gitDir, e.Name())); err != nil {
			return fmt.Errorf("prune %s: %w", gitDir, err)
		}
	}
	return nil
}

// prepareWorkDir makes work_dir and its git/, keys/, uploads/ and go-build/
// subdirectories private, and empties keys/ (so only the current key
// material remains), uploads/ (spooled uploads an earlier run left behind)
// and go-build/ (Go git archives an earlier run left behind).
func prepareWorkDir(dir string) (gitDir, keyDir, uploadDir string, err error) {
	gitDir, keyDir, uploadDir = filepath.Join(dir, "git"), filepath.Join(dir, "keys"), filepath.Join(dir, "uploads")
	goBuildDir := filepath.Join(dir, "go-build")
	for _, d := range []string{dir, gitDir, keyDir, uploadDir, goBuildDir} {
		if err := workdir.EnsurePrivateDir(d); err != nil {
			return "", "", "", err
		}
	}
	for _, d := range []string{keyDir, uploadDir, goBuildDir} {
		entries, err := os.ReadDir(d)
		if err != nil {
			return "", "", "", err
		}
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(d, e.Name())); err != nil {
				return "", "", "", fmt.Errorf("clear %s: %w", d, err)
			}
		}
	}
	return gitDir, keyDir, uploadDir, nil
}

// newGitHubApp returns the configured GitHub App, or nil without one. Its
// mint requests go to the API host only.
func newGitHubApp(cfg *config.Config, h Hooks) (*githubapp.App, error) {
	a := cfg.GitHubApp
	if a == nil {
		return nil, nil
	}
	api := cmp.Or(h.GitHubAPI, githubapp.API)
	u, err := url.Parse(api)
	if err != nil {
		return nil, fmt.Errorf("github_app: %w", err)
	}
	app, err := githubapp.New(githubapp.Options{
		ClientID:       a.ClientID,
		InstallationID: a.InstallationID,
		PrivateKey:     a.PrivateKey,
		BaseURL:        api,
		Client:         upstream.New(upstream.Options{FetchHosts: []string{u.Host}, AllowPrivateForTesting: h.AllowPrivateUpstreams}),
	})
	if err != nil {
		return nil, fmt.Errorf("github_app: %w", err)
	}
	return app, nil
}

// upstreamClient builds the HTTP client of a registry source: its fetch
// hosts, download credentials, and its credentials for the URL's host. A
// download credential with github_app: true becomes a source of installation
// tokens that may read metadata only: public repositories, never a private
// one, whatever URL the upstream's metadata names.
func upstreamClient(s config.Source, app *githubapp.App, h Hooks) (*upstream.Client, error) {
	var tokens map[string]upstream.TokenSource
	creds := maps.Clone(s.DownloadCredentials)
	for host, cr := range creds {
		if !cr.GitHubApp {
			continue
		}
		if app == nil {
			return nil, errors.New("github_app credential without a github_app")
		}
		if tokens == nil {
			tokens = map[string]upstream.TokenSource{}
		}
		tokens[host] = app.Tokens(nil, map[string]string{"metadata": "read"})
		delete(creds, host)
	}
	if s.Credentials != nil {
		u, err := url.Parse(s.URL)
		if err != nil {
			return nil, fmt.Errorf("url: %w", err)
		}
		if creds == nil {
			creds = map[string]config.Credential{}
		}
		creds[u.Host] = *s.Credentials
	}
	return upstream.New(upstream.Options{
		FetchHosts:             s.FetchHosts,
		Credentials:            creds,
		TokenSources:           tokens,
		AllowPrivateForTesting: h.AllowPrivateUpstreams,
	}), nil
}

// sourceMirrors writes a git source's SSH material to keyPrefix.key and
// keyPrefix.known_hosts and returns a mirror per remote. One key per source,
// under a fixed name, keeps the mirror directory (derived from the key path)
// stable across restarts. For a source with github_app: true it also
// returns the source of the installation tokens its mirrors fetch with.
func sourceMirrors(s config.Source, keyPrefix, gitDir string, mirrors mirrorSet, app *githubapp.App, h Hooks, log *slog.Logger) ([]*gitmirror.Mirror, *githubapp.TokenSource, error) {
	opts := gitmirror.Options{
		BaseDir:                    gitDir,
		Token:                      s.Token,
		Logger:                     log,
		AllowFileRemotesForTesting: h.AllowFileRemotes,
	}
	var tokens *githubapp.TokenSource
	if s.GitHubApp {
		if app == nil {
			return nil, nil, errors.New("github_app: true without a github_app")
		}
		// Tokens narrowed to this source's repositories, read-only. The
		// mirror directory follows the installation, not the token.
		var repos []string
		for _, r := range s.Remotes {
			_, name, _ := strings.Cut(config.GitHubRepository(r), "/")
			repos = append(repos, name)
		}
		tokens = app.Tokens(repos, map[string]string{"contents": "read"})
		opts.Tokens = tokens
		opts.TokenSourceID = "github-app:" + strconv.FormatInt(app.InstallationID(), 10)
	}
	var err error
	if opts.SSHKeyPath, err = writeSecret(keyPrefix+".key", s.SSHKey); err != nil {
		return nil, nil, err
	}
	if opts.KnownHostsPath, err = writeSecret(keyPrefix+".known_hosts", s.KnownHosts); err != nil {
		return nil, nil, err
	}
	var ms []*gitmirror.Mirror
	for _, remote := range s.Remotes {
		opts.Remote = remote
		m, err := mirrors.get(opts)
		if err != nil {
			return nil, nil, err
		}
		ms = append(ms, m)
	}
	return ms, tokens, nil
}

// writeSecret writes content plus a newline (ssh rejects a key without one)
// to a 0600 file and returns its path, or "" for empty content.
func writeSecret(p, content string) (string, error) {
	if content == "" {
		return "", nil
	}
	if err := os.WriteFile(p, []byte(content+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", p, err)
	}
	return p, nil
}
