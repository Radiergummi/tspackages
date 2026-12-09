package web_test

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/githubrepo"
	"github.com/radiergummi/tspackages/internal/records"
	"github.com/radiergummi/tspackages/internal/web"
)

const libRemote = "https://github.com/acme/lib.git"

// libRepo is what GitHub says about acme/lib.
func libRepo() githubrepo.Repo {
	return githubrepo.Repo{
		FullName: "acme/lib", Description: "From <GitHub>", Homepage: "https://lib.example.com", DefaultBranch: "main", License: "Apache-2.0",
		Topics: []string{"php", "schema"}, PushedAt: time.Now().Add(-50 * time.Hour), OpenIssues: 4,
		Contributors: []githubrepo.Contributor{
			{Login: "ada", AvatarURL: "https://avatars.githubusercontent.com/u/1?v=4"}, {Login: "bob", AvatarURL: "https://avatars.githubusercontent.com/u/2?v=4"},
			{Login: "dependabot[bot]", AvatarURL: "https://avatars.githubusercontent.com/in/29110?v=4"}, {Login: "no-avatar"},
		},
		Releases: map[string]githubrepo.Release{
			"v1.1.0": {Name: "One one", Body: "## Fixed\n\n- a bug, see [the guide](docs/guide.md)\n\n<script>alert(1)</script>\n", PublishedAt: time.Now().Add(-72 * time.Hour)},
		},
	}
}

// repoWeb has acme/lib, built from libRemote at Dir "pkg" with a readme,
// and acme/upload, an upload whose manifest names a repository. calls counts
// the lookups of repository data, by remote.
func repoWeb(t *testing.T, repo func(remote string) (githubrepo.Repo, bool)) (*web.Web, *atomic.Int64) {
	t.Helper()
	origin := web.Origin{Remote: libRemote, Tag: "v1.1.0", Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Dir: "pkg"}
	cat := &readmeCatalog{
		fakeCatalog: &fakeCatalog{
			pkgs: []web.Package{
				{Name: "acme/lib", Latest: "1.1.0", Remote: libRemote, Source: "repos", SourceType: "git", Versions: []web.VersionRef{{Version: "1.1.0"}, {Version: "1.0.0"}}},
				{Name: "acme/upload", Latest: "1.0.0", Source: "hosted", SourceType: "storage", Versions: []web.VersionRef{{Version: "1.0.0"}}},
				{Name: "acme/own", Description: "Its own words", Latest: "1.0.0", Remote: libRemote, Versions: []web.VersionRef{{Version: "1.0.0"}}},
				{Name: "other/secret", Latest: "1.0.0", Remote: libRemote, Versions: []web.VersionRef{{Version: "1.0.0"}}},
			},
			vers: map[string]web.Version{
				"acme/lib@1.1.0": {Name: "acme/lib", Version: "1.1.0", Origin: origin},
				"acme/lib@1.0.0": {Name: "acme/lib", Version: "1.0.0", Origin: web.Origin{Remote: libRemote, Tag: "v1.0.0", Commit: "b1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Dir: "pkg"}},
				"acme/upload@1.0.0": {Name: "acme/upload", Version: "1.0.0", Repository: "https://github.com/acme/lib",
					Origin: web.Origin{Uploader: &records.Uploader{Login: "dev@acme"}}},
				"other/secret@1.0.0": {Name: "other/secret", Version: "1.0.0", Origin: origin},
				"acme/own@1.0.0":     {Name: "acme/own", Version: "1.0.0", License: "MIT", Origin: origin},
			},
		},
		readmes: map[string]web.Readme{
			"acme/lib@1.1.0":    {Name: "README.md", Body: []byte("# Lib\n\nSee [the guide](<docs/a b.md>), [up](../other.md), [top](/LICENSE) and [far](../../../x.md).\n")},
			"acme/upload@1.0.0": {Name: "README.md", Body: []byte("# Upload\n\nSee [the guide](docs/a.md).\n")},
		},
	}
	calls := new(atomic.Int64)
	o := web.Options{}
	if repo != nil {
		o.Repo = func(remote string) (githubrepo.Repo, bool) {
			calls.Add(1)
			return repo(remote)
		}
	}
	sec := catalogSection("composer", cat)
	sec.Title, sec.Client, sec.Use = "Composer", "Composer", composerUse
	return catalogWeb(t, o, sec), calls
}

func known(remote string) (githubrepo.Repo, bool) {
	if remote != libRemote {
		return githubrepo.Repo{}, false
	}
	return libRepo(), true
}

func TestRepositoryBlock(t *testing.T) {
	w, _ := repoWeb(t, known)
	rec := serve(t, w, "/packages/composer/acme/lib", acme)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<h2 id="r-repo">Repository</h2>`, `href="https://github.com/acme/lib"`, `<span class="skip">GitHub: </span>acme/lib`,
		"Last push", "2 days ago", `href="https://github.com/acme/lib/issues"`, "4 open issues and pull requests",
		`<img src="https://avatars.githubusercontent.com/u/1?v=4" alt="ada"`, `loading="lazy"`, `href="https://github.com/ada"`,
		"php", "schema", `href="https://lib.example.com"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q", want)
		}
	}
	// The last push may have gone to any branch: none is named.
	if strings.Contains(body, "to main") {
		t.Error("the last push is said to have gone to the default branch")
	}
	if strings.Contains(body, `href="https://github.com/dependabot`) {
		t.Error("a login that isn't a user name is linked")
	}
	if n := strings.Count(body, "<img "); n != 3 {
		t.Errorf("%d images, want the three contributors with an avatar", n)
	}
	if !strings.Contains(text(body), "no-avatar") {
		t.Error("a contributor without an avatar is not named")
	}
}

func TestRepositoryBlockAbsentWithoutData(t *testing.T) {
	none := func(string) (githubrepo.Repo, bool) { return githubrepo.Repo{}, false }
	for name, repo := range map[string]func(string) (githubrepo.Repo, bool){"no lookup": nil, "no data": none} {
		w, _ := repoWeb(t, repo)
		rec := serve(t, w, "/packages/composer/acme/lib", acme)
		if rec.Code != 200 {
			t.Fatalf("%s: code %d", name, rec.Code)
		}
		if body := rec.Body.String(); strings.Contains(body, "Repository</h2>") || strings.Contains(body, "avatars.githubusercontent.com") {
			t.Errorf("%s: the page has a repository block", name)
		}
	}
}

func TestRepositoryNotForUploads(t *testing.T) {
	// The lookup would answer for anything, as if the manifest's URL were asked for.
	w, calls := repoWeb(t, func(string) (githubrepo.Repo, bool) { return libRepo(), true })
	calls.Store(0)
	for _, p := range []string{"/packages/composer/acme/upload", "/packages/composer/acme/upload?version=1.0.0"} {
		rec := serve(t, w, p, acme)
		if rec.Code != 200 {
			t.Fatalf("%s: code %d", p, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "Repository</h2>") || strings.Contains(body, "open issues") || strings.Contains(body, "/blob/") {
			t.Errorf("%s: repository data on an uploaded package", p)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("repository data was looked up %d times for an upload", n)
	}
	rec := serve(t, w, "/packages/composer/acme/upload?version=1.0.0", acme)
	if !strings.Contains(rec.Body.String(), `<a href="https://github.com/acme/lib" rel="noopener noreferrer">https://github.com/acme/lib</a>`) {
		t.Error("the manifest's repository is not shown as a plain link")
	}
}

func TestRepositoryUnreadablePackage(t *testing.T) {
	w, calls := repoWeb(t, known)
	calls.Store(0)
	missing := serve(t, w, "/packages/composer/other/missing", acme)
	for _, p := range []string{"/packages/composer/other/secret", "/packages/composer/other/secret?version=1.0.0"} {
		rec := serve(t, w, p, acme)
		if rec.Code != 404 || rec.Body.String() != missing.Body.String() {
			t.Errorf("%s: code %d, or a body unlike a missing package's", p, rec.Code)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("repository data was looked up %d times for a package the caller may not read", n)
	}
}

func TestArchivedRepositoryNotice(t *testing.T) {
	for _, archived := range []bool{true, false} {
		w, _ := repoWeb(t, func(remote string) (githubrepo.Repo, bool) {
			r, ok := known(remote)
			r.Archived = archived
			return r, ok
		})
		body := serve(t, w, "/packages/composer/acme/lib", acme).Body.String()
		if got := strings.Contains(body, "archived"); got != archived {
			t.Errorf("archived %v: notice shown %v", archived, got)
		}
	}
}

func TestDescriptionFallsBackToRepository(t *testing.T) {
	w, _ := repoWeb(t, known)
	for _, p := range []string{"/", "/packages/composer", "/packages/composer/acme/lib", "/search?q=github"} {
		rec := serve(t, w, p, acme)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "From &lt;GitHub&gt;") {
			t.Errorf("%s: code %d, or the repository's description is missing", p, rec.Code)
		}
	}
	// What the package says of itself wins.
	own := serve(t, w, "/packages/composer/acme/own", acme).Body.String()
	if !strings.Contains(own, "Its own words") || strings.Contains(own, "From &lt;GitHub&gt;") || !strings.Contains(own, "MIT") || strings.Contains(own, "Apache-2.0") {
		t.Errorf("the repository's description or licence replaced the package's own:\n%s", own)
	}
	if list := serve(t, w, "/packages/composer", acme).Body.String(); !strings.Contains(list, "Its own words") {
		t.Error("the list lacks the package's own description")
	}
	// The licence GitHub found stands in too.
	if body := serve(t, w, "/packages/composer/acme/lib", acme).Body.String(); !strings.Contains(body, "Apache-2.0") {
		t.Error("the repository's licence is missing")
	}
}

func TestReleaseNotesOnVersionPage(t *testing.T) {
	w, _ := repoWeb(t, known)
	body := serve(t, w, "/packages/composer/acme/lib?version=1.1.0", acme).Body.String()
	_, notes, ok := strings.Cut(body, `<h2 id="notes">Release notes</h2>`)
	if !ok {
		t.Fatalf("no release notes:\n%s", body)
	}
	notes, _, _ = strings.Cut(notes, "</article>")
	for _, want := range []string{"<h3>Fixed</h3>", "<li>a bug", `href="https://github.com/acme/lib/releases/tag/v1.1.0"`} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "<script") || strings.Contains(notes, "alert(1)") && strings.Contains(notes, "<script>") {
		t.Errorf("script in the notes:\n%s", notes)
	}
	// Notes aren't a file of the repository: a relative link has no target.
	if strings.Contains(notes, "docs/guide.md\"") {
		t.Errorf("a relative link in the notes is a link:\n%s", notes)
	}
	// A version without a release has none.
	if other := serve(t, w, "/packages/composer/acme/lib?version=1.0.0", acme).Body.String(); strings.Contains(other, "Release notes") {
		t.Error("release notes on a version without a release")
	}
}

func TestReadmeRelativeLinkToGitHub(t *testing.T) {
	w, _ := repoWeb(t, known)
	const blob = `href="https://github.com/acme/lib/blob/a1b2c3d4e5f60718293a4b5c6d7e8f9012345678/`
	for _, p := range []string{"/packages/composer/acme/lib", "/packages/composer/acme/lib?version=1.1.0"} {
		body := serve(t, w, p, acme).Body.String()
		// In the package's directory, above it, from the repository's root,
		// and never above that root.
		for _, want := range []string{`pkg/docs/a%20b.md"`, `other.md"`, `LICENSE"`, `x.md"`} {
			if !strings.Contains(body, blob+want) {
				t.Errorf("%s: no link to %s at the commit:\n%s", p, want, body)
			}
		}
	}
	// Without repository data the same links are text.
	bare, _ := repoWeb(t, nil)
	if body := serve(t, bare, "/packages/composer/acme/lib", acme).Body.String(); strings.Contains(body, "/blob/") || !strings.Contains(body, "the guide") {
		t.Error("without repository data a relative link is not plain text")
	}
}

func TestDetachedReadmeHasNoGitHubLinks(t *testing.T) {
	cat := &readmeCatalog{
		fakeCatalog: &fakeCatalog{
			pkgs: []web.Package{{Name: "acme/lib", Latest: "1.1.0", Remote: libRemote, Versions: []web.VersionRef{{Version: "1.1.0"}}}},
			vers: map[string]web.Version{"acme/lib@1.1.0": {Name: "acme/lib", Version: "1.1.0", Origin: web.Origin{Remote: libRemote, Tag: "v1.1.0", Commit: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"}}},
		},
		// A description from metadata: where its file is in the repository isn't known.
		readmes: map[string]web.Readme{"acme/lib@1.1.0": {Name: "README.md", Body: []byte("See [the guide](docs/a.md).\n"), Detached: true}},
	}
	sec := catalogSection("composer", cat)
	sec.Title, sec.Client = "Composer", "Composer"
	dw := catalogWeb(t, web.Options{Repo: known}, sec)
	if body := serve(t, dw, "/packages/composer/acme/lib", acme).Body.String(); strings.Contains(body, "/blob/") || !strings.Contains(body, "the guide") {
		t.Errorf("a detached readme's relative link is a GitHub link:\n%s", body)
	}
}
