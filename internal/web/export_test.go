package web

import (
	"time"

	"github.com/radiergummi/tspackages/internal/identity"
)

// SetReadyTimeout lets external tests shorten the /readyz deadline.
func (w *Web) SetReadyTimeout(d time.Duration) { w.readyTimeout = d }

// AssetPath is the URL of an embedded asset.
func AssetPath(name string) string { return assetPath(name) }

// CSP is the Content-Security-Policy every HTML page carries.
const CSP = contentSecurityPolicy

// Readable, Failing and Loaded expose the snapshot to external tests.
func (w *Web) Readable(c identity.Caller, eco string) []Summary { return w.readable(c, eco) }
func (w *Web) Failing(c identity.Caller) bool                   { return w.failing(c) }
func (w *Web) Loaded() bool                                     { return w.loaded() }

// SetRenderBudget lets external tests shorten how long a page waits for a
// readme to render.
func (w *Web) SetRenderBudget(d time.Duration) { w.renderBudget = d }
