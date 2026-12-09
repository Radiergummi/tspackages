package readme

import (
	"archive/zip"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/radiergummi/tspackages/internal/resolve"
)

// zipFiles returns the regular files directly in root ("" is the archive's
// root), by base name.
func zipFiles(zr *zip.Reader, root string) map[string]*zip.File {
	out := map[string]*zip.File{}
	prefix := ""
	if root != "" {
		prefix = root + "/"
	}
	for _, f := range zr.File {
		rest, ok := strings.CutPrefix(f.Name, prefix)
		if ok && rest != "" && !strings.Contains(rest, "/") && f.Mode().IsRegular() {
			out[rest] = f
		}
	}
	return out
}

// readZip reads at most max bytes of an entry.
func readZip(f *zip.File, max int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, max))
}

// FromZip reads the readme in root ("" is the archive's root): its file
// name and at most MaxBytes+1 bytes of it. Without one, the error wraps
// resolve.ErrNotFound.
func FromZip(zr *zip.Reader, root string) (name string, body []byte, err error) {
	files := zipFiles(zr, root)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	name, ok := Pick(names)
	if !ok {
		return "", nil, fmt.Errorf("%w: no readme", resolve.ErrNotFound)
	}
	body, err = readZip(files[name], MaxBytes+1)
	return name, body, err
}

// FileFromZip reads the regular file at p, a path relative to root. A path
// that leaves root, a missing entry, one that isn't a regular file and one
// over MaxImageBytes all wrap resolve.ErrNotFound.
func FileFromZip(zr *zip.Reader, root, p string) ([]byte, error) {
	missing := fmt.Errorf("%w: %s", resolve.ErrNotFound, p)
	if p == "" || path.Clean("/"+p) != "/"+p {
		return nil, missing
	}
	full := path.Join(root, p)
	dir := path.Dir(full)
	if dir == "." {
		dir = ""
	}
	f, ok := zipFiles(zr, dir)[path.Base(full)]
	if !ok || f.UncompressedSize64 > MaxImageBytes {
		return nil, missing
	}
	body, err := readZip(f, MaxImageBytes+1)
	if err != nil {
		return nil, err
	}
	if len(body) > MaxImageBytes {
		return nil, missing
	}
	return body, nil
}
