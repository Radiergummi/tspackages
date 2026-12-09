package web

import (
	"context"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/radiergummi/tspackages/internal/flight"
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

const (
	// renderSlots is how many readmes render at a time: parsing Markdown
	// can take long, and only this much of the machine is given to it.
	renderSlots = 2
	// defaultRenderBudget is how long a page waits for its readme.
	defaultRenderBudget = 2 * time.Second
	// fileSlots is how many readme images are read at a time: reading one
	// can mean reading a whole archive.
	fileSlots = 2

	stillRendering = `<p class="muted">This text is still being rendered. Reload the page in a moment.</p>`
	cantRender     = `<p class="muted">This text can't be shown.</p>`
)

// contentID tells a version's content from what the same version held
// before: the commit it is built from, or its files' digests. A branch
// version moves, and a version can get another file.
func contentID(v Version) string {
	if v.Origin.Commit != "" {
		return v.Origin.Commit
	}
	var b strings.Builder
	for _, f := range v.Files {
		for _, d := range f.Digests {
			b.WriteString(d.Value + ",")
		}
	}
	return b.String()
}

// noFiles is the set of images of a version without a readme.
var noFiles = map[string]bool{}

func filesKey(s Section, name, version string) string {
	return s.Ecosystem + "\x00" + name + "\x00" + version
}

// renderedReadme is a version's readme as HTML; "" when it has none. id is
// the version's contentID. It is rendered once for that content and kept, a
// missing one included; one that couldn't be read is not.
// top is the heading level the readme's own h1 gets on the page it is for.
// linkTo resolves the readme's relative links (see blobLink) and linkKey names
// where to, for the cache; without them the links are text.
func (w *Web) renderedReadme(ctx context.Context, s Section, name, version, id string, top int, linkTo func(string) string, linkKey string) template.HTML {
	rs, ok := s.Catalog.(Readmes)
	if !ok || version == "" {
		return ""
	}
	key := filesKey(s, name, version) + "\x00" + id + "\x00" + strconv.Itoa(top) + "\x00" + linkKey
	if h, ok := w.readmes.Get(key); ok {
		return h
	}
	// Whoever asks meanwhile waits for the same rendering.
	h, _ := flight.Do(ctx, &w.rendering, key, func() (template.HTML, error) {
		return w.renderReadme(ctx, rs, s, name, version, key, top, linkTo)
	})
	return h
}

// renderReadme reads and renders a readme and keeps the result under key.
func (w *Web) renderReadme(ctx context.Context, rs Readmes, s Section, name, version, key string, top int, linkTo func(string) string) (template.HTML, error) {
	rd, err := rs.Readme(ctx, name, version)
	if err != nil {
		// Only a definite miss is remembered; a failing store is asked
		// again.
		if isNotFound(err) {
			w.readmes.Put(key, "")
			w.readmeFiles.Put(filesKey(s, name, version), noFiles)
		}
		return "", nil
	}
	files := map[string]bool{}
	o := readme.Options{
		TopHeading: top,
		Image: func(p string) string {
			if !imagePath(p) {
				return ""
			}
			files[p] = true
			return packageURL(s.Ecosystem, name, version) + "&file=" + url.QueryEscape(p)
		},
	}
	if !rd.Detached {
		o.Link = linkTo
	}
	return w.bounded(ctx, key, func() template.HTML {
		h := readme.Render(rd.Name, rd.Body, o)
		w.readmeFiles.Put(filesKey(s, name, version), files)
		return h
	})
}

// bounded runs render and keeps its result under key. Rendering takes a
// slot and at most the render budget of the caller's time: past that the
// page says so, and shows the result once it is there.
func (w *Web) bounded(ctx context.Context, key string, render func() template.HTML) (template.HTML, error) {
	select {
	case w.renderSlot <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	var (
		mu       sync.Mutex
		finished bool
		done     = make(chan template.HTML, 1)
	)
	go func() {
		defer func() { <-w.renderSlot }()
		var h template.HTML = cantRender
		func() {
			// A parser's panic costs this text, not the registry.
			defer func() {
				if r := recover(); r != nil {
					slog.Error("web: rendering Markdown panicked", "panic", r)
				}
			}()
			h = render()
		}()
		mu.Lock()
		finished = true
		w.readmes.Put(key, h)
		mu.Unlock()
		done <- h
	}()
	budget := time.NewTimer(w.renderBudget)
	defer budget.Stop()
	select {
	case h := <-done:
		return h, nil
	case <-budget.C:
	case <-ctx.Done():
	}
	// Later views get this sentence until the rendering replaces it.
	mu.Lock()
	defer mu.Unlock()
	if !finished {
		w.readmes.Put(key, stillRendering)
	}
	return stillRendering, nil
}

// shownFiles returns the images the readme of a version shows. A readme
// that wasn't rendered yet is, as its version's page would.
func (w *Web) shownFiles(ctx context.Context, s Section, name, version string) map[string]bool {
	if files, ok := w.readmeFiles.Get(filesKey(s, name, version)); ok {
		return files
	}
	v, err := s.Catalog.Version(ctx, name, version)
	if err != nil {
		return nil
	}
	w.renderedReadme(ctx, s, v.Name, v.Version, contentID(v), 3, nil, "")
	files, _ := w.readmeFiles.Get(filesKey(s, v.Name, v.Version))
	return files
}

// readmeImage serves an image a version's readme shows. The caller's right
// to read the package was checked before. The response is sandboxed:
// an SVG opened on its own can't run script in the registry's origin.
func (w *Web) readmeImage(ctx context.Context, rw http.ResponseWriter, r *http.Request, s Section, name, version, file string) {
	rs, ok := s.Catalog.(Readmes)
	// Only what the readme shows is served, so nothing else in the package's
	// directory can be asked for, and a file that isn't shown costs nothing.
	if !ok || version == "" || !imagePath(file) || !w.shownFiles(ctx, s, name, version)[file] {
		w.fail(rw, r, http.StatusNotFound)
		return
	}
	select {
	case w.fileSlot <- struct{}{}:
		defer func() { <-w.fileSlot }()
	case <-ctx.Done():
		w.fail(rw, r, http.StatusServiceUnavailable)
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
