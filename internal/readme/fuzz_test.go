package readme

import (
	"strings"
	"testing"
)

func FuzzRender(f *testing.F) {
	for _, in := range hostile {
		f.Add("README.md", in)
	}
	f.Add("README.md", "# T\n\n[a](b) ![c](d)\n\n```json\n{}\n```")
	f.Add("README.rst", "<script>")
	f.Fuzz(func(t *testing.T, name, body string) {
		if len(body) > 8192 {
			t.Skip()
		}
		got := strings.ToLower(string(Render(name, []byte(body), Options{
			Image: func(p string) string { return "/i/" + p },
			Link:  func(p string) string { return "https://git.example/" + p },
		})))
		// Elements that must never open. A word such as "srcdoc" in the text
		// is harmless; as an attribute it is caught below.
		for _, bad := range []string{"<script", "<style", "<iframe", "<form", "<object", "<embed", "<base", "<meta", "<link"} {
			if strings.Contains(got, bad) {
				t.Fatalf("output contains %q for %q:\n%s", bad, body, got)
			}
		}
		// No event handler or style attribute, and no script URL in a
		// link or image.
		for _, tag := range tagRE.FindAllString(got, -1) {
			if attrRE.MatchString(tag) {
				t.Fatalf("active attribute in %q for %q", tag, body)
			}
		}
	})
}
