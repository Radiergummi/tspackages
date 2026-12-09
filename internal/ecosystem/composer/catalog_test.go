package composer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/gitmirror"
	"github.com/radiergummi/tspackages/internal/pins"
	"github.com/radiergummi/tspackages/internal/readme"
	"github.com/radiergummi/tspackages/internal/records"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/testutil"
	"github.com/radiergummi/tspackages/internal/web"
)

const libJSON = `{"name":"matchory/lib","description":"A library","license":"MIT","keywords":["schema","Json"],"homepage":"https://example.com/lib",` +
	`"support":{"source":"https://github.com/matchory/lib"},"require":{"php":">=8.3","matchory/dep":"^1"},"require-dev":{"phpunit/phpunit":"^12"}}`

// libRepo is a repository for matchory/lib with tags v1.0.0 and v1.1.0; it
// returns the work tree and the two commits.
func libRepo(t *testing.T) (dir, first, second string) {
	t.Helper()
	dir = t.TempDir()
	testutil.Git(t, dir, "init", "-q")
	first = commitFile(t, dir, "composer.json", libJSON, "one")
	testutil.Git(t, dir, "tag", "v1.0.0")
	second = commitFile(t, dir, "README.md", "# lib", "two")
	testutil.Git(t, dir, "tag", "v1.1.0")
	return dir, first, second
}

func commitTime(t *testing.T, dir, commit string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, testutil.Git(t, dir, "show", "-s", "--format=%cI", commit))
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func find(t *testing.T, pkgs []web.Summary, name string) web.Summary {
	t.Helper()
	for _, p := range pkgs {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no %s among %d summaries", name, len(pkgs))
	return web.Summary{}
}

func TestCatalogGitPackage(t *testing.T) {
	ctx := context.Background()
	dir, first, second := libRepo(t)
	d := fsState(t)
	g, _ := newGit(t, d, nil, dir)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog([]Source{g})

	pkgs, err := cat.Packages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := find(t, pkgs, "matchory/lib")
	if s.Description != "A library" || s.Latest != "v1.1.0" || s.Source != "git" || s.SourceType != "git" || s.Remote != dir {
		t.Errorf("summary = %+v", s)
	}
	if !slices.Equal(s.Requires, []string{"matchory/dep", "php"}) || !slices.Equal(s.Keywords, []string{"schema", "Json"}) {
		t.Errorf("requires %v, keywords %v", s.Requires, s.Keywords)
	}
	if !s.Updated.Equal(commitTime(t, dir, second)) {
		t.Errorf("updated %v, want the commit time of v1.1.0 %v", s.Updated, commitTime(t, dir, second))
	}

	p, err := cat.Package(ctx, "matchory/lib")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range p.Versions {
		got = append(got, v.Version)
	}
	// Tags come highest first; the default branch's dev version sorts last.
	if len(got) != 3 || !slices.Equal(got[:2], []string{"v1.1.0", "v1.0.0"}) || !strings.HasPrefix(got[2], "dev-") {
		t.Fatalf("versions %v, want the tags highest first and then the branch", got)
	}
	if old := p.Versions[1]; !old.Time.Equal(commitTime(t, dir, first)) || old.Pre || len(old.Notes) != 0 {
		t.Errorf("v1.0.0 = %+v", old)
	}
	if !p.Versions[2].Pre {
		t.Error("the branch version is not marked as a pre-release")
	}

	v, err := cat.Version(ctx, "matchory/lib", "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Name != "matchory/lib" || v.Version != "v1.1.0" || v.License != "MIT" || v.Runtime != "PHP >=8.3" || v.Description != "A library" {
		t.Errorf("version = %+v", v)
	}
	if v.Homepage != "https://example.com/lib" || v.Repository != "https://github.com/matchory/lib" {
		t.Errorf("homepage %q, repository %q", v.Homepage, v.Repository)
	}
	if v.Origin.Remote != dir || v.Origin.Tag != "v1.1.0" || v.Origin.Commit != second || v.Origin.Uploader != nil {
		t.Errorf("origin = %+v", v.Origin)
	}
	if !v.Time.Equal(commitTime(t, dir, second)) {
		t.Errorf("time %v", v.Time)
	}
	wantReq := []web.Dependency{{Name: "matchory/dep", Constraint: "^1"}, {Name: "php", Constraint: ">=8.3"}, {Name: "phpunit/phpunit", Constraint: "^12", Kind: "dev"}}
	if !slices.Equal(v.Requires, wantReq) {
		t.Errorf("requires %+v", v.Requires)
	}
	if len(v.Files) != 1 || v.Files[0].Size <= 0 || v.Files[0].Name != "matchory-lib-v1.1.0.zip" {
		t.Fatalf("files = %+v", v.Files)
	}
	dg := v.Files[0].Digests
	if len(dg) != 2 || dg[0].Label != "sha256" || len(dg[0].Value) != 64 || dg[1].Label != "shasum" || len(dg[1].Value) != 40 {
		t.Errorf("digests = %+v", dg)
	}
	// The digests are those of the archive Composer is served.
	art, err := g.Dist(ctx, "matchory/lib", "v1.1.0", second)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(art.Body)
	art.Body.Close()
	if sum := sumsOf(body); sum.sha256 != dg[0].Value || sum.sha1 != dg[1].Value || int64(len(body)) != v.Files[0].Size {
		t.Error("the file's size or digests differ from the served archive")
	}
}

func TestCatalogGitConflictIsWithheld(t *testing.T) {
	ctx := context.Background()
	a, b := gitRepo(t, "matchory/twice"), gitRepo(t, "matchory/twice")
	g, _ := newGit(t, fsState(t), nil, a, b)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog([]Source{g})
	pkgs, err := cat.Packages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s := find(t, pkgs, "matchory/twice"); s.Withheld == "" || s.Latest != "" {
		t.Errorf("summary = %+v, want it withheld", s)
	}
	p, err := cat.Package(ctx, "matchory/twice")
	if err != nil || p.Withheld == "" || len(p.Versions) != 0 {
		t.Errorf("package = %+v, %v", p, err)
	}
}

func TestCatalogGitMovedTagNote(t *testing.T) {
	ctx := context.Background()
	dir, first, _ := libRepo(t)
	g, _ := newGit(t, fsState(t), nil, dir)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, "x.txt", "x", "three")
	testutil.Git(t, dir, "tag", "-f", "v1.0.0")
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := NewCatalog([]Source{g}).Package(ctx, "matchory/lib")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range p.Versions {
		moved := slices.Contains(v.Notes, "tag moved")
		if moved != (v.Version == "v1.0.0") {
			t.Errorf("%s: notes %v", v.Version, v.Notes)
		}
	}
	// The pinned commit is what is described.
	v, err := NewCatalog([]Source{g}).Version(ctx, "matchory/lib", "v1.0.0")
	if err != nil || v.Origin.Commit != first {
		t.Errorf("commit %q, %v; want the pinned %q", v.Origin.Commit, err, first)
	}
}

func TestCatalogDevVersionsMarkedPre(t *testing.T) {
	ctx := context.Background()
	dir := gitRepo(t, "matchory/pre")
	testutil.Git(t, dir, "tag", "1.0.0-RC1")
	g, _ := newGit(t, fsState(t), nil, dir)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog([]Source{g})
	p, err := cat.Package(ctx, "matchory/pre")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Versions) != 2 {
		t.Fatalf("versions = %+v", p.Versions)
	}
	for _, v := range p.Versions {
		if !v.Pre {
			t.Errorf("%s is not marked as a pre-release", v.Version)
		}
	}
	if p.Latest != "" {
		t.Errorf("latest %q although no version is stable", p.Latest)
	}
	// A branch version has a commit but no tag.
	branch := p.Versions[slices.IndexFunc(p.Versions, func(v web.VersionRef) bool { return strings.HasPrefix(v.Version, "dev-") })].Version
	v, err := cat.Version(ctx, "matchory/pre", branch)
	if err != nil || v.Origin.Tag != "" || v.Origin.Commit == "" {
		t.Errorf("%s origin = %+v, %v", branch, v.Origin, err)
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

func TestCatalogStoragePackage(t *testing.T) {
	ctx := context.Background()
	s, d := newSource(t)
	before := time.Now().Add(-time.Second)
	zip := pkgZip(t, `{"name":"matchory-internal/foo","description":"Foo","license":["MIT","Apache-2.0"],"require":{"php":"^8.4"}}`)
	if _, err := s.Upload(ctx, caller, "matchory-internal/foo", "1.2.0", zip); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog([]Source{s})
	pkgs, err := cat.Packages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sum := find(t, pkgs, "matchory-internal/foo")
	if sum.Description != "Foo" || sum.Latest != "1.2.0" || sum.Source != "internal" || sum.SourceType != "storage" || sum.Remote != "" {
		t.Errorf("summary = %+v", sum)
	}
	if sum.Updated.Before(before) || sum.Updated.After(time.Now().Add(time.Second)) {
		t.Errorf("updated %v is not the time of the upload", sum.Updated)
	}
	v, err := cat.Version(ctx, "matchory-internal/foo", "1.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Origin.Uploader == nil || v.Origin.Uploader.Login != caller.Login || v.Origin.Uploader.NodeName != caller.NodeName || v.Origin.Commit != "" {
		t.Errorf("origin = %+v", v.Origin)
	}
	if v.License != "MIT, Apache-2.0" || v.Runtime != "PHP ^8.4" || !v.Time.Equal(sum.Updated) {
		t.Errorf("version = %+v", v)
	}
	if sum256 := sumsOf(zip); len(v.Files) != 1 || v.Files[0].Size != int64(len(zip)) || v.Files[0].Digests[0].Value != sum256.sha256 {
		t.Errorf("files = %+v", v.Files)
	}
	_ = d
}

func TestCatalogStorageRereadsOnlyChanged(t *testing.T) {
	ctx := context.Background()
	fs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := &counting{Driver: fs, gets: map[string]int{}}
	s := newSourceOn(d)
	for _, name := range []string{"matchory-internal/a", "matchory-internal/b"} {
		if _, err := s.Upload(ctx, caller, name, "1.0.0", pkgZip(t, `{"name":"`+name+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	cat := NewCatalog([]Source{s})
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
	if _, err := s.Upload(ctx, caller, "matchory-internal/b", "1.1.0", pkgZip(t, `{"name":"matchory-internal/b"}`)); err != nil {
		t.Fatal(err)
	}
	d.reset()
	pkgs, err := cat.Packages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b := find(t, pkgs, "matchory-internal/b"); b.Latest != "1.1.0" {
		t.Errorf("b latest %q after the second upload", b.Latest)
	}
	for key := range d.reset() {
		if strings.Contains(key, "matchory-internal/a/") {
			t.Errorf("the unchanged package was read again: %s", key)
		}
	}
}

func TestCatalogFirstSourceWins(t *testing.T) {
	ctx := context.Background()
	dir, _, _ := libRepo(t)
	d := fsState(t)
	g, _ := newGit(t, d, nil, dir)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	s := NewStorageSource("hosted", []string{"matchory/*"}, d, g.rec, newSourceOn(d).limits, nil)
	if _, err := s.Upload(ctx, caller, "matchory/lib", "9.9.9", pkgZip(t, `{"name":"matchory/lib"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upload(ctx, caller, "matchory/only-hosted", "1.0.0", pkgZip(t, `{"name":"matchory/only-hosted"}`)); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog([]Source{g, s})
	pkgs, err := cat.Packages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if lib := find(t, pkgs, "matchory/lib"); lib.Source != "git" || lib.Latest != "v1.1.0" {
		t.Errorf("matchory/lib is described by %q with latest %q; the git source comes first", lib.Source, lib.Latest)
	}
	if only := find(t, pkgs, "matchory/only-hosted"); only.Source != "hosted" {
		t.Errorf("only-hosted = %+v", only)
	}
	if len(pkgs) != 2 {
		t.Errorf("%d summaries, want one per name", len(pkgs))
	}
	p, err := cat.Package(ctx, "matchory/lib")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range p.Versions {
		if v.Version == "9.9.9" {
			t.Error("versions of a later source are merged in")
		}
	}
	if _, err := cat.Version(ctx, "matchory/lib", "9.9.9"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a version of the later source is described: %v", err)
	}
}

func TestCatalogUnknownIsNotFound(t *testing.T) {
	ctx := context.Background()
	dir, _, _ := libRepo(t)
	g, _ := newGit(t, fsState(t), nil, dir)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	s, _ := newSource(t)
	cat := NewCatalog([]Source{g, s})
	if _, err := cat.Package(ctx, "matchory/nope"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("unknown package: %v", err)
	}
	if _, err := cat.Package(ctx, "Not A Name"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("invalid name: %v", err)
	}
	if _, err := cat.Version(ctx, "matchory/lib", "v9.9.9"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("unknown version: %v", err)
	}
	if _, err := cat.Version(ctx, "matchory/nope", "v1.0.0"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("version of an unknown package: %v", err)
	}
}

// The catalog's dates come from the index, never from the metadata Composer
// is served: a new field there would change every client's lock file hash.
func TestServedMetadataHasNoNewFields(t *testing.T) {
	ctx := context.Background()
	dir, _, _ := libRepo(t)
	g, _ := newGit(t, fsState(t), nil, dir)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	for _, v := range mustVersions(t, g, "matchory/lib") {
		var keys []string
		for k := range v.Package {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		want := []string{"description", "dist", "homepage", "keywords", "license", "name", "require", "require-dev", "support", "version", "version_normalized"}
		if v.Dev { // the default branch's version says so, as before
			want = slices.Insert(want, 0, "default-branch")
		}
		if !slices.Equal(keys, want) {
			t.Errorf("%s: fields %v, want %v", v.Version, keys, want)
		}
		dist, _ := v.Package["dist"].(map[string]any)
		var dk []string
		for k := range dist {
			dk = append(dk, k)
		}
		slices.Sort(dk)
		if !slices.Equal(dk, []string{"reference", "shasum", "type"}) {
			t.Errorf("%s: dist fields %v", v.Version, dk)
		}
	}
}

func TestUse(t *testing.T) {
	for _, c := range []struct{ version, command, manifest string }{
		{"v2.4.1", "composer require matchory/lib:^2.4", `"matchory/lib": "^2.4"`},
		{"1.0.0", "composer require matchory/lib:^1.0", `"matchory/lib": "^1.0"`},
		{"0.3.2", "composer require matchory/lib:^0.3", `"matchory/lib": "^0.3"`},
		{"1.0.0-RC1", "composer require matchory/lib:1.0.0-RC1", `"matchory/lib": "1.0.0-RC1"`},
		{"dev-main", "composer require matchory/lib:dev-main", `"matchory/lib": "dev-main"`},
		{"not a version", "composer require matchory/lib", `"matchory/lib": "*"`},
	} {
		got := Use("matchory/lib", c.version)
		if len(got) != 2 || got[0].Label != "Command" || got[0].Text != c.command || got[1].File != "composer.json" || got[1].Text != c.manifest {
			t.Errorf("%s: %+v", c.version, got)
		}
	}
}

// unclaimedGit is a git source without claims over the given remotes.
func unclaimedGit(t *testing.T, d storage.Driver, remotes ...string) *GitSource {
	t.Helper()
	var ms []*gitmirror.Mirror
	for _, r := range remotes {
		m, err := gitmirror.New(gitmirror.Options{Remote: r, BaseDir: t.TempDir(), AllowFileRemotesForTesting: true})
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, m)
	}
	g, err := NewGitSource("unclaimed", nil, nil, ms, pins.New(d), records.New(d), d, time.Minute, slog.New(slog.DiscardHandler), 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// The catalog lists what a client would get. A name another source claims
// is never asked of the unclaimed source, so the unclaimed source's package
// of that name isn't served and must not be listed.
func TestCatalogFollowsClaims(t *testing.T) {
	ctx := context.Background()
	dir, _, _ := libRepo(t) // declares matchory/lib
	d := fsState(t)
	g := unclaimedGit(t, d, dir)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	hosted := NewStorageSource("hosted", []string{"matchory/*"}, d, records.New(d), newSourceOn(d).limits, nil)
	cat := NewCatalog([]Source{g, hosted})
	pkgs, err := cat.Packages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 0 {
		t.Errorf("listed %+v, but clients are served matchory/* by the claiming source only", pkgs)
	}
	if _, err := cat.Package(ctx, "matchory/lib"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("Package: %v, want not found", err)
	}
	// Once the claiming source has the name, it describes it.
	if _, err := hosted.Upload(ctx, caller, "matchory/lib", "3.0.0", pkgZip(t, `{"name":"matchory/lib"}`)); err != nil {
		t.Fatal(err)
	}
	pkgs, err = cat.Packages(ctx)
	if err != nil || len(pkgs) != 1 || pkgs[0].Source != "hosted" || pkgs[0].Latest != "3.0.0" {
		t.Errorf("after the upload: %+v, %v", pkgs, err)
	}
	// Without the claiming source, the unclaimed one serves the name.
	if alone, err := NewCatalog([]Source{g}).Packages(ctx); err != nil || len(alone) != 1 || alone[0].Source != "unclaimed" {
		t.Errorf("alone: %+v, %v", alone, err)
	}
}

// Until a git source has finished its first pass it can't say what it
// serves; the endpoint answers 503 then, and so must the catalog.
func TestCatalogNotReadyBeforeFirstPass(t *testing.T) {
	ctx := context.Background()
	dir, _, _ := libRepo(t)
	g, _ := newGit(t, fsState(t), nil, dir)
	cat := NewCatalog([]Source{g})
	if _, err := cat.Packages(ctx); !errors.Is(err, web.ErrNotReady) {
		t.Errorf("Packages before the first pass: %v", err)
	}
	if _, err := cat.Package(ctx, "matchory/lib"); !errors.Is(err, web.ErrNotReady) {
		t.Errorf("Package before the first pass: %v", err)
	}
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	if pkgs, err := cat.Packages(ctx); err != nil || len(pkgs) != 1 {
		t.Errorf("after the first pass: %+v, %v", pkgs, err)
	}
}

// writes counts every write to the store.
type writes struct {
	storage.Driver
	n atomic.Int64
}

func (w *writes) Put(ctx context.Context, key string, r io.Reader) (storage.Info, error) {
	w.n.Add(1)
	return w.Driver.Put(ctx, key, r)
}

func (w *writes) PutIfAbsent(ctx context.Context, key string, r io.Reader) (storage.Info, error) {
	w.n.Add(1)
	return w.Driver.PutIfAbsent(ctx, key, r)
}

func (w *writes) PutIfMatch(ctx context.Context, key string, r io.Reader, etag string) (storage.Info, error) {
	w.n.Add(1)
	return w.Driver.PutIfMatch(ctx, key, r, etag)
}

// A page view is no reason to rebuild an index: a package whose index is
// broken is left out, nothing is written, and the others are still listed.
func TestCatalogStorageNeverRepairs(t *testing.T) {
	ctx := context.Background()
	fs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := &writes{Driver: fs}
	s := newSourceOn(d)
	for _, name := range []string{"matchory-internal/good", "matchory-internal/broken"} {
		if _, err := s.Upload(ctx, caller, name, "1.0.0", pkgZip(t, `{"name":"`+name+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fs.Put(ctx, indexKey("matchory-internal/broken"), strings.NewReader("not json")); err != nil {
		t.Fatal(err)
	}
	before := d.n.Load()
	cat := NewCatalog([]Source{s})
	pkgs, err := cat.Packages(ctx)
	if err != nil {
		t.Fatalf("one broken index fails the whole list: %v", err)
	}
	if len(pkgs) != 1 || pkgs[0].Name != "matchory-internal/good" {
		t.Errorf("packages = %+v", pkgs)
	}
	if _, err := cat.Package(ctx, "matchory-internal/broken"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a package with a broken index: %v", err)
	}
	if got := d.n.Load(); got != before {
		t.Errorf("the catalog wrote to the store %d times", got-before)
	}
}

// failing fails every read once armed.
type failing struct {
	storage.Driver
	armed atomic.Bool
	gets  atomic.Int64
}

func (f *failing) Get(ctx context.Context, key string) (io.ReadCloser, storage.Info, error) {
	if f.armed.Load() && strings.Contains(key, "/zzz/") {
		return nil, storage.Info{}, errors.New("store timed out")
	}
	f.gets.Add(1)
	return f.Driver.Get(ctx, key)
}

// A refresh that fails part-way keeps what it read, so the next one
// finishes instead of starting over.
func TestCatalogStorageKeepsProgress(t *testing.T) {
	ctx := context.Background()
	fs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := &failing{Driver: fs}
	s := newSourceOn(d)
	for _, name := range []string{"matchory-internal/aaa", "matchory-internal/zzz"} {
		if _, err := s.Upload(ctx, caller, name, "1.0.0", pkgZip(t, `{"name":"`+name+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	cat := NewCatalog([]Source{s})
	d.armed.Store(true)
	if _, err := cat.Packages(ctx); err == nil {
		t.Fatal("a failing store gave no error")
	}
	d.armed.Store(false)
	d.gets.Store(0)
	pkgs, err := cat.Packages(ctx)
	if err != nil || len(pkgs) != 2 {
		t.Fatalf("second refresh: %+v, %v", pkgs, err)
	}
	// Only the package that failed is read now: its index and its newest
	// version's record.
	if got := d.gets.Load(); got > 2 {
		t.Errorf("the second refresh read %d objects; the package read before was read again", got)
	}
}

func readmes(t *testing.T, cat web.Catalog) web.Readmes {
	t.Helper()
	rs, ok := cat.(web.Readmes)
	if !ok {
		t.Fatal("the catalog has no readmes")
	}
	return rs
}

func TestReadmeFromCommit(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	testutil.Git(t, dir, "init", "-q")
	// export-ignore keeps the readme out of the archive Composer gets; the
	// page still shows it.
	commitFile(t, dir, ".gitattributes", "README.md export-ignore\n", "attrs")
	commitFile(t, dir, "composer.json", `{"name":"matchory/lib"}`, "one")
	commitFile(t, dir, "README.md", "# First\n\n![a](img/a.png)", "readme")
	if err := os.MkdirAll(filepath.Join(dir, "img"), 0o755); err != nil {
		t.Fatal(err)
	}
	commitFile(t, dir, "img/a.png", "png-one", "img")
	testutil.Git(t, dir, "tag", "v1.0.0")
	commitFile(t, dir, "README.md", "# Second", "readme two")
	testutil.Git(t, dir, "tag", "v1.1.0")
	g, _ := newGit(t, fsState(t), nil, dir)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	rs := readmes(t, NewCatalog([]Source{g}))
	for version, want := range map[string]string{"v1.0.0": "# First\n\n![a](img/a.png)", "v1.1.0": "# Second"} {
		rd, err := rs.Readme(ctx, "matchory/lib", version)
		if err != nil || rd.Name != "README.md" || string(rd.Body) != want {
			t.Errorf("%s: %q %q, %v", version, rd.Name, rd.Body, err)
		}
	}
	rc, size, err := rs.ReadmeFile(ctx, "matchory/lib", "v1.0.0", "img/a.png")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	if string(body) != "png-one" || size != int64(len(body)) {
		t.Errorf("file %q, size %d", body, size)
	}
	for _, p := range []string{"../x.png", "composer.json/../../x", "missing.png"} {
		if _, _, err := rs.ReadmeFile(ctx, "matchory/lib", "v1.0.0", p); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%q: %v", p, err)
		}
	}
	if _, err := rs.Readme(ctx, "matchory/lib", "v9.9.9"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("unknown version: %v", err)
	}
}

func TestReadmeNoneAndMirrorLost(t *testing.T) {
	ctx := context.Background()
	dir := gitRepo(t, "matchory/bare")
	testutil.Git(t, dir, "tag", "v1.0.0")
	base := t.TempDir()
	g, _ := newGitIn(t, base, fsState(t), nil, dir)
	if err := g.Index(ctx); err != nil {
		t.Fatal(err)
	}
	rs := readmes(t, NewCatalog([]Source{g}))
	if _, err := rs.Readme(ctx, "matchory/bare", "v1.0.0"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a repository without a readme: %v", err)
	}
	// The version stays served when the mirror is gone. Its readme can't be
	// read then, which is not the same as having none: the mirror comes back.
	if err := os.RemoveAll(base); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Readme(ctx, "matchory/bare", "v1.0.0"); !errors.Is(err, readme.ErrUnavailable) || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a lost mirror: %v, want unavailable", err)
	}
}

func TestReadmeFromZip(t *testing.T) {
	ctx := context.Background()
	s, _ := newSource(t)
	for version, files := range map[string]map[string]string{
		"1.0.0": {"composer.json": `{"name":"matchory-internal/foo"}`, "ReadMe.md": "# Root", "docs/a.png": "png", "docs/README.md": "# inner"},
		"2.0.0": {"foo-2.0.0/composer.json": `{"name":"matchory-internal/foo"}`, "foo-2.0.0/README.rst": "Top\n===", "foo-2.0.0/b.svg": "<svg/>"},
		"3.0.0": {"composer.json": `{"name":"matchory-internal/foo"}`, "src/a.php": "<?php"},
		// A top-level directory whose name starts with a dot is still that directory.
		"4.0.0": {".foo/composer.json": `{"name":"matchory-internal/foo"}`, ".foo/README.md": "# Dotted"},
	} {
		if _, err := s.Upload(ctx, caller, "matchory-internal/foo", version, testutil.ZipOf(t, files)); err != nil {
			t.Fatalf("%s: %v", version, err)
		}
	}
	rs := readmes(t, NewCatalog([]Source{s}))
	if rd, err := rs.Readme(ctx, "matchory-internal/foo", "1.0.0"); err != nil || rd.Name != "ReadMe.md" || string(rd.Body) != "# Root" {
		t.Errorf("1.0.0: %+v, %v", rd, err)
	}
	if rd, err := rs.Readme(ctx, "matchory-internal/foo", "2.0.0"); err != nil || rd.Name != "README.rst" || string(rd.Body) != "Top\n===" {
		t.Errorf("2.0.0 (one top-level directory): %+v, %v", rd, err)
	}
	if rd, err := rs.Readme(ctx, "matchory-internal/foo", "4.0.0"); err != nil || string(rd.Body) != "# Dotted" {
		t.Errorf("4.0.0 (the package in a dot directory): %+v, %v", rd, err)
	}
	if _, err := rs.Readme(ctx, "matchory-internal/foo", "3.0.0"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("3.0.0 has no readme: %v", err)
	}
	for version, p := range map[string]string{"1.0.0": "docs/a.png", "2.0.0": "b.svg"} {
		rc, size, err := rs.ReadmeFile(ctx, "matchory-internal/foo", version, p)
		if err != nil || size <= 0 {
			t.Errorf("%s %s: size %d, %v", version, p, size, err)
			continue
		}
		rc.Close()
	}
	for _, p := range []string{"../../etc/passwd", "docs", "missing.png", "/docs/a.png"} {
		if _, _, err := rs.ReadmeFile(ctx, "matchory-internal/foo", "1.0.0", p); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%q: %v", p, err)
		}
	}
}
