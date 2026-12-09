package readme

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/testutil"
)

func zipOf(t *testing.T, files map[string]string) *zip.Reader {
	t.Helper()
	data := testutil.ZipOf(t, files)
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	return zr
}

func TestFromZipPicksTheReadmeInRoot(t *testing.T) {
	zr := zipOf(t, map[string]string{"pkg/composer.json": "{}", "pkg/ReadMe.md": "# Root", "pkg/docs/README.md": "# inner", "README.md": "# outside"})
	if name, body, err := FromZip(zr, "pkg"); err != nil || name != "ReadMe.md" || string(body) != "# Root" {
		t.Errorf("readme = %q %q, %v", name, body, err)
	}
	if name, body, err := FromZip(zr, ""); err != nil || name != "README.md" || string(body) != "# outside" {
		t.Errorf("readme at the archive's root = %q %q, %v", name, body, err)
	}
	if _, _, err := FromZip(zr, "pkg/docs/none"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a directory without a readme: %v", err)
	}
}

func TestFileFromZipIsConfinedAndExact(t *testing.T) {
	zr := zipOf(t, map[string]string{
		"pkg/img/a.png": "png", "pkg/.github/logo.png": "dot-github", "pkg/github/logo.png": "plain-github", "pkg/.a/x.png": "dot-a", "pkg/..a/x.png": "dotdot-a",
		"pkg/top.png": "top", "outside.png": "no", "pkg/big.png": strings.Repeat("b", MaxImageBytes+1),
	})
	for p, want := range map[string]string{
		"img/a.png": "png", "top.png": "top",
		// A directory whose name starts with a dot is that directory.
		".github/logo.png": "dot-github", "github/logo.png": "plain-github", ".a/x.png": "dot-a", "..a/x.png": "dotdot-a",
	} {
		if body, err := FileFromZip(zr, "pkg", p); err != nil || string(body) != want {
			t.Errorf("%q: %q, %v, want %q", p, body, err, want)
		}
	}
	if body, err := FileFromZip(zr, "", "outside.png"); err != nil || string(body) != "no" {
		t.Errorf("a file at the archive's root: %q, %v", body, err)
	}
	// The same when the package is the archive's root.
	flat := zipOf(t, map[string]string{".github/logo.png": "dot-github", "github/logo.png": "plain-github", ".a/x.png": "dot-a", "top.png": "top"})
	for p, want := range map[string]string{".github/logo.png": "dot-github", "github/logo.png": "plain-github", ".a/x.png": "dot-a", "top.png": "top"} {
		if body, err := FileFromZip(flat, "", p); err != nil || string(body) != want {
			t.Errorf("at the root, %q: %q, %v, want %q", p, body, err, want)
		}
	}
	for _, p := range []string{"", "../outside.png", "img/../../outside.png", "img", "missing.png", "big.png", "/img/a.png", "img//a.png"} {
		if body, err := FileFromZip(zr, "pkg", p); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%q: %q, %v, want not found", p, body, err)
		}
	}
}
