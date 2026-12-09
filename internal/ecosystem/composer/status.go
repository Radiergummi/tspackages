package composer

import (
	"html/template"

	"github.com/radiergummi/tspackages/internal/metrics"
	"github.com/radiergummi/tspackages/internal/pins"
	"github.com/radiergummi/tspackages/internal/web"
)

// StatusSection is Composer's part of the pages. Nil conflicts or
// changed report nothing; a nil movedPackage hides moved tags. The tables for
// name conflicts and changed archives are part of this section, so they are
// absent from the page when Composer isn't mounted.
func StatusSection(conflicts func() []Conflict, changed func() []ChangedDist, movedPackage func(pins.MovedTag) string) web.Section {
	return web.Section{
		Ecosystem: "composer",
		Title:     "Composer",
		Match:     Match,
		Use:       Use,
		Client:    "Composer",
		Noun:      "package",
		Language:  "PHP",
		Summary:   "Install and publish private PHP packages with Composer, without an auth.json.",
		Guide: []web.Step{
			{
				Title: "Point Composer at this registry",
				Intro: template.HTML("Add the registry to <code>composer.json</code> and switch Packagist off, so every name resolves here. No <code>auth.json</code> is needed."),
				Code: []web.Code{{File: "composer.json", Lang: "json", Text: "{\n" +
					"  \"repositories\": [\n" +
					"    {\"type\": \"composer\", \"url\": \"https://{{host}}/composer\"},\n" +
					"    {\"packagist.org\": false}\n" +
					"  ]\n" +
					"}"}},
			},
			{
				Title: "Add a package",
				Code:  []web.Code{{Text: "composer require <vendor>/<name>"}},
			},
			{
				Title: "Publish a package",
				Intro: template.HTML("A package built from a git repository needs no upload: tag a commit. Otherwise upload a zip of the package. The version comes from the URL, the name must match the <code>composer.json</code> inside the zip, and a published version can't be replaced."),
				Code:  []web.Code{{Text: "curl -fT pkg.zip https://{{host}}/composer/upload/<vendor>/<name>/<version>"}},
			},
			{Title: "Use it in CI", Intro: web.CIIntro},
		},
		MovedPackage: movedPackage,
		Tables: []web.Table{
			{
				Title:   "Package name conflicts",
				Intro:   "These names are declared by several remotes and are not served.",
				Empty:   "None.",
				Level:   2,
				Columns: []string{"Package", "Remotes"},
				Rows: func() []web.Row {
					if conflicts == nil {
						return nil
					}
					var rows []web.Row
					for _, c := range conflicts() {
						remotes := make([]string, len(c.Remotes))
						for i, r := range c.Remotes {
							remotes[i] = metrics.RedactRemote(r)
						}
						rows = append(rows, web.Row{
							Packages: []string{c.Package},
							Cells:    []web.Cell{{Lines: []string{c.Package}}, {Lines: remotes}},
						})
					}
					return rows
				},
			},
			{
				Title:   "Changed archives",
				Intro:   "These upstream archives changed after first being seen for the same version and reference. The new archive is served.",
				Empty:   "None.",
				Level:   2,
				Columns: []string{"Source", "Package", "Version", "Reference", "First sha256", "Seen sha256"},
				Rows: func() []web.Row {
					if changed == nil {
						return nil
					}
					var rows []web.Row
					for _, c := range changed() {
						rows = append(rows, web.Row{
							Packages: []string{c.Package},
							Cells: []web.Cell{
								{Lines: []string{c.Source}}, {Lines: []string{c.Package}}, {Lines: []string{c.Version}},
								{Lines: []string{c.Reference}, Code: true}, {Lines: []string{c.Pinned}, Code: true}, {Lines: []string{c.Seen}, Code: true},
							},
						})
					}
					return rows
				},
			},
		},
	}
}
