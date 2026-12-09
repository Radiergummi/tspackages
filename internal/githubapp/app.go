package githubapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/radiergummi/tspackages/internal/upstream"
)

const (
	apiVersion   = "2022-11-28"
	acceptJSON   = "application/vnd.github+json"
	maxJSONBytes = 64 << 20
)

// errUnauthorized is a 401 from the API: the installation token is no longer
// valid.
var errUnauthorized = errors.New("github: unauthorized (status 401)")

// apiURL joins a path (already escaped) and query onto the API root.
func (a *App) apiURL(path, query string) (string, error) {
	if a.api == nil || a.api.Host == "" {
		return "", errors.New("github: invalid API URL")
	}
	u := *a.api
	u.Path = strings.TrimSuffix(u.Path, "/") + path
	u.RawPath = ""
	if ep := a.api.EscapedPath(); ep != "" {
		u.RawPath = strings.TrimSuffix(ep, "/") + path
	}
	u.RawQuery = query
	return u.String(), nil
}

// ErrAuthFailed wraps a failed exchange of the App's JWT for an
// installation token.
var ErrAuthFailed = errors.New("github: App authentication failed")

// withToken runs fn with an installation token narrowed to apiPermissions.
// On a 401 it drops the token, mints another and runs fn once more.
func (a *App) withToken(ctx context.Context, fn func(token string) error) error {
	for attempt := 0; ; attempt++ {
		tok, err := a.apiTokens.Token(ctx)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrAuthFailed, err)
		}
		err = fn(tok)
		if !errors.Is(err, errUnauthorized) || attempt > 0 {
			return err
		}
		a.apiTokens.forget(tok)
	}
}

// newAPIRequest builds a request to an API URL carrying the token.
func newAPIRequest(ctx context.Context, target, token, accept string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", accept)
	req.Header.Set("X-Github-Api-Version", apiVersion)
	return req, nil
}

// RateLimitError reports an exhausted rate limit. Reset is when it lifts and
// is zero when GitHub did not say.
type RateLimitError struct{ Reset time.Time }

func (e *RateLimitError) Error() string {
	if e.Reset.IsZero() {
		return "github: rate limited"
	}
	return "github: rate limited until " + e.Reset.UTC().Format(time.RFC3339)
}

func (e *RateLimitError) Is(target error) bool { return target == ErrRateLimited }

// ErrRateLimited matches every *RateLimitError.
var ErrRateLimited = errors.New("github: rate limited")

// RateLimit returns the remaining requests and the reset time from the last
// response that carried them; remaining is -1 before any did.
func (a *App) RateLimit() (remaining int, reset time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.remaining, a.reset
}

// OnResponse sets f to be called with the status of every answered API
// request; a downloaded asset counts as 200. f must be safe for concurrent use.
func (a *App) OnResponse(f func(status int)) { a.onResponse.Store(&f) }

func (a *App) observe(status int) {
	if f := a.onResponse.Load(); f != nil {
		(*f)(status)
	}
}

func (a *App) noteRate(h http.Header) {
	rem, err := strconv.Atoi(h.Get("X-Ratelimit-Remaining"))
	if err != nil {
		return
	}
	a.mu.Lock()
	a.remaining = rem
	if ts, err := strconv.ParseInt(h.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
		a.reset = time.Unix(ts, 0).UTC()
	}
	a.mu.Unlock()
}

// statusError turns a non-success answer into an error: a 401 into
// errUnauthorized, an exhausted limit (429, or 403 with no requests left) into
// *RateLimitError, anything else into a plain status error. The URL's query is
// left out.
func (a *App) statusError(resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return errUnauthorized
	case resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-Ratelimit-Remaining") == "0":
		rl := &RateLimitError{}
		if ts, err := strconv.ParseInt(resp.Header.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
			rl.Reset = time.Unix(ts, 0).UTC()
		} else if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
			rl.Reset = a.now().Add(time.Duration(s) * time.Second)
		}
		return rl
	}
	return fmt.Errorf("github: status %d for %s", resp.StatusCode, resp.Request.URL.Path)
}

// OpenAsset opens a release asset's bytes. GitHub redirects the API URL to a
// signed download host; the token is not sent there. The caller closes the
// body. The size is the declared one, -1 if unknown. A body above maxBytes
// fails with upstream.ErrTooLarge.
func (a *App) OpenAsset(ctx context.Context, r Repo, assetID int64, maxBytes int64) (io.ReadCloser, int64, error) {
	path, err := repoPath(r)
	if err != nil {
		return nil, 0, err
	}
	target, err := a.apiURL(path+"/releases/assets/"+strconv.FormatInt(assetID, 10), "")
	if err != nil {
		return nil, 0, err
	}
	var body io.ReadCloser
	var size int64
	err = a.withToken(ctx, func(tok string) error {
		req, err := newAPIRequest(ctx, target, tok, "application/octet-stream")
		if err != nil {
			return err
		}
		b, n, _, err := a.client.OpenRequest(req, maxBytes)
		if err == nil {
			a.observe(http.StatusOK)
		}
		if se, ok := errors.AsType[*upstream.StatusError](err); ok {
			a.observe(se.Code)
			switch se.Code {
			case http.StatusUnauthorized:
				return errUnauthorized
			case http.StatusTooManyRequests:
				return &RateLimitError{}
			}
		}
		body, size = b, n
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return body, size, nil
}

// repoPath is "/repos/<owner>/<repo>" for r.FullName.
func repoPath(r Repo) (string, error) {
	owner, name, ok := strings.Cut(r.FullName, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("github: invalid repository name %q", r.FullName)
	}
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name), nil
}
