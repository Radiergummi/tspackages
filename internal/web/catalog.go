package web

import (
	"context"
	"io"
	"time"

	"github.com/radiergummi/tspackages/internal/records"
)

// Summary is a package as lists show it.
type Summary struct {
	Name        string // as clients write it
	Description string
	Latest      string    // latest stable version; "" = none
	Updated     time.Time // date of the newest version; zero = unknown
	Source      string    // name of the serving source
	SourceType  string    // "git" or "storage"
	Remote      string    // git-built: the remote it is built from; "" otherwise
	Keywords    []string
	Requires    []string // names of the latest version's dependencies
	Withheld    string   // why it is listed but not served ("declared by several remotes"); "" = served
}

// VersionRef is a version in a package's list.
type VersionRef struct {
	Version string
	Time    time.Time
	Pre     bool     // pre-release or dev
	Notes   []string // states that aren't the normal one: "tag moved"
}

// Package is a package with its versions.
type Package struct {
	Summary
	Versions []VersionRef      // newest first, in the ecosystem's own order
	Tags     map[string]string // npm dist-tags; nil elsewhere
}

// Dependency is one requirement of a version. Kind is "", "dev", "peer" or
// "optional".
type Dependency struct{ Name, Constraint, Kind string }

// Digest is a file's digest under the name its clients use: "sha256",
// "shasum", "integrity", "h1".
type Digest struct{ Label, Value string }

// File is one file of a version.
type File struct {
	Name    string
	Size    int64
	Digests []Digest // sha256 first
}

// Origin says where a version's bytes came from. Git-built versions set
// Remote, Tag and Commit; uploads set Uploader.
type Origin struct {
	Remote, Tag, Commit string
	Dir                 string // the package's directory in the repository; "" = root
	Uploader            *records.Uploader
	Attestation         string
}

// Version is one version of a package.
type Version struct {
	Name, Version        string
	Time                 time.Time
	Description, License string
	Runtime              string // "PHP >=8.3"; "" = not declared
	Homepage, Repository string // from the manifest: shown as links, never fetched
	Requires             []Dependency
	Files                []File
	Origin               Origin
	Suites               []string // apt: the "suite/component"s it is published in; nil elsewhere
}

// Catalog describes the packages an ecosystem's git and storage sources
// serve. Package and Version wrap resolve.ErrNotFound for an unknown name
// or version. Packages is called on every refresh of the snapshot, so an
// implementation re-reads only the packages whose index changed.
type Catalog interface {
	Packages(ctx context.Context) ([]Summary, error)
	Package(ctx context.Context, name string) (Package, error)
	Version(ctx context.Context, name, version string) (Version, error)
}

// Readme is a version's readme as found. Name is the file's base name: its
// extension decides whether the body is rendered as Markdown.
type Readme struct {
	Name string
	Body []byte
	// Detached says the body is not a file in the version's directory of
	// its repository (a description kept in metadata, for one): its relative
	// links have no file to point at.
	Detached bool
}

// Readmes is implemented by a Catalog that can read a version's readme and
// the files beside it. Both wrap resolve.ErrNotFound when there is none.
// path is relative to the readme's directory, slash-separated, cleaned and
// never starts with "..": an implementation must still confine it to the
// package's own directory.
type Readmes interface {
	Readme(ctx context.Context, name, version string) (Readme, error)
	ReadmeFile(ctx context.Context, name, version, path string) (io.ReadCloser, int64, error)
}
