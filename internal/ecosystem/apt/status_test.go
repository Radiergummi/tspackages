package apt_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/radiergummi/tspackages/internal/authz"
	"github.com/radiergummi/tspackages/internal/ecosystem"
	"github.com/radiergummi/tspackages/internal/ecosystem/apt"
	"github.com/radiergummi/tspackages/internal/highlight"
	"github.com/radiergummi/tspackages/internal/identity"
	"github.com/radiergummi/tspackages/internal/testutil"
	"github.com/radiergummi/tspackages/internal/web"
)

type fakeEco struct{}

func (fakeEco) Name() string         { return "apt" }
func (fakeEco) Mount(*http.ServeMux) {}

var _ ecosystem.Ecosystem = fakeEco{}

// statusPage is the status page followed by the setup guide's text, as the
// caller with the read rules sees them.
func statusPage(t *testing.T, signer *apt.Signer, read ...string) string {
	t.Helper()
	return page(t, "/status", signer, read...) + testutil.PageText(page(t, "/setup/apt", signer, read...))
}

func page(t *testing.T, path string, signer *apt.Signer, read ...string) string {
	t.Helper()
	w := web.New(web.Options{
		Hostname:   "fallback",
		Ecosystems: []ecosystem.Ecosystem{fakeEco{}},
		Sections: []web.Section{apt.StatusSection(
			[]string{"hosted"},
			[]apt.RegistryStanza{{Name: "debian", Suites: []string{"bookworm", "bookworm-updates"}, Components: []string{"main"}}},
			signer,
			func() []apt.ChangedFile {
				return []apt.ChangedFile{{Source: "debian", Package: "hello", Path: "pool/main/h/hello/hello_1.0_amd64.deb", First: "aaaa", Now: "bbbb"}}
			})},
	})
	mux := http.NewServeMux()
	w.Mount(mux)
	r := httptest.NewRequest("GET", path, nil)
	r.Host = "pkgs.tail.ts.net"
	r = r.WithContext(identity.WithCaller(r.Context(), identity.Caller{Login: "a@b", Rules: []authz.Rule{{Read: read}}}))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code != 200 {
		t.Fatalf("%s = %d", path, rec.Code)
	}
	return rec.Body.String()
}

func TestStatusSection(t *testing.T) {
	priv, _ := testutil.PGPKey(t, "status")
	signer, err := apt.LoadSigner(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	body := statusPage(t, signer, "apt:hello")
	for _, want := range []string{
		"Without this file a client is not protected against a claimed name being shadowed by another repository.",
		"https://pkgs.tail.ts.net/apt/hosted/", "https://pkgs.tail.ts.net/apt/debian/",
		"Suites: bookworm bookworm-updates", "/etc/apt/keyrings/tspackages.asc",
		"Signed-By: <upstream-keyring>", "Components: <component>", "Components: main", "/apt/preferences",
		"curl -fT acme-tool_1.0_amd64.deb https://pkgs.tail.ts.net/apt/hosted/", signer.Fingerprint(),
		"Changed artifacts", "hello_1.0_amd64.deb", "bbbb",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg") {
		t.Error("the guide names Debian's keyring for every upstream")
	}
	if n := strings.Count(body, "Types: deb"); n != 2 {
		t.Errorf("%d .sources stanzas, want 2", n)
	}
	if strings.Contains(body, "{{host}}") {
		t.Error("host placeholder left in the page")
	}

	if body := statusPage(t, nil, "apt:other"); strings.Contains(body, "hello_1.0_amd64.deb") || strings.Contains(body, "fingerprint") ||
		strings.Contains(body, "apt/key.asc") {
		t.Error("changed row shown without a read rule, or fingerprint or key download without a signer")
	}
}

// The setup guide installs the key and pins before the sources that need
// them, names the registry by the request host, and highlights the
// .sources file. Without a signer there is no key step.
func TestGuideSteps(t *testing.T) {
	priv, _ := testutil.PGPKey(t, "guide")
	signer, err := apt.LoadSigner(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	titles := func(sec web.Section) []string {
		var out []string
		for _, s := range sec.Guide {
			out = append(out, s.Title)
			for _, c := range s.Code {
				if strings.Contains(c.Text, "ts.net") || strings.Contains(c.Text, "localhost") {
					t.Errorf("step %q names a fixed host: %s", s.Title, c.Text)
				}
				if c.File != "" && !strings.Contains(string(highlight.HTML(c.Lang, c.Text)), "<span") {
					t.Errorf("step %q: the %s block (lang %q) is not highlighted", s.Title, c.File, c.Lang)
				}
			}
		}
		return out
	}
	stanza := []apt.RegistryStanza{{Name: "debian", Suites: []string{"bookworm"}, Components: []string{"main"}}}
	got := titles(apt.StatusSection([]string{"hosted"}, stanza, signer, nil))
	if want := []string{"Install the registry's signing key", "Install the pins", "Point apt at this registry", "Add a package", "Publish a package", "Use it in CI"}; !slices.Equal(got, want) {
		t.Errorf("steps %q, want %q", got, want)
	}
	got = titles(apt.StatusSection(nil, stanza, nil, nil))
	if want := []string{"Install the pins", "Point apt at this registry", "Add a package", "Use it in CI"}; !slices.Equal(got, want) {
		t.Errorf("registry only: steps %q, want %q", got, want)
	}
	sec := apt.StatusSection(nil, stanza, nil, nil)
	if sec.Client == "" || sec.Noun == "" || !strings.HasSuffix(sec.Summary, ".") || sec.Language == "" {
		t.Errorf("client %q, noun %q, language %q, summary %q", sec.Client, sec.Noun, sec.Language, sec.Summary)
	}
}

// apt's card on the setup index carries its logo, as every ecosystem's does.
func TestSetupIndexLogo(t *testing.T) {
	body := page(t, "/setup", nil, "apt:hello")
	_, card, ok := strings.Cut(body, `href="/setup/apt"`)
	if card, _, _ = strings.Cut(card, "</a>"); !ok || !strings.Contains(card, `<svg class="logo"`) {
		t.Errorf("apt card lacks a logo:\n%.300s", card)
	}
}
