package web

import "time"

// SetReadyTimeout lets external tests shorten the /readyz deadline.
func (w *Web) SetReadyTimeout(d time.Duration) { w.readyTimeout = d }

// AssetPath is the URL of an embedded asset.
func AssetPath(name string) string { return assetPath(name) }

// CSP is the Content-Security-Policy every HTML page carries.
const CSP = contentSecurityPolicy
