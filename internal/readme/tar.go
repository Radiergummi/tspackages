package readme

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/radiergummi/tspackages/internal/archive"
	"github.com/radiergummi/tspackages/internal/resolve"
)

// inspectTarGz reads the entries of a gzipped tar archive that want
// accepts. An archive that can't be read has none: the error wraps
// resolve.ErrNotFound.
func inspectTarGz(r io.Reader, l archive.Limits, want func(archive.Entry) bool) (map[string][]byte, error) {
	files, err := archive.InspectTarGz(r, l, want)
	if _, ok := errors.AsType[*archive.Error](err); ok {
		return nil, fmt.Errorf("%w: unreadable archive", resolve.ErrNotFound)
	}
	return files, err
}

// FromTarGz reads the readme directly in root of a gzipped tar archive:
// its file name and its content, or MaxBytes+1 bytes for a larger one, so
// that Render can say so. Without one, the error wraps resolve.ErrNotFound.
func FromTarGz(r io.Reader, l archive.Limits, root string) (name string, body []byte, err error) {
	var names []string
	files, err := inspectTarGz(r, l, func(e archive.Entry) bool {
		rest, ok := strings.CutPrefix(e.Name, root+"/")
		if !ok || strings.Contains(rest, "/") {
			return false
		}
		if _, ok := Pick([]string{rest}); !ok {
			return false
		}
		names = append(names, rest)
		return e.Size <= MaxBytes
	})
	if err != nil {
		return "", nil, err
	}
	name, ok := Pick(names)
	if !ok {
		return "", nil, fmt.Errorf("%w: no readme", resolve.ErrNotFound)
	}
	body, ok = files[root+"/"+name]
	if !ok {
		body = make([]byte, MaxBytes+1)
	}
	return name, body, nil
}

// FileFromTarGz reads the regular file at p, a path relative to root, of a
// gzipped tar archive, and stops there: what follows the file is not
// inflated. A path that leaves root, a missing entry, one over
// MaxImageBytes and an archive that can't be read that far all wrap
// resolve.ErrNotFound.
func FileFromTarGz(r io.Reader, l archive.Limits, root, p string) ([]byte, error) {
	missing := fmt.Errorf("%w: %s", resolve.ErrNotFound, p)
	if p == "" || path.Clean("/"+p) != "/"+p {
		return nil, missing
	}
	full := root + "/" + p
	gz, err := gzip.NewReader(io.LimitReader(r, l.MaxBytes))
	if err != nil {
		return nil, missing
	}
	defer gz.Close()
	tr := tar.NewReader(io.LimitReader(gz, l.MaxDecompressed))
	for range l.MaxEntries {
		h, err := tr.Next()
		if err != nil {
			return nil, missing // the end, or an archive that can't be read
		}
		if h.Name != full {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size > MaxImageBytes {
			return nil, missing
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			return nil, missing
		}
		return body, nil
	}
	return nil, missing
}
