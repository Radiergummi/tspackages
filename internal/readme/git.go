package readme

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/radiergummi/tspackages/internal/gitmirror"
	"github.com/radiergummi/tspackages/internal/resolve"
)

// MaxImageBytes is the largest file beside a readme that is read for it.
const MaxImageBytes = 5 << 20

// fileNames are the names a readme is looked for under, lowercased, best
// first.
var fileNames = []string{"readme.md", "readme.markdown", "readme", "readme.txt", "readme.rst"}

// Pick returns the readme among the names of one directory's files: the
// best of the known names, compared without case.
func Pick(names []string) (string, bool) {
	best, rank := "", len(fileNames)
	for _, n := range names {
		if i := slices.Index(fileNames, strings.ToLower(n)); i >= 0 && i < rank {
			best, rank = n, i
		}
	}
	return best, best != ""
}

// symlinkMode is git's mode of a symbolic link.
const symlinkMode = "120000"

// regular lists the regular files directly in dir at commit, by base name.
// A lost mirror, a commit the mirror lacks and a directory the commit lacks
// have none.
func regular(ctx context.Context, m *gitmirror.Mirror, commit, dir string) (map[string]bool, error) {
	// Versions stay served when the mirror or their commit in it is gone;
	// they just have no readme then.
	if _, err := os.Stat(m.Dir()); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if has, err := m.HasCommit(ctx, commit); err != nil || !has {
		return nil, err
	}
	entries, err := m.ListTree(ctx, commit, dir)
	if err != nil {
		if errors.Is(err, resolve.ErrNotFound) || errors.Is(err, gitmirror.ErrNoCommit) {
			return nil, nil
		}
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range entries {
		if d := path.Dir(e.Path); (d == dir || (dir == "" && d == ".")) && e.Type == "blob" && e.Mode != symlinkMode {
			out[path.Base(e.Path)] = true
		}
	}
	return out, nil
}

// FromCommit reads the readme in dir ("" is the repository's root) at
// commit: its file name and its content, at most MaxBytes+1 bytes of it, so
// that Render can say when it is too large. Without one, the error wraps
// resolve.ErrNotFound. A symlink is no readme.
func FromCommit(ctx context.Context, m *gitmirror.Mirror, commit, dir string) (name string, body []byte, err error) {
	files, err := regular(ctx, m, commit, dir)
	if err != nil {
		return "", nil, err
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	name, ok := Pick(names)
	if !ok {
		return "", nil, fmt.Errorf("%w: no readme", resolve.ErrNotFound)
	}
	body, err = read(ctx, m, commit, path.Join(dir, name), MaxBytes+1)
	return name, body, err
}

// FileFromCommit reads the regular file at p, a path relative to dir, at
// commit. A path that leaves dir, a symlink, a directory, a missing file
// and a file over MaxImageBytes all wrap resolve.ErrNotFound.
func FileFromCommit(ctx context.Context, m *gitmirror.Mirror, commit, dir, p string) ([]byte, error) {
	missing := fmt.Errorf("%w: %s", resolve.ErrNotFound, p)
	if p == "" || path.Clean("/"+p) != "/"+p || strings.ContainsAny(p, "\x00\n\r") {
		return nil, missing
	}
	full := path.Join(dir, p)
	files, err := regular(ctx, m, commit, path.Dir(full))
	if err != nil {
		return nil, err
	}
	// path.Dir of a file at the root is ".", which regular reads as "".
	if path.Dir(full) == "." {
		if files, err = regular(ctx, m, commit, ""); err != nil {
			return nil, err
		}
	}
	if !files[path.Base(full)] {
		return nil, missing
	}
	body, err := m.ReadFileMax(ctx, commit, full, MaxImageBytes)
	if errors.Is(err, gitmirror.ErrTooLarge) || errors.Is(err, gitmirror.ErrNoCommit) {
		return nil, missing
	}
	return body, err
}

// read reads a file of at most max bytes; a longer one is cut there.
func read(ctx context.Context, m *gitmirror.Mirror, commit, p string, max int64) ([]byte, error) {
	body, err := m.ReadFileMax(ctx, commit, p, max)
	if errors.Is(err, gitmirror.ErrTooLarge) {
		// Enough for Render to see that it is over its limit.
		return make([]byte, max), nil
	}
	return body, err
}
