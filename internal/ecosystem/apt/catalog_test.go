package apt

import (
	"context"
	"errors"
	"io"
	"iter"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/lru"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/testutil"
	"github.com/radiergummi/tspackages/internal/web"
)

// uploadControl uploads a .deb built from the control text to stable/main.
func (e *stEnv) uploadControl(t *testing.T, ctl string) {
	t.Helper()
	if _, _, err := e.uploadBytes("stable", "main", testutil.Deb(t, ctl, testutil.DebOptions{})); err != nil {
		t.Fatal(err)
	}
}

func toolControl(version, arch string) string {
	return "Package: acme-tool\nVersion: " + version + "\nArchitecture: " + arch + "\nMaintainer: A <a@example.com>\n" +
		"Depends: libc6 (>= 2.34), acme-lib | acme-lib-compat (>= 2)\nPre-Depends: acme-init\nRecommends: acme-extra\n" +
		"Suggests: acme-docs\nHomepage: https://example.com/tool\n" +
		"Description: Acme tool " + version + "\n Does acme things.\n .\n At length.\n"
}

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

func TestCatalogPackage(t *testing.T) {
	ctx := context.Background()
	e := newStEnv(t, fsDriver(t))
	before := time.Now().Add(-time.Second)
	e.uploadControl(t, toolControl("1.0", "amd64"))
	e.uploadControl(t, toolControl("1.0", "arm64"))
	e.uploadControl(t, toolControl("1.1~rc1", "amd64"))
	e.uploadControl(t, toolControl("1:0.5", "all"))
	e.uploadControl(t, "Package: acme-lib\nVersion: 2.0\nArchitecture: all\nMaintainer: A <a@example.com>\nDescription: Acme lib\n")
	cat := NewCatalog([]Source{e.src})

	s := summaryOf(t, cat, "acme-tool")
	// The epoch outranks every version without one.
	if s.Latest != "1:0.5" || s.Description != "Acme tool 1:0.5" || s.Source != "hosted" || s.SourceType != "storage" || s.Updated.Before(before) {
		t.Errorf("summary = %+v", s)
	}
	if want := []string{"acme-init", "acme-lib", "acme-lib-compat", "libc6"}; !slices.Equal(s.Requires, want) {
		t.Errorf("requires %v, want %v: what installing it pulls in", s.Requires, want)
	}
	if s := summaryOf(t, cat, "acme-lib"); s.Latest != "2.0" || s.Description != "Acme lib" {
		t.Errorf("acme-lib summary = %+v", s)
	}

	p, err := cat.Package(ctx, "acme-tool")
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, v := range p.Versions {
		versions = append(versions, v.Version)
		if v.Pre != (v.Version == "1.1~rc1") || v.Time.Before(before) {
			t.Errorf("version ref %+v", v)
		}
	}
	if want := []string{"1:0.5", "1.1~rc1", "1.0"}; !slices.Equal(versions, want) {
		t.Errorf("versions %v, want %v", versions, want)
	}

	v, err := cat.Version(ctx, "acme-tool", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Name != "acme-tool" || v.Version != "1.0" || v.Description != "Acme tool 1.0" || v.Homepage != "https://example.com/tool" || v.Time.Before(before) {
		t.Errorf("version = %+v", v)
	}
	wantDeps := []web.Dependency{
		{Name: "libc6", Constraint: ">= 2.34"},
		{Name: "acme-lib", Kind: "alternative"},
		{Name: "acme-lib-compat", Constraint: ">= 2", Kind: "alternative"},
		{Name: "acme-init", Kind: "pre-depends"},
		{Name: "acme-extra", Kind: "recommends"},
		{Name: "acme-docs", Kind: "suggests"},
	}
	if !slices.Equal(v.Requires, wantDeps) {
		t.Errorf("requires = %+v\nwant       %+v", v.Requires, wantDeps)
	}
	var files []string
	for _, f := range v.Files {
		files = append(files, f.Name)
		if f.Size == 0 || len(f.Digests) != 1 || f.Digests[0].Label != "sha256" || len(f.Digests[0].Value) != 64 {
			t.Errorf("file %+v", f)
		}
	}
	if want := []string{"acme-tool_1.0_amd64.deb", "acme-tool_1.0_arm64.deb"}; !slices.Equal(files, want) {
		t.Errorf("files %v, want %v", files, want)
	}
	if v.Origin.Uploader == nil || v.Origin.Uploader.Login != uploadCaller.Login {
		t.Errorf("origin %+v", v.Origin)
	}
	if v, err := cat.Version(ctx, "acme-tool", "1:0.5"); err != nil || len(v.Files) != 1 || v.Files[0].Name != "acme-tool_0.5_all.deb" {
		t.Errorf("epoch version = %+v, %v", v, err)
	}

	for _, miss := range [][2]string{{"acme-none", ""}, {"acme-tool", "9.9"}, {"acme-tool", "0.5"}, {"Acme-Tool", ""}, {"../x", ""}} {
		var err error
		if miss[1] == "" {
			_, err = cat.Package(ctx, miss[0])
		} else {
			_, err = cat.Version(ctx, miss[0], miss[1])
		}
		if !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%v: err = %v, want ErrNotFound", miss, err)
		}
	}
}

// A new upload shows on the next refresh.
func TestCatalogRefresh(t *testing.T) {
	e := newStEnv(t, fsDriver(t))
	e.uploadControl(t, toolControl("1.0", "all"))
	cat := NewCatalog([]Source{e.src}).(*catalog)
	if s := summaryOf(t, cat, "acme-tool"); s.Latest != "1.0" {
		t.Fatalf("summary = %+v", s)
	}
	e.uploadControl(t, toolControl("1.1", "all"))
	if s := summaryOf(t, cat, "acme-tool"); s.Latest != "1.1" {
		t.Errorf("after an upload, summary = %+v", s)
	}
}

// A name in two storage sources is described by the first; its versions
// aren't merged.
func TestCatalogFirstSourceDescribes(t *testing.T) {
	ctx := context.Background()
	first, second := newStEnv(t, fsDriver(t)), newStEnv(t, fsDriver(t))
	second.src = NewStorageSource("other", []string{"acme*"}, second.d, nil, second.src.rec, second.src.signer, second.src.log)
	first.uploadControl(t, toolControl("1.0", "all"))
	second.uploadControl(t, toolControl("2.0", "all"))
	second.uploadControl(t, "Package: acme-only\nVersion: 1.0\nArchitecture: all\nMaintainer: A <a@example.com>\nDescription: d\n")
	cat := NewCatalog([]Source{first.src, second.src})

	pkgs, err := cat.Packages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range pkgs {
		names = append(names, p.Name+"@"+p.Source)
	}
	slices.Sort(names)
	if want := []string{"acme-only@other", "acme-tool@hosted"}; !slices.Equal(names, want) {
		t.Errorf("packages %v, want %v", names, want)
	}
	p, err := cat.Package(ctx, "acme-tool")
	if err != nil || len(p.Versions) != 1 || p.Versions[0].Version != "1.0" {
		t.Errorf("package = %+v, %v", p, err)
	}
	if _, err := cat.Version(ctx, "acme-tool", "2.0"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("the second source's version: err = %v", err)
	}
}

// A version's readme is its extended description as text: one leading space
// removed, " ." a blank line, indented lines kept verbatim. A description of
// one line has none.
func TestCatalogReadme(t *testing.T) {
	ctx := context.Background()
	e := newStEnv(t, fsDriver(t))
	e.uploadControl(t, "Package: acme-tool\nVersion: 1.0\nArchitecture: all\nMaintainer: A <a@example.com>\n"+
		"Description: Acme tool\n Does acme things,\n\tin two lines.\n .\n Usage:\n   acme-tool --all\n")
	e.uploadControl(t, "Package: acme-lib\nVersion: 1.0\nArchitecture: all\nMaintainer: A <a@example.com>\nDescription: Acme lib\n")
	cat := NewCatalog([]Source{e.src}).(web.Readmes)

	rd, err := cat.Readme(ctx, "acme-tool", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Does acme things,\nin two lines.\n\nUsage:\n  acme-tool --all\n"; string(rd.Body) != want || rd.Name != "README.txt" || !rd.Detached {
		t.Errorf("readme = %q %q detached %v, want body %q", rd.Name, rd.Body, rd.Detached, want)
	}
	for _, miss := range [][2]string{{"acme-lib", "1.0"}, {"acme-tool", "2.0"}, {"acme-none", "1.0"}} {
		if _, err := cat.Readme(ctx, miss[0], miss[1]); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%v: err = %v, want ErrNotFound", miss, err)
		}
	}
	if _, _, err := cat.ReadmeFile(ctx, "acme-tool", "1.0", "logo.png"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("readme file: err = %v", err)
	}
}

// A version lists the suites and components its files are in; one that only
// some of its architectures are in names them.
func TestCatalogSuites(t *testing.T) {
	ctx := context.Background()
	d := &listLog{Driver: fsDriver(t)}
	e := newStEnv(t, d)
	put := func(suite, component, ctl string) {
		t.Helper()
		if _, _, err := e.uploadBytes(suite, component, testutil.Deb(t, ctl, testutil.DebOptions{})); err != nil {
			t.Fatal(err)
		}
	}
	amd, arm := toolControl("1.0", "amd64"), toolControl("1.0", "arm64")
	put("stable", "main", amd)
	put("stable", "main", arm)
	put("testing", "main", arm)
	put("testing", "contrib", amd)
	put("testing", "contrib", arm)
	put("unstable", "main", toolControl("1.1", "amd64"))
	put("experimental", "main", "Package: acme-tool-extra\nVersion: 1.0\nArchitecture: all\nMaintainer: A <a@example.com>\nDescription: d\n")
	cat := NewCatalog([]Source{e.src})

	d.prefixes = nil
	v, err := cat.Version(ctx, "acme-tool", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"stable/main", "testing/contrib", "testing/main (arm64)"}; !slices.Equal(v.Suites, want) {
		t.Errorf("suites %q, want %q", v.Suites, want)
	}
	// Only the version's own files are listed, never every suite's members.
	for _, p := range d.prefixes {
		if !strings.HasPrefix(p, "apt/hosted/pool/"+storage.EscapeSegment("acme-tool")+"/") {
			t.Errorf("listed %s", p)
		}
	}

	// A membership whose marker an interrupted upload left unwritten is
	// shown once the upload is retried.
	marker := markerKey("hosted", "stable", "main", Deb{Name: "acme-tool", Version: "1.0", Arch: "amd64"})
	if _, err := e.d.Stat(ctx, marker); err != nil {
		t.Fatalf("marker %s: %v", marker, err)
	}
	if err := e.d.Delete(ctx, marker); err != nil {
		t.Fatal(err)
	}
	put("stable", "main", amd)
	if v, err := cat.Version(ctx, "acme-tool", "1.0"); err != nil || !slices.Contains(v.Suites, "stable/main") {
		t.Errorf("after a retry: suites %q, %v", v.Suites, err)
	}
	if v, err := cat.Version(ctx, "acme-tool", "1.1"); err != nil || !slices.Equal(v.Suites, []string{"unstable/main"}) {
		t.Errorf("1.1 suites %q, %v", v.Suites, err)
	}
}

// listLog is a driver that records the prefixes it is asked to list.
type listLog struct {
	storage.Driver
	mu       sync.Mutex
	prefixes []string
}

func (d *listLog) List(ctx context.Context, prefix string) iter.Seq2[storage.Info, error] {
	d.mu.Lock()
	d.prefixes = append(d.prefixes, prefix)
	d.mu.Unlock()
	return d.Driver.List(ctx, prefix)
}

// sidecarReads is a driver that counts reads of sidecars.
type sidecarReads struct {
	storage.Driver
	n atomic.Int64
}

func (d *sidecarReads) Get(ctx context.Context, key string) (io.ReadCloser, storage.Info, error) {
	if strings.HasSuffix(key, "/deb.json") {
		d.n.Add(1)
	}
	return d.Driver.Get(ctx, key)
}

// The sidecars the catalog keeps are bounded: one dropped is read again.
func TestCatalogBounded(t *testing.T) {
	d := &sidecarReads{Driver: fsDriver(t)}
	e := newStEnv(t, d)
	for _, v := range []string{"1.0", "1.1", "1.2"} {
		e.uploadControl(t, toolControl(v, "amd64"))
	}
	for _, tc := range []struct {
		max       int64
		wantReads int64
	}{{maxCatalogBytes, 3}, {1, 6}} {
		cat := NewCatalog([]Source{e.src}).(*catalog)
		cat.files = lru.New(tc.max, catFile.memSize)
		d.n.Store(0)
		for range 2 {
			if s := summaryOf(t, cat, "acme-tool"); s.Latest != "1.2" {
				t.Fatalf("summary = %+v", s)
			}
		}
		if got := d.n.Load(); got != tc.wantReads {
			t.Errorf("max %d: %d sidecar reads, want %d", tc.max, got, tc.wantReads)
		}
	}
}
