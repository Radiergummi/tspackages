package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/metrics"
	"github.com/radiergummi/tspackages/internal/resolve"
)

const (
	railVersions     = 5   // versions in the package page's rail
	maxVersionsShown = 200 // versions per page of the versions tab
)

// versionRow is a version in a list.
type versionRow struct {
	Version, URL string
	When, ISO    string
	Flags        []string // states that aren't the normal one
}

// depRow is a requirement; URL is set when it is a package the caller may
// read here.
type depRow struct {
	Name, URL, Constraint, Kind string
}

// tagRow is a dist-tag and the version it names.
type tagRow struct{ Tag, Version, URL string }

// tabLink is one of a package page's tabs.
type tabLink struct {
	Label, Icon, URL string
	Count            int // -1: the tab has no count
	Current          bool
}

type packageData struct {
	Ecosystem, EcoTitle, Client string
	Name, Description           string
	Use                         []Code
	Notices                     []string
	Tab                         string
	Tabs                        []tabLink
	Readme                      template.HTML // sanitised by internal/readme
	Repo                        *repoView     // nil without repository data
	Homepage                    link
	Versions                    []versionRow // the versions tab's page
	Pager                       pager
	Rail                        []versionRow
	Tags                        []tagRow // npm dist-tags, latest first
	VersionCount                int
	AllVersionsURL              string
	Requires                    []depRow
	UsedBy                      []row
	License, Runtime            string
	Source, Access              string
}

// fileRow is one file of a version.
type fileRow struct {
	Name, Size string
	Digests    []Digest
}

type versionData struct {
	Ecosystem, EcoTitle, Client string
	Name, Version, PackageURL   string
	When, ISO, Description      string
	Use                         []Code
	Files                       []fileRow
	Requires                    []depRow
	License, Runtime            string
	Homepage, Repository        link
	Suites                      []string
	Readme                      template.HTML // sanitised by internal/readme
	Notes                       template.HTML // release notes, sanitised by internal/readme
	Release                     link          // the release the notes are of
	Remote                      link
	Tag, Commit, CommitShort    string
	Dir                         string
	Uploader, Node, Attestation string
	UploaderTags                []string
}

// link is text that is a link only when URL is set.
type link struct{ Text, URL string }

// webLink links s only if it is an http or https URL; anything else is text.
func webLink(s string) link {
	if u, err := url.Parse(s); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		return link{Text: s, URL: s}
	}
	return link{Text: s}
}

// byteSize is n as people read sizes: "1.5 kB".
func byteSize(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}

// usedBy returns the packages of eco the caller may read whose latest
// version requires name.
func (w *Web) usedBy(c identity.Caller, eco, name string) []Summary {
	s, ok := w.section(eco)
	if !ok {
		return nil
	}
	key := s.key(name)
	var out []Summary
	for _, p := range w.readable(c, eco) {
		for _, r := range p.Requires {
			if s.key(r) == key {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// deps turns requirements into rows, linking those that are packages of the
// same ecosystem the caller may read.
func (w *Web) deps(c identity.Caller, s Section, reqs []Dependency) []depRow {
	here := map[string]string{} // key to name
	for _, p := range w.readable(c, s.Ecosystem) {
		here[s.key(p.Name)] = p.Name
	}
	out := make([]depRow, len(reqs))
	for i, r := range reqs {
		out[i] = depRow{Name: r.Name, Constraint: r.Constraint, Kind: r.Kind}
		if name, ok := here[s.key(r.Name)]; ok {
			out[i].URL = packageURL(s.Ecosystem, name, "")
		}
	}
	return out
}

func versionRows(eco, name string, refs []VersionRef, now time.Time) []versionRow {
	out := make([]versionRow, len(refs))
	for i, v := range refs {
		out[i] = versionRow{Version: v.Version, URL: packageURL(eco, name, v.Version), Flags: v.Notes}
		if v.Pre {
			out[i].Flags = append([]string{"pre-release"}, v.Notes...)
		}
		if !v.Time.IsZero() {
			out[i].When, out[i].ISO = relTime(v.Time, now), v.Time.UTC().Format(time.RFC3339)
		}
	}
	return out
}

// isNotFound reports a definite miss.
func isNotFound(err error) bool { return errors.Is(err, resolve.ErrNotFound) }

// catalogFailed answers a catalog error: a definite miss is the plain 404,
// anything else a 502 that says nothing about the cause.
func (w *Web) catalogFailed(rw http.ResponseWriter, r *http.Request, eco string, err error) {
	if errors.Is(err, resolve.ErrNotFound) {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	if errors.Is(err, ErrNotReady) {
		w.notReady(rw, r)
		return
	}
	slog.Warn("web: catalog failed", "ecosystem", eco, "error", err)
	w.failWith(rw, r, http.StatusBadGateway, "This page can't be shown right now", "The registry couldn't read this package's data. The status page may say why.")
}

// pkg is the page of a package, or with ?version= of one version. The
// caller's right to read the name is checked before the catalog is asked, so
// a name they may not read costs and answers exactly what a missing one does.
func (w *Web) pkg(rw http.ResponseWriter, r *http.Request, c identity.Caller) {
	if !w.loaded() {
		w.notReady(rw, r)
		return
	}
	s, ok := w.section(r.PathValue("eco"))
	name := r.PathValue("name")
	if !ok || name == "" || s.Catalog == nil || !authz.Allowed(c.Rules, s.Ecosystem, s.key(name), authz.Read, s.Match) {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if file := r.URL.Query().Get("file"); file != "" && r.URL.Query().Get("version") != "" {
		w.readmeImage(ctx, rw, r, s, name, r.URL.Query().Get("version"), file)
		return
	}
	if v := r.URL.Query().Get("version"); v != "" {
		w.version(ctx, rw, r, c, s, name, v)
		return
	}
	tab := r.URL.Query().Get("tab")
	if tab != "" && tab != "readme" && tab != "versions" && tab != "requires" && tab != "usedby" {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	p, err := s.Catalog.Package(ctx, name)
	if err != nil {
		w.catalogFailed(rw, r, s.Ecosystem, err)
		return
	}
	now := time.Now()
	base := packageURL(s.Ecosystem, p.Name, "")
	d := packageData{
		Ecosystem: s.Ecosystem, EcoTitle: s.Title, Client: s.Client, Name: p.Name, Description: p.Description, Tab: tab,
		VersionCount: len(p.Versions), AllVersionsURL: base + "?tab=versions", Access: "Read",
	}
	if authz.Allowed(c.Rules, s.Ecosystem, s.key(name), authz.Write, s.Match) {
		d.Access = "Read and publish"
	}
	if p.Source != "" {
		d.Source = p.Source
		if p.SourceType != "" {
			d.Source += " (" + p.SourceType + ")"
		}
	}
	if p.Withheld != "" {
		d.Notices = append(d.Notices, "This "+s.Noun+" is not served: "+p.Withheld+".")
	}
	repo, hasRepo := w.repoOf(p.Remote)
	if hasRepo {
		d.Repo = repoBlock(repo, now)
		if repo.Homepage != "" {
			d.Homepage = webLink(repo.Homepage)
		}
		if repo.Archived {
			d.Notices = append(d.Notices, "The repository of this "+s.Noun+" is archived on GitHub: it gets no new versions.")
		}
	}
	if s.Shadowed != nil {
		if first := s.Shadowed(s.key(name)); first != "" {
			d.Notices = append(d.Notices, fmt.Sprintf("The source %q is asked first for this name. If it has a %s of this name, clients get that one, not this.", first, s.Noun))
		}
	}
	// The newest version stands in when none is stable.
	shown := p.Latest
	if shown == "" && len(p.Versions) > 0 {
		shown = p.Versions[0].Version
	}
	var requires []Dependency
	var origin Origin  // of the shown version, when it is built from the package's remote
	var shownID string // the shown version's content, for its readme
	if shown != "" && p.Withheld == "" {
		if s.Use != nil {
			d.Use = codeWithHost(s.Use(p.Name, shown), hostOf(r, w.hostname))
		}
		switch v, err := s.Catalog.Version(ctx, name, shown); {
		case err == nil:
			requires, d.License, d.Runtime, shownID = v.Requires, v.License, v.Runtime, contentID(v)
			if d.Description == "" {
				d.Description = v.Description
			}
			if hasRepo && v.Origin.Remote == p.Remote {
				origin = v.Origin
			}
		case !errors.Is(err, resolve.ErrNotFound):
			w.catalogFailed(rw, r, s.Ecosystem, err)
			return
		}
	}
	if hasRepo {
		d.Description, d.License = cmp.Or(d.Description, repo.Description), cmp.Or(d.License, repo.License)
	}
	dependents := w.usedBy(c, s.Ecosystem, p.Name)
	// The readme is the page's front when there is one; else the versions.
	if p.Withheld == "" {
		d.Readme = w.renderedReadme(ctx, s, p.Name, shown, shownID, 2, blobLink(repo, origin.Commit, origin.Dir), repoKey(repo, origin))
	}
	versionsURL := base
	if d.Readme != "" {
		versionsURL = base + "?tab=versions"
		if tab == "" {
			tab = "readme"
		}
		d.Tabs = append(d.Tabs, tabLink{Label: "Readme", Icon: "book-open", URL: base, Count: -1, Current: tab == "readme"})
	} else if tab == "" || tab == "readme" {
		tab = "versions"
	}
	d.Tab = tab
	d.Tabs = append(d.Tabs,
		tabLink{Label: "Versions", Icon: "tag", URL: versionsURL, Count: len(p.Versions), Current: tab == "versions"},
		tabLink{Label: "Requires", Icon: "package", URL: base + "?tab=requires", Count: len(requires), Current: tab == "requires"},
		tabLink{Label: "Used by", Icon: "network", URL: base + "?tab=usedby", Count: len(dependents), Current: tab == "usedby"},
	)
	for _, tag := range slices.Sorted(maps.Keys(p.Tags)) {
		row := tagRow{Tag: tag, Version: p.Tags[tag], URL: packageURL(s.Ecosystem, p.Name, p.Tags[tag])}
		if tag == "latest" {
			d.Tags = slices.Insert(d.Tags, 0, row)
		} else {
			d.Tags = append(d.Tags, row)
		}
	}
	rows := versionRows(s.Ecosystem, p.Name, p.Versions, now)
	d.Rail = rows[:min(len(rows), railVersions)]
	switch tab {
	case "versions":
		start, end, pg, ok := paginate(r, len(rows), maxVersionsShown, base+"?tab=versions")
		if !ok {
			w.fail(rw, r, http.StatusNotFound)
			return
		}
		d.Versions, d.Pager = rows[start:end], pg
	case "requires":
		d.Requires = w.deps(c, s, requires)
	case "usedby":
		for _, u := range dependents {
			d.UsedBy = append(d.UsedBy, rowOf(s, u, now, false))
		}
	}
	w.render(rw, r, "package.html", page{Title: p.Name + ", " + s.Title, Nav: "packages", Data: d})
}

func hostOf(r *http.Request, fallback string) string {
	if r.Host != "" {
		return r.Host
	}
	return fallback
}

// version is the page of one version of a package the caller may read.
func (w *Web) version(ctx context.Context, rw http.ResponseWriter, r *http.Request, c identity.Caller, s Section, name, version string) {
	v, err := s.Catalog.Version(ctx, name, version)
	if err != nil {
		w.catalogFailed(rw, r, s.Ecosystem, err)
		return
	}
	d := versionData{
		Ecosystem: s.Ecosystem, EcoTitle: s.Title, Client: s.Client, Name: v.Name, Version: v.Version,
		PackageURL: packageURL(s.Ecosystem, v.Name, ""), Description: v.Description,
		Requires: w.deps(c, s, v.Requires), License: v.License, Runtime: v.Runtime, Suites: v.Suites,
		Tag: v.Origin.Tag, Commit: v.Origin.Commit, CommitShort: v.Origin.Commit[:min(len(v.Origin.Commit), 12)], Dir: v.Origin.Dir,
		Attestation: v.Origin.Attestation,
	}
	if !v.Time.IsZero() {
		d.When, d.ISO = relTime(v.Time, time.Now()), v.Time.UTC().Format(time.RFC3339)
	}
	if s.Use != nil {
		d.Use = codeWithHost(s.Use(v.Name, v.Version), hostOf(r, w.hostname))
	}
	for _, f := range v.Files {
		d.Files = append(d.Files, fileRow{Name: f.Name, Size: byteSize(f.Size), Digests: f.Digests})
	}
	if v.Homepage != "" {
		d.Homepage = webLink(v.Homepage)
	}
	if v.Repository != "" {
		d.Repository = webLink(v.Repository)
	}
	if v.Origin.Remote != "" {
		d.Remote = webLink(metrics.RedactRemote(v.Origin.Remote))
	}
	var linkTo func(string) string
	var linkKey string
	if repo, ok := w.repoOf(v.Origin.Remote); ok {
		linkTo, linkKey = blobLink(repo, v.Origin.Commit, v.Origin.Dir), repoKey(repo, v.Origin)
		if rel, ok := repo.Releases[v.Origin.Tag]; ok && v.Origin.Tag != "" && rel.Body != "" {
			d.Notes = w.releaseNotes(ctx, rel.Body)
			d.Release = link{Text: cmp.Or(rel.Name, v.Origin.Tag), URL: githubURL(repo, "releases", "tag", v.Origin.Tag)}
		}
	}
	d.Readme = w.renderedReadme(ctx, s, v.Name, v.Version, contentID(v), 3, linkTo, linkKey)
	if u := v.Origin.Uploader; u != nil {
		d.Uploader, d.Node, d.UploaderTags = u.Login, u.NodeName, u.Tags
		if d.Uploader == "" {
			d.Uploader = strings.Join(u.Tags, ", ")
			d.UploaderTags = nil
		}
	}
	w.render(rw, r, "version.html", page{Title: v.Name + " " + v.Version + ", " + s.Title, Nav: "packages", Data: d})
}
