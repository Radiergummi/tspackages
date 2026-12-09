// Package readme turns a package's readme into HTML the web interface can
// show: Markdown is rendered and the result is reduced to an allowlist of
// elements and attributes, so nothing in a readme can run script, load a
// frame or restyle the page around it.
package readme

import (
	"bytes"
	"errors"
	"html/template"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	goldhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/radiergummi/tspackages/internal/highlight"
)

// MaxBytes is the largest readme Render renders. Parsing Markdown takes
// time quadratic in its size for some inputs; this keeps the worst case to
// tens of seconds, which callers must not make a page wait for.
const MaxBytes = 256 << 10

// MaxOutputBytes is the most HTML a readme may render to: a reference used
// often, or nested quotes, multiply a small file.
const MaxOutputBytes = 8 << 20

// maxTableCells is the most table cells a readme is parsed with. Every row
// of a table is padded to its header's width, so a wide header and many
// short rows make cells no byte of the file pays for.
const maxTableCells = 200_000

// Options rewrite relative references. A nil func, or one returning "",
// drops the image or turns the link into plain text. The path they get is
// slash-separated and cleaned. An image's never leaves the readme's
// directory. A link's may: it starts with "/" when written from the root and
// with ".." when it climbs, for the resolver to place.
type Options struct {
	Image func(path string) string
	Link  func(path string) string
	// TopHeading is the level a readme's h1 becomes, with every heading
	// below it moving down as far (never past h6): the page a readme sits in
	// has headings of its own. 0 and 1 leave the levels as written.
	TopHeading int
}

const (
	tooLarge = `<p class="muted">This readme is too large to show.</p>`
	notText  = `<p class="muted">This readme can't be shown: it isn't text.</p>`
)

// Render returns sanitised HTML for a readme. name decides the format:
// ".md", ".markdown" or no extension is Markdown; anything else is shown as
// preformatted text. A body over MaxBytes, one that renders to more than
// MaxOutputBytes, or one that isn't UTF-8 text, yields a sentence saying so.
func Render(name string, body []byte, o Options) template.HTML {
	switch {
	case len(body) == 0:
		return ""
	case len(body) > MaxBytes:
		return tooLarge
	case !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0:
		return notText
	}
	switch strings.ToLower(path.Ext(name)) {
	case "", ".md", ".markdown":
	default:
		return template.HTML("<pre>" + template.HTMLEscapeString(string(body)) + "</pre>") //nolint:gosec // escaped on this line
	}
	md := markdown
	if tableCells(body) > maxTableCells {
		md = markdownNoTables
	}
	out := &capped{}
	if err := md.Convert(body, out); err != nil {
		if out.over {
			return tooLarge
		}
		return notText
	}
	// The allowlist is the gate; rewriting works on what passed it.
	clean := policy.SanitizeBytes(out.buf.Bytes())
	return template.HTML(rewrite(clean, o)) //nolint:gosec // sanitised by the allowlist policy above; rewrite only sets href, src and rel
}

// capped collects at most MaxOutputBytes and fails every write after.
type capped struct {
	buf  bytes.Buffer
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.over || c.buf.Len()+len(p) > MaxOutputBytes {
		c.over = true
		return 0, errors.New("readme: output over the cap")
	}
	return c.buf.Write(p)
}

// tableCells is an upper bound of the cells the tables in body parse to:
// the widest line of cells times the lines that have any.
func tableCells(body []byte) int {
	widest, rows := 0, 0
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if n := bytes.Count(line, []byte("|")); n > 0 {
			rows++
			widest = max(widest, n+1)
		}
	}
	return widest * rows
}

// markdown renders GitHub-flavoured Markdown. Raw HTML passes through to the
// sanitiser, which is what decides what stays. markdownNoTables is the same
// without tables, which then show as their text.
var (
	markdown         = newMarkdown(extension.GFM)
	markdownNoTables = newMarkdown(extension.Strikethrough, extension.Linkify, extension.TaskList)
)

func newMarkdown(ext ...goldmark.Extender) goldmark.Markdown {
	return goldmark.New(
		goldmark.WithExtensions(ext...),
		goldmark.WithRendererOptions(
			goldhtml.WithUnsafe(),
			renderer.WithNodeRenderers(util.Prioritized(codeRenderer{}, 100)),
		),
	)
}

// codeRenderer renders fenced code blocks through the highlighter, which
// colours a block only when its language is named and known.
type codeRenderer struct{}

func (codeRenderer) RegisterFuncs(r renderer.NodeRendererFuncRegisterer) {
	r.Register(ast.KindFencedCodeBlock, func(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		block := n.(*ast.FencedCodeBlock)
		var text bytes.Buffer
		for i := range block.Lines().Len() {
			line := block.Lines().At(i)
			text.Write(line.Value(source))
		}
		_, _ = w.WriteString("<pre><code>")
		_, _ = w.WriteString(string(highlight.HTML(string(block.Language(source)), text.String())))
		_, _ = w.WriteString("</code></pre>\n")
		return ast.WalkSkipChildren, nil
	})
}

// policy is the allowlist: text structure, tables, images and links.
// Nothing that scripts, frames, submits or styles, and no id, which the
// page's own script and stylesheet address elements by.
var policy = func() *bluemonday.Policy {
	p := bluemonday.NewPolicy()
	p.AllowElements("h1", "h2", "h3", "h4", "h5", "h6", "p", "br", "hr", "blockquote", "pre", "code", "kbd", "samp", "var",
		"em", "strong", "b", "i", "u", "s", "del", "ins", "sub", "sup", "mark", "small", "abbr", "cite", "q",
		"ul", "ol", "li", "dl", "dt", "dd", "table", "thead", "tbody", "tfoot", "tr", "th", "td", "caption",
		"details", "summary", "div", "span", "picture", "figure", "figcaption")
	p.AllowAttrs("href").OnElements("a")
	p.AllowAttrs("src", "alt", "title").OnElements("img")
	p.AllowAttrs("width", "height").Matching(bluemonday.NumberOrPercent).OnElements("img", "td", "th", "table")
	p.AllowAttrs("align").Matching(regexp.MustCompile(`^(?i)(left|right|center|justify)$`)).OnElements("p", "div", "h1", "h2", "h3", "h4", "h5", "h6", "td", "th", "tr", "table", "img")
	p.AllowAttrs("colspan", "rowspan").Matching(bluemonday.Integer).OnElements("td", "th")
	p.AllowAttrs("start").Matching(bluemonday.Integer).OnElements("ol")
	p.AllowAttrs("open").OnElements("details")
	p.AllowAttrs("title").OnElements("abbr", "a")
	// Task lists are disabled checkboxes; no other input passes.
	p.AllowAttrs("type").Matching(regexp.MustCompile(`^checkbox$`)).OnElements("input")
	p.AllowAttrs("checked", "disabled").OnElements("input")
	// Only the highlighter's token classes, one per span.
	p.AllowAttrs("class").Matching(regexp.MustCompile(`^(` + strings.Join(highlight.Classes(), "|") + `)$`)).OnElements("span")
	p.AllowURLSchemes("http", "https", "mailto")
	p.AllowRelativeURLs(true)
	p.RequireParseableURLs(true)
	return p
}()

// rewrite walks sanitised HTML and settles every link and image: absolute
// ones stay, relative ones go through o, and what o refuses becomes text
// (a link) or disappears (an image).
func rewrite(clean []byte, o Options) string {
	root := &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"}
	nodes, err := html.ParseFragment(bytes.NewReader(clean), root)
	if err != nil {
		return template.HTMLEscapeString(string(clean))
	}
	for _, n := range nodes {
		root.AppendChild(n)
	}
	// Collected first: the tree changes while links are unwrapped.
	var links, images []*html.Node
	for n := range root.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		if level := headings[n.DataAtom]; level > 0 && o.TopHeading > 1 {
			to := min(level+o.TopHeading-1, 6)
			n.DataAtom, n.Data = headingAtoms[to], headingAtoms[to].String()
		}
		switch n.DataAtom {
		case atom.A:
			links = append(links, n)
		case atom.Img:
			images = append(images, n)
		default:
		}
	}
	for _, a := range links {
		href, ok := attr(a, "href")
		target, relative := linkTarget(href)
		switch {
		case !ok:
			unwrap(a)
		case !relative:
			setAttr(a, "rel", "noopener noreferrer")
		case target == "" || o.Link == nil:
			unwrap(a)
		default:
			if to := o.Link(target); to != "" {
				setAttr(a, "href", to)
				setAttr(a, "rel", "noopener noreferrer")
			} else {
				unwrap(a)
			}
		}
	}
	for _, img := range images {
		src, ok := attr(img, "src")
		target, relative := relativeTarget(src)
		switch {
		case !ok:
			img.Parent.RemoveChild(img)
		case !relative:
			setAttr(img, "loading", "lazy")
		case target == "" || o.Image == nil:
			img.Parent.RemoveChild(img)
		default:
			if to := o.Image(target); to != "" {
				setAttr(img, "src", to)
				setAttr(img, "loading", "lazy")
			} else {
				img.Parent.RemoveChild(img)
			}
		}
	}
	var out strings.Builder
	for c := root.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&out, c); err != nil {
			return template.HTMLEscapeString(string(clean))
		}
	}
	return out.String()
}

// headings maps a heading element to its level, and headingAtoms back.
var (
	headings     = map[atom.Atom]int{atom.H1: 1, atom.H2: 2, atom.H3: 3, atom.H4: 4, atom.H5: 5, atom.H6: 6}
	headingAtoms = [7]atom.Atom{0, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6}
)

// relativeTarget tells an absolute reference from a relative one. For a relative
// one it returns the path, cleaned so that it can't leave the directory it
// is relative to; "" for a reference without a path (a fragment).
func relativeTarget(ref string) (target string, relative bool) {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", true
	}
	if u.Scheme != "" || u.Host != "" {
		return "", false
	}
	if u.Path == "" {
		return "", true
	}
	// Cleaned as if rooted, so ".." stops at the top.
	return strings.TrimPrefix(path.Clean("/"+u.Path), "/"), true
}

// linkTarget is relativeTarget for a link: the path is cleaned but not
// confined, so a leading "/" or ".." stays.
func linkTarget(ref string) (target string, relative bool) {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", true
	}
	if u.Scheme != "" || u.Host != "" {
		return "", false
	}
	if u.Path == "" {
		return "", true
	}
	return path.Clean(u.Path), true
}

func attr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

func setAttr(n *html.Node, key, val string) {
	if i := slices.IndexFunc(n.Attr, func(a html.Attribute) bool { return a.Key == key }); i >= 0 {
		n.Attr[i].Val = val
		return
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

// unwrap replaces an element with its children.
func unwrap(n *html.Node) {
	for c := n.FirstChild; c != nil; c = n.FirstChild {
		n.RemoveChild(c)
		n.Parent.InsertBefore(c, n)
	}
	n.Parent.RemoveChild(n)
}
