package web_test

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/radiergummi/tspackages/internal/ecosystem"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/web"
)

// named is a mounted ecosystem that serves nothing.
type named string

func (n named) Name() string       { return string(n) }
func (named) Mount(*http.ServeMux) {}

// fakeCatalog serves fixed packages and counts its calls.
type fakeCatalog struct {
	pkgs  []web.Package          // in the order Packages returns their summaries
	vers  map[string]web.Version // by name + "@" + version
	err   error                  // returned by every method when set
	calls struct{ list, pkg, ver atomic.Int64 }
}

func (f *fakeCatalog) Packages(context.Context) ([]web.Summary, error) {
	f.calls.list.Add(1)
	if f.err != nil {
		return nil, f.err
	}
	out := make([]web.Summary, len(f.pkgs))
	for i, p := range f.pkgs {
		out[i] = p.Summary
	}
	return out, nil
}

func (f *fakeCatalog) Package(_ context.Context, name string) (web.Package, error) {
	f.calls.pkg.Add(1)
	if f.err != nil {
		return web.Package{}, f.err
	}
	for _, p := range f.pkgs {
		if p.Name == name {
			return p, nil
		}
	}
	return web.Package{}, fmt.Errorf("%w: %s", resolve.ErrNotFound, name)
}

func (f *fakeCatalog) Version(_ context.Context, name, version string) (web.Version, error) {
	f.calls.ver.Add(1)
	if f.err != nil {
		return web.Version{}, f.err
	}
	if v, ok := f.vers[name+"@"+version]; ok {
		return v, nil
	}
	return web.Version{}, fmt.Errorf("%w: %s %s", resolve.ErrNotFound, name, version)
}

// catalogSection is a section named eco whose names match by goMatch.
func catalogSection(eco string, c web.Catalog) web.Section {
	return web.Section{Ecosystem: eco, Title: eco, Client: eco, Noun: "package", Match: goMatch, Catalog: c}
}

// catalogWeb mounts an ecosystem per section and takes the first snapshot.
func catalogWeb(t *testing.T, o web.Options, sections ...web.Section) *web.Web {
	t.Helper()
	for _, s := range sections {
		o.Ecosystems = append(o.Ecosystems, ecosystem.Ecosystem(named(s.Ecosystem)))
	}
	o.Sections = sections
	if o.Hostname == "" {
		o.Hostname = "h"
	}
	w := web.New(o)
	w.Refresh(t.Context())
	return w
}

func ecosystems(names ...string) []ecosystem.Ecosystem {
	out := make([]ecosystem.Ecosystem, len(names))
	for i, n := range names {
		out[i] = named(n)
	}
	return out
}
