package maven

import (
	"html/template"
	"strings"
	"time"

	"github.com/radiergummi/tspackages/internal/web"
)

// StatusSection is Maven's part of the pages. A nil changed reports
// nothing.
func StatusSection(changed func() []ChangedFile) web.Section {
	return web.Section{
		Ecosystem: "maven",
		Title:     "Maven",
		Match: func(pattern, name string) bool {
			group, artifact, _ := strings.Cut(name, ":")
			return Match(pattern, Coords{Group: group, Artifact: artifact})
		},
		Client:   "Maven and Gradle",
		Use:      Use,
		Noun:     "package",
		Language: "Java and Kotlin",
		Summary:  "Resolve and deploy private artifacts with Maven and Gradle, without a server entry or credentials.",
		Guide: []web.Step{
			{
				Title: "Point Maven or Gradle at this registry",
				Intro: template.HTML("The registry has to be the only repository: both clients try the next repository after a 403. No <code>&lt;server&gt;</code> entry and no <code>credentials</code> block is needed. In Maven the mirror covers everything, and the profile enables snapshots on it."),
				Code: []web.Code{
					{Label: "Maven", File: "~/.m2/settings.xml", Lang: "xml", Text: "<settings>\n" +
						"  <mirrors>\n" +
						"    <mirror>\n" +
						"      <id>tspackages</id>\n" +
						"      <mirrorOf>*</mirrorOf>\n" +
						"      <url>https://{{host}}/maven/</url>\n" +
						"    </mirror>\n" +
						"  </mirrors>\n" +
						"  <profiles>\n" +
						"    <profile>\n" +
						"      <id>tspackages</id>\n" +
						"      <repositories>\n" +
						"        <repository>\n" +
						"          <id>tspackages</id>\n" +
						"          <url>https://{{host}}/maven/</url>\n" +
						"          <snapshots><enabled>true</enabled></snapshots>\n" +
						"        </repository>\n" +
						"      </repositories>\n" +
						"    </profile>\n" +
						"  </profiles>\n" +
						"  <activeProfiles>\n" +
						"    <activeProfile>tspackages</activeProfile>\n" +
						"  </activeProfiles>\n" +
						"</settings>"},
					{Label: "Gradle", File: "build.gradle.kts", Lang: "kotlin", Text: "repositories {\n" +
						"    maven { url = uri(\"https://{{host}}/maven/\") }\n" +
						"}"},
				},
			},
			{
				Title: "Add a package",
				Code: []web.Code{
					{Label: "Maven", File: "pom.xml", Lang: "xml", Text: "<dependency>\n" +
						"  <groupId>com.example</groupId>\n" +
						"  <artifactId>library</artifactId>\n" +
						"  <version>1.0.0</version>\n" +
						"</dependency>"},
					{Label: "Gradle", File: "build.gradle.kts", Lang: "kotlin", Text: "dependencies {\n" +
						"    implementation(\"com.example:library:1.0.0\")\n" +
						"}"},
				},
			},
			{
				Title: "Publish a package",
				Intro: template.HTML("Name the registry as the deploy target, then run <code>mvn deploy</code> or <code>gradle publish</code>. Release files can't be replaced once deployed."),
				Code: []web.Code{
					{Label: "Maven", File: "pom.xml", Lang: "xml", Text: "<distributionManagement>\n" +
						"  <repository>\n" +
						"    <id>tspackages</id>\n" +
						"    <url>https://{{host}}/maven/</url>\n" +
						"  </repository>\n" +
						"  <snapshotRepository>\n" +
						"    <id>tspackages</id>\n" +
						"    <url>https://{{host}}/maven/</url>\n" +
						"  </snapshotRepository>\n" +
						"</distributionManagement>"},
					{Label: "Gradle", File: "build.gradle.kts", Lang: "kotlin", Text: "publishing {\n" +
						"    repositories {\n" +
						"        maven { url = uri(\"https://{{host}}/maven/\") }\n" +
						"    }\n" +
						"}"},
				},
			},
			{
				Title: "Resolve Gradle plugins",
				Intro: template.HTML("Plugins resolve through the Gradle plugin portal, so keep it and send your own groups to this registry only. Replace <code>com.example</code> with your group."),
				Code: []web.Code{{File: "settings.gradle.kts", Lang: "kotlin", Text: "pluginManagement {\n" +
					"    repositories {\n" +
					"        exclusiveContent {\n" +
					"            forRepository { maven { url = uri(\"https://{{host}}/maven/\") } }\n" +
					"            filter { includeGroupByRegex(\"com\\\\.example(\\\\..*)?\") }\n" +
					"        }\n" +
					"        gradlePluginPortal()\n" +
					"    }\n" +
					"}"}},
			},
			{
				Title: "Use it in CI",
				Intro: web.CIIntro + " A deploy reads as well as writes: both clients fetch the metadata before they upload, so the runner's tag needs a read and a write rule for its own packages.",
			},
		},
		Tables: []web.Table{
			{
				Title:   "Changed artifacts",
				Intro:   "These upstream files changed after first being seen for the same version. The new file is served.",
				Empty:   "None.",
				Level:   3,
				Columns: []string{"Package", "Version", "File", "Source", "First sha256", "Now sha256", "Seen"},
				Rows: func() []web.Row {
					if changed == nil {
						return nil
					}
					var rows []web.Row
					for _, c := range changed() {
						rows = append(rows, web.Row{
							// Rules match lowercased names; c.Package is exact.
							Packages: []string{strings.ToLower(c.Package)},
							Cells: []web.Cell{
								{Lines: []string{c.Package}}, {Lines: []string{c.Version}}, {Lines: []string{c.File}}, {Lines: []string{c.Source}},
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
