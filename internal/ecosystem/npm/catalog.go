package npm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/radiergummi/tspackages/internal/archive"
	"github.com/radiergummi/tspackages/internal/readme"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/web"
)

// catalog describes the packages of the storage sources for the web
// interface. A name is described by the first source that has it.
type catalog struct {
	all     []Source // every source, in order: claims decide who is asked for a name
	sources []*StorageSource

	mu     sync.Mutex
	stored map[*StorageSource]map[string]storedSummary
}

// storedSummary is a package's summary and the state of its index and
// dist-tags documents when the summary was built.
type storedSummary struct {
	index, tags fileState
	summary     web.Summary
}

// fileState is what a listing tells about an object.
type fileState struct {
	size    int64
	modTime time.Time
	etag    string
}

// asked reports whether the endpoint would ask src for the name.
func (c *catalog) asked(src *StorageSource, norm string) bool {
	cands, _ := resolve.Candidates(c.all, norm, Match)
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

// Use returns how a project adds version of a package, with npm and with
// pnpm.
func Use(name, version string) []web.Code {
	return []web.Code{
		{Label: "npm", Text: "npm install " + name + "@" + version},
		{Label: "pnpm", Text: "pnpm add " + name + "@" + version},
	}
}

// manifest is what the catalog shows of a version's package.json.
type manifest struct {
	Description string          `json:"description"`
	Homepage    string          `json:"homepage"`
	Keywords    json.RawMessage `json:"keywords"`
	License     json.RawMessage `json:"license"`
	Repository  json.RawMessage `json:"repository"`
	Engines     json.RawMessage `json:"engines"`
	Deps        json.RawMessage `json:"dependencies"`
	Peer        json.RawMessage `json:"peerDependencies"`
	Optional    json.RawMessage `json:"optionalDependencies"`
	Dev         json.RawMessage `json:"devDependencies"`
}

// parseManifest reads a stored version object. Every field is taken only
// in the shape npm documents; anything else is left empty.
func parseManifest(doc json.RawMessage) manifest {
	var m manifest
	_ = json.Unmarshal(doc, &m) // a field of another type leaves the rest as parsed
	return m
}

// stringOr reads raw as a string, or as an object's field.
func stringOr(raw json.RawMessage, field string) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		_ = json.Unmarshal(obj[field], &s)
	}
	return s
}

func stringList(raw json.RawMessage) []string {
	var out []string
	_ = json.Unmarshal(raw, &out)
	return out
}

// deps reads a dependencies object into rows of kind, sorted by name.
func deps(raw json.RawMessage, kind string) []web.Dependency {
	var obj map[string]string
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	var out []web.Dependency
	for _, name := range slices.Sorted(maps.Keys(obj)) {
		out = append(out, web.Dependency{Name: name, Constraint: obj[name], Kind: kind})
	}
	return out
}

// found is a package in the source that has it.
type found struct {
	n        Name
	s        *StorageSource
	idx      map[string]indexEntry
	versions []string // highest first
	tags     map[string]string
}

// find returns the package in the first source that has it. Storage holds
// lowercase names only, so any other spelling is unknown.
func (c *catalog) find(ctx context.Context, name string) (found, error) {
	n, err := ParseName(name)
	if err != nil || n.Exact != n.Norm {
		return found{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
	}
	for _, s := range c.sources {
		if !c.asked(s, n.Norm) {
			continue
		}
		f, err := load(ctx, s, n)
		if errors.Is(err, resolve.ErrNotFound) {
			continue
		}
		return f, err
	}
	return found{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
}

// load reads a package's index and dist-tags from one source.
func load(ctx context.Context, s *StorageSource, n Name) (found, error) {
	idx, _, _, err := s.readIndex(ctx, n)
	if err != nil {
		return found{}, err
	}
	if len(idx) == 0 {
		return found{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, n.Exact)
	}
	tags, _, lost, err := s.readTags(ctx, n)
	if err != nil {
		return found{}, err
	}
	if lost {
		tags = fallbackTags(idx)
	}
	versions := sortedVersions(idx)
	slices.Reverse(versions)
	return found{n: n, s: s, idx: idx, versions: versions, tags: tags}, nil
}

// latest is the version the latest dist-tag names, if it is stored.
func (f found) latest() string {
	if v, ok := f.tags["latest"]; ok {
		if _, stored := f.idx[v]; stored {
			return v
		}
	}
	return ""
}

func (f found) summary(ctx context.Context) web.Summary {
	out := web.Summary{Name: f.n.Exact, Source: f.s.name, SourceType: "storage", Latest: f.latest()}
	for _, e := range f.idx {
		if e.Published.After(out.Updated) {
			out.Updated = e.Published
		}
	}
	shown := out.Latest
	if shown == "" && len(f.versions) > 0 {
		shown = f.versions[0]
	}
	if sc, err := f.s.readSidecar(ctx, f.n, shown); err == nil {
		m := parseManifest(sc.Doc)
		out.Description, out.Keywords = m.Description, stringList(m.Keywords)
		for _, d := range append(deps(m.Deps, ""), deps(m.Peer, "peer")...) {
			if !slices.Contains(out.Requires, d.Name) {
				out.Requires = append(out.Requires, d.Name)
			}
		}
		slices.Sort(out.Requires)
	}
	return out
}

func (c *catalog) Packages(ctx context.Context) ([]web.Summary, error) {
	var out []web.Summary
	seen := map[string]bool{}
	for _, s := range c.sources {
		summaries, err := c.storedSummaries(ctx, s)
		if err != nil {
			return nil, fmt.Errorf("npm source %q: %w", s.name, err)
		}
		for _, sum := range summaries {
			if !seen[sum.Name] && c.asked(s, sum.Name) {
				seen[sum.Name] = true
				out = append(out, sum)
			}
		}
	}
	return out, nil
}

// storedSummaries lists a source's packages by their index documents. A
// package's summary is rebuilt only when its index or its dist-tags changed
// since the last call, so an unchanged store costs one listing. What was
// read is kept when the call fails part-way, so the next one goes on from
// there.
func (c *catalog) storedSummaries(ctx context.Context, s *StorageSource) ([]web.Summary, error) {
	type docs struct{ index, tags fileState }
	listed := map[string]*docs{}
	var order []string
	for info, err := range s.d.List(ctx, "npm/") {
		if err != nil {
			return nil, err
		}
		seg, file, ok := strings.Cut(strings.TrimPrefix(info.Key, "npm/"), "/")
		if !ok || (file != "index.json" && file != "dist-tags.json") {
			continue
		}
		name, err := storage.UnescapeSegment(seg)
		if err != nil {
			continue
		}
		d := listed[name]
		if d == nil {
			d = &docs{}
			listed[name] = d
			order = append(order, name)
		}
		state := fileState{size: info.Size, modTime: info.ModTime, etag: info.ETag}
		if file == "index.json" {
			d.index = state
		} else {
			d.tags = state
		}
	}
	c.mu.Lock()
	prev := c.stored[s]
	c.mu.Unlock()
	next := map[string]storedSummary{}
	var out []web.Summary
	for _, name := range order {
		d := listed[name]
		if d.index == (fileState{}) {
			continue // dist-tags without an index: nothing is published
		}
		if p, ok := prev[name]; ok && p.index == d.index && p.tags == d.tags {
			next[name] = p
			out = append(out, p.summary)
			continue
		}
		n, err := ParseName(name)
		if err != nil {
			continue
		}
		f, err := load(ctx, s, n)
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
		next[name] = storedSummary{index: d.index, tags: d.tags, summary: sum}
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
	p := web.Package{Summary: f.summary(ctx), Tags: f.tags}
	for _, v := range f.versions {
		parsed, _ := ParseVersion(v)
		p.Versions = append(p.Versions, web.VersionRef{Version: v, Time: f.idx[v].Published, Pre: parsed.Prerelease()})
	}
	return p, nil
}

func (c *catalog) Version(ctx context.Context, name, version string) (web.Version, error) {
	f, err := c.find(ctx, name)
	if err != nil {
		return web.Version{}, err
	}
	if _, ok := f.idx[version]; !ok {
		return web.Version{}, fmt.Errorf("%w: %s@%s", resolve.ErrNotFound, name, version)
	}
	sc, err := f.s.readSidecar(ctx, f.n, version)
	if errors.Is(err, storage.ErrNotFound) {
		return web.Version{}, fmt.Errorf("%w: %s@%s", resolve.ErrNotFound, name, version)
	}
	if err != nil {
		return web.Version{}, err
	}
	m := parseManifest(sc.Doc)
	uploader := sc.Uploader
	out := web.Version{
		Name: f.n.Exact, Version: version, Time: sc.Published, Description: m.Description,
		License: stringOr(m.License, "type"), Homepage: m.Homepage,
		// npm writes "git+https://…"; the page links what a browser opens.
		Repository: strings.TrimPrefix(stringOr(m.Repository, "url"), "git+"),
		Origin:     web.Origin{Uploader: &uploader},
	}
	if node := stringOr(m.Engines, "node"); node != "" && json.Unmarshal(m.Engines, new(string)) != nil {
		out.Runtime = "Node " + node
	}
	out.Requires = slices.Concat(deps(m.Deps, ""), deps(m.Peer, "peer"), deps(m.Optional, "optional"), deps(m.Dev, "dev"))
	if prov, err := f.s.rec.GetProvenance(ctx, ecoName, f.n.Norm, version, sc.SHA256); err == nil {
		out.Origin.Attestation = prov.Attestation
	}
	file := web.File{Name: f.n.TarballFile(version), Digests: []web.Digest{{Label: "sha256", Value: sc.SHA256}}}
	if sc.Dist.Integrity != "" {
		file.Digests = append(file.Digests, web.Digest{Label: "integrity", Value: sc.Dist.Integrity})
	}
	if sc.Dist.Shasum != "" {
		file.Digests = append(file.Digests, web.Digest{Label: "shasum", Value: sc.Dist.Shasum})
	}
	if info, err := f.s.d.Stat(ctx, versionKey(f.n, version, "package.tgz")); err == nil {
		file.Size = info.Size
	}
	out.Files = []web.File{file}
	return out, nil
}

// tarballRoot is the directory of a tarball that holds the package.
const tarballRoot = "package"

// tarball opens the stored tarball of a version.
func (c *catalog) tarball(ctx context.Context, name, version string) (io.ReadCloser, archive.Limits, error) {
	f, err := c.find(ctx, name)
	if err != nil {
		return nil, archive.Limits{}, err
	}
	missing := fmt.Errorf("%w: %s@%s", resolve.ErrNotFound, name, version)
	if _, ok := f.idx[version]; !ok {
		return nil, archive.Limits{}, missing
	}
	rc, _, err := f.s.d.Get(ctx, versionKey(f.n, version, "package.tgz"))
	if errors.Is(err, storage.ErrNotFound) {
		return nil, archive.Limits{}, missing
	}
	return rc, f.s.limits, err
}

// Readme returns the readme in a version's tarball.
func (c *catalog) Readme(ctx context.Context, name, version string) (web.Readme, error) {
	rc, limits, err := c.tarball(ctx, name, version)
	if err != nil {
		return web.Readme{}, err
	}
	defer rc.Close()
	file, body, err := readme.FromTarGz(rc, limits, tarballRoot)
	if err != nil {
		return web.Readme{}, err
	}
	return web.Readme{Name: file, Body: body}, nil
}

// ReadmeFile returns a file of a version's tarball.
func (c *catalog) ReadmeFile(ctx context.Context, name, version, p string) (io.ReadCloser, int64, error) {
	rc, limits, err := c.tarball(ctx, name, version)
	if err != nil {
		return nil, 0, err
	}
	defer rc.Close()
	body, err := readme.FileFromTarGz(rc, limits, tarballRoot, p)
	if err != nil {
		return nil, 0, err
	}
	return io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
}
