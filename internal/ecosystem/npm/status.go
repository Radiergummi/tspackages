package npm

import (
	"html/template"
	"strings"
	"time"

	"github.com/radiergummi/tspackages/internal/web"
)

// StatusSection is npm's part of the pages. A nil changed reports
// nothing.
func StatusSection(changed func() []ChangedTarball) web.Section {
	const npmrc = "registry=https://{{host}}/npm/\n//{{host}}/npm/:_authToken=tailscale"
	return web.Section{
		Ecosystem: "npm",
		Title:     "npm",
		Match:     Match,
		Use:       Use,
		Client:    "npm and pnpm",
		Noun:      "package",
		Language:  "JavaScript",
		Summary:   "Install and publish private npm packages with npm and pnpm, without a registry login.",
		Guide: []web.Step{
			{
				Title: "Point npm or pnpm at this registry",
				Intro: template.HTML("Both read the project's <code>.npmrc</code>, or the one in your home directory. The token is a placeholder: npm won't publish without one, and the registry ignores it. Don't add <code>@scope:registry=</code> lines that point elsewhere. Lockfiles written against registry.npmjs.org install unchanged."),
				Code:  []web.Code{{File: ".npmrc", Lang: "ini", Text: npmrc}},
			},
			{
				Title: "Add a package",
				Code: []web.Code{
					{Label: "npm", Text: "npm install <name>"},
					{Label: "pnpm", Text: "pnpm add <name>"},
				},
			},
			{
				Title: "Publish a package",
				Intro: template.HTML("Set the registry in <code>package.json</code>, so a publish from a machine with another configuration can't go to registry.npmjs.org. Then run <code>npm publish</code> or <code>pnpm publish</code>. A published version can't be replaced."),
				Code:  []web.Code{{File: "package.json", Lang: "json", Text: "\"publishConfig\": {\"registry\": \"https://{{host}}/npm/\"}"}},
			},
			{Title: "Use it in CI", Intro: web.CIIntro},
		},
		Tables: []web.Table{
			{
				Title:   "Changed tarballs",
				Intro:   "These upstream tarballs changed after first being seen for the same version. The new tarball is served.",
				Empty:   "None.",
				Level:   3,
				Columns: []string{"Package", "Version", "Source", "First sha256", "Now sha256", "Seen"},
				Rows: func() []web.Row {
					if changed == nil {
						return nil
					}
					var rows []web.Row
					for _, c := range changed() {
						rows = append(rows, web.Row{
							// Rules match normalised names; c.Package is exact.
							Packages: []string{strings.ToLower(c.Package)},
							Cells: []web.Cell{
								{Lines: []string{c.Package}}, {Lines: []string{c.Version}}, {Lines: []string{c.Source}},
								{Lines: []string{c.FirstSHA256}, Code: true}, {Lines: []string{c.NowSHA256}, Code: true},
								{Lines: []string{c.Seen.UTC().Format(time.RFC3339)}},
							},
						})
					}
					return rows
				},
			},
		},
	}
}
