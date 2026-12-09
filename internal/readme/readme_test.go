package readme

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func render(md string, o ...Options) string {
	var opts Options
	if len(o) > 0 {
		opts = o[0]
	}
	return string(Render("README.md", []byte(md), opts))
}

func TestRenderMarkdown(t *testing.T) {
	got := render("## Usage\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n- [x] done\n- [ ] open\n\n~~gone~~ https://example.com/x\n\n```\nplain <b>\n```\n")
	for _, want := range []string{"<h2>Usage</h2>", "<table>", "<td>1</td>", `type="checkbox"`, "disabled", "<del>gone</del>",
		`<a href="https://example.com/x" rel="noopener noreferrer">https://example.com/x</a>`, "<pre><code>plain &lt;b&gt;\n</code></pre>"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

var hostile = []string{
	"<script>alert(1)</script>",
	`<img src=x onerror=alert(1)>`,
	"[x](javascript:alert(1))",
	`<a href="JaVaScRiPt:alert(1)">x</a>`,
	"<svg><script>alert(1)</script></svg>",
	"<math><mtext><script>alert(1)</script></mtext></math>",
	"<style>*{display:none}</style>",
	`<p style="position:fixed">x</p>`,
	`<h1 id="main">x</h1>`,
	`<iframe src="https://evil.example"></iframe>`,
	`<iframe srcdoc="<script>x</script>"></iframe>`,
	`<form action="/x"><input name=a><button>go</button></form>`,
	`<object data="x"></object><embed src="x">`,
	`<a href="x" onclick="alert(1)">x</a>`,
	`<base href="https://evil.example/">`,
	`<meta http-equiv="refresh" content="0;url=https://evil.example">`,
	`<link rel="stylesheet" href="https://evil.example/x.css">`,
	"![x](javascript:alert(1))",
	`<img src="data:image/svg+xml,<svg onload=alert(1)>">`,
	"```<script>alert(1)</script>\nx\n```",
	`<span class="evil nt" style="x">x</span>`,
}

var forbidden = []string{"<script", "onerror", "onclick", "onload", "javascript:", "<style", "style=", "<iframe", "<form", "<object", "<embed", " id=", "srcdoc", "<base", "<meta", "<link", "data:", `class="evil`}

func TestRenderDropsActiveContent(t *testing.T) {
	for _, in := range hostile {
		got := strings.ToLower(render(in))
		for _, bad := range forbidden {
			if strings.Contains(got, bad) {
				t.Errorf("input %q: output contains %q:\n%s", in, bad, got)
			}
		}
	}
}

func TestRenderKeepsCommonReadmeHTML(t *testing.T) {
	got := render(`<p align="center"><img src="https://x.example/y.png" width="200" alt="logo"></p>` + "\n\n<details><summary>More</summary>\n\nBody <kbd>Ctrl</kbd> H<sub>2</sub>O\n\n</details>\n")
	for _, want := range []string{`<p align="center">`, `src="https://x.example/y.png"`, `width="200"`, `alt="logo"`, "<details>", "<summary>More</summary>", "<kbd>Ctrl</kbd>", "<sub>2</sub>"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

func TestRenderAbsoluteLinks(t *testing.T) {
	got := render("[a](https://example.com/a) [b](http://example.com/b) [c](data:text/html,x) [d](file:///etc/passwd) [e](mailto:a@example.com)")
	for _, want := range []string{`<a href="https://example.com/a" rel="noopener noreferrer">a</a>`, `<a href="http://example.com/b" rel="noopener noreferrer">b</a>`, `href="mailto:a@example.com"`} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"data:", "file:"} {
		if strings.Contains(got, bad) {
			t.Errorf("output keeps a %s link:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "c") || !strings.Contains(got, "d") {
		t.Error("the text of a dropped link is gone too")
	}
}

func TestRenderRelativeLinks(t *testing.T) {
	var asked []string
	o := Options{Link: func(p string) string { asked = append(asked, p); return "https://git.example/blob/" + p }}
	got := render("[doc](docs/a.md) [up](../../x.md?y=1#z) [abs](/CHANGELOG.md) [here](#usage) [dot](./b/../c.md)", o)
	// A link may leave the readme's directory: its resolver knows where that is.
	want := []string{"docs/a.md", "../../x.md", "/CHANGELOG.md", "c.md"}
	if strings.Join(asked, " ") != strings.Join(want, " ") {
		t.Errorf("asked for %v, want %v", asked, want)
	}
	if !strings.Contains(got, `<a href="https://git.example/blob/docs/a.md" rel="noopener noreferrer">doc</a>`) {
		t.Errorf("relative link not rewritten:\n%s", got)
	}
	if strings.Contains(got, `href="#usage"`) || !strings.Contains(got, "here") {
		t.Errorf("a fragment link should become its text (ids are stripped):\n%s", got)
	}
	plain := render("[doc](docs/a.md)")
	if strings.Contains(plain, "<a ") || !strings.Contains(plain, "doc") {
		t.Errorf("without a link resolver a relative link should be text:\n%s", plain)
	}
}

func TestRenderRelativeImages(t *testing.T) {
	var asked []string
	o := Options{Image: func(p string) string {
		asked = append(asked, p)
		if p == "gone.png" {
			return ""
		}
		return "/files?file=" + p
	}}
	got := render(`![logo](./img/logo.png?x=1 "t") ![gone](gone.png) ![abs](https://x.example/a.png)`+"\n\n"+`<img src="../../up.svg" alt="up">`, o)
	if strings.Join(asked, " ") != "img/logo.png gone.png up.svg" {
		t.Errorf("asked for %v", asked)
	}
	for _, want := range []string{`src="/files?file=img/logo.png"`, `alt="logo"`, `src="https://x.example/a.png"`, `src="/files?file=up.svg"`} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "gone.png") {
		t.Errorf("an image the resolver refused is still there:\n%s", got)
	}
	if none := render("![logo](img/logo.png)"); strings.Contains(none, "<img") {
		t.Errorf("without an image resolver a relative image should be dropped:\n%s", none)
	}
}

func TestRenderPlainText(t *testing.T) {
	for _, name := range []string{"README.rst", "README.txt", "readme.RST", "LICENSE.html"} {
		got := string(Render(name, []byte("Title\n=====\n\n<b>x</b> & *y*"), Options{}))
		if got != "<pre>Title\n=====\n\n&lt;b&gt;x&lt;/b&gt; &amp; *y*</pre>" {
			t.Errorf("%s: %s", name, got)
		}
	}
	for _, name := range []string{"README", "README.md", "readme.MARKDOWN"} {
		if got := string(Render(name, []byte("# T"), Options{})); !strings.Contains(got, "<h1>T</h1>") {
			t.Errorf("%s is not rendered as Markdown: %s", name, got)
		}
	}
}

func TestRenderNotText(t *testing.T) {
	for _, body := range [][]byte{{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0}, {0xff, 0xfe, 'a'}, []byte("ok\x00binary")} {
		got := string(Render("README.md", body, Options{}))
		if !strings.Contains(got, "can't be shown") || strings.Contains(got, "PNG") {
			t.Errorf("%q: %s", body, got)
		}
	}
	if got := string(Render("README.md", nil, Options{})); got != "" {
		t.Errorf("an empty readme renders %q", got)
	}
}

func TestRenderTooLarge(t *testing.T) {
	start := time.Now()
	got := string(Render("README.md", []byte(strings.Repeat("# x\n", MaxBytes/4+1)), Options{}))
	if !strings.Contains(got, "too large") || strings.Contains(got, "<h1>") {
		t.Errorf("output: %.200s", got)
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("took %v", d)
	}
}

func TestRenderDeepNesting(t *testing.T) {
	for name, in := range map[string]string{
		"blockquotes": strings.Repeat(">", 10000) + " x",
		"brackets":    strings.Repeat("[", 10000) + "x" + strings.Repeat("]", 10000),
		"lists":       strings.Repeat("- ", 5000) + "x",
		"emphasis":    strings.Repeat("*", 20000),
		"html":        strings.Repeat("<div>", 20000),
	} {
		start := time.Now()
		_ = render(in)
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s: took %v", name, d)
		}
	}
}

func TestRenderHighlightsFencedCode(t *testing.T) {
	got := render("```json\n{\"a\": true}\n```\n\n```\n{\"b\": 1}\n```\n\n```nope\n{\"c\": 1}\n```\n\n<span class=\"evil\">x</span> <span class=\"nt\" style=\"color:red\">y</span>")
	if !strings.Contains(got, `<span class="nt">&#34;a&#34;</span>`) || !strings.Contains(got, `<span class="kc">true</span>`) {
		t.Errorf("a json block is not highlighted:\n%s", got)
	}
	_, rest, _ := strings.Cut(got, "</pre>")
	if strings.Count(rest, "<span class=") != 1 { // the hand-written class="nt", without its style
		t.Errorf("unlabelled and unknown blocks, or a hand-written class, got token spans:\n%s", rest)
	}
	if strings.Contains(got, "evil") || strings.Contains(got, "style") {
		t.Errorf("a class outside the highlighter's, or a style, survived:\n%s", got)
	}
}

// tagRE and attrRE are for the fuzz target: every tag of the output, and
// the attributes none may carry.
var (
	tagRE  = regexp.MustCompile(`<[a-z][^>]*>`)
	attrRE = regexp.MustCompile(`\s(on[a-z]+|style|id|srcdoc)\s*=|(href|src)\s*=\s*"?\s*(javascript|data|vbscript|file):`)
)

// A readme sits inside a page that has its own headings, so its headings
// move down to start at the level the page gives it.
func TestRenderShiftsHeadings(t *testing.T) {
	const md = "# One\n\n## Two\n\n<h3>Three</h3>\n\n###### Six\n"
	if got := render(md, Options{TopHeading: 2}); !strings.Contains(got, "<h2>One</h2>") || !strings.Contains(got, "<h3>Two</h3>") ||
		!strings.Contains(got, "<h4>Three</h4>") || !strings.Contains(got, "<h6>Six</h6>") || strings.Contains(got, "<h1") {
		t.Errorf("top heading 2:\n%s", got)
	}
	if got := render(md, Options{TopHeading: 3}); !strings.Contains(got, "<h3>One</h3>") || !strings.Contains(got, "<h5>Three</h5>") || strings.Contains(got, "<h2") {
		t.Errorf("top heading 3:\n%s", got)
	}
	if got := render(md); !strings.Contains(got, "<h1>One</h1>") {
		t.Errorf("without a top heading the levels should stay:\n%s", got)
	}
}

// A small readme must not render into a huge page, or for long.
func TestRenderBoundsWhatASmallReadmeCosts(t *testing.T) {
	wideTable := "|" + strings.Repeat("a|", 1000) + "\n|" + strings.Repeat("-|", 1000) + "\n" + strings.Repeat("|a|\n", 3000)
	references := "[a]: https://example.com/" + strings.Repeat("x", 16<<10) + "\n\n" + strings.Repeat("[a][a][a][a]\n", 3000)
	for name, body := range map[string]string{"a wide table with many short rows": wideTable, "one long reference used often": references} {
		start := time.Now()
		got := render(body)
		if len(got) > MaxOutputBytes+1024 {
			t.Errorf("%s: %d bytes in, %d bytes out", name, len(body), len(got))
		}
		// Unbounded, these take minutes and gigabytes.
		if d := time.Since(start); d > 20*time.Second {
			t.Errorf("%s: rendering took %v", name, d)
		}
	}
	if got := render(references); got != tooLarge {
		t.Errorf("an output over the cap should be the sentence, got %d bytes", len(got))
	}
	// The table is shown as its text; an ordinary one is still a table.
	if got := render(wideTable); strings.Contains(got, "<table") {
		t.Error("a table of millions of cells was built")
	}
	if got := render("|a|b|\n|-|-|\n|1|2|\n"); !strings.Contains(got, "<table") {
		t.Errorf("an ordinary table is not a table:\n%s", got)
	}
}
