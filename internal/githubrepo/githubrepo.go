// Package githubrepo keeps what GitHub says about a fixed set of
// repositories in memory, for the web interface: description, topics,
// activity, contributors and release notes.
package githubrepo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/radiergummi/tspackages/internal/metrics"
	"github.com/radiergummi/tspackages/internal/upstream"
)

const (
	defaultInterval = 10 * time.Minute
	// repoTimeout bounds the three requests of one repository.
	repoTimeout = 30 * time.Second

	maxRepoBytes         = 1 << 20
	maxReleasesBytes     = 4 << 20
	maxContributorsBytes = 256 << 10
	// maxNotesBytes is how much of a release's notes is kept.
	maxNotesBytes = 64 << 10
	// failedPasses is how many passes in a row may fail before Health says
	// so.
	failedPasses = 3

	avatarHost = "avatars.githubusercontent.com"
)

// Contributor is one of a repository's top contributors. AvatarURL is ""
// unless it is an https URL on GitHub's avatar host.
type Contributor struct{ Login, AvatarURL string }

// Release is a published release.
type Release struct {
	Name, Body  string // Body is Markdown, at most 64KiB of it
	PublishedAt time.Time
}

// Repo is what GitHub says about a repository. Every string is as GitHub
// sent it: escaping is the job of whoever shows it.
type Repo struct {
	FullName      string // as configured, never as GitHub names it
	Description   string
	Homepage      string // "" unless an http or https URL
	DefaultBranch string
	License       string // SPDX identifier, "" when GitHub found none
	Topics        []string
	PushedAt      time.Time
	Archived      bool
	OpenIssues    int                // GitHub's count: issues and pull requests
	Contributors  []Contributor      // at most 5
	Releases      map[string]Release // by tag name; published ones of the newest 100
}

// entry is a repository's data and the ETags of the responses it came from:
// the repository, its releases, its contributors.
type entry struct {
	repo  Repo
	etags [3]string
}

// Store keeps repository data of the given repositories in memory. It asks
// only for those repositories, whatever the answers name.
type Store struct {
	client   *upstream.Client
	api      string
	repos    []string
	interval time.Duration
	log      *slog.Logger

	mu      sync.RWMutex
	data    map[string]entry // by lowercased name
	failed  int              // passes that failed in a row
	lastErr string
	lastOK  time.Time // end of the last pass without a failure
}

// repoName is an owner and a repository name as GitHub allows them.
var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// New returns a store for repos ("owner/name"), reading api
// (githubapp.API in production) through client. Names that aren't an owner
// and a repository are left out.
func New(client *upstream.Client, api string, repos []string, interval time.Duration, log *slog.Logger) *Store {
	if interval <= 0 {
		interval = defaultInterval
	}
	s := &Store{client: client, api: strings.TrimSuffix(api, "/"), interval: interval, log: log, data: map[string]entry{}}
	for _, r := range repos {
		owner, name, _ := strings.Cut(r, "/")
		if !repoName.MatchString(r) || strings.Trim(owner, ".") == "" || strings.Trim(name, ".") == "" {
			log.Warn("github repository data: not a repository name", "repository", r)
			continue
		}
		s.repos = append(s.repos, r)
	}
	return s
}

// Repo returns the data of a repository, whose name is compared without
// case. It is false until the repository was fetched, and once GitHub says
// it is gone.
func (s *Store) Repo(fullName string) (Repo, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.data[strings.ToLower(fullName)]
	return e.repo, ok
}

// Health reports whether recent passes worked. It never calls GitHub.
func (s *Store) Health(context.Context) []metrics.Health {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h := metrics.Health{Name: "github repository data", OK: s.failed < failedPasses}
	switch {
	case !h.OK:
		h.Detail = fmt.Sprintf("the last %d refreshes failed; of %d repositories in the last: %s", s.failed, len(s.repos), s.lastErr)
	case s.lastOK.IsZero():
		h.Detail = "not refreshed yet"
	default:
		h.Detail = "last refresh " + s.lastOK.UTC().Format(time.RFC3339)
	}
	return []metrics.Health{h}
}

// Run refreshes at once and then every interval, until ctx ends.
func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("github repository data", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Failures of one repository, by category: an error never carries a URL, a
// token or anything GitHub sent.
var (
	errGone        = errors.New("not found")
	errRateLimited = errors.New("rate limited")
	errTimeout     = errors.New("timed out")
	errUnreachable = errors.New("unreachable")
	errTooLarge    = errors.New("response too large")
	errUnreadable  = errors.New("unreadable response")
)

// Refresh fetches every repository once. A repository that fails keeps the
// data it had, except one GitHub says is gone, which is dropped. The error
// names the repositories that failed and why, by category only; what Health
// reports of it names none, since its readers may not know they exist.
func (s *Store) Refresh(ctx context.Context) error {
	var failures []string
	kinds := map[string]int{} // failures by category
	for i, name := range s.repos {
		key := strings.ToLower(name)
		s.mu.RLock()
		old := s.data[key]
		s.mu.RUnlock()

		rctx, cancel := context.WithTimeout(ctx, repoTimeout)
		e, err := s.fetch(rctx, name, old)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}

		s.mu.Lock()
		switch {
		case err == nil:
			s.data[key] = e
		case errors.Is(err, errGone):
			delete(s.data, key)
		}
		s.mu.Unlock()
		if err != nil {
			failures = append(failures, name+": "+err.Error())
			kinds[err.Error()]++
		}
		// The limit is the installation's: the rest would get the same answer.
		if errors.Is(err, errRateLimited) {
			if rest := len(s.repos) - i - 1; rest > 0 {
				failures = append(failures, fmt.Sprintf("%d more not asked", rest))
				kinds["not asked"] += rest
			}
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(failures) == 0 {
		s.failed, s.lastErr, s.lastOK = 0, "", time.Now()
		return nil
	}
	s.failed++
	var summary []string
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		summary = append(summary, fmt.Sprintf("%d %s", kinds[kind], kind))
	}
	s.lastErr = strings.Join(summary, ", ")
	return errors.New(strings.Join(failures, "; "))
}

// fetch reads a repository, its releases and its contributors, each only
// when it changed since old.
func (s *Store) fetch(ctx context.Context, name string, old entry) (entry, error) {
	e := entry{repo: old.repo, etags: old.etags}
	base := s.api + "/repos/" + name

	body, err := s.get(ctx, base, &e.etags[0], maxRepoBytes)
	if err != nil {
		return entry{}, err
	}
	if body != nil {
		var doc struct {
			Description   string    `json:"description"`
			Homepage      string    `json:"homepage"`
			DefaultBranch string    `json:"default_branch"`
			Topics        []string  `json:"topics"`
			PushedAt      time.Time `json:"pushed_at"`
			Archived      bool      `json:"archived"`
			OpenIssues    int       `json:"open_issues_count"`
			License       *struct {
				SPDX string `json:"spdx_id"`
			} `json:"license"`
		}
		if json.Unmarshal(body, &doc) != nil {
			return entry{}, errUnreadable
		}
		e.repo = Repo{
			Description: doc.Description, DefaultBranch: doc.DefaultBranch, Topics: doc.Topics,
			PushedAt: doc.PushedAt, Archived: doc.Archived, OpenIssues: doc.OpenIssues,
			Contributors: old.repo.Contributors, Releases: old.repo.Releases,
		}
		if u, err := url.Parse(doc.Homepage); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			e.repo.Homepage = doc.Homepage
		}
		if doc.License != nil && doc.License.SPDX != "NOASSERTION" {
			e.repo.License = doc.License.SPDX
		}
	}
	e.repo.FullName = name

	if body, err = s.get(ctx, base+"/releases?per_page=100", &e.etags[1], maxReleasesBytes); err != nil {
		return entry{}, err
	}
	if body != nil {
		var docs []struct {
			Tag         string    `json:"tag_name"`
			Name        string    `json:"name"`
			Body        string    `json:"body"`
			Draft       bool      `json:"draft"`
			PublishedAt time.Time `json:"published_at"`
		}
		if json.Unmarshal(body, &docs) != nil {
			return entry{}, errUnreadable
		}
		e.repo.Releases = map[string]Release{}
		for _, d := range docs {
			if d.Draft || d.Tag == "" {
				continue
			}
			e.repo.Releases[d.Tag] = Release{Name: d.Name, Body: cut(d.Body, maxNotesBytes), PublishedAt: d.PublishedAt}
		}
	}

	if body, err = s.get(ctx, base+"/contributors?per_page=5", &e.etags[2], maxContributorsBytes); err != nil {
		return entry{}, err
	}
	if body != nil {
		var docs []struct {
			Login  string `json:"login"`
			Avatar string `json:"avatar_url"`
		}
		// An empty repository answers 204 with no body.
		if len(body) > 0 && json.Unmarshal(body, &docs) != nil {
			return entry{}, errUnreadable
		}
		e.repo.Contributors = nil
		for _, d := range docs[:min(len(docs), 5)] {
			c := Contributor{Login: d.Login}
			if u, err := url.Parse(d.Avatar); err == nil && u.Scheme == "https" && u.Host == avatarHost {
				c.AvatarURL = d.Avatar
			}
			e.repo.Contributors = append(e.repo.Contributors, c)
		}
	}
	return e, nil
}

// cut returns at most max bytes of s, ending on a character boundary.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// get fetches rawURL unless it still has *etag, which it then updates. A nil
// body with a nil error means nothing changed.
func (s *Store) get(ctx context.Context, rawURL string, etag *string, max int64) ([]byte, error) {
	header := http.Header{"Accept": {"application/vnd.github+json"}, "X-Github-Api-Version": {"2022-11-28"}}
	if *etag != "" {
		header.Set("If-None-Match", *etag)
	}
	resp, err := s.client.GetWith(ctx, rawURL, header)
	if err != nil {
		if ne, ok := errors.AsType[net.Error](err); errors.Is(err, context.DeadlineExceeded) || ok && ne.Timeout() {
			return nil, errTimeout
		}
		return nil, errUnreachable
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return nil, nil
	case resp.StatusCode == http.StatusNotFound:
		return nil, errGone
	case (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) &&
		(resp.Header.Get("X-Ratelimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""):
		return nil, errRateLimited
	case resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent:
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	switch {
	case err != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)):
		return nil, errTimeout
	case err != nil:
		return nil, errUnreachable
	case int64(len(body)) > max:
		return nil, errTooLarge
	}
	*etag = resp.Header.Get("ETag")
	if body == nil {
		body = []byte{}
	}
	return body, nil
}
