package composer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/web"
)

// catalog describes the packages of the git and storage sources for the web
// interface. A name is described by the first source that has it; versions
// are never merged across sources.
type catalog struct {
	sources []Source

	mu     sync.Mutex
	stored map[*StorageSource]map[string]storedSummary
}

// storedSummary is a storage package's summary and the state of its index
// when the summary was built.
type storedSummary struct {
	size    int64
	modTime time.Time
	summary web.Summary
}

// NewCatalog returns the catalog of the git and storage sources among
// sources, in their order. Registry sources are not listed.
func NewCatalog(sources []Source) web.Catalog {
	c := &catalog{stored: map[*StorageSource]map[string]storedSummary{}}
	for _, s := range sources {
		switch s.(type) {
		case *GitSource, *StorageSource:
			c.sources = append(c.sources, s)
		}
	}
	return c
}

// Use returns how a project requires version of a package: as a command and
// as the line for composer.json. A stable version gives a caret constraint
// on its major and minor number, any other the version itself.
func Use(name, version string) []web.Code {
	constraint := version
	if normalized, err := NormalizeVersion(version); err != nil {
		constraint = ""
	} else if core, rest, _ := strings.Cut(normalized, "-"); !isDevVersion(normalized) && stabilityRank(rest) == stableRank {
		if parts := strings.Split(core, "."); len(parts) >= 2 {
			constraint = "^" + parts[0] + "." + parts[1]
		}
	}
	command, manifest := "composer require "+name, `"`+name+`": "*"`
	if constraint != "" {
		command, manifest = command+":"+constraint, `"`+name+`": "`+constraint+`"`
	}
	return []web.Code{
		{Label: "Command", Text: command},
		{Label: "composer.json", File: "composer.json", Lang: "json", Text: manifest},
	}
}

// stableRank is stabilityRank's value for a version without a stability
// suffix.
const stableRank = 4

// stable reports whether v is neither a branch nor a pre-release.
func stable(v Version) bool {
	_, rest, _ := strings.Cut(normalizedOf(v), "-")
	return !v.Dev && !isDevVersion(normalizedOf(v)) && stabilityRank(rest) == stableRank
}

// summarize builds a package's summary from its versions, highest first.
// The latest stable version describes it; without one, the highest does.
func summarize(name string, vs []Version, source, sourceType string) web.Summary {
	s := web.Summary{Name: name, Source: source, SourceType: sourceType}
	if len(vs) == 0 {
		return s
	}
	shown := vs[0]
	if i := slices.IndexFunc(vs, stable); i >= 0 {
		shown, s.Latest = vs[i], vs[i].Version
	}
	s.Description = strOf(shown.Package["description"])
	if kw, ok := shown.Package["keywords"].([]any); ok {
		for _, k := range kw {
			if k, ok := k.(string); ok {
				s.Keywords = append(s.Keywords, k)
			}
		}
	}
	if req, ok := shown.Package["require"].(map[string]any); ok {
		s.Requires = slices.Sorted(maps.Keys(req))
	}
	return s
}

func (c *catalog) Packages(ctx context.Context) ([]web.Summary, error) {
	var out []web.Summary
	seen := map[string]bool{}
	add := func(s web.Summary) {
		if !seen[s.Name] {
			seen[s.Name] = true
			out = append(out, s)
		}
	}
	for _, src := range c.sources {
		switch src := src.(type) {
		case *GitSource:
			idx := src.idx.Load()
			for _, name := range slices.Sorted(maps.Keys(idx.pkgs)) {
				vs := idx.pkgs[name]
				s := summarize(name, vs, src.name, "git")
				s.Remote = idx.remotes[name]
				s.Updated = newest(vs, func(v Version) time.Time { return idx.info[v.Reference].time })
				add(s)
			}
			for _, conflict := range idx.conflicts {
				add(web.Summary{Name: conflict.Package, Source: src.name, SourceType: "git", Withheld: "declared by several remotes"})
			}
		case *StorageSource:
			stored, err := c.storedSummaries(ctx, src)
			if err != nil {
				return nil, fmt.Errorf("composer source %q: %w", src.name, err)
			}
			for _, s := range stored {
				add(s)
			}
		}
	}
	return out, nil
}

// newest is the latest of the versions' times.
func newest(vs []Version, at func(Version) time.Time) time.Time {
	var t time.Time
	for _, v := range vs {
		if vt := at(v); vt.After(t) {
			t = vt
		}
	}
	return t
}

// storedSummaries lists a storage source's packages by their index files. A
// package's summary is rebuilt only when its index changed since the last
// call, so an unchanged store costs one listing.
func (c *catalog) storedSummaries(ctx context.Context, s *StorageSource) ([]web.Summary, error) {
	c.mu.Lock()
	prev := c.stored[s]
	c.mu.Unlock()
	next := map[string]storedSummary{}
	var out []web.Summary
	for info, err := range s.d.List(ctx, "composer/") {
		if err != nil {
			return nil, err
		}
		name, ok := strings.CutSuffix(strings.TrimPrefix(info.Key, "composer/"), "/index.json")
		if !ok || strings.Count(name, "/") != 1 {
			continue
		}
		if p, ok := prev[name]; ok && p.size == info.Size && p.modTime.Equal(info.ModTime) {
			next[name] = p
			out = append(out, p.summary)
			continue
		}
		vs, err := s.versions(ctx, name)
		if err != nil {
			if errors.Is(err, resolve.ErrNotFound) || errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return nil, err
		}
		sum := summarize(name, vs, s.name, "storage")
		sum.Updated = newest(vs, func(v Version) time.Time { return s.published(ctx, name, v).Created })
		next[name] = storedSummary{size: info.Size, modTime: info.ModTime, summary: sum}
		out = append(out, sum)
	}
	c.mu.Lock()
	c.stored[s] = next
	c.mu.Unlock()
	return out, nil
}

// found is a package in the source that describes it.
type found struct {
	name     string
	versions []Version // highest first
	git      *GitSource
	idx      *gitIndex // of git
	storage  *StorageSource
	withheld string
}

// find returns the package in the first source that has it.
func (c *catalog) find(ctx context.Context, name string) (found, error) {
	pkg, err := Normalize(name)
	if err != nil {
		return found{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
	}
	for _, src := range c.sources {
		switch src := src.(type) {
		case *GitSource:
			idx := src.idx.Load()
			if vs, ok := idx.pkgs[pkg]; ok {
				return found{name: pkg, versions: vs, git: src, idx: idx}, nil
			}
			if slices.ContainsFunc(idx.conflicts, func(c Conflict) bool { return c.Package == pkg }) {
				return found{name: pkg, git: src, idx: idx, withheld: "declared by several remotes"}, nil
			}
		case *StorageSource:
			vs, err := src.versions(ctx, pkg)
			switch {
			case err == nil:
				return found{name: pkg, versions: vs, storage: src}, nil
			case !errors.Is(err, resolve.ErrNotFound) && !errors.Is(err, storage.ErrNotFound):
				return found{}, err
			}
		}
	}
	return found{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
}

func (c *catalog) Package(ctx context.Context, name string) (web.Package, error) {
	f, err := c.find(ctx, name)
	if err != nil {
		return web.Package{}, err
	}
	var p web.Package
	if f.git != nil {
		p.Summary = summarize(f.name, f.versions, f.git.name, "git")
		p.Remote, p.Withheld = f.idx.remotes[f.name], f.withheld
		moved := f.git.movedTags(p.Remote)
		for _, v := range f.versions {
			ref := web.VersionRef{Version: v.Version, Time: f.idx.info[v.Reference].time, Pre: !stable(v)}
			if !v.Dev && moved[v.Version] {
				ref.Notes = []string{"tag moved"}
			}
			p.Versions = append(p.Versions, ref)
		}
	} else {
		p.Summary = summarize(f.name, f.versions, f.storage.name, "storage")
		for _, v := range f.versions {
			p.Versions = append(p.Versions, web.VersionRef{Version: v.Version, Time: f.storage.published(ctx, f.name, v).Created, Pre: !stable(v)})
		}
	}
	for _, v := range p.Versions {
		if v.Time.After(p.Updated) {
			p.Updated = v.Time
		}
	}
	return p, nil
}

func (c *catalog) Version(ctx context.Context, name, version string) (web.Version, error) {
	f, err := c.find(ctx, name)
	if err != nil {
		return web.Version{}, err
	}
	i := slices.IndexFunc(f.versions, func(v Version) bool { return v.Version == version })
	if i < 0 {
		return web.Version{}, fmt.Errorf("%w: %s %s", resolve.ErrNotFound, name, version)
	}
	v := f.versions[i]
	out := web.Version{
		Name: f.name, Version: v.Version, Description: strOf(v.Package["description"]), License: licenseOf(v.Package["license"]),
		Homepage: strOf(v.Package["homepage"]),
	}
	if support, ok := v.Package["support"].(map[string]any); ok {
		out.Repository = strOf(support["source"])
	}
	for _, field := range []struct{ key, kind string }{{"require", ""}, {"require-dev", "dev"}} {
		req, _ := v.Package[field.key].(map[string]any)
		for _, dep := range slices.Sorted(maps.Keys(req)) {
			out.Requires = append(out.Requires, web.Dependency{Name: dep, Constraint: strOf(req[dep]), Kind: field.kind})
			if dep == "php" && field.kind == "" {
				out.Runtime = "PHP " + strOf(req[dep])
			}
		}
	}
	file := web.File{Name: strings.ReplaceAll(f.name, "/", "-") + "-" + v.Version + ".zip"}
	dist, _ := v.Package["dist"].(map[string]any)
	if f.git != nil {
		info := f.idx.info[v.Reference]
		out.Time = info.time
		out.Origin = web.Origin{Remote: f.idx.remotes[f.name], Commit: v.Reference}
		if !v.Dev {
			out.Origin.Tag = v.Version
		}
		file.Size = f.idx.sizes[v.Reference]
		file.Digests = digests(info.sha256, strOf(dist["shasum"]))
	} else {
		prov := f.storage.published(ctx, f.name, v)
		out.Time = prov.Created
		out.Origin = web.Origin{Uploader: prov.Uploader, Attestation: prov.Attestation}
		if info, err := f.storage.d.Stat(ctx, zipKey(f.name, normalizedOf(v))); err == nil {
			file.Size = info.Size
		}
		file.Digests = digests(v.Reference, strOf(dist["shasum"]))
	}
	out.Files = []web.File{file}
	return out, nil
}

func digests(sha256, sha1 string) []web.Digest {
	var out []web.Digest
	if sha256 != "" {
		out = append(out, web.Digest{Label: "sha256", Value: sha256})
	}
	if sha1 != "" {
		out = append(out, web.Digest{Label: "shasum", Value: sha1})
	}
	return out
}

// licenseOf is composer.json's license, a string or a list of them.
func licenseOf(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case []any:
		var names []string
		for _, l := range v {
			if l, ok := l.(string); ok {
				names = append(names, l)
			}
		}
		return strings.Join(names, ", ")
	}
	return ""
}
