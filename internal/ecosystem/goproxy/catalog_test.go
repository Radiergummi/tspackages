package goproxy

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/readme"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/web"
)

const richMod = "module " + modP + "\n\ngo 1.24\n\nrequire (\n\tgit.test/acme/dep v1.2.0\n\tgolang.org/x/mod v0.20.0 // indirect\n)\n"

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

func TestCatalogModule(t *testing.T) {
	ctx := context.Background()
	e := newGitEnv(t)
	first := e.commit(map[string]string{"go.mod": richMod, "a.go": "package m\n"})
	e.tag("v1.0.0")
	second := e.commit(map[string]string{"b.go": "package m\n"})
	e.tag("v1.1.0", "v1.2.0-rc.1")
	g := e.source(rootMod())
	pass(t, g)
	cat := NewCatalog([]*GitSource{g})

	s := catalogSummary(t, cat, modP)
	at, err := time.Parse(time.RFC3339, e.git("show", "-s", "--format=%cI", second))
	if err != nil {
		t.Fatal(err)
	}
	if s.Latest != "v1.1.0" || s.Description != "" || s.Source != "acme" || s.SourceType != "git" || s.Remote != e.remote || !s.Updated.Equal(at) {
		t.Errorf("summary = %+v, want updated %v", s, at)
	}
	if !slices.Equal(s.Requires, []string{"git.test/acme/dep"}) {
		t.Errorf("requires %v, want the direct requirement only", s.Requires)
	}
	p, err := cat.Package(ctx, modP)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range p.Versions {
		got = append(got, v.Version)
		if v.Pre != (v.Version == "v1.2.0-rc.1") {
			t.Errorf("%s: pre = %v", v.Version, v.Pre)
		}
	}
	if !slices.Equal(got, []string{"v1.2.0-rc.1", "v1.1.0", "v1.0.0"}) {
		t.Errorf("versions %v, want newest first", got)
	}
	v, err := cat.Version(ctx, modP, "v1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Runtime != "Go 1.24" || v.Origin.Remote != e.remote || v.Origin.Tag != "v1.0.0" || v.Origin.Commit != first || v.Origin.Dir != "" {
		t.Errorf("version = %+v", v)
	}
	if !slices.Equal(v.Requires, []web.Dependency{{Name: "git.test/acme/dep", Constraint: "v1.2.0"}}) {
		t.Errorf("requires %+v", v.Requires)
	}
	if len(v.Files) != 2 || v.Files[0].Name != "v1.0.0.zip" || v.Files[1].Name != "v1.0.0.mod" {
		t.Fatalf("files = %+v", v.Files)
	}
	zip := fetch(t, g.Zip, modP, "v1.0.0")
	zd := v.Files[0].Digests
	if v.Files[0].Size != int64(len(zip)) || len(zd) != 2 || zd[0].Label != "sha256" || len(zd[0].Value) != 64 || zd[1].Label != "h1" || zd[1].Value != zipHashOf(t, zip) {
		t.Errorf("zip file = %+v", v.Files[0])
	}
	if md := v.Files[1].Digests; v.Files[1].Size != int64(len(richMod)) || len(md) != 1 || md[0].Label != "h1" || !strings.HasPrefix(md[0].Value, "h1:") {
		t.Errorf("mod file = %+v", v.Files[1])
	}
}

func TestCatalogMajorVersionsAreSeparate(t *testing.T) {
	e := newGitEnv(t)
	e.commit(map[string]string{"go.mod": gomodOf(modP), "a.go": "package m\n"})
	e.tag("v1.0.0")
	e.commit(map[string]string{"go.mod": gomodOf(modP + "/v2")})
	e.tag("v2.0.0")
	g := e.source(rootMod())
	pass(t, g)
	cat := NewCatalog([]*GitSource{g})
	if s := catalogSummary(t, cat, modP); s.Latest != "v1.0.0" {
		t.Errorf("v1 summary = %+v", s)
	}
	if s := catalogSummary(t, cat, modP+"/v2"); s.Latest != "v2.0.0" {
		t.Errorf("v2 summary = %+v", s)
	}
	if p, err := cat.Package(context.Background(), modP+"/v2"); err != nil || len(p.Versions) != 1 {
		t.Errorf("v2 package = %+v, %v", p, err)
	}
}

func TestCatalogConfiguredButUnbuilt(t *testing.T) {
	e := newGitEnv(t)
	e.commit(map[string]string{"go.mod": gomodOf(modP), "a.go": "package m\n"})
	g := e.source(rootMod())
	pass(t, g)
	cat := NewCatalog([]*GitSource{g})
	if s := catalogSummary(t, cat, modP); s.Latest != "" || s.Remote != e.remote || !s.Updated.IsZero() {
		t.Errorf("summary = %+v", s)
	}
	p, err := cat.Package(context.Background(), modP)
	if err != nil || len(p.Versions) != 0 {
		t.Errorf("package = %+v, %v", p, err)
	}
}

func TestCatalogUnknownAndPseudo(t *testing.T) {
	ctx := context.Background()
	e := newGitEnv(t)
	commit := e.commit(map[string]string{"go.mod": gomodOf(modP), "a.go": "package m\n"})
	e.tag("v1.0.0")
	g := e.source(rootMod())
	pass(t, g)
	// Ask for a pseudo-version, as the go command does for a commit.
	info, err := g.Info(ctx, modP, commit[:12])
	if err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog([]*GitSource{g})
	p, err := cat.Package(ctx, modP)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range p.Versions {
		if isPseudo(v.Version) {
			t.Errorf("pseudo-version %s is listed", v.Version)
		}
	}
	_ = info
	for _, c := range []struct{ name, version string }{{"git.test/other/m", ""}, {modP + "/v9", ""}, {modP, "v9.9.9"}, {modP, "not-a-version"}, {"", "v1.0.0"}} {
		var err error
		if c.version == "" {
			_, err = cat.Package(ctx, c.name)
		} else {
			_, err = cat.Version(ctx, c.name, c.version)
		}
		if !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%q %q: %v, want not found", c.name, c.version, err)
		}
	}
}

func TestCatalogMovedTagNote(t *testing.T) {
	e := newGitEnv(t)
	e.commit(map[string]string{"go.mod": gomodOf(modP), "a.go": "package m\n"})
	e.tag("v1.0.0", "v1.1.0")
	g := e.source(rootMod())
	pass(t, g)
	e.commit(map[string]string{"b.go": "package m\n"})
	e.tag("v1.0.0")
	pass(t, g)
	p, err := NewCatalog([]*GitSource{g}).Package(context.Background(), modP)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range p.Versions {
		if moved := slices.Contains(v.Notes, "tag moved"); moved != (v.Version == "v1.0.0") {
			t.Errorf("%s: notes %v", v.Version, v.Notes)
		}
	}
}

// Describing a version must not build anything: a page view is no request
// from the go command.
func TestCatalogDoesNotBuild(t *testing.T) {
	e := newGitEnv(t)
	e.commit(map[string]string{"go.mod": gomodOf(modP), "a.go": "package m\n"})
	e.tag("v1.0.0")
	g := e.sourceIn("", rootMod()) // the queue is not started: nothing gets built
	if err := g.Index(t.Context()); err != nil {
		t.Fatal(err)
	}
	queued := func() int { g.q.mu.Lock(); defer g.q.mu.Unlock(); return len(g.q.jobs) }
	before := queued()
	cat := NewCatalog([]*GitSource{g})
	if _, err := cat.Packages(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Version(t.Context(), modP, "v1.0.0"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a version that isn't built yet: %v", err)
	}
	if after := queued(); after != before {
		t.Errorf("the catalog queued %d builds", after-before)
	}
}

func TestUse(t *testing.T) {
	if got := Use(modP, "v1.0.0"); len(got) != 1 || got[0].Text != "go get "+modP+"@v1.0.0" {
		t.Errorf("%+v", got)
	}
}

// A module with nothing stored can't be described before its remote has
// synced; the endpoint answers 503 for it then, and so must the catalog.
func TestCatalogNotReadyBeforeFirstPass(t *testing.T) {
	e := newGitEnv(t)
	e.commit(map[string]string{"go.mod": gomodOf(modP), "a.go": "package m\n"})
	e.tag("v1.0.0")
	g := e.source(rootMod())
	cat := NewCatalog([]*GitSource{g})
	// Stored versions are loaded when the source is built, so only a module
	// with nothing stored is unknown until its remote has synced.
	if pkgs, err := cat.Packages(t.Context()); err != nil || len(pkgs) != 0 {
		t.Errorf("Packages before the first pass: %+v, %v; the module can't be described yet", pkgs, err)
	}
	if _, err := cat.Package(t.Context(), modP); !errors.Is(err, web.ErrNotReady) {
		t.Errorf("Package before the first pass: %v", err)
	}
	pass(t, g)
	if pkgs, err := cat.Packages(t.Context()); err != nil || len(pkgs) != 1 {
		t.Errorf("after the first pass: %+v, %v", pkgs, err)
	}
}

func goReadmes(t *testing.T, cat web.Catalog) web.Readmes {
	t.Helper()
	rs, ok := cat.(web.Readmes)
	if !ok {
		t.Fatal("the catalog has no readmes")
	}
	return rs
}

func TestReadmeAtThePinnedCommit(t *testing.T) {
	ctx := context.Background()
	e := newGitEnv(t)
	tools := modP + "/tools"
	e.commit(map[string]string{
		"go.mod": gomodOf(modP), "a.go": "package m\n", "README.md": "# Root one", "docs/a.png": "png-one",
		"tools/go.mod": gomodOf(tools), "tools/t.go": "package tools\n", "tools/README.md": "# Tools", "tools/shot.png": "png-tools",
	})
	e.tag("v1.0.0", "tools/v0.1.0")
	e.commit(map[string]string{"README.md": "# Root two", "b.go": "package m\n"})
	e.tag("v1.1.0")
	e.commit(map[string]string{"README.md": "# Unreleased"})
	g := e.source([]Module{{Path: modP}, {Path: tools, Dir: "tools"}})
	pass(t, g)
	rs := goReadmes(t, NewCatalog([]*GitSource{g}))

	for _, c := range []struct{ name, version, file, body string }{
		{modP, "v1.0.0", "README.md", "# Root one"},
		{modP, "v1.1.0", "README.md", "# Root two"},
		{tools, "v0.1.0", "README.md", "# Tools"},
	} {
		r, err := rs.Readme(ctx, c.name, c.version)
		if err != nil || r.Name != c.file || string(r.Body) != c.body {
			t.Errorf("%s@%s: %q %q, %v", c.name, c.version, r.Name, r.Body, err)
		}
	}
	for _, c := range []struct{ name, version, path, body string }{
		{modP, "v1.0.0", "docs/a.png", "png-one"},
		{tools, "v0.1.0", "shot.png", "png-tools"},
	} {
		rc, size, err := rs.ReadmeFile(ctx, c.name, c.version, c.path)
		if err != nil {
			t.Fatalf("%s %s: %v", c.name, c.path, err)
		}
		body, _ := io.ReadAll(rc)
		rc.Close()
		if string(body) != c.body || size != int64(len(body)) {
			t.Errorf("%s %s: %q, size %d", c.name, c.path, body, size)
		}
	}
	// A module in a directory sees only that directory.
	for _, p := range []string{"../README.md", "../docs/a.png", "missing.png", "go.mod/../../a.go"} {
		if _, _, err := rs.ReadmeFile(ctx, tools, "v0.1.0", p); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%q: %v, want not found", p, err)
		}
	}
	for _, c := range []struct{ name, version string }{{modP, "v9.9.9"}, {"git.test/other/m", "v1.0.0"}} {
		if _, err := rs.Readme(ctx, c.name, c.version); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%s@%s: %v, want not found", c.name, c.version, err)
		}
		if _, _, err := rs.ReadmeFile(ctx, c.name, c.version, "docs/a.png"); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%s@%s file: %v, want not found", c.name, c.version, err)
		}
	}
}

func TestReadmeNoneAndMirrorLost(t *testing.T) {
	ctx := context.Background()
	e := newGitEnv(t)
	e.commit(map[string]string{"go.mod": gomodOf(modP), "a.go": "package m\n"})
	e.tag("v1.0.0")
	g := e.source(rootMod())
	pass(t, g)
	rs := goReadmes(t, NewCatalog([]*GitSource{g}))
	if _, err := rs.Readme(ctx, modP, "v1.0.0"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a module without a readme: %v", err)
	}
	// The version stays served when the mirror is gone. Its readme can't be
	// read then, which is not the same as having none: the mirror comes back.
	if err := os.RemoveAll(g.mirrors[e.remote].Dir()); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Readme(ctx, modP, "v1.0.0"); !errors.Is(err, readme.ErrUnavailable) || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a lost mirror: %v, want unavailable", err)
	}
}
