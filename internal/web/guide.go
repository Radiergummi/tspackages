package web

import (
	"html/template"
	"strings"
)

// Code is one block of text to copy. "{{host}}" in Text is replaced with
// the request host before the text is escaped.
type Code struct {
	Label string // variant name ("npm", "pnpm", "Maven", "Gradle"); "" when a step has one block
	File  string // the file Text belongs in ("composer.json"); "" = a shell command
	Lang  string // highlighting language, a name internal/highlight knows ("json"); "" = plain
	Text  string
}

// Step is one step of a setup guide. Intro is trusted HTML and must be built
// only from server-side strings, never request data.
type Step struct {
	Title string
	Intro template.HTML
	Code  []Code
}

// withHost returns the steps with the request host in every code block.
func withHost(steps []Step, host string) []Step {
	out := make([]Step, len(steps))
	for i, s := range steps {
		out[i] = Step{Title: s.Title, Intro: s.Intro, Code: codeWithHost(s.Code, host)}
	}
	return out
}

func codeWithHost(code []Code, host string) []Code {
	out := make([]Code, len(code))
	for i, c := range code {
		c.Text = strings.ReplaceAll(c.Text, "{{host}}", host)
		out[i] = c
	}
	return out
}

// CIIntro opens every guide's CI step: what a runner needs before the
// earlier steps work on it.
const CIIntro template.HTML = "The runner has to be on the tailnet, under a tag that the tailnet policy grants rules for what it reads and publishes. " +
	"The steps above then work unchanged, and the job needs no secret for this registry."
