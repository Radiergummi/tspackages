package maven

import (
	"slices"
	"strings"
	"testing"

	"github.com/radiergummi/tspackages/internal/highlight"
)

// The setup guide is a sequence: the client is pointed at the registry
// before anything else, and every block that names the registry takes the
// host from the request.
func TestGuideSteps(t *testing.T) {
	sec := StatusSection(nil)
	var titles []string
	for _, s := range sec.Guide {
		titles = append(titles, s.Title)
		if s.Title == "" {
			t.Error("a step has no title")
		}
		for _, c := range s.Code {
			if strings.Contains(c.Text, "ts.net") || strings.Contains(c.Text, "localhost") {
				t.Errorf("step %q names a fixed host: %s", s.Title, c.Text)
			}
			if len(s.Code) > 1 && c.Label == "" {
				t.Errorf("step %q has several blocks but one has no label", s.Title)
			}
			// A block for a file names its language, and that language
			// is one the highlighter knows.
			if c.File != "" && !strings.Contains(string(highlight.HTML(c.Lang, c.Text)), "<span") {
				t.Errorf("step %q: the %s block (lang %q) is not highlighted", s.Title, c.File, c.Lang)
			}
		}
	}
	if want := []string{"Point Maven or Gradle at this registry", "Add a package", "Publish a package", "Resolve Gradle plugins", "Use it in CI"}; !slices.Equal(titles, want) {
		t.Errorf("steps %q, want %q", titles, want)
	}
	if len(sec.Guide) == 0 || len(sec.Guide[0].Code) == 0 {
		t.Fatal("the first step has nothing to copy")
	}
	for _, c := range sec.Guide[0].Code {
		if !strings.Contains(c.Text, "https://{{host}}/") {
			t.Errorf("the first step does not name the registry by the request host: %s", c.Text)
		}
	}
	if sec.Client == "" || sec.Noun == "" {
		t.Error("the section lacks its client or noun")
	}
	// The guide index shows the language and one sentence on what the
	// guide gets you.
	if sec.Language != "Java and Kotlin" || !strings.Contains(sec.Summary, "Maven") || !strings.HasSuffix(sec.Summary, ".") {
		t.Errorf("language %q, summary %q", sec.Language, sec.Summary)
	}
}
