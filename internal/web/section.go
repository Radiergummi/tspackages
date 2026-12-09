package web

import (
	"html/template"
	"strconv"
	"strings"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/pins"
)

// Cell is one table cell: its lines are joined by <br>, and Code wraps each
// in <code>.
type Cell struct {
	Lines []string
	Code  bool
}

// Row is one table row, shown when the caller may read any of its Packages.
// A row without packages is shown to nobody.
type Row struct {
	Packages []string
	Cells    []Cell
}

// Table is a status-page table that lists rows of one ecosystem.
type Table struct {
	Title string
	Intro string // shown above the table when it has rows
	Empty string // shown instead of the table when it has none
	// Level is the heading level: 2 puts the table in the shared part of the
	// page after "Moved tags", 3 under its section's heading.
	Level   int
	Columns []string
	Rows    func() []Row
}

// Section is one ecosystem's part of the pages. It is shown when an
// ecosystem of the same name is mounted.
type Section struct {
	Ecosystem string
	Title     string        // "Composer", "PyPI"
	Client    string        // the clients its guide is for: "Composer", "pip and uv"
	Noun      string        // what it serves, singular: "package", "module"
	Language  string        // the language its packages are for: "PHP"
	Summary   string        // one sentence on what its setup guide gets the reader
	Match     authz.Matcher // matches the ecosystem's package names against capability rules
	Guide     []Step        // the setup guide, in order
	// Catalog lists what the ecosystem's git and storage sources serve; nil:
	// the ecosystem lists nothing.
	Catalog Catalog
	// Key maps a package name to the form capability rules match; nil
	// lowercases it.
	Key func(name string) string
	// Use returns the blocks that add version of a package to a project, one
	// per client; nil shows none.
	Use func(name, version string) []Code
	// Shadowed names a registry source that is asked before the source that
	// serves the package with this key, or ""; nil: none ever is.
	Shadowed func(key string) string
	// MovedPackage names the package a moved tag's remote declares, so the
	// page shows the tag only to callers allowed to read that package. Nil:
	// the ecosystem pins nothing and its moved tags are hidden.
	MovedPackage func(pins.MovedTag) string
	// Tables with Level 2 are shown only while the section is, so a table such
	// as Composer's name conflicts is absent when Composer isn't mounted.
	Tables []Table
}

type (
	sectionView struct {
		Title  string
		Tables []tableView // level 3
	}
	tableView struct {
		ID      string // of the heading that names the table
		Level   int
		Title   string
		Intro   string
		Empty   string
		Columns []string
		Rows    [][]template.HTML
	}
)

// readable reports whether the caller may read any of the packages; an empty
// name is never readable.
func (s Section) readable(c identity.Caller, pkgs []string) bool {
	for _, p := range pkgs {
		if p != "" && authz.Allowed(c.Rules, s.Ecosystem, p, authz.Read, s.Match) {
			return true
		}
	}
	return false
}

func (s Section) view(c identity.Caller) sectionView {
	v := sectionView{Title: s.Title}
	for i, t := range s.Tables {
		if t.Level == 3 {
			v.Tables = append(v.Tables, s.tableView(c, i))
		}
	}
	return v
}

// tableView is the section's i-th table as the caller may see it.
func (s Section) tableView(c identity.Caller, i int) tableView {
	t := s.Tables[i]
	v := tableView{ID: "t-" + s.Ecosystem + "-" + strconv.Itoa(i), Level: t.Level, Title: t.Title, Intro: t.Intro, Empty: t.Empty, Columns: t.Columns}
	if t.Rows == nil {
		return v
	}
	for _, r := range t.Rows() {
		if !s.readable(c, r.Packages) {
			continue
		}
		cells := make([]template.HTML, len(r.Cells))
		for i, cell := range r.Cells {
			cells[i] = cell.html()
		}
		v.Rows = append(v.Rows, cells)
	}
	return v
}

func (c Cell) html() template.HTML {
	parts := make([]string, len(c.Lines))
	for i, l := range c.Lines {
		parts[i] = template.HTMLEscapeString(l)
		if c.Code {
			parts[i] = "<code>" + parts[i] + "</code>"
		}
	}
	return template.HTML(strings.Join(parts, "<br>")) //nolint:gosec // every line is escaped above
}

// mounted returns the sections whose ecosystem is mounted, in display order.
func (w *Web) mounted() []Section {
	names := map[string]bool{}
	for _, e := range w.eco {
		names[e.Name()] = true
	}
	var out []Section
	for _, s := range w.sections {
		if names[s.Ecosystem] {
			out = append(out, s)
		}
	}
	return out
}
