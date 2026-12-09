package server

import (
	"slices"

	"github.com/radiergummi/tspackages/internal/config"
)

// shadowed returns, for an ecosystem's sources, the lookup a section uses to
// warn about a private package: the name of the registry source that claims
// the package's key and is asked before any git or storage source that
// claims it, or "". Clients get that registry's package of the name whenever
// it has one. The answer comes from the config alone; no upstream is asked.
func shadowed(e config.Ecosystem, match func(pattern, key string) bool) func(key string) string {
	return func(key string) string {
		for _, s := range e.Sources {
			if !slices.ContainsFunc(s.Claims, func(pattern string) bool { return match(pattern, key) }) {
				continue
			}
			if s.Type == "registry" {
				return s.Name
			}
			return ""
		}
		return ""
	}
}
