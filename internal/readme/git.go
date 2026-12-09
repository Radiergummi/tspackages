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

// ErrUnavailable is returned when a readme can't be looked for: the mirror,
// or the commit in it, is gone. Neither is a definite miss, since a mirror is
// cloned again.
var ErrUnavailable = errors.New("readme: the commit is not in the mirror")

// present reports whether commit can be read from m.
func present(ctx context.Context, m *gitmirror.Mirror, commit string) error {
	// Versions stay served when the mirror or their commit in it is gone;
	// their readme just can't be read then.
	if _, err := os.Stat(m.Dir()); errors.Is(err, fs.ErrNotExist) {
		return ErrUnavailable
	}
	has, err := m.HasCommit(ctx, commit)
	if err == nil && !has {
		err = ErrUnavailable
	}
	return err
}

// FromCommit reads the readme in dir ("" is the repository's root) at
// commit: its file name and its content, at most MaxBytes+1 bytes of it, so
// that Render can say when it is too large. Without one, the error wraps
// resolve.ErrNotFound; without the commit, it is ErrUnavailable. A symlink
// is no readme.
func FromCommit(ctx context.Context, m *gitmirror.Mirror, commit, dir string) (name string, body []byte, err error) {
	if err := present(ctx, m, commit); err != nil {
		return "", nil, err
	}
	entries, err := m.ListDir(ctx, commit, dir)
	if err != nil {
		return "", nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type == "blob" && e.Mode != symlinkMode {
			names = append(names, path.Base(e.Path))
		}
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
// and a file over MaxImageBytes all wrap resolve.ErrNotFound; without the
// commit, the error is ErrUnavailable.
func FileFromCommit(ctx context.Context, m *gitmirror.Mirror, commit, dir, p string) ([]byte, error) {
	missing := fmt.Errorf("%w: %s", resolve.ErrNotFound, p)
	full := path.Join(dir, p)
	// A leading "-" is what git would read as an option; no file is asked
	// for that way.
	if p == "" || path.Clean("/"+p) != "/"+p || strings.ContainsAny(p, "\x00\n\r") || strings.HasPrefix(full, "-") {
		return nil, missing
	}
	if err := present(ctx, m, commit); err != nil {
		return nil, err
	}
	e, ok, err := m.Entry(ctx, commit, full)
	if err != nil {
		return nil, err
	}
	if !ok || e.Type != "blob" || e.Mode == symlinkMode {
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
