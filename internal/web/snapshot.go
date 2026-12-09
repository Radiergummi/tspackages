package web

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/identity"
)

// healthTimeout bounds the status sources' part of a refresh.
const healthTimeout = 10 * time.Second

// ErrNotReady is what a Catalog wraps while it can't yet say what it serves:
// a git source that hasn't finished its first pass. Pages answer 503 for
// it, and lists say they are still loading.
var ErrNotReady = errors.New("catalog not ready")

// States of an ecosystem's list in a snapshot that isn't current.
const (
	staleLoading = "loading" // the catalog isn't ready yet
	staleFailed  = "failed"  // the last refresh failed; the list is the last one that worked
)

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
	stale    map[string]string  // by ecosystem: staleLoading or staleFailed; absent when current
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

// Refresh takes a new snapshot. Every catalog is asked at the same time
// with its own deadline, and the status sources with theirs, so one slow
// store delays nothing else. An ecosystem whose catalog fails or isn't ready
// keeps the packages of the previous snapshot and is marked as such.
func (w *Web) Refresh(ctx context.Context) {
	prev := w.snap.Load()
	sections := w.mounted()
	type result struct {
		entries []entry
		err     error
	}
	results := make([]result, len(sections))
	var wg sync.WaitGroup
	for i, s := range sections {
		if s.Catalog == nil {
			continue
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, w.catalogTimeout)
			defer cancel()
			pkgs, err := s.Catalog.Packages(ctx)
			if err != nil {
				results[i].err = err
				return
			}
			entries := make([]entry, len(pkgs))
			for j, p := range pkgs {
				// A package without a description gets its repository's.
				if p.Description == "" {
					if r, ok := w.repoOf(p.Remote); ok {
						p.Description = r.Description
					}
				}
				entries[j] = entry{Summary: p, key: s.key(p.Name)}
			}
			// Newest first; a package without a date sorts last.
			slices.SortFunc(entries, func(a, b entry) int {
				return cmp.Or(b.Updated.Compare(a.Updated), strings.Compare(a.Name, b.Name))
			})
			results[i].entries = entries
		})
	}
	var health []Health
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, healthTimeout)
		defer cancel()
		for _, src := range w.sources {
			health = append(health, src.Health(ctx)...)
		}
	})
	wg.Wait()
	next := &snapshot{packages: map[string][]entry{}, stale: map[string]string{}, health: health}
	for i, s := range sections {
		if s.Catalog == nil {
			continue
		}
		switch err := results[i].err; {
		case err == nil:
			next.packages[s.Ecosystem] = results[i].entries
			continue
		case errors.Is(err, ErrNotReady):
			next.stale[s.Ecosystem] = staleLoading
		default:
			slog.Warn("web: catalog refresh failed", "ecosystem", s.Ecosystem, "error", err)
			next.stale[s.Ecosystem] = staleFailed
		}
		if prev != nil {
			next.packages[s.Ecosystem] = prev.packages[s.Ecosystem]
		}
	}
	w.snap.Store(next)
}

// stale says why an ecosystem's list isn't current: staleLoading,
// staleFailed or "".
func (w *Web) stale(eco string) string {
	if snap := w.snap.Load(); snap != nil {
		return snap.stale[eco]
	}
	return ""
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
