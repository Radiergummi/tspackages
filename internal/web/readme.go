package web

import (
	"context"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/radiergummi/tspackages/internal/readme"
)

// maxImageBytes is the largest readme image the registry serves.
const maxImageBytes = 5 << 20

// imageTypes are the files a readme may show, by lowercased extension. The
// type is taken from the name, never from the bytes.
var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".avif": "image/avif", ".svg": "image/svg+xml",
}

// imagePath reports whether p names a file a readme may show: a clean
// relative path with an image extension and a base name.
func imagePath(p string) bool {
	_, ok := imageTypes[strings.ToLower(path.Ext(p))]
	return ok && p != "" && !strings.ContainsRune(p, 0) && path.Clean("/"+p) == "/"+p && path.Base(p) != path.Ext(p)
}

// renderedReadme is a version's readme as HTML; "" when it has none. It is
// rendered once and kept, a missing one included: a version's files never
// change.
// top is the heading level the readme's own h1 gets on the page it is for.
func (w *Web) renderedReadme(ctx context.Context, s Section, name, version string, top int) template.HTML {
	rs, ok := s.Catalog.(Readmes)
	if !ok || version == "" {
		return ""
	}
	key := s.Ecosystem + "\x00" + name + "\x00" + version + "\x00" + strconv.Itoa(top)
	if h, ok := w.readmes.Get(key); ok {
		return h
	}
	rd, err := rs.Readme(ctx, name, version)
	if err != nil {
		// Only a definite miss is remembered; a failing store is asked
		// again.
		if isNotFound(err) {
			w.readmes.Put(key, "")
		}
		return ""
	}
	h := readme.Render(rd.Name, rd.Body, readme.Options{
		TopHeading: top,
		Image: func(p string) string {
			if !imagePath(p) {
				return ""
			}
			return packageURL(s.Ecosystem, name, version) + "&file=" + url.QueryEscape(p)
		},
	})
	w.readmes.Put(key, h)
	return h
}

// readmeImage serves an image a version's readme refers to. The caller's
// right to read the package was checked before. The response is sandboxed:
// an SVG opened on its own can't run script in the registry's origin.
func (w *Web) readmeImage(ctx context.Context, rw http.ResponseWriter, r *http.Request, s Section, name, version, file string) {
	rs, ok := s.Catalog.(Readmes)
	if !ok || version == "" || !imagePath(file) {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	rc, size, err := rs.ReadmeFile(ctx, name, version, file)
	if err != nil {
		w.catalogFailed(rw, r, s.Ecosystem, err)
		return
	}
	defer rc.Close()
	if size > maxImageBytes {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(io.LimitReader(rc, maxImageBytes+1))
	if err != nil || len(body) > maxImageBytes {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	h := rw.Header()
	h.Set("Content-Type", imageTypes[strings.ToLower(path.Ext(file))])
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=3600")
	_, _ = rw.Write(body)
}
