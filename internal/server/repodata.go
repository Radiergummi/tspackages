package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/radiergummi/tspackages/internal/config"
	"github.com/radiergummi/tspackages/internal/githubrepo"
	"github.com/radiergummi/tspackages/internal/metrics"
	"github.com/radiergummi/tspackages/internal/upstream"
)

// repoData is what GitHub says about the repositories of the git sources
// that use the GitHub App, for the web interface. Each source's repositories
// are read with that source's own installation token, and nothing else is:
// a lookup knows only remotes a source was configured with.
type repoData struct {
	api    string // the API's base URL
	hooks  Hooks
	log    *slog.Logger
	stores []sourceRepos
	byRepo map[string]*githubrepo.Store // by lowercased owner/name
}

// sourceRepos is the repository data of one source, named after it on the
// status page.
type sourceRepos struct {
	source string
	*githubrepo.Store
}

func (s sourceRepos) Health(ctx context.Context) []metrics.Health {
	h := s.Store.Health(ctx)
	for i := range h {
		h[i].Name = "GitHub data: " + s.source
	}
	return h
}

// add gives git source s, whose mirrors fetch with tokens, a store for its
// repositories. A repository an earlier source has is left to that one.
func (d *repoData) add(s config.Source, tokens upstream.TokenSource) error {
	u, err := url.Parse(d.api)
	if err != nil {
		return fmt.Errorf("github_app: %w", err)
	}
	var repos []string
	for _, remote := range s.Remotes {
		name := config.GitHubRepository(remote)
		if _, taken := d.byRepo[strings.ToLower(name)]; name == "" || taken {
			continue
		}
		repos = append(repos, name)
	}
	if len(repos) == 0 {
		return nil
	}
	client := upstream.New(upstream.Options{
		FetchHosts:             []string{u.Host},
		TokenSources:           map[string]upstream.TokenSource{u.Host: tokens},
		AllowPrivateForTesting: d.hooks.AllowPrivateUpstreams,
	})
	store := githubrepo.New(client, d.api, repos, 0, d.log)
	if d.byRepo == nil {
		d.byRepo = map[string]*githubrepo.Store{}
	}
	for _, name := range repos {
		d.byRepo[strings.ToLower(name)] = store
	}
	d.stores = append(d.stores, sourceRepos{s.Name, store})
	return nil
}

// lookup returns the data of the repository behind a git source's remote.
func (d *repoData) lookup(remote string) (githubrepo.Repo, bool) {
	name := config.GitHubRepository(remote)
	store, ok := d.byRepo[strings.ToLower(name)]
	if name == "" || !ok {
		return githubrepo.Repo{}, false
	}
	return store.Repo(name)
}
