// Package highlight turns source text into HTML with a class per token, for
// the web interface's code blocks. It never emits styles: the stylesheet
// gives the classes their colours.
package highlight

import (
	"html/template"
	"slices"
	"strings"
	"time"

	"github.com/alecthomas/chroma/v2"
	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
)

// MaxBytes is the largest text HTML highlights; longer text stays plain.
const MaxBytes = 64 << 10

// budget bounds the time spent lexing one text. chroma bounds a single
// regular-expression match on its own, so a text takes at most budget plus
// one such match.
const budget = 500 * time.Millisecond

var formatter = chromahtml.New(chromahtml.WithClasses(true), chromahtml.PreventSurroundingPre(true))

// HTML returns text as HTML for the inside of a <code> element: spans with
// chroma's token classes when lang is the name or an alias of a lexer and
// text is at most MaxBytes, the escaped text otherwise. It never emits a
// style attribute and never guesses a language.
func HTML(lang, text string) template.HTML {
	if h, ok := highlighted(lang, text); ok {
		return template.HTML(h) //nolint:gosec // chroma's formatter escapes every token and emits only class attributes
	}
	return template.HTML(template.HTMLEscapeString(text)) //nolint:gosec // escaped on this line
}

func highlighted(lang, text string) (string, bool) {
	if lang == "" || len(text) > MaxBytes {
		return "", false
	}
	lexer := lexers.Get(lang)
	if lexer == nil || !named(lexer.Config(), lang) {
		return "", false
	}
	next, err := chroma.Coalesce(lexer).Tokenise(nil, text)
	if err != nil {
		return "", false
	}
	var tokens []chroma.Token
	for deadline := time.Now().Add(budget); ; {
		t := next()
		if t == chroma.EOF {
			break
		}
		if time.Now().After(deadline) {
			return "", false
		}
		tokens = append(tokens, t)
	}
	// Some lexers end the text with a newline it didn't have.
	if n := len(tokens); n > 0 && !strings.HasSuffix(text, "\n") && strings.HasSuffix(tokens[n-1].Value, "\n") {
		tokens[n-1].Value = strings.TrimSuffix(tokens[n-1].Value, "\n")
	}
	var b strings.Builder
	if err := formatter.Format(&b, styles.Fallback, chroma.Literator(tokens...)); err != nil {
		return "", false
	}
	return b.String(), strings.Contains(b.String(), "<span")
}

// named reports whether lang is the lexer's name or one of its aliases.
// lexers.Get also matches file names, which would be a guess.
func named(c *chroma.Config, lang string) bool {
	return strings.EqualFold(c.Name, lang) || slices.ContainsFunc(c.Aliases, func(a string) bool { return strings.EqualFold(a, lang) })
}

// Classes are the token class names HTML can emit, sorted.
func Classes() []string {
	var out []string
	for _, class := range chroma.StandardTypes {
		if class != "" {
			out = append(out, class)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
