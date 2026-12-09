package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"net/url"
	"path"
	"regexp"
	"time"

	"github.com/radiergummi/tspackages/internal/flight"
	"github.com/radiergummi/tspackages/internal/githubrepo"
	"github.com/radiergummi/tspackages/internal/readme"
)

// person is a contributor in the Repository block. URL is set for a login
// that is a user's.
type person struct{ Login, Avatar, URL string }

// repoView is the Repository block of a package's page.
type repoView struct {
	Name, URL         string
	Pushed, PushedISO string // the last push, to any branch
	Issues, IssuesURL string
	People            []person
	Topics            []string
}

// userLogin is a login that names a user's profile; an app's ("x[bot]")
// doesn't.
var userLogin = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// repoOf returns what GitHub says about the repository a package is built
// from. remote is the remote an operator configured for a git source, never
// a URL from a package's metadata; an upload has none and is never looked up.
func (w *Web) repoOf(remote string) (githubrepo.Repo, bool) {
	if w.repo == nil || remote == "" {
		return githubrepo.Repo{}, false
	}
	return w.repo(remote)
}

// githubURL is a page of repository r on github.com.
func githubURL(r githubrepo.Repo, elem ...string) string {
	return (&url.URL{Scheme: "https", Host: "github.com", Path: "/" + path.Join(append([]string{r.FullName}, elem...)...)}).String()
}

func repoBlock(r githubrepo.Repo, now time.Time) *repoView {
	v := &repoView{Name: r.FullName, URL: githubURL(r), IssuesURL: githubURL(r, "issues"), Topics: r.Topics}
	if !r.PushedAt.IsZero() {
		v.Pushed, v.PushedISO = relTime(r.PushedAt, now), r.PushedAt.UTC().Format(time.RFC3339)
	}
	switch r.OpenIssues {
	case 0:
		v.Issues = "No open issues or pull requests"
	case 1:
		v.Issues = "1 open issue or pull request"
	default:
		v.Issues = fmt.Sprintf("%d open issues and pull requests", r.OpenIssues)
	}
	for _, c := range r.Contributors {
		p := person{Login: c.Login, Avatar: c.AvatarURL}
		if userLogin.MatchString(c.Login) {
			p.URL = "https://github.com/" + c.Login
		}
		v.People = append(v.People, p)
	}
	return v
}

// blobLink resolves a readme's relative links to files on GitHub at commit,
// from directory dir of the repository: a link may climb out of dir or
// start at the repository's root, and never leaves the repository. It is
// nil without a commit.
func blobLink(r githubrepo.Repo, commit, dir string) func(string) string {
	if commit == "" {
		return nil
	}
	return func(p string) string {
		if !path.IsAbs(p) {
			p = path.Join("/", dir, p)
		}
		return githubURL(r, "blob", commit, path.Clean(p))
	}
}

// repoKey names what blobLink(r, o.Commit, o.Dir) links to; "" when that
// is nothing.
func repoKey(r githubrepo.Repo, o Origin) string {
	if o.Commit == "" {
		return ""
	}
	return r.FullName + "\x00" + o.Commit + "\x00" + o.Dir
}

// releaseNotes renders a release's notes like a readme, with the same
// bounds. They are kept by their content: notes can be edited on GitHub.
func (w *Web) releaseNotes(ctx context.Context, body string) template.HTML {
	sum := sha256.Sum256([]byte(body))
	key := "notes\x00" + hex.EncodeToString(sum[:])
	if h, ok := w.readmes.Get(key); ok {
		return h
	}
	h, _ := flight.Do(ctx, &w.rendering, key, func() (template.HTML, error) {
		return w.bounded(ctx, key, func() template.HTML {
			return readme.Render("notes.md", []byte(body), readme.Options{TopHeading: 2})
		})
	})
	return h
}
