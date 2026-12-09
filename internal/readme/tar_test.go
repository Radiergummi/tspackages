package readme

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/radiergummi/tspackages/internal/archive"
	"github.com/radiergummi/tspackages/internal/resolve"
)

var tarLimits = archive.Limits{MaxBytes: 16 << 20, MaxDecompressed: 64 << 20, MaxEntries: 1000}

func tgzOf(t *testing.T, names []string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFromTarGzPicksTheReadmeInRoot(t *testing.T) {
	files := map[string]string{
		"package/package.json": "{}", "package/README": "plain", "package/readme.md": "# Best",
		"package/docs/README.md": "# inner", "README.md": "# outside",
	}
	tgz := tgzOf(t, []string{"package/package.json", "package/README", "package/docs/README.md", "package/readme.md", "README.md"}, files)
	name, body, err := FromTarGz(bytes.NewReader(tgz), tarLimits, "package")
	if err != nil || name != "readme.md" || string(body) != "# Best" {
		t.Errorf("readme = %q %q, %v", name, body, err)
	}
	none := tgzOf(t, []string{"package/package.json", "package/docs/README.md"}, files)
	if _, _, err := FromTarGz(bytes.NewReader(none), tarLimits, "package"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("no readme in the root: %v", err)
	}
	if _, _, err := FromTarGz(strings.NewReader("not gzip"), tarLimits, "package"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("an unreadable archive: %v", err)
	}
}

func TestFromTarGzTooLargeIsStillReturned(t *testing.T) {
	tgz := tgzOf(t, []string{"package/README.md"}, map[string]string{"package/README.md": strings.Repeat("a", MaxBytes+10)})
	name, body, err := FromTarGz(bytes.NewReader(tgz), tarLimits, "package")
	if err != nil || name != "README.md" || len(body) != MaxBytes+1 {
		t.Errorf("readme = %q, %d bytes, %v", name, len(body), err)
	}
}

func TestFileFromTarGzIsConfined(t *testing.T) {
	files := map[string]string{
		"package/package.json": "{}", "package/docs/a.png": "png", "outside.png": "no",
		"package/big.png": strings.Repeat("b", MaxImageBytes+1),
	}
	tgz := tgzOf(t, []string{"package/package.json", "package/docs/a.png", "outside.png", "package/big.png"}, files)
	body, err := FileFromTarGz(bytes.NewReader(tgz), tarLimits, "package", "docs/a.png")
	if err != nil || string(body) != "png" {
		t.Errorf("file = %q, %v", body, err)
	}
	for _, p := range []string{"", "../outside.png", "docs/../../outside.png", "docs", "missing.png", "big.png", "/docs/a.png", "docs//a.png"} {
		if _, err := FileFromTarGz(bytes.NewReader(tgz), tarLimits, "package", p); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("%q: %v, want not found", p, err)
		}
	}
}

// errAfter fails once n bytes have been read from it.
type errAfter struct {
	r io.Reader
	n int
}

func (e *errAfter) Read(p []byte) (int, error) {
	if e.n <= 0 {
		return 0, errors.New("read past the file that was asked for")
	}
	if len(p) > e.n {
		p = p[:e.n]
	}
	n, err := e.r.Read(p)
	e.n -= n
	return n, err
}

// A file is found without inflating what follows it in the archive.
func TestFileFromTarGzStopsAtTheFile(t *testing.T) {
	rest := make([]byte, 4<<20)
	if _, err := rand.Read(rest); err != nil {
		t.Fatal(err)
	}
	tgz := tgzOf(t, []string{"package/a.png", "package/rest.bin"}, map[string]string{"package/a.png": "png", "package/rest.bin": string(rest)})
	body, err := FileFromTarGz(&errAfter{r: bytes.NewReader(tgz), n: 256 << 10}, tarLimits, "package", "a.png")
	if err != nil || string(body) != "png" {
		t.Errorf("file = %q, %v", body, err)
	}
}
