package server

import (
	"testing"

	"github.com/radiergummi/tspackages/internal/config"
	"github.com/radiergummi/tspackages/internal/ecosystem/composer"
)

func TestShadowed(t *testing.T) {
	src := func(name, kind string, claims ...string) config.Source {
		return config.Source{Name: name, Type: kind, Claims: claims}
	}
	for _, c := range []struct {
		what    string
		sources []config.Source
		key     string
		want    string
	}{
		{"a claimed registry before the git source", []config.Source{src("mirror", "registry", "acme/*"), src("repos", "git", "acme/*")}, "acme/lib", "mirror"},
		{"the git source first", []config.Source{src("repos", "git", "acme/*"), src("mirror", "registry", "acme/*")}, "acme/lib", ""},
		{"an unclaimed registry before the git source", []config.Source{src("packagist", "registry"), src("repos", "git", "acme/*")}, "acme/lib", ""},
		{"a registry that claims other names", []config.Source{src("mirror", "registry", "other/*"), src("hosted", "storage", "acme/*")}, "acme/lib", ""},
		{"a registry that claims everything", []config.Source{src("mirror", "registry", "*"), src("hosted", "storage", "acme/*")}, "acme/lib", "mirror"},
		{"a key no source claims", []config.Source{src("mirror", "registry", "acme/*"), src("repos", "git", "acme/*")}, "zzz/lib", ""},
		{"the second of two registries", []config.Source{src("one", "registry", "other/*"), src("two", "registry", "acme/lib"), src("repos", "git", "acme/*")}, "acme/lib", "two"},
		{"no sources", nil, "acme/lib", ""},
	} {
		if got := shadowed(config.Ecosystem{Sources: c.sources}, composer.Match)(c.key); got != c.want {
			t.Errorf("%s: shadowed(%q) = %q, want %q", c.what, c.key, got, c.want)
		}
	}
}
