package readme

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/radiergummi/tspackages/internal/gitmirror"
	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/testutil"
)

// repoWith commits files (a value starting with "->" makes a symlink to the
// rest) and returns a synced mirror and the commit.
func repoWith(t *testing.T, files map[string]string) (*gitmirror.Mirror, string) {
	t.Helper()
	dir := t.TempDir()
	testutil.Git(t, dir, "init", "-q")
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(content, "->"); ok {
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	testutil.Git(t, dir, "add", "-A")
	testutil.Git(t, dir, "commit", "-q", "-m", "c")
	commit := testutil.Git(t, dir, "rev-parse", "HEAD")
	m, err := gitmirror.New(gitmirror.Options{Remote: dir, BaseDir: t.TempDir(), AllowFileRemotesForTesting: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m, commit
}

func TestFromCommitPicksTheReadme(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		what  string
		files map[string]string
		dir   string
		name  string
		body  string
	}{
		{"markdown at the root", map[string]string{"README.md": "# root", "src/README.md": "# inner"}, "", "README.md", "# root"},
		{"any case", map[string]string{"ReadMe.MD": "# x", "a.txt": "a"}, "", "ReadMe.MD", "# x"},
		{"markdown before other kinds", map[string]string{"README": "plain", "readme.md": "# md", "README.rst": "rst"}, "", "readme.md", "# md"},
		{"no extension before txt and rst", map[string]string{"README.rst": "rst", "README": "plain", "README.txt": "txt"}, "", "README", "plain"},
		{"in the package's directory", map[string]string{"README.md": "# root", "packages/a/README.md": "# a", "packages/b/README.md": "# b"}, "packages/a", "README.md", "# a"},
	} {
		m, commit := repoWith(t, c.files)
		name, body, err := FromCommit(ctx, m, commit, c.dir)
		if err != nil || name != c.name || string(body) != c.body {
			t.Errorf("%s: %q, %q, %v", c.what, name, body, err)
		}
	}
}

func TestFromCommitNone(t *testing.T) {
	ctx := context.Background()
	m, commit := repoWith(t, map[string]string{"a.txt": "a", "docs/README.md": "# inner", "README.md.bak": "x", "target": "# real", "README.md": "->target"})
	// A readme in a subdirectory, a backup and a symlink are no readme.
	if name, _, err := FromCommit(ctx, m, commit, ""); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("got %q, %v; want not found", name, err)
	}
	if _, _, err := FromCommit(ctx, m, commit, "missing/dir"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a missing directory: %v", err)
	}
}

// A commit or a mirror that is gone may come back: that is no definite
// miss, which a caller would remember.
func TestFromCommitWithoutTheCommitIsUnavailable(t *testing.T) {
	ctx := context.Background()
	m, commit := repoWith(t, map[string]string{"README.md": "# r", "a.png": "png"})
	gone := strings.Repeat("0", 40)
	if _, _, err := FromCommit(ctx, m, gone, ""); !errors.Is(err, ErrUnavailable) || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a commit the mirror lacks: %v", err)
	}
	if _, err := FileFromCommit(ctx, m, gone, "", "a.png"); !errors.Is(err, ErrUnavailable) || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a file at a commit the mirror lacks: %v", err)
	}
	if err := os.RemoveAll(m.Dir()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := FromCommit(ctx, m, commit, ""); !errors.Is(err, ErrUnavailable) || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a lost mirror: %v", err)
	}
}

func TestFromCommitTooLargeIsStillReturned(t *testing.T) {
	m, commit := repoWith(t, map[string]string{"README.md": strings.Repeat("x", MaxBytes+10)})
	_, body, err := FromCommit(context.Background(), m, commit, "")
	// Render says "too large"; the caller must get enough to see that it is.
	if err != nil || len(body) <= MaxBytes {
		t.Errorf("%d bytes, %v", len(body), err)
	}
}

func TestFileFromCommitIsConfined(t *testing.T) {
	ctx := context.Background()
	m, commit := repoWith(t, map[string]string{
		"packages/a/README.md": "# a", "packages/a/img/x.png": "png-a", "packages/b/secret.png": "png-b", "top.png": "png-top",
		"packages/a/link.png": "->../b/secret.png", "packages/a/big.png": strings.Repeat("x", MaxImageBytes+1),
	})
	if body, err := FileFromCommit(ctx, m, commit, "packages/a", "img/x.png"); err != nil || string(body) != "png-a" {
		t.Errorf("a file of the package: %q, %v", body, err)
	}
	if body, err := FileFromCommit(ctx, m, commit, "", "top.png"); err != nil || string(body) != "png-top" {
		t.Errorf("a file at the root: %q, %v", body, err)
	}
	if _, err := FileFromCommit(ctx, m, commit, "", "-x/a.png"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a path git would read as an option: %v, want not found", err)
	}
	for _, p := range []string{"../b/secret.png", "../../top.png", "/top.png", "img/../../b/secret.png", "link.png", "big.png", "img", "missing.png", "", "img/x.png\n", "link.png/x", "README.md/x"} {
		if body, err := FileFromCommit(ctx, m, commit, "packages/a", p); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%q: %q, %v; want not found", p, body, err)
		}
	}
}
