package pypi

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/gitmirror"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/testutil"
	"github.com/radiergummi/tspackages/internal/web"
)

func summaryOf(t *testing.T, cat web.Catalog, name string) web.Summary {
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

func TestCompareVersions(t *testing.T) {
	// PEP 440's own ordering example, lowest first.
	ordered := []string{"1.dev0", "1.0.dev456", "1.0a1", "1.0a2.dev456", "1.0a12.dev456", "1.0a12", "1.0b1.dev456", "1.0b2",
		"1.0b2.post345.dev456", "1.0b2.post345", "1.0rc1.dev456", "1.0rc1", "1.0", "1.0.post456.dev34", "1.0.post456", "1.0.15", "1.1.dev1", "1!0.5"}
	for i := range ordered {
		for j := range ordered {
			a, err := ParseVersion(ordered[i])
			if err != nil {
				t.Fatal(err)
			}
			b, _ := ParseVersion(ordered[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := compareVersions(a, b); got != want {
				t.Errorf("compare(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
	if a, _ := ParseVersion("1.0"); compareVersions(a, mustVersion(t, "1.0.0")) != 0 {
		t.Error("1.0 and 1.0.0 differ")
	}
}

func mustVersion(t *testing.T, s string) Version {
	t.Helper()
	v, err := ParseVersion(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

const coreMeta = "Summary: Core things\nLicense-Expression: MIT\nKeywords: billing,invoices\nHome-page: https://example.com/core\n" +
	"Project-URL: Repository, https://github.com/acme/core\nRequires-Dist: Acme_Dep>=2 ; python_version >= \"3.11\"\nRequires-Dist: pytest ; extra == \"test\"\n" +
	"Description-Content-Type: text/markdown\n"

func TestCatalogStorageWheelMetadata(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t)
	before := time.Now().Add(-time.Second)
	for _, v := range []string{"1.2.0", "2.0.0rc1"} {
		whl := wheelOf(t, "acme_core", v, metadataFor("acme_core", v, coreMeta)+"\n# Readme\n")
		if _, err := e.upload(t, "acme-core", v, "acme_core-"+v+"-py3-none-any.whl", whl, sum256(whl)); err != nil {
			t.Fatal(err)
		}
	}
	cat := NewCatalog([]Source{e.src})
	s := summaryOf(t, cat, "acme-core")
	if s.Description != "Core things" || s.Latest != "1.2.0" || s.Source != "hosted" || s.SourceType != "storage" {
		t.Errorf("summary = %+v", s)
	}
	if !slices.Equal(s.Requires, []string{"acme-dep", "requests"}) || !slices.Equal(s.Keywords, []string{"billing", "invoices"}) {
		t.Errorf("requires %v, keywords %v", s.Requires, s.Keywords)
	}
	if s.Updated.Before(before) {
		t.Errorf("updated %v", s.Updated)
	}
	p, err := cat.Package(ctx, "Acme_Core")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Versions) != 2 || p.Versions[0].Version != "2.0.0rc1" || !p.Versions[0].Pre || p.Versions[1].Version != "1.2.0" || p.Versions[1].Pre {
		t.Errorf("versions = %+v", p.Versions)
	}
	for _, query := range []string{"1.2", "1.2.0"} {
		v, err := cat.Version(ctx, "acme-core", query)
		if err != nil {
			t.Fatalf("version %s: %v", query, err)
		}
		if v.Version != "1.2.0" || v.License != "MIT" || v.Runtime != "Python >=3.10" || v.Homepage != "https://example.com/core" || v.Repository != "https://github.com/acme/core" {
			t.Errorf("version = %+v", v)
		}
		want := []web.Dependency{{Name: "acme-dep", Constraint: ">=2"}, {Name: "pytest", Kind: "optional"}, {Name: "requests"}}
		if !slices.Equal(v.Requires, want) {
			t.Errorf("requires = %+v", v.Requires)
		}
		if len(v.Files) != 1 || v.Files[0].Name != "acme_core-1.2.0-py3-none-any.whl" || v.Files[0].Size <= 0 || len(v.Files[0].Digests) != 1 || len(v.Files[0].Digests[0].Value) != 64 {
			t.Errorf("files = %+v", v.Files)
		}
		if v.Origin.Uploader == nil || v.Origin.Uploader.Login != uploader.Login || v.Time.Before(before) {
			t.Errorf("origin = %+v, time %v", v.Origin, v.Time)
		}
	}
}

func TestCatalogSdistWithoutStoredMetadata(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t)
	// Dynamic dependencies: the sdist's PKG-INFO isn't stored as metadata.
	info := "Metadata-Version: 2.2\nName: acme-dyn\nVersion: 1.0.0\nSummary: Dynamic one\nDynamic: Requires-Dist\n"
	sdist := sdistOf(t, "acme_dyn-1.0.0", info)
	f, err := e.upload(t, "acme-dyn", "1.0.0", "acme_dyn-1.0.0.tar.gz", sdist, sum256(sdist))
	if err != nil {
		t.Fatal(err)
	}
	if f.CoreMetadata != "" {
		t.Fatal("fixture: the sdist's metadata was stored; the test needs one without")
	}
	cat := NewCatalog([]Source{e.src})
	if s := summaryOf(t, cat, "acme-dyn"); s.Description != "Dynamic one" || s.Latest != "1.0.0" {
		t.Errorf("summary = %+v", s)
	}
	// The sdist is opened once; later calls use what was read from it.
	c := cat.(*catalog)
	opened := c.sdistReads.Load()
	summaryOf(t, cat, "acme-dyn")
	if _, err := cat.Version(ctx, "acme-dyn", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if got := c.sdistReads.Load(); got != opened || opened != 1 {
		t.Errorf("the sdist was read %d times, then %d", opened, got)
	}
}

func TestCatalogFilesOfVersion(t *testing.T) {
	e := newStoreEnv(t)
	meta := metadataFor("acme_core", "1.0.0")
	sdist := sdistOf(t, "acme_core-1.0.0", meta)
	uploads := map[string][]byte{
		"acme_core-1.0.0.tar.gz":                         sdist,
		"acme_core-1.0.0-py3-none-any.whl":               wheelOf(t, "acme_core", "1.0.0", meta),
		"acme_core-1.0.0-cp312-cp312-manylinux_2_28.whl": wheelOf(t, "acme_core", "1.0.0", meta+"Summary: x\n"),
	}
	for name, content := range uploads {
		if _, err := e.upload(t, "acme-core", "1.0.0", name, content, sum256(content)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	v, err := NewCatalog([]Source{e.src}).Version(context.Background(), "acme-core", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Files) != 3 {
		t.Fatalf("files = %+v", v.Files)
	}
	for _, f := range v.Files {
		content, ok := uploads[f.Name]
		if !ok || f.Size != int64(len(content)) || f.Digests[0].Label != "sha256" || f.Digests[0].Value != sum256(content) {
			t.Errorf("file %+v doesn't match what was uploaded", f)
		}
	}
}

func TestCatalogGitRelease(t *testing.T) {
	ctx := context.Background()
	e := newGitEnv(t)
	r := newRepo(t)
	first := r.write(map[string]string{"pyproject.toml": pyproject("acme-gitpkg", "1.0.0"), "acme_gitpkg/__init__.py": ""})
	r.tag("v1.0.0")
	second := r.write(map[string]string{"pyproject.toml": pyproject("acme-gitpkg", "1.1.0")})
	r.tag("v1.1.0")
	g := e.source(t, nil, r.dir)
	index(t, g)
	cat := NewCatalog([]Source{g})
	s := summaryOf(t, cat, "acme-gitpkg")
	at, err := time.Parse(time.RFC3339, testutil.Git(t, r.dir, "show", "-s", "--format=%cI", second))
	if err != nil {
		t.Fatal(err)
	}
	if s.Latest != "1.1.0" || s.Source != "git" || s.SourceType != "git" || s.Remote != r.dir || !s.Updated.Equal(at) {
		t.Errorf("summary = %+v, want updated %v", s, at)
	}
	if !slices.Equal(s.Requires, []string{"requests"}) {
		t.Errorf("requires %v", s.Requires)
	}
	p, err := cat.Package(ctx, "acme-gitpkg")
	if err != nil || len(p.Versions) != 2 || p.Versions[0].Version != "1.1.0" || p.Versions[1].Version != "1.0.0" {
		t.Fatalf("versions = %+v, %v", p.Versions, err)
	}
	v, err := cat.Version(ctx, "acme-gitpkg", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Origin.Remote != r.dir || v.Origin.Tag != "v1.0.0" || v.Origin.Commit != first || v.Origin.Uploader != nil {
		t.Errorf("origin = %+v", v.Origin)
	}
	if v.Runtime != "Python >=3.10" || len(v.Files) != 1 || v.Files[0].Name != "acme_gitpkg-1.0.0.tar.gz" || v.Files[0].Size <= 0 {
		t.Errorf("version = %+v", v)
	}
}

func TestCatalogWithheldAndUnknown(t *testing.T) {
	ctx := context.Background()
	e := newGitEnv(t)
	a, b := newRepo(t), newRepo(t)
	for _, r := range []*repo{a, b} {
		r.write(map[string]string{"pyproject.toml": pyproject("acme-twice", "1.0.0"), "acme_twice/__init__.py": ""})
		r.tag("v1.0.0")
	}
	g := e.source(t, nil, a.dir, b.dir)
	index(t, g)
	cat := NewCatalog([]Source{g})
	if s := summaryOf(t, cat, "acme-twice"); s.Withheld == "" || s.Latest != "" {
		t.Errorf("summary = %+v, want it withheld", s)
	}
	if p, err := cat.Package(ctx, "acme-twice"); err != nil || p.Withheld == "" || len(p.Versions) != 0 {
		t.Errorf("package = %+v, %v", p, err)
	}
	for _, name := range []string{"acme-nope", "not a name!"} {
		if _, err := cat.Package(ctx, name); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("Package(%q): %v", name, err)
		}
	}
	if _, err := cat.Version(ctx, "acme-twice", "1.0.0"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("version of a withheld package: %v", err)
	}
	if _, err := cat.Version(ctx, "acme-nope", "not a version"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("invalid version: %v", err)
	}
}

func TestCatalogFirstSourceWins(t *testing.T) {
	e := newGitEnv(t)
	r := newRepo(t)
	r.write(map[string]string{"pyproject.toml": pyproject("acme-core", "1.0.0"), "acme_core/__init__.py": ""})
	r.tag("v1.0.0")
	g := e.source(t, nil, r.dir)
	index(t, g)
	st := newStoreEnv(t)
	whl := wheelOf(t, "acme_core", "9.0.0", metadataFor("acme_core", "9.0.0"))
	if _, err := st.upload(t, "acme-core", "9.0.0", "acme_core-9.0.0-py3-none-any.whl", whl, sum256(whl)); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog([]Source{g, st.src})
	if s := summaryOf(t, cat, "acme-core"); s.Source != "git" || s.Latest != "1.0.0" {
		t.Errorf("summary = %+v; the git source comes first", s)
	}
	if _, err := cat.Version(context.Background(), "acme-core", "9.0.0"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a version of the later source is described: %v", err)
	}
}

func TestUse(t *testing.T) {
	got := Use("acme-core", "1.2")
	if len(got) != 2 || got[0].Label != "pip" || got[0].Text != "pip install acme-core==1.2" || got[1].Label != "uv" || got[1].Text != "uv add acme-core==1.2" {
		t.Errorf("%+v", got)
	}
}

// The catalog lists what a client would get: a name another source claims
// is never asked of the unclaimed source.
func TestCatalogFollowsClaims(t *testing.T) {
	ctx := context.Background()
	e := newGitEnv(t)
	r := newRepo(t)
	r.write(map[string]string{"pyproject.toml": pyproject("acme-core", "1.0.0"), "acme_core/__init__.py": ""})
	r.tag("v1.0.0")
	m, err := gitmirror.New(gitmirror.Options{Remote: r.dir, BaseDir: t.TempDir(), AllowFileRemotesForTesting: true})
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGitSource("unclaimed", nil, []*gitmirror.Mirror{m}, nil, e.state, e.rec, 0, nil, MaxGitSdistBytes)
	if err != nil {
		t.Fatal(err)
	}
	index(t, g)
	st := newStoreEnv(t) // claims acme-*
	cat := NewCatalog([]Source{g, st.src})
	pkgs, err := cat.Packages(ctx)
	if err != nil || len(pkgs) != 0 {
		t.Errorf("listed %+v (%v), but clients are served acme-* by the claiming source only", pkgs, err)
	}
	if _, err := cat.Package(ctx, "acme-core"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("Package: %v, want not found", err)
	}
	if alone, err := NewCatalog([]Source{g}).Packages(ctx); err != nil || len(alone) != 1 {
		t.Errorf("alone: %+v, %v", alone, err)
	}
}

func TestCatalogNotReadyBeforeFirstPass(t *testing.T) {
	ctx := context.Background()
	e := newGitEnv(t)
	r := newRepo(t)
	r.write(map[string]string{"pyproject.toml": pyproject("acme-core", "1.0.0"), "acme_core/__init__.py": ""})
	r.tag("v1.0.0")
	g := e.source(t, nil, r.dir)
	cat := NewCatalog([]Source{g})
	if _, err := cat.Packages(ctx); !errors.Is(err, web.ErrNotReady) {
		t.Errorf("Packages before the first pass: %v", err)
	}
	if _, err := cat.Package(ctx, "acme-core"); !errors.Is(err, web.ErrNotReady) {
		t.Errorf("Package before the first pass: %v", err)
	}
	index(t, g)
	if pkgs, err := cat.Packages(ctx); err != nil || len(pkgs) != 1 {
		t.Errorf("after the first pass: %+v, %v", pkgs, err)
	}
}

// gets counts the reads of each key.
type gets struct {
	storage.Driver
	mu   sync.Mutex
	keys map[string]int
}

func (g *gets) Get(ctx context.Context, key string) (io.ReadCloser, storage.Info, error) {
	g.mu.Lock()
	g.keys[key]++
	g.mu.Unlock()
	return g.Driver.Get(ctx, key)
}

func (g *gets) reset() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	old := g.keys
	g.keys = map[string]int{}
	return old
}

func TestCatalogStorageRereadsOnlyChanged(t *testing.T) {
	ctx := context.Background()
	fs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := &gets{Driver: fs, keys: map[string]int{}}
	e := newStoreEnv(t)
	e.src = NewStorageSource("hosted", []string{"acme-*"}, d, e.rec, testLimits, nil)
	for _, name := range []string{"acme_a", "acme_b"} {
		whl := wheelOf(t, name, "1.0.0", metadataFor(name, "1.0.0"))
		if _, err := e.upload(t, strings.ReplaceAll(name, "_", "-"), "1.0.0", name+"-1.0.0-py3-none-any.whl", whl, sum256(whl)); err != nil {
			t.Fatal(err)
		}
	}
	cat := NewCatalog([]Source{e.src})
	if pkgs, err := cat.Packages(ctx); err != nil || len(pkgs) != 2 {
		t.Fatalf("%d packages, %v", len(pkgs), err)
	}
	d.reset()
	if pkgs, err := cat.Packages(ctx); err != nil || len(pkgs) != 2 {
		t.Fatalf("%d packages, %v", len(pkgs), err)
	}
	if read := d.reset(); len(read) != 0 {
		t.Errorf("an unchanged catalog was read again: %v", read)
	}
	time.Sleep(10 * time.Millisecond) // the file system's modification time has to move
	whl := wheelOf(t, "acme_b", "1.1.0", metadataFor("acme_b", "1.1.0"))
	if _, err := e.upload(t, "acme-b", "1.1.0", "acme_b-1.1.0-py3-none-any.whl", whl, sum256(whl)); err != nil {
		t.Fatal(err)
	}
	d.reset()
	if s := summaryOf(t, cat, "acme-b"); s.Latest != "1.1.0" {
		t.Errorf("b latest %q after the second upload", s.Latest)
	}
	for key := range d.reset() {
		if strings.HasPrefix(key, projectPrefix("acme-a")) {
			t.Errorf("the unchanged project was read again: %s", key)
		}
	}
}

// The cache of parsed metadata must not be charged for a long description
// it doesn't keep.
func TestMetadataCacheIsChargedForWhatItKeeps(t *testing.T) {
	long := metadataFor("acme_core", "1.0.0", "Summary: short\n") + "\n" + strings.Repeat("A very long description.\n", 40000)
	if info := parsePkgInfo([]byte(long)); info.size > 4096 || info.Summary != "short" {
		t.Errorf("parsed metadata of %d bytes is charged %d", len(long), info.size)
	}
}

func pyReadmes(t *testing.T, cat web.Catalog) web.Readmes {
	t.Helper()
	rs, ok := cat.(web.Readmes)
	if !ok {
		t.Fatal("the catalog has no readmes")
	}
	return rs
}

func TestReadmeIsTheMetadataDescription(t *testing.T) {
	ctx := context.Background()
	e := newStoreEnv(t)
	whl := wheelOf(t, "acme_core", "1.2.0", metadataFor("acme_core", "1.2.0", coreMeta)+"\n# Core\n\nBilling things.\n")
	if _, err := e.upload(t, "acme-core", "1.2.0", "acme_core-1.2.0-py3-none-any.whl", whl, sum256(whl)); err != nil {
		t.Fatal(err)
	}
	// An sdist whose PKG-INFO isn't stored as metadata: read from the file.
	info := "Metadata-Version: 2.2\nName: acme-dyn\nVersion: 1.0.0\nDynamic: Requires-Dist\nDescription-Content-Type: text/x-rst; charset=UTF-8\n\nDyn\n===\n"
	sdist := sdistOf(t, "acme_dyn-1.0.0", info)
	if _, err := e.upload(t, "acme-dyn", "1.0.0", "acme_dyn-1.0.0.tar.gz", sdist, sum256(sdist)); err != nil {
		t.Fatal(err)
	}
	// No content type: plain text. No description: no readme.
	plain := wheelOf(t, "acme_plain", "1.0.0", metadataFor("acme_plain", "1.0.0")+"\nJust words.\n")
	if _, err := e.upload(t, "acme-plain", "1.0.0", "acme_plain-1.0.0-py3-none-any.whl", plain, sum256(plain)); err != nil {
		t.Fatal(err)
	}
	bare := wheelOf(t, "acme_bare", "1.0.0", metadataFor("acme_bare", "1.0.0"))
	if _, err := e.upload(t, "acme-bare", "1.0.0", "acme_bare-1.0.0-py3-none-any.whl", bare, sum256(bare)); err != nil {
		t.Fatal(err)
	}
	rs := pyReadmes(t, NewCatalog([]Source{e.src}))
	for _, c := range []struct{ name, version, file, body string }{
		{"acme-core", "1.2", "README.md", "# Core\n\nBilling things.\n"},
		{"Acme_Dyn", "1.0.0", "README.rst", "Dyn\n===\n"},
		{"acme-plain", "1.0.0", "README.txt", "Just words.\n"},
	} {
		r, err := rs.Readme(ctx, c.name, c.version)
		if err != nil || r.Name != c.file || string(r.Body) != c.body {
			t.Errorf("%s %s: %q %q, %v", c.name, c.version, r.Name, r.Body, err)
		}
		// Where the description's file is in a repository isn't recorded.
		if !r.Detached {
			t.Errorf("%s %s: the description is not marked as detached", c.name, c.version)
		}
	}
	for _, c := range []struct{ name, version string }{{"acme-bare", "1.0.0"}, {"acme-core", "9.9.9"}, {"acme-core", "not a version"}, {"acme-none", "1.0.0"}} {
		if _, err := rs.Readme(ctx, c.name, c.version); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%s %s: %v, want not found", c.name, c.version, err)
		}
	}
	// A description is one text: nothing lies beside it.
	if _, _, err := rs.ReadmeFile(ctx, "acme-core", "1.2.0", "docs/a.png"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("file: %v, want not found", err)
	}
}

func TestReadmeOfGitRelease(t *testing.T) {
	ctx := context.Background()
	e := newGitEnv(t)
	r := newRepo(t)
	withReadme := strings.Replace(pyproject("acme-gitpkg", "1.0.0"), "[project]\n", "[project]\nreadme = \"README.md\"\n", 1)
	r.write(map[string]string{"pyproject.toml": withReadme, "README.md": "# Git package\n", "acme_gitpkg/__init__.py": ""})
	r.tag("v1.0.0")
	g := e.source(t, nil, r.dir)
	index(t, g)
	rs := pyReadmes(t, NewCatalog([]Source{g}))
	got, err := rs.Readme(ctx, "acme-gitpkg", "1.0.0")
	if err != nil || got.Name != "README.md" || string(got.Body) != "# Git package\n" {
		t.Errorf("readme = %q %q, %v", got.Name, got.Body, err)
	}
}
