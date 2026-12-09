package npm

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/web"
)

func catalogSummary(t *testing.T, cat web.Catalog, name string) web.Summary {
	t.Helper()
	pkgs, err := cat.Packages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no %s among %d summaries", name, len(pkgs))
	return web.Summary{}
}

func uiManifest(m map[string]any) {
	m["description"] = "UI parts"
	m["keywords"] = []any{"vue", "tokens"}
	m["license"] = "MIT"
	m["homepage"] = "https://example.com/ui"
	m["repository"] = map[string]any{"type": "git", "url": "git+https://github.com/s/ui.git"}
	m["engines"] = map[string]any{"node": ">=20"}
	m["dependencies"] = map[string]any{"@s/tokens": "^1.0.0"}
	m["peerDependencies"] = map[string]any{"vue": "^3.5.0"}
	m["devDependencies"] = map[string]any{"vitest": "^3.0.0"}
	m["optionalDependencies"] = map[string]any{"fsevents": "*"}
}

func TestCatalogPackage(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, fsDriver(t))
	before := time.Now().Add(-time.Second)
	for _, v := range []string{"1.0.0", "1.1.0"} {
		e.mustPublish(t, "@s/ui", npmBody(t, withName("@s/ui"), withVersion(v), withManifest(uiManifest)))
	}
	e.mustPublish(t, "@s/ui", npmBody(t, withName("@s/ui"), withVersion("2.0.0-rc.1"), withTag("next", "2.0.0-rc.1"), withManifest(uiManifest)))
	cat := NewCatalog([]Source{e.src})

	s := catalogSummary(t, cat, "@s/ui")
	if s.Description != "UI parts" || s.Latest != "1.1.0" || s.Source != "hosted" || s.SourceType != "storage" || s.Updated.Before(before) {
		t.Errorf("summary = %+v", s)
	}
	if !slices.Equal(s.Keywords, []string{"vue", "tokens"}) || !slices.Equal(s.Requires, []string{"@s/tokens", "vue"}) {
		t.Errorf("keywords %v, requires %v", s.Keywords, s.Requires)
	}
	p, err := cat.Package(ctx, "@s/ui")
	if err != nil {
		t.Fatal(err)
	}
	if p.Tags["latest"] != "1.1.0" || p.Tags["next"] != "2.0.0-rc.1" {
		t.Errorf("tags = %v", p.Tags)
	}
	var got []string
	for _, v := range p.Versions {
		got = append(got, v.Version)
		if v.Pre != (v.Version == "2.0.0-rc.1") || v.Time.Before(before) {
			t.Errorf("%s: %+v", v.Version, v)
		}
	}
	if !slices.Equal(got, []string{"2.0.0-rc.1", "1.1.0", "1.0.0"}) {
		t.Errorf("versions %v, want highest first", got)
	}
	v, err := cat.Version(ctx, "@s/ui", "1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Description != "UI parts" || v.License != "MIT" || v.Runtime != "Node >=20" || v.Homepage != "https://example.com/ui" || v.Repository != "https://github.com/s/ui.git" {
		t.Errorf("version = %+v", v)
	}
	want := []web.Dependency{
		{Name: "@s/tokens", Constraint: "^1.0.0"}, {Name: "vue", Constraint: "^3.5.0", Kind: "peer"},
		{Name: "fsevents", Constraint: "*", Kind: "optional"}, {Name: "vitest", Constraint: "^3.0.0", Kind: "dev"},
	}
	if !slices.Equal(v.Requires, want) {
		t.Errorf("requires = %+v", v.Requires)
	}
	if v.Origin.Uploader == nil || v.Origin.Uploader.Login != publisher.Login || v.Origin.Uploader.NodeName != publisher.NodeName {
		t.Errorf("origin = %+v", v.Origin)
	}
	if len(v.Files) != 1 {
		t.Fatalf("files = %+v", v.Files)
	}
	f := v.Files[0]
	n, _ := ParseName("@s/ui")
	a, err := e.src.Tarball(ctx, n, n.TarballFile("1.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	tgz, _ := io.ReadAll(a.Body)
	a.Body.Close()
	if f.Name != "ui-1.1.0.tgz" || f.Size != int64(len(tgz)) || len(f.Digests) != 3 {
		t.Fatalf("file = %+v, tarball of %d bytes", f, len(tgz))
	}
	if f.Digests[0].Label != "sha256" || len(f.Digests[0].Value) != 64 || f.Digests[1].Label != "integrity" || !strings.HasPrefix(f.Digests[1].Value, "sha512-") || f.Digests[2].Label != "shasum" || len(f.Digests[2].Value) != 40 {
		t.Errorf("digests = %+v", f.Digests)
	}
}

func TestCatalogLatestFallsBackWhenTagsLost(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, fsDriver(t))
	e.mustPublish(t, "pkg", npmBody(t, withVersion("1.0.0")))
	e.mustPublish(t, "pkg", npmBody(t, withVersion("1.2.0")))
	e.mustPublish(t, "pkg", npmBody(t, withVersion("2.0.0-beta.1"), withTag("beta", "2.0.0-beta.1")))
	n, _ := ParseName("pkg")
	if err := e.d.Delete(ctx, tagsKey(n)); err != nil {
		t.Fatal(err)
	}
	if s := catalogSummary(t, NewCatalog([]Source{e.src}), "pkg"); s.Latest != "1.2.0" {
		t.Errorf("latest %q, want the highest release", s.Latest)
	}
}

// counting counts the reads of each key.
type counting struct {
	storage.Driver
	mu   sync.Mutex
	gets map[string]int
}

func (c *counting) Get(ctx context.Context, key string) (io.ReadCloser, storage.Info, error) {
	c.mu.Lock()
	c.gets[key]++
	c.mu.Unlock()
	return c.Driver.Get(ctx, key)
}

func (c *counting) reset() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.gets
	c.gets = map[string]int{}
	return old
}

func TestCatalogRereadsOnlyChanged(t *testing.T) {
	ctx := context.Background()
	d := &counting{Driver: fsDriver(t), gets: map[string]int{}}
	e := newStoreEnv(t, d)
	e.mustPublish(t, "@s/a", npmBody(t, withName("@s/a")))
	e.mustPublish(t, "@s/b", npmBody(t, withName("@s/b")))
	cat := NewCatalog([]Source{e.src})
	if pkgs, err := cat.Packages(ctx); err != nil || len(pkgs) != 2 {
		t.Fatalf("%d packages, %v", len(pkgs), err)
	}
	d.reset()
	if pkgs, err := cat.Packages(ctx); err != nil || len(pkgs) != 2 {
		t.Fatalf("%d packages, %v", len(pkgs), err)
	}
	if gets := d.reset(); len(gets) != 0 {
		t.Errorf("an unchanged catalog was read again: %v", gets)
	}
	time.Sleep(10 * time.Millisecond) // the file system's modification time has to move
	e.mustPublish(t, "@s/b", npmBody(t, withName("@s/b"), withVersion("1.1.0")))
	d.reset()
	if s := catalogSummary(t, cat, "@s/b"); s.Latest != "1.1.0" {
		t.Errorf("b latest %q after the second publish", s.Latest)
	}
	a, _ := ParseName("@s/a")
	for key := range d.reset() {
		if strings.HasPrefix(key, pkgPrefix(a)) {
			t.Errorf("the unchanged package was read again: %s", key)
		}
	}
}

func TestCatalogNameCaseAndUnknown(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, fsDriver(t))
	e.mustPublish(t, "@s/ui", npmBody(t, withName("@s/ui")))
	cat := NewCatalog([]Source{e.src})
	if s := catalogSummary(t, cat, "@s/ui"); s.Name != "@s/ui" {
		t.Errorf("name %q", s.Name)
	}
	for _, name := range []string{"@S/UI", "@s/nope", "not a name", ""} {
		if _, err := cat.Package(ctx, name); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("Package(%q): %v", name, err)
		}
	}
	for _, version := range []string{"9.9.9", "latest", "not-a-version"} {
		if _, err := cat.Version(ctx, "@s/ui", version); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("Version(%q): %v", version, err)
		}
	}
}

func TestCatalogSparseManifest(t *testing.T) {
	e := newStoreEnv(t, fsDriver(t))
	e.mustPublish(t, "pkg", npmBody(t, withManifest(func(m map[string]any) {
		delete(m, "description")
		m["license"] = map[string]any{"type": "ISC"}
		m["repository"] = "github:s/pkg"
		m["keywords"] = "not a list"
		m["dependencies"] = "not an object"
	})))
	cat := NewCatalog([]Source{e.src})
	if s := catalogSummary(t, cat, "pkg"); s.Description != "" || len(s.Keywords) != 0 || len(s.Requires) != 0 {
		t.Errorf("summary = %+v", s)
	}
	v, err := cat.Version(context.Background(), "pkg", "1.0.0")
	if err != nil || v.License != "ISC" || v.Repository != "github:s/pkg" || v.Runtime != "" {
		t.Errorf("version = %+v, %v", v, err)
	}
}

func TestUse(t *testing.T) {
	got := Use("@s/ui", "1.1.0")
	if len(got) != 2 || got[0].Label != "npm" || got[0].Text != "npm install @s/ui@1.1.0" || got[1].Label != "pnpm" || got[1].Text != "pnpm add @s/ui@1.1.0" {
		t.Errorf("%+v", got)
	}
}

// A package stored under claims the source no longer has isn't asked of it
// by the endpoint, so the catalog must not list it.
func TestCatalogFollowsClaims(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, fsDriver(t))
	e.mustPublish(t, "@s/ui", npmBody(t, withName("@s/ui")))
	narrowed := NewStorageSource("hosted", []string{"@other/*"}, e.d, e.rec, inspectLimits, 16<<20, e.dir, slog.New(slog.DiscardHandler))
	cat := NewCatalog([]Source{narrowed})
	if pkgs, err := cat.Packages(ctx); err != nil || len(pkgs) != 0 {
		t.Errorf("listed %+v (%v) although the source no longer claims the name", pkgs, err)
	}
	if _, err := cat.Package(ctx, "@s/ui"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("Package: %v, want not found", err)
	}
	if pkgs, err := NewCatalog([]Source{e.src}).Packages(ctx); err != nil || len(pkgs) != 1 {
		t.Errorf("with the claim: %+v, %v", pkgs, err)
	}
}

func TestReadmeFromTheTarball(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t, fsDriver(t))
	e.mustPublish(t, "@s/ui", npmBody(t, withName("@s/ui"), withFile("README.md", "# UI one"), withFile("docs/a.png", "png-one"), withFile("docs/README.md", "# inner")))
	e.mustPublish(t, "@s/ui", npmBody(t, withName("@s/ui"), withVersion("1.1.0"), withFile("readme.markdown", "# UI two")))
	e.mustPublish(t, "bare", npmBody(t, withName("bare")))
	rs, ok := NewCatalog([]Source{e.src}).(web.Readmes)
	if !ok {
		t.Fatal("the catalog has no readmes")
	}
	for _, c := range []struct{ version, file, body string }{{"1.0.0", "README.md", "# UI one"}, {"1.1.0", "readme.markdown", "# UI two"}} {
		r, err := rs.Readme(ctx, "@s/ui", c.version)
		if err != nil || r.Name != c.file || string(r.Body) != c.body {
			t.Errorf("%s: %q %q, %v", c.version, r.Name, r.Body, err)
		}
	}
	rc, size, err := rs.ReadmeFile(ctx, "@s/ui", "1.0.0", "docs/a.png")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	if string(body) != "png-one" || size != int64(len(body)) {
		t.Errorf("file %q, size %d", body, size)
	}
	for _, p := range []string{"../package.json", "missing.png", "docs"} {
		if _, _, err := rs.ReadmeFile(ctx, "@s/ui", "1.0.0", p); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%q: %v, want not found", p, err)
		}
	}
	for _, c := range []struct{ name, version string }{{"bare", "1.0.0"}, {"@s/ui", "9.9.9"}, {"@s/none", "1.0.0"}, {"@S/UI", "1.0.0"}} {
		if _, err := rs.Readme(ctx, c.name, c.version); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%s@%s: %v, want not found", c.name, c.version, err)
		}
		if _, _, err := rs.ReadmeFile(ctx, c.name, c.version, "docs/a.png"); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%s@%s file: %v, want not found", c.name, c.version, err)
		}
	}
}
