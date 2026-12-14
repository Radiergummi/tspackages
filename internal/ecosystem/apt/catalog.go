package apt

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/radiergummi/tspackages/internal/lru"
	"github.com/radiergummi/tspackages/internal/records"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/web"
)

// catalog describes the packages of the storage sources for the web
// interface, from their files' sidecars. A name is described by the first
// source that has a file of it; versions are never merged across sources.
type catalog struct {
	sources []*StorageSource

	// files holds what the catalog needs of each sidecar, by key, at most
	// maxCatalogBytes. A stored file never changes, so one kept is not read
	// again.
	files *lru.Cache[catFile]
}

// maxCatalogBytes caps the sidecars the catalog keeps in memory.
const maxCatalogBytes = 16 << 20

// memSize estimates f's memory.
func (f catFile) memSize() int64 {
	n := 256 + len(f.etag) + len(f.deb.Name) + len(f.deb.Version) + len(f.deb.Arch) + len(f.sha256) +
		len(f.uploader.Login) + len(f.uploader.NodeName) + len(f.uploader.NodeStableID)
	for _, t := range f.uploader.Tags {
		n += 16 + len(t)
	}
	for _, fl := range f.fields {
		n += 32 + len(fl.Name) + len(fl.Value)
	}
	return int64(n)
}

// catFile is one stored .deb as the catalog sees it.
type catFile struct {
	etag     string // of the sidecar when read
	deb      Deb    // Version with its epoch
	fields   Stanza // catalogFields only
	size     int64
	sha256   string
	uploaded time.Time
	uploader records.Uploader
}

// catalogFields are the control fields the pages show.
var catalogFields = []string{"Description", "Homepage", "Depends", "Pre-Depends", "Recommends", "Suggests"}

// NewCatalog returns the catalog of the storage sources among sources, in
// their order. Registry sources are not listed.
func NewCatalog(sources []Source) web.Catalog {
	c := &catalog{files: lru.New(maxCatalogBytes, catFile.memSize)}
	for _, s := range sources {
		if s, ok := s.(*StorageSource); ok {
			c.sources = append(c.sources, s)
		}
	}
	return c
}

// list returns the files of s under prefix, which is the source's pool or one
// package's directory in it. A sidecar that can't be read, or that disagrees
// with its key, is skipped.
func (c *catalog) list(ctx context.Context, s *StorageSource, prefix string) ([]catFile, error) {
	pool := "apt/" + s.name + "/pool/"
	var out []catFile
	for info, err := range s.d.List(ctx, prefix) {
		if err != nil {
			return nil, err
		}
		parts := strings.Split(strings.TrimPrefix(info.Key, pool), "/")
		if len(parts) != 4 || parts[3] != "deb.json" {
			continue
		}
		f, ok := c.files.Get(info.Key)
		if ok && f.etag == info.ETag {
			out = append(out, f)
			continue
		}
		f, ok = c.read(ctx, s, info.Key, parts[:3])
		if !ok {
			continue
		}
		f.etag = info.ETag
		c.files.Put(info.Key, f)
		out = append(out, f)
	}
	return out, nil
}

// read reads the sidecar at key, whose escaped name, version and architecture
// are segs.
func (c *catalog) read(ctx context.Context, s *StorageSource, key string, segs []string) (catFile, bool) {
	var v [3]string
	for i, seg := range segs {
		var err error
		if v[i], err = storage.UnescapeSegment(seg); err != nil {
			return catFile{}, false
		}
	}
	sc, _, err := s.readSidecar(ctx, key)
	if err != nil {
		return catFile{}, false
	}
	fields := stanza(sc.Fields)
	name, _ := fields.Get("Package")
	version, _ := fields.Get("Version")
	if name != v[0] || StripEpoch(version) != v[1] {
		return catFile{}, false
	}
	var kept Stanza
	for _, f := range fields {
		if slices.Contains(catalogFields, f.Name) {
			kept = append(kept, f)
		}
	}
	return catFile{deb: Deb{Name: name, Version: version, Arch: v[2]}, fields: kept, size: sc.Size, sha256: sc.SHA256,
		uploaded: sc.Uploaded, uploader: sc.Uploader}, true
}

func (c *catalog) Packages(ctx context.Context) ([]web.Summary, error) {
	var out []web.Summary
	seen := map[string]bool{}
	for _, s := range c.sources {
		files, err := c.list(ctx, s, "apt/"+s.name+"/pool/")
		if err != nil {
			return nil, fmt.Errorf("apt source %q: %w", s.name, err)
		}
		byName := map[string][]catFile{}
		for _, f := range files {
			byName[f.deb.Name] = append(byName[f.deb.Name], f)
		}
		for name, files := range byName {
			if !seen[name] {
				seen[name] = true
				out = append(out, summary(s, files))
			}
		}
	}
	return out, nil
}

// find returns the source that describes name and its files there.
func (c *catalog) find(ctx context.Context, name string) (*StorageSource, []catFile, error) {
	if ValidName(name) {
		for _, s := range c.sources {
			files, err := c.list(ctx, s, "apt/"+s.name+"/pool/"+storage.EscapeSegment(name)+"/")
			if err != nil {
				return nil, nil, err
			}
			if len(files) > 0 {
				return s, files, nil
			}
		}
	}
	return nil, nil, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
}

func (c *catalog) Package(ctx context.Context, name string) (web.Package, error) {
	s, files, err := c.find(ctx, name)
	if err != nil {
		return web.Package{}, err
	}
	p := web.Package{Summary: summary(s, files)}
	for _, v := range byVersion(files) {
		p.Versions = append(p.Versions, web.VersionRef{Version: v[0].deb.Version, Time: v[0].uploaded, Pre: pre(v[0].deb.Version)})
	}
	return p, nil
}

func (c *catalog) Version(ctx context.Context, name, version string) (web.Version, error) {
	s, files, err := c.find(ctx, name)
	if err != nil {
		return web.Version{}, err
	}
	versions := byVersion(files)
	i := slices.IndexFunc(versions, func(v []catFile) bool { return v[0].deb.Version == version })
	if i < 0 {
		return web.Version{}, fmt.Errorf("%w: %s %s", resolve.ErrNotFound, name, version)
	}
	v := versions[i]
	first := v[0]
	homepage, _ := first.fields.Get("Homepage")
	out := web.Version{Name: name, Version: version, Time: first.uploaded, Description: synopsis(first.fields),
		Homepage: strings.TrimSpace(homepage), Requires: relations(first.fields), Origin: web.Origin{Uploader: &first.uploader}}
	if out.Suites, err = suites(ctx, s, v); err != nil {
		return web.Version{}, err
	}
	slices.SortFunc(v, func(a, b catFile) int { return strings.Compare(a.deb.FileName(), b.deb.FileName()) })
	for _, f := range v {
		out.Files = append(out.Files, web.File{Name: f.deb.FileName(), Size: f.size, Digests: []web.Digest{{Label: "sha256", Value: f.sha256}}})
	}
	return out, nil
}

// Readme returns a version's extended description, the lines of the
// Description field after the synopsis, as text. That is how apt shows it.
func (c *catalog) Readme(ctx context.Context, name, version string) (web.Readme, error) {
	_, files, err := c.find(ctx, name)
	if err != nil {
		return web.Readme{}, err
	}
	versions := byVersion(files)
	i := slices.IndexFunc(versions, func(v []catFile) bool { return v[0].deb.Version == version })
	if i < 0 {
		return web.Readme{}, fmt.Errorf("%w: %s %s", resolve.ErrNotFound, name, version)
	}
	d, _ := versions[i][0].fields.Get("Description")
	body := extendedDescription(d)
	if strings.TrimSpace(body) == "" {
		return web.Readme{}, fmt.Errorf("%w: %s %s has no extended description", resolve.ErrNotFound, name, version)
	}
	return web.Readme{Name: "README.txt", Body: []byte(body), Detached: true}, nil
}

// ReadmeFile finds nothing: a description is one text, with no files
// beside it.
func (c *catalog) ReadmeFile(_ context.Context, name, version, p string) (io.ReadCloser, int64, error) {
	return nil, 0, fmt.Errorf("%w: %s %s: %s", resolve.ErrNotFound, name, version, p)
}

// extendedDescription decodes the lines after a Description's synopsis
// (Debian Policy 5.6.13): each loses its leading space or tab, " ." is a blank
// line, and a line indented further keeps the rest of its indentation.
func extendedDescription(d string) string {
	_, rest, ok := strings.Cut(d, "\n")
	if !ok {
		return ""
	}
	var b strings.Builder
	for line := range strings.SplitSeq(rest, "\n") {
		if line != "" && (line[0] == ' ' || line[0] == '\t') {
			line = line[1:]
		}
		if line == "." {
			line = ""
		}
		b.WriteString(strings.TrimRight(line, " \t") + "\n")
	}
	return b.String()
}

// suites lists the "suite/component"s that files, one version's, are
// members of, sorted, from the files' markers. One that only some of the
// files are in names their architectures: "testing/main (arm64)".
func suites(ctx context.Context, s *StorageSource, files []catFile) ([]string, error) {
	in := map[string][]string{} // suite/component: architectures
	for _, f := range files {
		prefix := poolPrefix(s.name, f.deb) + "suites/"
		for info, err := range s.d.List(ctx, prefix) {
			if err != nil {
				return nil, err
			}
			// <suite>/<component>
			parts := strings.Split(strings.TrimPrefix(info.Key, prefix), "/")
			if len(parts) != 2 {
				continue
			}
			suite, serr := storage.UnescapeSegment(parts[0])
			component, cerr := storage.UnescapeSegment(parts[1])
			if serr != nil || cerr != nil {
				continue
			}
			in[suite+"/"+component] = append(in[suite+"/"+component], f.deb.Arch)
		}
	}
	var out []string
	for sc, archs := range in {
		if len(archs) < len(files) {
			slices.Sort(archs)
			sc += " (" + strings.Join(archs, ", ") + ")"
		}
		out = append(out, sc)
	}
	slices.Sort(out)
	return out, nil
}

// byVersion groups files by version, highest first; each group is ordered
// by upload time, earliest first.
func byVersion(files []catFile) [][]catFile {
	groups := map[string][]catFile{}
	for _, f := range files {
		groups[f.deb.Version] = append(groups[f.deb.Version], f)
	}
	out := make([][]catFile, 0, len(groups))
	for _, g := range groups {
		slices.SortFunc(g, func(a, b catFile) int {
			if c := a.uploaded.Compare(b.uploaded); c != 0 {
				return c
			}
			return strings.Compare(a.deb.Arch, b.deb.Arch)
		})
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b []catFile) int { return CompareVersions(b[0].deb.Version, a[0].deb.Version) })
	return out
}

// summary describes a package by its latest stable version, or its highest
// one when every version is a pre-release.
func summary(s *StorageSource, files []catFile) web.Summary {
	versions := byVersion(files)
	out := web.Summary{Name: versions[0][0].deb.Name, Source: s.name, SourceType: "storage"}
	for _, f := range files {
		if f.uploaded.After(out.Updated) {
			out.Updated = f.uploaded
		}
	}
	shown := versions[0]
	if i := slices.IndexFunc(versions, func(v []catFile) bool { return !pre(v[0].deb.Version) }); i >= 0 {
		shown = versions[i]
		out.Latest = shown[0].deb.Version
	}
	out.Description = synopsis(shown[0].fields)
	// What installing it pulls in: Depends and Pre-Depends, every alternative.
	for _, d := range relations(shown[0].fields) {
		if (d.Kind == "" || d.Kind == "alternative" || d.Kind == "pre-depends") && !slices.Contains(out.Requires, d.Name) {
			out.Requires = append(out.Requires, d.Name)
		}
	}
	slices.Sort(out.Requires)
	return out
}

// pre reports whether v is a pre-release: one that sorts before the version
// without its "~" part.
func pre(v string) bool { return strings.Contains(v, "~") }

// synopsis is the first line of the Description field.
func synopsis(fields Stanza) string {
	d, _ := fields.Get("Description")
	line, _, _ := strings.Cut(d, "\n")
	return strings.TrimSpace(line)
}

// relationKinds are the relationship fields the pages list, and the kind
// each is shown with.
var relationKinds = []struct{ field, kind string }{
	{"Depends", ""}, {"Pre-Depends", "pre-depends"}, {"Recommends", "recommends"}, {"Suggests", "suggests"},
}

// relations lists the relationship fields' packages in field order. Each
// alternative of "a | b" is listed; in Depends its kind is "alternative".
func relations(fields Stanza) []web.Dependency {
	var out []web.Dependency
	for _, rk := range relationKinds {
		value, ok := fields.Get(rk.field)
		if !ok {
			continue
		}
		for rel := range strings.SplitSeq(value, ",") {
			alts := strings.Split(rel, "|")
			for _, alt := range alts {
				d, ok := relation(alt)
				if !ok {
					continue
				}
				d.Kind = rk.kind
				if len(alts) > 1 && d.Kind == "" {
					d.Kind = "alternative"
				}
				out = append(out, d)
			}
		}
	}
	return out
}

// relation parses "name[:arch] [(op version)] [[archs]] [<profiles>]".
func relation(s string) (web.Dependency, bool) {
	s = strings.Join(strings.Fields(s), " ")
	end := strings.IndexAny(s, " ([<")
	if end < 0 {
		end = len(s)
	}
	name, _, _ := strings.Cut(s[:end], ":")
	if !ValidName(name) {
		return web.Dependency{}, false
	}
	d := web.Dependency{Name: name}
	if open := strings.IndexByte(s, '('); open >= 0 {
		if closing := strings.IndexByte(s[open:], ')'); closing > 0 {
			d.Constraint = strings.TrimSpace(s[open+1 : open+closing])
		}
	}
	return d, true
}
