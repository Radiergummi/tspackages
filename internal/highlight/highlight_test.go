package highlight

import (
	"html"
	"html/template"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var tag = regexp.MustCompile(`<[^>]*>`)

// plain is what a browser shows and copies for h.
func plain(h template.HTML) string { return html.UnescapeString(tag.ReplaceAllString(string(h), "")) }

var samples = map[string]string{
	"json":   "{\n\t\"repositories\": [{\"type\": \"composer\", \"url\": \"https://h/composer\"}, {\"packagist.org\": false}]\n}\n",
	"ini":    "[global]\nindex-url = https://h/pypi/simple/\n; a comment\n",
	"toml":   "[[tool.uv.index]]\nname = \"x\"\ndefault = true\n",
	"xml":    "<settings>\n  <mirror><id>t</id></mirror> <!-- note -->\n</settings>",
	"kotlin": "repositories {\n    maven { url = uri(\"https://h/maven/\") } // only this\n}",
	"bash":   "go env -w GOPROXY=https://h/go\nexport A=1 # set\ncomposer require <vendor>/<name>",
	"php":    "<?php\nuse A\\B;\n$x = B::from($p); // c\n",
}

func TestHTMLHighlightsKnownLanguage(t *testing.T) {
	got := string(HTML("json", `{"a": true}`))
	for _, want := range []string{`<span class="nt">&#34;a&#34;</span>`, `<span class="kc">true</span>`} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q: %s", want, got)
		}
	}
}

func TestHTMLRoundTripsText(t *testing.T) {
	for lang, text := range samples {
		h := HTML(lang, text)
		if !strings.Contains(string(h), "<span") {
			t.Errorf("%s: nothing highlighted: %s", lang, h)
		}
		if got := plain(h); got != text {
			t.Errorf("%s: text changed:\n got %q\nwant %q", lang, got, text)
		}
	}
}

func TestHTMLUnknownOrEmptyLanguage(t *testing.T) {
	const text = `<a href="x">1 & 2</a>`
	for _, lang := range []string{"", "nope", "JSON ", "../json", "text", "plaintext"} {
		if got := HTML(lang, text); got != template.HTML(template.HTMLEscapeString(text)) {
			t.Errorf("lang %q: got %q, want the escaped text", lang, got)
		}
	}
}

func TestHTMLEscapes(t *testing.T) {
	const text = `</code><script>alert(1)</script><img src=x onerror=y>`
	for lang := range samples {
		got := strings.ToLower(string(HTML(lang, text)))
		for _, bad := range []string{"<script", "</code", "<img"} {
			if strings.Contains(got, bad) {
				t.Errorf("%s: output contains %q: %s", lang, bad, got)
			}
		}
	}
}

func TestHTMLEmitsOnlyClassedSpans(t *testing.T) {
	allowed := regexp.MustCompile(`^(<span class="[a-z][a-z0-9]{0,3}">|</span>)$`)
	for lang, text := range samples {
		for _, m := range tag.FindAllString(string(HTML(lang, text)), -1) {
			if !allowed.MatchString(m) {
				t.Errorf("%s: unexpected markup %q", lang, m)
			}
		}
	}
}

func TestHTMLTooLargeIsPlain(t *testing.T) {
	text := `{"a": "` + strings.Repeat("x", MaxBytes) + `"}`
	start := time.Now()
	got := HTML("json", text)
	if strings.Contains(string(got), "<span") {
		t.Error("a block over MaxBytes was highlighted")
	}
	if plain(got) != text {
		t.Error("a block over MaxBytes lost text")
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("took %v", d)
	}
}

func TestHTMLPathologicalInput(t *testing.T) {
	for lang, text := range map[string]string{
		"kotlin": strings.Repeat("(", MaxBytes-1),
		"json":   `"` + strings.Repeat(`\`, MaxBytes-2),
		"xml":    strings.Repeat("<a ", MaxBytes/3-1),
		"bash":   strings.Repeat("$(", MaxBytes/2-1),
	} {
		start := time.Now()
		if got := plain(HTML(lang, text)); got != text {
			t.Errorf("%s: text changed", lang)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s: took %v", lang, d)
		}
	}
}

func TestClassesCoverOutput(t *testing.T) {
	classes := Classes()
	if !slices.IsSorted(classes) || len(classes) == 0 {
		t.Fatalf("Classes() = %v, want a sorted, non-empty list", classes)
	}
	class := regexp.MustCompile(`class="([^"]+)"`)
	for lang, text := range samples {
		for _, m := range class.FindAllStringSubmatch(string(HTML(lang, text)), -1) {
			if _, ok := slices.BinarySearch(classes, m[1]); !ok {
				t.Errorf("%s: class %q is not in Classes()", lang, m[1])
			}
		}
	}
}

func FuzzHTML(f *testing.F) {
	for lang, text := range samples {
		f.Add(lang, text)
	}
	f.Add("xml", `</code><script>alert(1)</script>`)
	f.Add("nope", "x")
	f.Fuzz(func(t *testing.T, lang, text string) {
		if _, known := samples[lang]; len(text) > 4096 || (!known && lang != "nope") {
			t.Skip()
		}
		h := string(HTML(lang, text))
		low := strings.ToLower(h)
		if strings.Contains(low, "<script") || strings.Contains(low, "style=") {
			t.Fatalf("active content in %q", h)
		}
		for _, m := range tag.FindAllString(h, -1) {
			if m != "</span>" && !strings.HasPrefix(m, `<span class="`) {
				t.Fatalf("unexpected markup %q in %q", m, h)
			}
		}
	})
}
