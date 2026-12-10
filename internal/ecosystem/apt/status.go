package apt

import (
	"html/template"
	"path"
	"strings"

	"github.com/radiergummi/tspackages/internal/web"
)

// StatusSection is apt's part of the pages: a setup guide with one deb822
// stanza per source, storage sources (names in storage) first, then registry
// sources with their configured suites and components. A nil signer hides
// the key download and fingerprint; a nil changed reports nothing.
func StatusSection(storage []string, registry []RegistryStanza, signer *Signer, changed func() []ChangedFile) web.Section {
	return web.Section{
		Ecosystem: "apt",
		Title:     "apt",
		Match:     Match,
		Client:    "apt",
		Use:       Use,
		Noun:      "package",
		Language:  "Debian and Ubuntu",
		Summary:   "Install private Debian packages with apt and upload them with curl, without credentials.",
		Guide:     guide(storage, registry, signer),
		Tables: []web.Table{
			{
				Title:   "Changed artifacts",
				Intro:   "These upstream files changed after first being seen. The new file is served.",
				Empty:   "None.",
				Level:   3,
				Columns: []string{"Package", "File", "Source", "First sha256", "Now sha256"},
				Rows: func() []web.Row {
					if changed == nil {
						return nil
					}
					var rows []web.Row
					for _, c := range changed() {
						file := path.Base(c.Path)
						pkg := c.Package
						rows = append(rows, web.Row{
							Packages: []string{pkg},
							Cells: []web.Cell{
								{Lines: []string{pkg}}, {Lines: []string{file}}, {Lines: []string{c.Source}},
								{Lines: []string{c.First}, Code: true}, {Lines: []string{c.Now}, Code: true},
							},
						})
					}
					return rows
				},
			},
		},
	}
}

// Use is the command that installs version of a package.
func Use(name, version string) []web.Code {
	return []web.Code{{Text: "sudo apt install " + name + "=" + version}}
}

func guide(storage []string, registry []RegistryStanza, signer *Signer) []web.Step {
	var stanzas []string
	for _, s := range storage {
		stanzas = append(stanzas, "Types: deb\n"+
			"URIs: https://{{host}}/apt/"+s+"/\n"+
			"Suites: <suite>\n"+
			"Components: <component>\n"+
			"Signed-By: /etc/apt/keyrings/tspackages.asc")
	}
	for _, r := range registry {
		stanzas = append(stanzas, "# tspackages serves the upstream's own signed Release: trust its keyring.\n"+
			"Types: deb\n"+
			"URIs: https://{{host}}/apt/"+r.Name+"/\n"+
			"Suites: "+strings.Join(r.Suites, " ")+"\n"+
			"Components: "+strings.Join(r.Components, " ")+"\n"+
			"Signed-By: <upstream-keyring>")
	}
	sourcesIntro := "One stanza per source. Each source is its own repository."
	if len(storage) > 0 {
		sourcesIntro += " Replace <code>&lt;suite&gt;</code> and <code>&lt;component&gt;</code> with those you upload to."
	}
	if len(registry) > 0 {
		sourcesIntro += " For an upstream repository, replace <code>&lt;upstream-keyring&gt;</code> with the path of the upstream's keyring (Debian's is <code>/usr/share/keyrings/debian-archive-keyring.gpg</code>), not the registry's key."
	}

	var steps []web.Step
	if signer != nil {
		steps = append(steps, web.Step{
			Title: "Install the registry's signing key",
			Intro: template.HTML("It signs the repositories this registry generates. Its fingerprint is <code>" + template.HTMLEscapeString(signer.Fingerprint()) + "</code>."), //nolint:gosec // server-side strings; the fingerprint is escaped
			Code:  []web.Code{{Text: "sudo curl -fsSL https://{{host}}/apt/key.asc -o /etc/apt/keyrings/tspackages.asc"}},
		})
	}
	steps = append(steps,
		web.Step{
			Title: "Install the pins",
			Intro: "apt merges the versions of every repository it knows. The pins keep each private name to the source that claims it. Without this file a client is not protected against a claimed name being shadowed by another repository.",
			Code:  []web.Code{{Text: "sudo curl -fsSL https://{{host}}/apt/preferences -o /etc/apt/preferences.d/tspackages.pref"}},
		},
		web.Step{
			Title: "Point apt at this registry",
			Intro: template.HTML(sourcesIntro), //nolint:gosec // built from constants above
			Code:  []web.Code{{File: "/etc/apt/sources.list.d/tspackages.sources", Lang: "yaml", Text: strings.Join(stanzas, "\n\n")}},
		},
		web.Step{
			Title: "Add a package",
			Code:  []web.Code{{Text: "sudo apt update\nsudo apt install acme-tool"}},
		},
	)
	if len(storage) > 0 {
		steps = append(steps, web.Step{
			Title: "Publish a package",
			Intro: "Upload the <code>.deb</code> to a suite and component. A file can't be replaced once uploaded.",
			Code:  []web.Code{{Text: "curl -fT acme-tool_1.0_amd64.deb https://{{host}}/apt/" + storage[0] + "/<suite>/<component>/"}},
		})
	}
	steps = append(steps, web.Step{Title: "Use it in CI", Intro: web.CIIntro})
	return steps
}

// RegistryStanza is what the setup guide shows for one registry source.
type RegistryStanza struct {
	Name               string
	Suites, Components []string
}
