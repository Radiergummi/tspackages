package maven

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/records"
	"github.com/radiergummi/tspackages/internal/resolve"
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

func richPOM(version string) string {
	return pom(`<groupId>com.matchory</groupId><artifactId>lib</artifactId><version>` + version + `</version>
<description>A library</description><url>https://example.com/lib</url>
<licenses><license><name>Apache-2.0</name></license><license><name>MIT</name></license></licenses>
<scm><url>https://github.com/matchory/lib</url></scm>
<dependencies>
<dependency><groupId>com.matchory</groupId><artifactId>core</artifactId><version>2.0</version></dependency>
<dependency><groupId>org.slf4j</groupId><artifactId>slf4j-api</artifactId><version>2.0.16</version><scope>runtime</scope></dependency>
<dependency><groupId>org.junit.jupiter</groupId><artifactId>junit-jupiter</artifactId><version>5.11.0</version><scope>test</scope></dependency>
<dependency><groupId>com.matchory</groupId><artifactId>extra</artifactId><version>1.0</version><optional>true</optional></dependency>
</dependencies>`)
}

func deployLib(t *testing.T, e *stEnv, version string) {
	t.Helper()
	dir := "com/matchory/lib/" + version + "/lib-" + version
	e.mustDeploy(t, dir+".pom", richPOM(version))
	e.mustDeploy(t, dir+".jar", "jar bytes of "+version)
}

func TestCatalogArtifact(t *testing.T) {
	ctx := context.Background()
	e := newStEnv(t, fsDriver(t))
	before := time.Now().Add(-time.Second)
	deployLib(t, e, "1.0")
	e.mustDeploy(t, "com/matchory/lib/1.0/lib-1.0-sources.jar", "sources")
	cat := NewCatalog([]Source{e.src})

	s := catalogSummary(t, cat, "com.matchory:lib")
	if s.Description != "A library" || s.Latest != "1.0" || s.Source != "hosted" || s.SourceType != "storage" || s.Updated.Before(before) {
		t.Errorf("summary = %+v", s)
	}
	if !slices.Equal(s.Requires, []string{"com.matchory:core", "org.slf4j:slf4j-api"}) {
		t.Errorf("requires %v, want what a consumer gets by default", s.Requires)
	}
	v, err := cat.Version(ctx, "com.matchory:lib", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Name != "com.matchory:lib" || v.Description != "A library" || v.License != "Apache-2.0, MIT" || v.Homepage != "https://example.com/lib" || v.Repository != "https://github.com/matchory/lib" {
		t.Errorf("version = %+v", v)
	}
	want := []web.Dependency{
		{Name: "com.matchory:core", Constraint: "2.0"}, {Name: "com.matchory:extra", Constraint: "1.0", Kind: "optional"},
		{Name: "org.junit.jupiter:junit-jupiter", Constraint: "5.11.0", Kind: "dev"}, {Name: "org.slf4j:slf4j-api", Constraint: "2.0.16"},
	}
	if !slices.Equal(v.Requires, want) {
		t.Errorf("requires = %+v", v.Requires)
	}
	var names []string
	for _, f := range v.Files {
		names = append(names, f.Name)
		if f.Size <= 0 || len(f.Digests) != 2 || f.Digests[0].Label != "sha256" || len(f.Digests[0].Value) != 64 || f.Digests[1].Label != "sha1" || len(f.Digests[1].Value) != 40 {
			t.Errorf("file = %+v", f)
		}
	}
	if !slices.Equal(names, []string{"lib-1.0-sources.jar", "lib-1.0.jar", "lib-1.0.pom"}) {
		t.Errorf("files %v", names)
	}
	if v.Origin.Uploader == nil || v.Origin.Uploader.Login != deployCaller.Login || v.Time.Before(before) {
		t.Errorf("origin = %+v, time %v", v.Origin, v.Time)
	}
}

func TestCatalogSnapshotsMarkedPre(t *testing.T) {
	ctx := context.Background()
	e := newStEnv(t, fsDriver(t))
	deployLib(t, e, "1.0")
	e.mustDeploy(t, "com/matchory/lib/1.1-SNAPSHOT/lib-1.1-20261201.101500-1.pom", richPOM("1.1-SNAPSHOT"))
	cat := NewCatalog([]Source{e.src})
	p, err := cat.Package(ctx, "com.matchory:lib")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Versions) != 2 || p.Versions[0].Version != "1.1-SNAPSHOT" || !p.Versions[0].Pre || p.Versions[1].Version != "1.0" || p.Versions[1].Pre {
		t.Errorf("versions = %+v", p.Versions)
	}
	if p.Latest != "1.0" {
		t.Errorf("latest %q, want the newest release", p.Latest)
	}
	v, err := cat.Version(ctx, "com.matchory:lib", "1.1-SNAPSHOT")
	if err != nil || len(v.Files) != 1 || v.Description != "A library" {
		t.Errorf("snapshot version = %+v, %v", v, err)
	}
}

func TestCatalogVersionOrder(t *testing.T) {
	e := newStEnv(t, fsDriver(t))
	for _, v := range []string{"1.9", "1.10", "1.2"} {
		deployLib(t, e, v)
	}
	p, err := NewCatalog([]Source{e.src}).Package(context.Background(), "com.matchory:lib")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range p.Versions {
		got = append(got, v.Version)
	}
	if !slices.Equal(got, []string{"1.10", "1.9", "1.2"}) || p.Latest != "1.10" {
		t.Errorf("versions %v, latest %q", got, p.Latest)
	}
}

func TestCatalogExactCaseAndUnknown(t *testing.T) {
	ctx := context.Background()
	e := newStEnv(t, fsDriver(t))
	dir := "com/matchory/Lib/1.0/Lib-1.0"
	e.mustDeploy(t, dir+".pom", pom(`<groupId>com.matchory</groupId><artifactId>Lib</artifactId><version>1.0</version>`))
	cat := NewCatalog([]Source{e.src})
	if s := catalogSummary(t, cat, "com.matchory:Lib"); s.Latest != "1.0" || s.Description != "" {
		t.Errorf("summary = %+v", s)
	}
	if _, err := cat.Package(ctx, "com.matchory:Lib"); err != nil {
		t.Errorf("exact case: %v", err)
	}
	for _, name := range []string{"com.matchory:lib", "com.matchory:nope", "com.matchory", "", "a:b:c", "../x:y"} {
		if _, err := cat.Package(ctx, name); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("Package(%q): %v", name, err)
		}
	}
	if _, err := cat.Version(ctx, "com.matchory:Lib", "9.9"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("unknown version: %v", err)
	}
}

func TestUse(t *testing.T) {
	got := Use("com.matchory:lib", "1.0")
	if len(got) != 2 || got[0].Label != "Maven" || got[0].File != "pom.xml" || got[1].Label != "Gradle" || got[1].Text != `implementation("com.matchory:lib:1.0")` {
		t.Fatalf("%+v", got)
	}
	want := "<dependency>\n  <groupId>com.matchory</groupId>\n  <artifactId>lib</artifactId>\n  <version>1.0</version>\n</dependency>"
	if got[0].Text != want {
		t.Errorf("maven block:\n%s", got[0].Text)
	}
}

// An artifact stored under claims the source no longer has isn't asked of
// it by the endpoint, so the catalog must not list it.
func TestCatalogFollowsClaims(t *testing.T) {
	ctx := context.Background()
	e := newStEnv(t, fsDriver(t))
	deployLib(t, e, "1.0")
	narrowed := NewStorageSource("hosted", []string{"org.other:*"}, e.d, records.New(e.recD), 16<<20, slog.New(slog.DiscardHandler))
	cat := NewCatalog([]Source{narrowed})
	if pkgs, err := cat.Packages(ctx); err != nil || len(pkgs) != 0 {
		t.Errorf("listed %+v (%v) although the source no longer claims the name", pkgs, err)
	}
	if _, err := cat.Package(ctx, "com.matchory:lib"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("Package: %v, want not found", err)
	}
	if pkgs, err := NewCatalog([]Source{e.src}).Packages(ctx); err != nil || len(pkgs) != 1 {
		t.Errorf("with the claim: %+v, %v", pkgs, err)
	}
}
