package pypi

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/textproto"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/radiergummi/tspackages/internal/archive"
	"github.com/radiergummi/tspackages/internal/lru"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/web"
)

// maxCoreMetadata bounds the core metadata the catalog reads for one file.
const maxCoreMetadata = 4 << 20

// catalog describes the projects of the git and storage sources for the web
// interface. A name is described by the first source that has it.
type catalog struct {
	sources []Source // every source, in order: claims decide who is asked for a name
	// info holds parsed core metadata by the sha256 of the file it
	// describes. A published file never changes, so entries never go stale.
	info       *lru.Cache[pkgInfo]
	sdistReads atomic.Int64 // sdists opened for their PKG-INFO

	mu     sync.Mutex
	stored map[*StorageSource]map[string]storedSummary
}

// storedSummary is a stored project's summary and the state of its index
// when the summary was built.
type storedSummary struct {
	size    int64
	modTime time.Time
	etag    string
	summary web.Summary
}

// NewCatalog returns the catalog of the git and storage sources among
// sources. It takes every source, in order: a name is listed for a source
// only if the endpoint would ask that source for it. Registry sources are
// not listed.
func NewCatalog(sources []Source) web.Catalog {
	return &catalog{
		sources: sources,
		info:    lru.New(8<<20, func(i pkgInfo) int64 { return i.size }),
		stored:  map[*StorageSource]map[string]storedSummary{},
	}
}

// asked reports whether the endpoint would ask src for name.
func (c *catalog) asked(src Source, name string) bool {
	cands, _ := resolve.Candidates(c.sources, name, Match)
	return slices.Contains(cands, src)
}

// notReady is the error for a git source whose first pass hasn't finished.
func notReady(g *GitSource) error {
	return fmt.Errorf("%w: pypi source %q has not finished its first pass", web.ErrNotReady, g.name)
}

// Use returns how a project adds version of a package, with pip and with uv.
func Use(name, version string) []web.Code {
	return []web.Code{
		{Label: "pip", Text: "pip install " + name + "==" + version},
		{Label: "uv", Text: "uv add " + name + "==" + version},
	}
}

// compareVersions orders versions as PEP 440 does, ignoring local version
// labels.
func compareVersions(a, b Version) int {
	if c := cmp.Compare(a.epoch, b.epoch); c != 0 {
		return c
	}
	for i := range max(len(a.release), len(b.release)) {
		var x, y int
		if i < len(a.release) {
			x = a.release[i]
		}
		if i < len(b.release) {
			y = b.release[i]
		}
		if c := cmp.Compare(x, y); c != 0 {
			return c
		}
	}
	// A dev release of a final version sorts before its pre-releases; a
	// final or post release after them.
	pre := func(v Version) (rank, n int) {
		switch {
		case v.pre != "":
			return strings.Index("a b rc", v.pre) + 1, v.preN
		case v.post < 0 && v.dev >= 0:
			return 0, 0
		}
		return 9, 0
	}
	ar, an := pre(a)
	br, bn := pre(b)
	// No post release sorts before any; no dev release after any.
	dev := func(v Version) int {
		if v.dev < 0 {
			return int(^uint(0) >> 1)
		}
		return v.dev
	}
	return cmp.Or(cmp.Compare(ar, br), cmp.Compare(an, bn), cmp.Compare(a.post, b.post), cmp.Compare(dev(a), dev(b)))
}

// prerelease reports whether v is an alpha, beta, release candidate or dev
// release.
func prerelease(v Version) bool { return v.pre != "" || v.dev >= 0 }

// pkgInfo is what the catalog shows of a file's core metadata.
type pkgInfo struct {
	Summary, License, RequiresPython, Homepage, Repository string
	Keywords                                               []string
	Requires                                               []web.Dependency
	size                                                   int64 // of what is kept, for the cache
}

var (
	requirementName = regexp.MustCompile(`^\s*([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?)\s*(?:\[[^\]]*\])?\s*(.*)$`)
	extraMarker     = regexp.MustCompile(`\bextra\s*==`)
)

// parsePkgInfo reads the headers of core metadata the catalog shows.
func parsePkgInfo(b []byte) pkgInfo {
	h, err := textproto.NewReader(bufio.NewReader(bytes.NewReader(b))).ReadMIMEHeader()
	if err != nil && !errors.Is(err, io.EOF) {
		return pkgInfo{size: 128}
	}
	info := pkgInfo{Summary: h.Get("Summary"), RequiresPython: h.Get("Requires-Python"), Homepage: h.Get("Home-page")}
	// License-Expression is the current field; License often holds a whole
	// licence text, which is no name.
	if info.License = h.Get("License-Expression"); info.License == "" {
		if l := h.Get("License"); len(l) <= 64 && !strings.Contains(l, "\n") {
			info.License = l
		}
	}
	for _, k := range strings.FieldsFunc(h.Get("Keywords"), func(r rune) bool { return r == ',' }) {
		if k = strings.TrimSpace(k); k != "" {
			info.Keywords = append(info.Keywords, k)
		}
	}
	for _, u := range h.Values("Project-Url") {
		label, target, ok := strings.Cut(u, ",")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(label)) {
		case "homepage", "home":
			if info.Homepage == "" {
				info.Homepage = strings.TrimSpace(target)
			}
		case "repository", "source", "source code", "github":
			if info.Repository == "" {
				info.Repository = strings.TrimSpace(target)
			}
		}
	}
	for _, r := range h.Values("Requires-Dist") {
		spec, marker, _ := strings.Cut(r, ";")
		m := requirementName.FindStringSubmatch(spec)
		if m == nil {
			continue
		}
		name, err := Normalize(m[1])
		if err != nil {
			continue
		}
		dep := web.Dependency{Name: name, Constraint: strings.TrimSpace(strings.Trim(strings.TrimSpace(m[2]), "()"))}
		if extraMarker.MatchString(marker) {
			dep.Kind = "optional"
		}
		info.Requires = append(info.Requires, dep)
	}
	slices.SortFunc(info.Requires, func(a, b web.Dependency) int { return strings.Compare(a.Name, b.Name) })
	// The cache is charged for what it keeps: the description, often most
	// of the metadata, is not kept.
	info.size = int64(128 + len(info.Summary) + len(info.License) + len(info.RequiresPython) + len(info.Homepage) + len(info.Repository))
	for _, k := range info.Keywords {
		info.size += int64(16 + len(k))
	}
	for _, d := range info.Requires {
		info.size += int64(48 + len(d.Name) + len(d.Constraint))
	}
	return info
}

// catFile is one file of a project in the source that describes it.
type catFile struct {
	name, sha256 string
	size         int64
	at           time.Time // git: the commit's time; storage: the upload's
	version      Version
	display      string // the version as the page shows it
	metadata     bool   // core metadata is stored beside the file
	release      *release
}

// catProject is a project in the source that describes it.
type catProject struct {
	name     string
	files    []catFile // highest version first
	git      *GitSource
	storage  *StorageSource
	withheld string
}

func (p catProject) source() (name, kind string) {
	if p.git != nil {
		return p.git.name, "git"
	}
	return p.storage.name, "storage"
}

// load returns the project as one source has it. A storage project is read
// from its index only: the index is never rebuilt for a page.
func (c *catalog) load(ctx context.Context, src Source, n string) (catProject, error) {
	switch src := src.(type) {
	case *GitSource:
		idx := src.idx.Load()
		if idx.withheld[n] {
			return catProject{name: n, git: src, withheld: "declared by several repositories"}, nil
		}
		if rs := idx.releases[n]; len(rs) > 0 {
			return gitProject(src, n, rs), nil
		}
		if !idx.complete {
			return catProject{}, notReady(src)
		}
	case *StorageSource:
		files, _, err := src.loadIndex(ctx, n)
		switch {
		case err == nil && len(files) > 0:
			return storedProject(src, n, files), nil
		case err != nil && !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, errCorruptIndex):
			return catProject{}, err
		}
	}
	return catProject{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, n)
}

// find returns the project in the first source that has it, among the
// sources the endpoint would ask for the name.
func (c *catalog) find(ctx context.Context, name string) (catProject, error) {
	n, err := Normalize(name)
	if err != nil {
		return catProject{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
	}
	cands, _ := resolve.Candidates(c.sources, n, Match)
	for _, src := range cands {
		p, err := c.load(ctx, src, n)
		if errors.Is(err, resolve.ErrNotFound) {
			continue
		}
		return p, err
	}
	return catProject{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
}

func gitProject(g *GitSource, name string, rs []release) catProject {
	p := catProject{name: name, git: g}
	for i := range rs {
		r := &rs[i]
		v, err := ParseVersion(r.Version)
		if err != nil {
			continue
		}
		p.files = append(p.files, catFile{name: r.Filename, sha256: r.SHA256, size: r.Size, at: r.UploadTime, version: v, display: r.Version, metadata: r.Metadata != "", release: r})
	}
	p.sort()
	return p
}

func storedProject(s *StorageSource, name string, files []storedFile) catProject {
	p := catProject{name: name, storage: s}
	for _, f := range files {
		v, err := ParseVersion(f.Version)
		if err != nil {
			continue
		}
		// The index keeps the canonical form ("1.2"); the page shows the
		// version as it was published ("1.2.0").
		display := f.Version
		if dist, err := parseDistribution(f.Filename); err == nil {
			display = dist.display
		}
		p.files = append(p.files, catFile{name: f.Filename, sha256: f.SHA256, size: f.Size, at: f.UploadTime, version: v, display: display, metadata: f.CoreMetadata != ""})
	}
	p.sort()
	return p
}

// sort orders the files by version, highest first, then by name.
func (p *catProject) sort() {
	slices.SortStableFunc(p.files, func(a, b catFile) int {
		return cmp.Or(compareVersions(b.version, a.version), strings.Compare(a.name, b.name))
	})
}

// versions returns the first file of each version, highest version first.
func (p catProject) versions() []catFile {
	var out []catFile
	for _, f := range p.files {
		if len(out) == 0 || compareVersions(out[len(out)-1].version, f.version) != 0 {
			out = append(out, f)
		}
	}
	return out
}

// described picks the file whose metadata describes a version: one with
// stored metadata if there is any, else an sdist, else the first.
func described(files []catFile) catFile {
	if i := slices.IndexFunc(files, func(f catFile) bool { return f.metadata }); i >= 0 {
		return files[i]
	}
	if i := slices.IndexFunc(files, func(f catFile) bool { return strings.HasSuffix(f.name, ".tar.gz") }); i >= 0 {
		return files[i]
	}
	return files[0]
}

// metadata returns the parsed core metadata of a file: the stored copy, or
// for an sdist without one its PKG-INFO. A file without either has none.
func (c *catalog) metadata(ctx context.Context, p catProject, f catFile) pkgInfo {
	if info, ok := c.info.Get(f.sha256); ok {
		return info
	}
	raw, err := c.rawMetadata(ctx, p, f)
	if err != nil {
		return pkgInfo{}
	}
	info := parsePkgInfo(raw)
	c.info.Put(f.sha256, info)
	return info
}

func (c *catalog) rawMetadata(ctx context.Context, p catProject, f catFile) ([]byte, error) {
	read := func(a Artifact, err error, limit int64) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		defer a.Body.Close()
		return io.ReadAll(io.LimitReader(a.Body, limit))
	}
	if f.metadata {
		var src Source = p.storage
		if p.git != nil {
			src = p.git
		}
		a, err := src.Metadata(ctx, p.name, f.name)
		return read(a, err, maxCoreMetadata)
	}
	if p.storage == nil || !strings.HasSuffix(f.name, ".tar.gz") {
		return nil, fmt.Errorf("%w: no metadata for %s", resolve.ErrNotFound, f.name)
	}
	c.sdistReads.Add(1)
	a, err := p.storage.File(ctx, p.name, f.name)
	if err != nil {
		return nil, err
	}
	defer a.Body.Close()
	found, err := archive.InspectTarGz(a.Body, p.storage.limits, func(e archive.Entry) bool {
		dir, base := path.Split(e.Name)
		return base == "PKG-INFO" && strings.Count(dir, "/") == 1 && e.Size <= maxCoreMetadata
	})
	if err != nil {
		return nil, err
	}
	for _, body := range found {
		return body, nil
	}
	return nil, fmt.Errorf("%w: no PKG-INFO in %s", resolve.ErrNotFound, f.name)
}

func (c *catalog) summary(ctx context.Context, p catProject) web.Summary {
	source, kind := p.source()
	s := web.Summary{Name: p.name, Source: source, SourceType: kind, Withheld: p.withheld}
	versions := p.versions()
	if len(versions) == 0 {
		return s
	}
	shown := versions[0]
	if i := slices.IndexFunc(versions, func(f catFile) bool { return !prerelease(f.version) }); i >= 0 {
		shown, s.Latest = versions[i], versions[i].display
	}
	for _, f := range p.files {
		if f.at.After(s.Updated) {
			s.Updated = f.at
		}
	}
	if shown.release != nil {
		s.Remote = shown.release.Remote
	}
	info := c.metadata(ctx, p, described(p.of(shown.version)))
	s.Description, s.Keywords = info.Summary, info.Keywords
	for _, d := range info.Requires {
		if d.Kind == "" && !slices.Contains(s.Requires, d.Name) {
			s.Requires = append(s.Requires, d.Name)
		}
	}
	return s
}

// of returns the files of one version.
func (p catProject) of(v Version) []catFile {
	var out []catFile
	for _, f := range p.files {
		if compareVersions(f.version, v) == 0 {
			out = append(out, f)
		}
	}
	return out
}

func (c *catalog) Packages(ctx context.Context) ([]web.Summary, error) {
	var out []web.Summary
	seen := map[string]bool{}
	add := func(src Source, sum web.Summary) {
		if !seen[sum.Name] && c.asked(src, sum.Name) {
			seen[sum.Name] = true
			out = append(out, sum)
		}
	}
	for _, src := range c.sources {
		switch src := src.(type) {
		case *GitSource:
			idx := src.idx.Load()
			if !idx.complete {
				return nil, notReady(src)
			}
			names := slices.AppendSeq(slices.Collect(maps.Keys(idx.releases)), maps.Keys(idx.withheld))
			slices.Sort(names)
			for _, name := range slices.Compact(names) {
				if seen[name] || !c.asked(src, name) {
					continue
				}
				if p, err := c.load(ctx, src, name); err == nil {
					add(src, c.summary(ctx, p))
				}
			}
		case *StorageSource:
			summaries, err := c.storedSummaries(ctx, src)
			if err != nil {
				return nil, fmt.Errorf("pypi source %q: %w", src.Name(), err)
			}
			for _, sum := range summaries {
				add(src, sum)
			}
		}
	}
	return out, nil
}

// storedSummaries lists a storage source's projects by their index files. A
// project's summary is rebuilt only when its index changed since the last
// call, so an unchanged store costs one listing. What was read is kept when
// the call fails part-way, so the next one goes on from there.
func (c *catalog) storedSummaries(ctx context.Context, s *StorageSource) ([]web.Summary, error) {
	c.mu.Lock()
	prev := c.stored[s]
	c.mu.Unlock()
	next := map[string]storedSummary{}
	keep := func() {
		for name, p := range prev {
			if _, ok := next[name]; !ok {
				next[name] = p
			}
		}
		c.mu.Lock()
		c.stored[s] = next
		c.mu.Unlock()
	}
	var out []web.Summary
	for info, err := range s.d.List(ctx, "pypi/") {
		if err != nil {
			keep()
			return nil, err
		}
		seg, rest, ok := strings.Cut(strings.TrimPrefix(info.Key, "pypi/"), "/")
		if !ok || rest != "index.json" {
			continue
		}
		name, err := storage.UnescapeSegment(seg)
		if err != nil {
			continue
		}
		if p, ok := prev[name]; ok && p.size == info.Size && p.modTime.Equal(info.ModTime) && p.etag == info.ETag {
			next[name] = p
			out = append(out, p.summary)
			continue
		}
		p, err := c.load(ctx, s, name)
		if errors.Is(err, resolve.ErrNotFound) {
			continue
		}
		if err != nil {
			keep()
			return nil, err
		}
		sum := c.summary(ctx, p)
		next[name] = storedSummary{size: info.Size, modTime: info.ModTime, etag: info.ETag, summary: sum}
		out = append(out, sum)
	}
	c.mu.Lock()
	c.stored[s] = next
	c.mu.Unlock()
	return out, nil
}

func (c *catalog) Package(ctx context.Context, name string) (web.Package, error) {
	p, err := c.find(ctx, name)
	if err != nil {
		return web.Package{}, err
	}
	out := web.Package{Summary: c.summary(ctx, p)}
	for _, f := range p.versions() {
		var at time.Time
		for _, other := range p.of(f.version) {
			if other.at.After(at) {
				at = other.at
			}
		}
		out.Versions = append(out.Versions, web.VersionRef{Version: f.display, Time: at, Pre: prerelease(f.version)})
	}
	return out, nil
}

// filesOf returns a project and the files of its version.
func (c *catalog) filesOf(ctx context.Context, name, version string) (catProject, []catFile, error) {
	want, err := ParseVersion(version)
	if err != nil {
		return catProject{}, nil, fmt.Errorf("%w: %s %s", resolve.ErrNotFound, name, version)
	}
	p, err := c.find(ctx, name)
	if err != nil {
		return catProject{}, nil, err
	}
	files := p.of(want)
	if len(files) == 0 {
		return catProject{}, nil, fmt.Errorf("%w: %s %s", resolve.ErrNotFound, name, version)
	}
	return p, files, nil
}

// Readme returns a version's long description: the body of the core
// metadata that describes it, named after its content type. That is the
// readme the package was built with.
func (c *catalog) Readme(ctx context.Context, name, version string) (web.Readme, error) {
	p, files, err := c.filesOf(ctx, name, version)
	if err != nil {
		return web.Readme{}, err
	}
	raw, err := c.rawMetadata(ctx, p, described(files))
	if err != nil {
		return web.Readme{}, err
	}
	r := bufio.NewReader(bytes.NewReader(raw))
	h, err := textproto.NewReader(r).ReadMIMEHeader()
	if err != nil && !errors.Is(err, io.EOF) {
		return web.Readme{}, fmt.Errorf("%w: %s %s: unreadable metadata", resolve.ErrNotFound, name, version)
	}
	body, _ := io.ReadAll(r)
	body = bytes.TrimLeft(body, "\r\n")
	if len(bytes.TrimSpace(body)) == 0 {
		return web.Readme{}, fmt.Errorf("%w: %s %s has no description", resolve.ErrNotFound, name, version)
	}
	file := "README.txt"
	switch kind, _, _ := strings.Cut(h.Get("Description-Content-Type"), ";"); strings.ToLower(strings.TrimSpace(kind)) {
	case "text/markdown":
		file = "README.md"
	case "text/x-rst":
		file = "README.rst"
	}
	return web.Readme{Name: file, Body: body, Detached: true}, nil
}

// ReadmeFile finds nothing: a description is one text, with no files
// beside it.
func (c *catalog) ReadmeFile(_ context.Context, name, version, p string) (io.ReadCloser, int64, error) {
	return nil, 0, fmt.Errorf("%w: %s %s: %s", resolve.ErrNotFound, name, version, p)
}

func (c *catalog) Version(ctx context.Context, name, version string) (web.Version, error) {
	p, files, err := c.filesOf(ctx, name, version)
	if err != nil {
		return web.Version{}, err
	}
	shown := described(files)
	info := c.metadata(ctx, p, shown)
	out := web.Version{
		Name: p.name, Version: files[0].display, Description: info.Summary, License: info.License,
		Homepage: info.Homepage, Repository: info.Repository, Requires: info.Requires,
	}
	if info.RequiresPython != "" {
		out.Runtime = "Python " + info.RequiresPython
	}
	for _, f := range files {
		out.Files = append(out.Files, web.File{Name: f.name, Size: f.size, Digests: []web.Digest{{Label: "sha256", Value: f.sha256}}})
		if f.at.After(out.Time) {
			out.Time = f.at
		}
	}
	if r := shown.release; r != nil {
		out.Origin = web.Origin{Remote: r.Remote, Tag: r.Tag, Commit: r.Commit}
	} else if dist, err := parseDistribution(shown.name); err == nil {
		if prov, err := p.storage.rec.GetProvenance(ctx, ecoName, p.name, dist.display, shown.sha256); err == nil {
			out.Origin = web.Origin{Uploader: prov.Uploader, Attestation: prov.Attestation}
		}
	}
	return out, nil
}
