package web

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/identity"
)

// refreshTimeout bounds one pass over the catalogs and status sources.
const refreshTimeout = 10 * time.Second

// entry is a summary with the name form capability rules match.
type entry struct {
	Summary
	key string
}

// snapshot is what the pages other than /status read: every ecosystem's
// packages and the sources' health, as of the last refresh. It is never
// changed after it is stored.
type snapshot struct {
	packages map[string][]entry // by ecosystem, newest first
	health   []Health
}

// key is the form of name that capability rules match.
func (s Section) key(name string) string {
	if s.Key != nil {
		return s.Key(name)
	}
	return strings.ToLower(name)
}

// Run refreshes the snapshot at once and then every refresh interval, until
// ctx ends.
func (w *Web) Run(ctx context.Context) {
	t := time.NewTicker(w.refresh)
	defer t.Stop()
	for {
		w.Refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Refresh takes a new snapshot. An ecosystem whose catalog fails keeps the
// packages of the previous one.
func (w *Web) Refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	prev := w.snap.Load()
	next := &snapshot{packages: map[string][]entry{}}
	for _, s := range w.mounted() {
		if s.Catalog == nil {
			continue
		}
		pkgs, err := s.Catalog.Packages(ctx)
		if err != nil {
			slog.Warn("web: catalog refresh failed", "ecosystem", s.Ecosystem, "error", err)
			if prev != nil {
				next.packages[s.Ecosystem] = prev.packages[s.Ecosystem]
			}
			continue
		}
		entries := make([]entry, len(pkgs))
		for i, p := range pkgs {
			entries[i] = entry{Summary: p, key: s.key(p.Name)}
		}
		// Newest first; a package without a date sorts last.
		slices.SortFunc(entries, func(a, b entry) int {
			return cmp.Or(b.Updated.Compare(a.Updated), strings.Compare(a.Name, b.Name))
		})
		next.packages[s.Ecosystem] = entries
	}
	for _, src := range w.sources {
		next.health = append(next.health, src.Health(ctx)...)
	}
	w.snap.Store(next)
}

// loaded reports whether a first snapshot exists.
func (w *Web) loaded() bool { return w.snap.Load() != nil }

// section returns the mounted section of an ecosystem.
func (w *Web) section(eco string) (Section, bool) {
	for _, s := range w.mounted() {
		if s.Ecosystem == eco {
			return s, true
		}
	}
	return Section{}, false
}

// readable returns the packages of eco the caller may read, newest first.
func (w *Web) readable(c identity.Caller, eco string) []Summary {
	snap := w.snap.Load()
	s, ok := w.section(eco)
	if snap == nil || !ok {
		return nil
	}
	var out []Summary
	for _, e := range snap.packages[eco] {
		if authz.Allowed(c.Rules, eco, e.key, authz.Read, s.Match) {
			out = append(out, e.Summary)
		}
	}
	return out
}

// failing reports whether a health row the caller may see is not ok, as of
// the last refresh.
func (w *Web) failing(c identity.Caller) bool {
	snap := w.snap.Load()
	if snap == nil {
		return false
	}
	for _, h := range snap.health {
		if h.OK {
			continue
		}
		if !h.Scoped {
			return true
		}
		if s, ok := w.section(h.Ecosystem); ok && s.readable(c, h.Packages) {
			return true
		}
	}
	return false
}
