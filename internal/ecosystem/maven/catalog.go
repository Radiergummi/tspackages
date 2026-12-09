package maven

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/web"
)

// catalog describes the artifacts of the storage sources for the web
// interface. A name is "groupId:artifactId" in its exact case, described by
// the first source that has it.
type catalog struct {
	all     []Source // every source, in order: claims decide who is asked for a name
	sources []*StorageSource

	mu     sync.Mutex
	stored map[*StorageSource]map[string]storedSummary
}

// storedSummary is an artifact's summary and the state of its index when
// the summary was built.
type storedSummary struct {
	size    int64
	modTime time.Time
	etag    string
	summary web.Summary
}

// asked reports whether the endpoint would ask src for the artifact.
func (c *catalog) asked(src *StorageSource, coords Coords) bool {
	cands, _ := resolve.Candidates(c.all, coords.Key(), matchKey)
	return slices.Contains(cands, Source(src))
}

// NewCatalog returns the catalog of the storage sources among sources, in
// their order. Registry sources are not listed.
func NewCatalog(sources []Source) web.Catalog {
	c := &catalog{all: sources, stored: map[*StorageSource]map[string]storedSummary{}}
	for _, s := range sources {
		if s, ok := s.(*StorageSource); ok {
			c.sources = append(c.sources, s)
		}
	}
	return c
}

// Use returns how a project depends on version of "groupId:artifactId", in
// a POM and in a Gradle build file.
func Use(name, version string) []web.Code {
	group, artifact, _ := strings.Cut(name, ":")
	return []web.Code{
		{Label: "Maven", File: "pom.xml", Lang: "xml", Text: "<dependency>\n  <groupId>" + group + "</groupId>\n  <artifactId>" + artifact +
			"</artifactId>\n  <version>" + version + "</version>\n</dependency>"},
		{Label: "Gradle", File: "build.gradle.kts", Lang: "kotlin", Text: `implementation("` + name + ":" + version + `")`},
	}
}

// pomSummary is what the catalog shows of a stored POM.
type pomSummary struct {
	Description string `xml:"description"`
	URL         string `xml:"url"`
	Licenses    []struct {
		Name string `xml:"name"`
	} `xml:"licenses>license"`
	SCM struct {
		URL string `xml:"url"`
	} `xml:"scm"`
	Dependencies []struct {
		GroupID    string `xml:"groupId"`
		ArtifactID string `xml:"artifactId"`
		Version    string `xml:"version"`
		Scope      string `xml:"scope"`
		Optional   string `xml:"optional"`
	} `xml:"dependencies>dependency"`
}

// requires lists the POM's dependencies by name. A test dependency is
// "dev", an optional one "optional", and any scope other than compile and
// runtime is named.
func (p pomSummary) requires() []web.Dependency {
	var out []web.Dependency
	for _, d := range p.Dependencies {
		dep := web.Dependency{Name: strings.TrimSpace(d.GroupID) + ":" + strings.TrimSpace(d.ArtifactID), Constraint: strings.TrimSpace(d.Version)}
		switch scope := strings.TrimSpace(d.Scope); {
		case strings.TrimSpace(d.Optional) == "true":
			dep.Kind = "optional"
		case scope == "test":
			dep.Kind = "dev"
		case scope != "" && scope != "compile" && scope != "runtime":
			dep.Kind = scope
		}
		out = append(out, dep)
	}
	slices.SortFunc(out, func(a, b web.Dependency) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// preRelease matches the qualifiers Maven orders before a release.
var preRelease = regexp.MustCompile(`(?i)[-.](alpha|beta|milestone|rc|cr|a|b|m)[-.]?\d*$`)

// pre reports whether v is a SNAPSHOT or carries a pre-release qualifier.
func pre(v string) bool { return IsSnapshot(v) || preRelease.MatchString(v) }

// found is an artifact in the source that has it.
type found struct {
	coords   Coords // without a version
	s        *StorageSource
	idx      map[string]indexEntry
	versions []string // highest first
}

func (f found) name() string { return f.coords.Group + ":" + f.coords.Artifact }

// coordsOf splits "groupId:artifactId".
func coordsOf(name string) (Coords, bool) {
	group, artifact, ok := strings.Cut(name, ":")
	if !ok || group == "" || artifact == "" || strings.Contains(artifact, ":") || storage.ValidKey(artifactPrefix(Coords{Group: group, Artifact: artifact})+"x") != nil {
		return Coords{}, false
	}
	return Coords{Group: group, Artifact: artifact}, true
}

func load(ctx context.Context, s *StorageSource, c Coords) (found, error) {
	// The index is rebuilt from the store when it is missing, so an unknown
	// artifact is one that has no index document.
	if _, err := s.d.Stat(ctx, indexKey(c)); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return found{}, fmt.Errorf("%w: %s:%s", resolve.ErrNotFound, c.Group, c.Artifact)
		}
		return found{}, err
	}
	idx, _, _, err := s.readIndex(ctx, c)
	if err != nil {
		return found{}, err
	}
	f := found{coords: c, s: s, idx: idx}
	for v := range idx {
		f.versions = append(f.versions, v)
	}
	slices.SortFunc(f.versions, func(a, b string) int { return CompareVersions(b, a) })
	return f, nil
}

func (c *catalog) find(ctx context.Context, name string) (found, error) {
	coords, ok := coordsOf(name)
	if !ok {
		return found{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
	}
	for _, s := range c.sources {
		if !c.asked(s, coords) {
			continue
		}
		f, err := load(ctx, s, coords)
		if errors.Is(err, resolve.ErrNotFound) {
			continue
		}
		return f, err
	}
	return found{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
}

// storedFile is a file of a version with its sidecar.
type storedFile struct {
	name string
	sc   sidecar
}

// files lists a version's files with their sidecars, by name.
func (f found) files(ctx context.Context, version string) ([]storedFile, error) {
	coords := f.coords
	coords.Version = version
	prefix := filesPrefix(coords)
	var out []storedFile
	for info, err := range f.s.d.List(ctx, prefix) {
		if err != nil {
			return nil, err
		}
		seg, ok := strings.CutSuffix(strings.TrimPrefix(info.Key, prefix), sidecarSuffix)
		if !ok || strings.Contains(seg, "/") {
			continue
		}
		name, err := storage.UnescapeSegment(seg)
		if err != nil {
			continue
		}
		sc, _, err := f.s.readSidecar(ctx, info.Key)
		if err != nil {
			continue
		}
		out = append(out, storedFile{name: name, sc: sc})
	}
	slices.SortFunc(out, func(a, b storedFile) int { return strings.Compare(a.name, b.name) })
	return out, nil
}

// pom reads the newest POM among a version's files.
func (f found) pom(ctx context.Context, version string, files []storedFile) (pomSummary, storedFile, bool) {
	var newest storedFile
	for _, file := range files {
		if strings.HasSuffix(file.name, ".pom") && !file.sc.Uploaded.Before(newest.sc.Uploaded) {
			newest = file
		}
	}
	if newest.name == "" {
		return pomSummary{}, storedFile{}, false
	}
	coords := f.coords
	coords.Version = version
	rc, _, err := f.s.d.Get(ctx, fileKey(coords, newest.name))
	if err != nil {
		return pomSummary{}, newest, true
	}
	defer rc.Close()
	var doc struct {
		XMLName xml.Name
		pomSummary
	}
	if err := DecodeXML(io.LimitReader(rc, UploadXML.MaxBytes), UploadXML, &doc); err != nil {
		return pomSummary{}, newest, true
	}
	return doc.pomSummary, newest, true
}

func (f found) summary(ctx context.Context) web.Summary {
	out := web.Summary{Name: f.name(), Source: f.s.name, SourceType: "storage"}
	for _, e := range f.idx {
		if e.POM.After(out.Updated) {
			out.Updated = e.POM
		}
	}
	if i := slices.IndexFunc(f.versions, func(v string) bool { return !pre(v) }); i >= 0 {
		out.Latest = f.versions[i]
	}
	shown := out.Latest
	if shown == "" && len(f.versions) > 0 {
		shown = f.versions[0]
	}
	if shown == "" {
		return out
	}
	files, err := f.files(ctx, shown)
	if err != nil {
		return out
	}
	p, _, _ := f.pom(ctx, shown, files)
	out.Description = strings.Join(strings.Fields(p.Description), " ")
	// What a consumer gets by default: no test, provided or optional
	// dependencies.
	for _, d := range p.requires() {
		if d.Kind == "" {
			out.Requires = append(out.Requires, d.Name)
		}
	}
	return out
}

func (c *catalog) Packages(ctx context.Context) ([]web.Summary, error) {
	var out []web.Summary
	seen := map[string]bool{}
	for _, s := range c.sources {
		summaries, err := c.storedSummaries(ctx, s)
		if err != nil {
			return nil, fmt.Errorf("maven source %q: %w", s.name, err)
		}
		for _, sum := range summaries {
			coords, ok := coordsOf(sum.Name)
			if ok && !seen[sum.Name] && c.asked(s, coords) {
				seen[sum.Name] = true
				out = append(out, sum)
			}
		}
	}
	return out, nil
}

// storedSummaries lists a source's artifacts by their index documents. An
// artifact's summary is rebuilt only when its index changed since the last
// call, so an unchanged store costs one listing.
func (c *catalog) storedSummaries(ctx context.Context, s *StorageSource) ([]web.Summary, error) {
	c.mu.Lock()
	prev := c.stored[s]
	c.mu.Unlock()
	next := map[string]storedSummary{}
	var out []web.Summary
	for info, err := range s.d.List(ctx, "maven/") {
		if err != nil {
			return nil, err
		}
		parts := strings.Split(strings.TrimPrefix(info.Key, "maven/"), "/")
		if len(parts) != 3 || parts[2] != "index.json" || strings.HasPrefix(parts[0], "~") {
			continue
		}
		group, gerr := storage.UnescapeSegment(parts[0])
		artifact, aerr := storage.UnescapeSegment(parts[1])
		if gerr != nil || aerr != nil {
			continue
		}
		name := group + ":" + artifact
		if p, ok := prev[name]; ok && p.size == info.Size && p.modTime.Equal(info.ModTime) && p.etag == info.ETag {
			next[name] = p
			out = append(out, p.summary)
			continue
		}
		f, err := load(ctx, s, Coords{Group: group, Artifact: artifact})
		if errors.Is(err, resolve.ErrNotFound) {
			continue
		}
		if err != nil {
			// Entries not reached this time stay, so they aren't read again.
			for name, p := range prev {
				if _, ok := next[name]; !ok {
					next[name] = p
				}
			}
			c.mu.Lock()
			c.stored[s] = next
			c.mu.Unlock()
			return nil, err
		}
		sum := f.summary(ctx)
		next[name] = storedSummary{size: info.Size, modTime: info.ModTime, etag: info.ETag, summary: sum}
		out = append(out, sum)
	}
	c.mu.Lock()
	c.stored[s] = next
	c.mu.Unlock()
	return out, nil
}

func (c *catalog) Package(ctx context.Context, name string) (web.Package, error) {
	f, err := c.find(ctx, name)
	if err != nil {
		return web.Package{}, err
	}
	p := web.Package{Summary: f.summary(ctx)}
	for _, v := range f.versions {
		p.Versions = append(p.Versions, web.VersionRef{Version: v, Time: f.idx[v].POM, Pre: pre(v)})
	}
	return p, nil
}

func (c *catalog) Version(ctx context.Context, name, version string) (web.Version, error) {
	f, err := c.find(ctx, name)
	if err != nil {
		return web.Version{}, err
	}
	entry, ok := f.idx[version]
	if !ok {
		return web.Version{}, fmt.Errorf("%w: %s:%s", resolve.ErrNotFound, name, version)
	}
	files, err := f.files(ctx, version)
	if err != nil {
		return web.Version{}, err
	}
	out := web.Version{Name: f.name(), Version: version, Time: entry.POM}
	p, pomFile, ok := f.pom(ctx, version, files)
	if ok {
		var licenses []string
		for _, l := range p.Licenses {
			if n := strings.TrimSpace(l.Name); n != "" {
				licenses = append(licenses, n)
			}
		}
		out.Description, out.License = strings.Join(strings.Fields(p.Description), " "), strings.Join(licenses, ", ")
		out.Homepage, out.Repository, out.Requires = strings.TrimSpace(p.URL), strings.TrimSpace(p.SCM.URL), p.requires()
		uploader := pomFile.sc.Uploader
		out.Origin = web.Origin{Uploader: &uploader}
	}
	for _, file := range files {
		out.Files = append(out.Files, web.File{Name: file.name, Size: file.sc.Size, Digests: []web.Digest{
			{Label: "sha256", Value: file.sc.Digests.SHA256}, {Label: "sha1", Value: file.sc.Digests.SHA1},
		}})
	}
	return out, nil
}
