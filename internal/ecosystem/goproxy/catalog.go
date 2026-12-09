package goproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"

	"github.com/radiergummi/tspackages/internal/gitmirror"
	"github.com/radiergummi/tspackages/internal/lru"
	"github.com/radiergummi/tspackages/internal/readme"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/web"
)

// maxGoMod bounds the go.mod the catalog reads of a stored version.
const maxGoMod = 1 << 20

// catalog describes the modules of the git sources for the web interface.
// It reads only what is stored: describing a version never builds one.
type catalog struct {
	sources []*GitSource
	// mods holds parsed go.mod files by module path and version. A stored
	// version never changes.
	mods *lru.Cache[goMod]
}

// goMod is what the catalog shows of a version's go.mod.
type goMod struct {
	goVersion string
	requires  []web.Dependency // direct requirements
	size      int64
}

// NewCatalog returns the catalog of the git sources, in their order.
func NewCatalog(sources []*GitSource) web.Catalog {
	return &catalog{sources: sources, mods: lru.New(4<<20, func(m goMod) int64 { return m.size + 64 })}
}

// Use returns how a module requires version of another.
func Use(path, version string) []web.Code {
	return []web.Code{{Text: "go get " + path + "@" + version}}
}

// notReady is the error for a source that hasn't loaded its stored versions.
func notReady(g *GitSource) error {
	return fmt.Errorf("%w: go source %q has not finished its first pass", web.ErrNotReady, g.name)
}

// stored is a module path in the source that serves it.
type stored struct {
	path     string
	mod      Module
	g        *GitSource
	idx      *goIndex
	versions []string // stored tag versions, newest first
}

// find returns the module path p in the first source that has it
// configured.
func (c *catalog) find(p string) (stored, error) {
	for _, g := range c.sources {
		mod, ok := g.moduleFor(p)
		if !ok {
			continue
		}
		if !g.loaded.Load() {
			return stored{}, notReady(g)
		}
		idx := g.idx.Load()
		s := stored{path: p, mod: mod, g: g, idx: idx}
		for _, v := range slices.Backward(idx.versions[p]) {
			if !isPseudo(v) {
				s.versions = append(s.versions, v)
			}
		}
		// A major version that has no stored version is a page of nothing,
		// except the module's own path, which is listed while it is empty.
		if len(s.versions) == 0 && p != mod.Path {
			continue
		}
		// Nothing stored and the remote not synced since the start: the
		// source can't say yet whether the module has versions, and the
		// endpoint answers 503 for it.
		if len(s.versions) == 0 && !g.synced(mod.Remote) {
			return stored{}, notReady(g)
		}
		return s, nil
	}
	return stored{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, p)
}

// goMod returns the parsed go.mod of a stored version.
func (c *catalog) goMod(ctx context.Context, s stored, version string) (goMod, error) {
	key := s.path + "@" + version
	if m, ok := c.mods.Get(key); ok {
		return m, nil
	}
	rc, _, err := storage.OpenObject(ctx, s.g.state, s.g.versionDir(verKey{s.path, version})+"go.mod")
	if err != nil {
		return goMod{}, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, maxGoMod))
	if err != nil {
		return goMod{}, err
	}
	m := goMod{size: int64(len(raw))}
	if f, err := modfile.ParseLax("go.mod", raw, nil); err == nil {
		if f.Go != nil {
			m.goVersion = f.Go.Version
		}
		for _, r := range f.Require {
			if !r.Indirect {
				m.requires = append(m.requires, web.Dependency{Name: r.Mod.Path, Constraint: r.Mod.Version})
			}
		}
		slices.SortFunc(m.requires, func(a, b web.Dependency) int { return strings.Compare(a.Name, b.Name) })
	}
	c.mods.Put(key, m)
	return m, nil
}

func (c *catalog) summary(ctx context.Context, s stored) web.Summary {
	out := web.Summary{Name: s.path, Source: s.g.name, SourceType: "git", Remote: s.mod.Remote}
	for _, v := range s.versions {
		if t := s.idx.listed[verKey{s.path, v}].Time; t.After(out.Updated) {
			out.Updated = t
		}
		if out.Latest == "" && semver.Prerelease(v) == "" {
			out.Latest = v
		}
	}
	shown := out.Latest
	if shown == "" && len(s.versions) > 0 {
		shown = s.versions[0]
	}
	if shown != "" {
		if m, err := c.goMod(ctx, s, shown); err == nil {
			for _, r := range m.requires {
				out.Requires = append(out.Requires, r.Name)
			}
		}
	}
	return out
}

func (c *catalog) Packages(ctx context.Context) ([]web.Summary, error) {
	var out []web.Summary
	seen := map[string]bool{}
	for _, g := range c.sources {
		if !g.loaded.Load() {
			return nil, notReady(g)
		}
		idx := g.idx.Load()
		var paths []string
		for _, mod := range g.modules {
			paths = append(paths, mod.Path)
		}
		for p := range idx.versions {
			paths = append(paths, p)
		}
		slices.Sort(paths)
		for _, p := range slices.Compact(paths) {
			if seen[p] {
				continue
			}
			// A module the source can't describe yet is left out until its
			// remote has synced.
			s, err := (&catalog{sources: []*GitSource{g}, mods: c.mods}).find(p)
			if err != nil {
				continue
			}
			seen[p] = true
			out = append(out, c.summary(ctx, s))
		}
	}
	return out, nil
}

func (c *catalog) Package(ctx context.Context, name string) (web.Package, error) {
	s, err := c.find(name)
	if err != nil {
		return web.Package{}, err
	}
	p := web.Package{Summary: c.summary(ctx, s)}
	// A tag that moved upstream after it was pinned, or after its version
	// was stored: the stored version is still what is served.
	movedTags, movedVersions := map[string]bool{}, map[string]bool{}
	for _, m := range s.g.pins.Moved() {
		if m.Ecosystem == ecoName && m.Source == s.g.name && m.Remote == s.mod.Remote {
			movedTags[m.Tag] = true
		}
	}
	for _, r := range s.g.Refusals() {
		if r.Kind == RefusalMovedAfterStore && r.Module == s.path {
			movedVersions[r.Version] = true
		}
	}
	for _, v := range s.versions {
		rec := s.idx.listed[verKey{s.path, v}]
		ref := web.VersionRef{Version: v, Time: rec.Time, Pre: semver.Prerelease(v) != ""}
		if movedTags[rec.Tag] || movedVersions[v] {
			ref.Notes = []string{"tag moved"}
		}
		p.Versions = append(p.Versions, ref)
	}
	return p, nil
}

func (c *catalog) Version(ctx context.Context, name, version string) (web.Version, error) {
	s, err := c.find(name)
	if err != nil {
		return web.Version{}, err
	}
	rec, ok := s.idx.listed[verKey{s.path, version}]
	if !ok || !slices.Contains(s.versions, version) {
		return web.Version{}, fmt.Errorf("%w: %s@%s", resolve.ErrNotFound, name, version)
	}
	out := web.Version{
		Name: s.path, Version: version, Time: rec.Time,
		Origin: web.Origin{Remote: rec.Remote, Tag: rec.Tag, Commit: rec.Commit, Dir: rec.Dir},
	}
	zip := web.File{Name: version + ".zip", Size: rec.Size, Digests: []web.Digest{{Label: "sha256", Value: rec.SHA256}, {Label: "h1", Value: rec.ZipHash}}}
	mod := web.File{Name: version + ".mod", Digests: []web.Digest{{Label: "h1", Value: rec.ModHash}}}
	switch m, err := c.goMod(ctx, s, version); {
	case err == nil:
		mod.Size, out.Requires = m.size, m.requires
		if m.goVersion != "" {
			out.Runtime = "Go " + m.goVersion
		}
	case !errors.Is(err, storage.ErrNotFound):
		return web.Version{}, err
	}
	out.Files = []web.File{zip, mod}
	return out, nil
}

// pinned returns the mirror, commit and directory a stored tag version was
// built from.
func (c *catalog) pinned(name, version string) (*gitmirror.Mirror, versionRecord, error) {
	s, err := c.find(name)
	if err != nil {
		return nil, versionRecord{}, err
	}
	rec, ok := s.idx.listed[verKey{s.path, version}]
	m := s.g.mirrors[rec.Remote]
	if !ok || !slices.Contains(s.versions, version) || m == nil {
		return nil, versionRecord{}, fmt.Errorf("%w: %s@%s", resolve.ErrNotFound, name, version)
	}
	return m, rec, nil
}

// Readme returns the readme in the module's directory at the commit its
// version was built from.
func (c *catalog) Readme(ctx context.Context, name, version string) (web.Readme, error) {
	m, rec, err := c.pinned(name, version)
	if err != nil {
		return web.Readme{}, err
	}
	file, body, err := readme.FromCommit(ctx, m, rec.Commit, rec.Dir)
	if err != nil {
		return web.Readme{}, err
	}
	return web.Readme{Name: file, Body: body}, nil
}

// ReadmeFile returns a file in the module's directory at the commit its
// version was built from.
func (c *catalog) ReadmeFile(ctx context.Context, name, version, p string) (io.ReadCloser, int64, error) {
	m, rec, err := c.pinned(name, version)
	if err != nil {
		return nil, 0, err
	}
	body, err := readme.FileFromCommit(ctx, m, rec.Commit, rec.Dir, p)
	if err != nil {
		return nil, 0, err
	}
	return io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
}
