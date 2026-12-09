package web_test

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/ecosystem"
	"github.com/radiergummi/tspackages/internal/ecosystem/composer"
	"github.com/radiergummi/tspackages/internal/ecosystem/maven"
	"github.com/radiergummi/tspackages/internal/ecosystem/npm"
	"github.com/radiergummi/tspackages/internal/ecosystem/pypi"
	"github.com/radiergummi/tspackages/internal/githubrepo"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/web"
)

// previewWeb has every ecosystem whose section the web tests can import.
func previewWeb() *web.Web {
	return web.New(web.Options{
		Hostname:   "preview",
		Capability: "example.com/cap/tspackages",
		Ecosystems: []ecosystem.Ecosystem{named("composer"), named("pypi"), named("npm"), named("maven")},
		Sources: []web.StatusSource{fakeSource{
			{Name: "repos https://github.com/acme/schema.git", Ecosystem: "composer", OK: true, Detail: "last sync 2026-12-09T07:29:43Z"},
			{Name: "packagist", Ecosystem: "composer", OK: true, Detail: "no upstream fetch has failed"},
			{Name: "hosted", Ecosystem: "npm", OK: false, Detail: "store unreachable"},
		}},
		Sections: []web.Section{
			withCatalog(composer.StatusSection(nil, nil, nil), previewReadmes), pypi.StatusSection(nil, nil, nil),
			withCatalog(npm.StatusSection(nil), previewNPM), maven.StatusSection(nil),
		},
		Repo: func(remote string) (githubrepo.Repo, bool) { return previewRepo, remote == previewRemote },
	})
}

// previewRemote is the remote acme/schema is built from in the preview, and
// previewRepo what GitHub says about it.
const previewRemote = "https://github.com/acme/schema.git"

var previewRepo = githubrepo.Repo{
	FullName: "acme/schema", Description: "Shared schema definitions.", Homepage: "https://schema.example.com", DefaultBranch: "main",
	Topics: []string{"php", "json-schema", "contracts"}, PushedAt: ago(50 * time.Hour), OpenIssues: 4,
	Contributors: []githubrepo.Contributor{{Login: "ada"}, {Login: "grace"}, {Login: "dependabot[bot]"}},
	Releases:     map[string]githubrepo.Release{"v2.4.1": {Name: "2.4.1", Body: "## Fixed\n\n- Supplier documents with an empty `capabilities` list validate again.\n\n## Changed\n\n- `Project::fromArray()` reports every violation, not the first.\n"}},
}

func withCatalog(s web.Section, c web.Catalog) web.Section {
	s.Catalog = c
	if s.Use == nil {
		s.Use = composerUse
	}
	return s
}

func ago(d time.Duration) time.Time { return time.Now().Add(-d) }

// previewComposer is the test catalog (acme/schema with versions, files and
// dependents) plus a few more packages for the lists.
var previewComposer = func() *fakeCatalog {
	c := schemaCatalog()
	// Built from a remote the preview has repository data for.
	c.pkgs[0].Remote = previewRemote
	for k, v := range c.vers {
		if v.Name == "acme/schema" {
			v.Origin.Remote = previewRemote
			c.vers[k] = v
		}
	}
	c.pkgs = append(c.pkgs, previewMore.pkgs...)
	many := web.Package{Name: "acme/many", Description: "A package with a long history.", Latest: "1.39.0", Updated: ago(time.Hour)}
	for i := 39; i >= 0; i-- {
		many.Versions = append(many.Versions, web.VersionRef{Version: fmt.Sprintf("1.%d.0", i), Time: ago(time.Duration(40-i) * 24 * time.Hour)})
	}
	c.pkgs = append(c.pkgs, many)
	return c
}()

var previewMore = &fakeCatalog{pkgs: []web.Package{
	{Name: "acme/laravel-audit", Description: "Audit log middleware for Laravel applications.", Latest: "0.9.3", Updated: ago(50 * 24 * time.Hour), Source: "hosted", SourceType: "storage"},
	{Name: "acme/twice", Withheld: "declared by several remotes"},
}}

var previewNPM = &fakeCatalog{pkgs: []web.Package{
	{Name: "@acme/ui", Description: "Vue components and design tokens.", Latest: "5.1.0", Updated: ago(20 * time.Hour), Keywords: []string{"vue", "schema"}},
	{Name: "@acme/eslint-config", Description: "Lint rules shared by the front-end repositories.", Latest: "3.0.2", Updated: ago(5 * 24 * time.Hour)},
	{Name: "@acme/api-client", Latest: "2.8.0"},
}}

// TestPreview serves the pages with fake data for a browser. It runs only
// when TSP_WEB_PREVIEW holds a listen address:
//
//	TSP_WEB_PREVIEW=127.0.0.1:8377 go test ./internal/web -run '^TestPreview$' -timeout 0
func TestPreview(t *testing.T) {
	addr := os.Getenv("TSP_WEB_PREVIEW")
	if addr == "" {
		t.Skip("TSP_WEB_PREVIEW is not set")
	}
	mux := http.NewServeMux()
	w := previewWeb()
	w.Mount(mux)
	w.Refresh(t.Context())
	caller := reader()
	caller.NodeName = "preview"
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("serving on http://%s", ln.Addr())
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(rw, r.WithContext(identity.WithCaller(r.Context(), *caller)))
	})}
	t.Fatal(srv.Serve(ln))
}

// previewReadmes gives the preview's packages a readme with what readmes
// usually hold: headings, a table, code, a task list and a picture.
var previewReadmes = &readmeCatalog{fakeCatalog: previewComposer,
	readmes: map[string]web.Readme{"acme/schema@2.4.1": {Name: "README.md", Body: []byte(`# Schema

Value objects and JSON Schema documents for the entities that Acme services exchange: suppliers, capabilities, projects and search requirements.

![A small picture](img/a.svg)

## Usage

` + "```php" + `
use Acme\Schema\Supplier;

$supplier = Supplier::fromArray($payload);
$supplier->validate(); // throws on a mismatch
` + "```" + `

| Entity | Document |
| --- | --- |
| Supplier | ` + "`resources/schema/supplier.json`" + ` |
| Project | ` + "`resources/schema/project.json`" + ` |

- [x] Suppliers
- [ ] Contracts

> Tag a commit on ` + "`main`" + ` to release. See the [changelog](CHANGELOG.md) and <a href="https://example.com/docs">the docs</a>.
`)}},
	files: map[string][]byte{"acme/schema@2.4.1:img/a.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 40" width="120" height="40"><rect width="120" height="40" rx="6" fill="#0b4fd3"/><circle cx="20" cy="20" r="8" fill="#fff"/></svg>`)},
}
