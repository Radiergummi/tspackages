package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"
	"path"
	"strconv"
	"strings"
)

//go:embed assets templates
var files embed.FS

// asset is an embedded file served under a name that carries its hash.
type asset struct {
	body  []byte
	ctype string
}

// assetSet maps asset names to their URL paths and served file names to
// their bytes.
type assetSet struct {
	paths  map[string]string
	served map[string]asset
}

var embedded = loadAssets()

// loadAssets hashes the embedded assets. The stylesheet names the fonts by
// their unhashed paths; those are replaced before it is hashed itself.
func loadAssets() assetSet {
	s := assetSet{paths: map[string]string{}, served: map[string]asset{}}
	add := func(name, ctype string, body []byte) {
		sum := sha256.Sum256(body)
		ext := path.Ext(name)
		file := strings.TrimSuffix(name, ext) + "." + hex.EncodeToString(sum[:6]) + ext
		s.paths[name] = "/assets/" + file
		s.served[file] = asset{body: body, ctype: ctype}
	}
	read := func(p string) []byte {
		b, err := files.ReadFile(p)
		if err != nil {
			panic(err) // the file is embedded at build time
		}
		return b
	}
	fonts := []string{"atkinson-hyperlegible-next.woff2", "atkinson-hyperlegible-mono.woff2"}
	for _, f := range fonts {
		add(f, "font/woff2", read("assets/fonts/"+f))
	}
	css := string(read("assets/app.css"))
	for _, f := range fonts {
		css = strings.ReplaceAll(css, `"/assets/`+f+`"`, `"`+s.paths[f]+`"`)
	}
	add("app.css", "text/css; charset=utf-8", []byte(css))
	add("app.js", "text/javascript; charset=utf-8", read("assets/app.js"))
	return s
}

// assetPath is the URL path of the embedded asset name.
func assetPath(name string) string { return embedded.paths[name] }

// asset serves an embedded asset by its hashed name. The name changes with
// the content, so the response may be cached forever.
func (w *Web) asset(rw http.ResponseWriter, r *http.Request) {
	a, ok := embedded.served[r.PathValue("file")]
	if !ok {
		http.NotFound(rw, r)
		return
	}
	h := rw.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("Content-Length", strconv.Itoa(len(a.body)))
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = rw.Write(a.body)
}
