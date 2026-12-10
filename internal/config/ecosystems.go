package config

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/module"

	"github.com/radiergummi/tspackages/internal/gitmirror"
)

// ecosystemRules is what validation knows about one ecosystem.
type ecosystemRules struct {
	types      []string               // allowed source types
	validClaim func(string) bool      // claim grammar
	hint       string                 // claim grammar hint in errors
	overlap    func(a, b string) bool // some name matches both valid claims
	// readingsOverlap, when set, reports whether a path that has two
	// readings can match one claim in each (maven-metadata.xml).
	readingsOverlap func(a, b string) bool
	// perRepository says unclaimed sources are not competing for the same
	// names (apt registry sources are separate repositories), so they aren't
	// counted.
	perRepository bool
	// source checks ecosystem-only keys of one source; earlier are the
	// sources before it, in order.
	source func(s Source, earlier []Source, opts ValidateOptions, add func(format string, a ...any))
}

var ecosystems = map[string]ecosystemRules{
	"apt": {
		types:         []string{"registry", "storage"},
		validClaim:    func(c string) bool { return aptClaimRe.MatchString(c) },
		hint:          `use "*" or a lowercase name pattern of [a-z0-9+.*-]`,
		overlap:       func(a, b string) bool { return a == "*" || b == "*" || globsOverlap(a, b) },
		perRepository: true,
		source:        aptSource,
	},
	"composer": {
		types:      []string{"git", "storage", "registry"},
		validClaim: func(c string) bool { return validClaim("composer", c) },
		hint:       `use "*" or "<vendor>/<name>" in lowercase [a-z0-9_.*-]`,
		overlap:    func(a, b string) bool { return claimsOverlap("composer", a, b) },
		source:     composerSource,
	},
	"pypi": {
		types:      []string{"git", "storage", "registry", "github"},
		validClaim: func(c string) bool { return validClaim("pypi", c) },
		hint:       `use "*" or a normalised name pattern of [a-z0-9-] and "*"`,
		overlap:    func(a, b string) bool { return claimsOverlap("pypi", a, b) },
		source:     pypiSource,
	},
	"go": {
		types:      []string{"git", "registry"},
		validClaim: ValidGoPattern,
		hint:       `use "*" or "/"-separated segments of [a-z0-9._~-] and "*"`,
		overlap:    goClaimsOverlap,
		source:     goSource,
	},
	"maven": {
		types:      []string{"registry", "storage"},
		validClaim: func(c string) bool { return c == "*" || mavenClaimRe.MatchString(c) },
		hint:       `use "*", "<group>" or "<group>:<artifact>" in lowercase; a group is dotted [a-z0-9_-] segments and may end in ".*"`,
		overlap:    func(a, b string) bool { return a == "*" || b == "*" || mavenOverlap(a, b) },
		readingsOverlap: func(a, b string) bool {
			return mavenReadingsOverlap(a, b) || mavenReadingsOverlap(b, a)
		},
		source: noGitSource("maven"),
	},
	"npm": {
		types:      []string{"registry", "storage"},
		validClaim: func(c string) bool { return validClaim("npm", c) },
		hint:       `use "*", "@<scope>/<name>" or "<name>" in lowercase [a-z0-9._*-]`,
		overlap:    func(a, b string) bool { return claimsOverlap("npm", a, b) },
		source:     noGitSource("npm"),
	},
}

// SupportedEcosystems returns the ecosystems with validation rules, sorted.
func SupportedEcosystems() []string { return slices.Sorted(maps.Keys(ecosystems)) }

func composerSource(s Source, _ []Source, opts ValidateOptions, add func(string, ...any)) {
	if len(s.Modules) > 0 {
		add("modules is only supported on go git sources")
	}
	if len(s.Tags) > 0 {
		add("tags is only supported on pypi git sources")
	}
	if s.Type == "git" {
		if len(s.Remotes) == 0 {
			add("remotes is required")
		}
		checkRemotes(s, s.Remotes, opts, add)
	}
}

func pypiSource(s Source, _ []Source, opts ValidateOptions, add func(string, ...any)) {
	if len(s.Modules) > 0 {
		add("modules is only supported on go git sources")
	}
	if len(s.Tags) > 0 && s.Type != "git" {
		add("tags is only supported on pypi git sources")
	} else {
		validateTags(s, add)
	}
	switch s.Type {
	case "git":
		if len(s.Remotes) == 0 {
			add("remotes is required")
		}
		checkRemotes(s, s.Remotes, opts, add)
		if len(s.Branches) > 0 {
			add("branches are not supported for pypi (Python indexes have no branch versions)")
		}
	case "github":
		githubSource(s, opts, add)
	case "registry":
		if u, err := url.Parse(s.URL); s.URL != "" && err == nil && u.Host != "" &&
			!strings.HasSuffix(strings.TrimSuffix(u.Path, "/"), "/simple") {
			add("url %q must point at a simple index (ending in /simple/)", s.URL)
		}
	}
}

// DefaultGitHubURL is the API of github.com, the default url of a github
// source.
const DefaultGitHubURL = "https://api.github.com/"

// githubDefaultHosts are the hosts a github.com source fetches from.
var githubDefaultHosts = []string{"api.github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com"}

// isGitHubCom reports whether u is the API of github.com.
func isGitHubCom(u *url.URL) bool { return strings.EqualFold(u.Host, "api.github.com") }

// GitHubFetchHosts returns the hosts a github source fetches from and, among
// them, the ones reached over the tailnet. github.com uses its three default
// hosts and no tailnet hosts; GitHub Enterprise Server uses the url host plus
// fetch_hosts, all on the tailnet.
func GitHubFetchHosts(s Source) (fetch, tailnet []string) {
	u, err := url.Parse(s.URL)
	if s.URL == "" || err != nil || isGitHubCom(u) {
		return slices.Clone(githubDefaultHosts), nil
	}
	fetch = append([]string{u.Host}, s.FetchHosts...)
	return fetch, slices.Clone(fetch)
}

// githubSource checks the keys of a pypi github source.
func githubSource(s Source, opts ValidateOptions, add func(string, ...any)) {
	if len(s.Remotes) > 0 {
		add("remotes is only supported on git sources")
	}
	if s.Credentials != nil || len(s.DownloadCredentials) > 0 {
		add("credentials are not supported on github sources")
	}
	for _, k := range []struct {
		key string
		set bool
	}{
		{"branches", len(s.Branches) > 0},
		{"ssh_key", s.SSHKey != ""},
		{"known_hosts", s.KnownHosts != ""},
		{"token", s.Token != ""},
		{"store", s.Store != ""},
	} {
		if k.set {
			add("%s is not supported on github sources", k.key)
		}
	}
	if s.AppID == 0 {
		add("app_id is required")
	}
	if s.InstallationID == 0 {
		add("installation_id is required")
	}
	if !isRSAPrivateKey(s.PrivateKey) {
		add("private_key is not a PEM RSA private key")
	}
	u, err := url.Parse(s.URL)
	switch {
	case err != nil || u.Host == "":
		add("url %q is not a valid URL", s.URL)
	case u.Scheme != "https" && (u.Scheme != "http" || !opts.AllowHTTPUpstreams):
		add("url %q must use https", s.URL)
	case isGitHubCom(u) && len(s.FetchHosts) > 0:
		add("fetch_hosts is only for GitHub Enterprise Server")
	}
}

// isRSAPrivateKey reports whether s holds a PEM PKCS#1 or PKCS#8 RSA private
// key. config can't import githubapp (upstream imports config), so it
// parses the key itself.
func isRSAPrivateKey(s string) bool {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return false
	}
	if _, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return true
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return false
	}
	_, ok := k.(*rsa.PrivateKey)
	return ok
}

// noGitSource checks a source of an ecosystem without git sources: a
// registry url ends in "/", and no git-only key is set.
func noGitSource(eco string) func(Source, []Source, ValidateOptions, func(string, ...any)) {
	return func(s Source, _ []Source, _ ValidateOptions, add func(string, ...any)) {
		if s.Type == "registry" && s.URL != "" && !strings.HasSuffix(s.URL, "/") {
			add("url %q must end in a trailing /", s.URL)
		}
		if len(s.Remotes) > 0 {
			add("remotes is not supported for " + eco)
		}
		if len(s.Branches) > 0 {
			add("branches is not supported for " + eco)
		}
		if len(s.Tags) > 0 {
			add("tags is not supported for " + eco)
		}
		if len(s.Modules) > 0 {
			add("modules is not supported for " + eco)
		}
	}
}

var aptClaimRe = regexp.MustCompile(`^[a-z0-9+.*-]+$`)

// aptSource checks the apt-only keys of one source. A storage claim of only
// "*" is refused because its pin would block every other repository; registry
// sources take no claims (clients pin claimed names) and mirror a fixed set of
// suites, components and architectures verified against a keyring.
func aptSource(s Source, _ []Source, _ ValidateOptions, add func(string, ...any)) {
	noGitSource("apt")(s, nil, ValidateOptions{}, add)
	switch s.Type {
	case "storage":
		if s.Keyring != "" || len(s.Suites) > 0 || len(s.Components) > 0 || len(s.Architectures) > 0 {
			add("keyring, suites, components and architectures are only supported on apt registry sources")
		}
		for _, c := range s.Claims {
			if c != "" && strings.Trim(c, "*") == "" {
				add("%q can't be a storage claim: its pin would block every other repository", c)
			}
		}
	case "registry":
		if len(s.Claims) > 0 {
			add("registry sources take no claims; clients pin claimed names (see /apt/preferences)")
		}
		for _, f := range []struct {
			name  string
			empty bool
		}{
			{"keyring", s.Keyring == ""}, {"suites", len(s.Suites) == 0},
			{"components", len(s.Components) == 0}, {"architectures", len(s.Architectures) == 0},
		} {
			if f.empty {
				add("%s is required", f.name)
			}
		}
		for _, f := range []struct {
			name   string
			values []string
			valid  func(string) bool
		}{
			{"suite", s.Suites, aptSuiteRe.MatchString}, {"component", s.Components, aptSuiteRe.MatchString},
			{"architecture", s.Architectures, aptArchRe.MatchString},
		} {
			for _, v := range f.values {
				if !f.valid(v) {
					add("invalid %s %q", f.name, v)
				}
			}
		}
	}
}

var (
	aptSuiteRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	aptArchRe  = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
)

// checkRemotes runs the remote checks (RemoteKind, no credentials,
// known_hosts for SSH) on remotes.
func checkRemotes(s Source, remotes []string, opts ValidateOptions, add func(string, ...any)) {
	ssh := false
	for _, r := range remotes {
		kind, err := gitmirror.RemoteKind(r, opts.AllowFileRemotes)
		switch {
		case errors.Is(err, gitmirror.ErrRemoteCredentials):
			add("remote must not contain credentials; use token")
		case err != nil:
			add("unsupported remote scheme in %q (use https:// or ssh)", r)
		case kind == "ssh":
			ssh = true
		}
	}
	if ssh && s.KnownHosts == "" {
		add("known_hosts is required for SSH remotes")
	}
	if !s.GitHubApp {
		return
	}
	if s.Token != "" || s.SSHKey != "" {
		add("github_app excludes token and ssh_key")
	}
	// An installation's tokens reach the repositories of its own account.
	owners := map[string]bool{}
	for _, r := range remotes {
		repo := GitHubRepository(r)
		if repo == "" {
			add("github_app: remote %q is not https://github.com/<owner>/<repository>", r)
			continue
		}
		owner, _, _ := strings.Cut(repo, "/")
		owners[strings.ToLower(owner)] = true
	}
	if len(owners) > 1 {
		add("github_app: remotes of more than one owner; an installation reaches one")
	}
}

// goPublicHosts are the hosts whose claims must name an owner: a claim of a
// whole public host would switch off checksum verification for it on every
// client (git claims become GONOSUMDB).
var goPublicHosts = []string{"github.com", "gitlab.com", "bitbucket.org"}

var goSegmentRe = regexp.MustCompile(`^[a-z0-9._~*-]+$`)

// ValidGoPattern reports whether p is a Go claim or rule: "*", or
// "/"-separated non-empty segments of [a-z0-9._~-] and "*". It is
// goproxy.ValidPattern; config keeps its own copy because it can't import
// goproxy.
func ValidGoPattern(p string) bool {
	if p == "*" {
		return true
	}
	return !slices.ContainsFunc(strings.Split(p, "/"), func(seg string) bool { return !goSegmentRe.MatchString(seg) })
}

// goOpen reports whether segs end in a segment that is exactly "*" after at
// least one other segment; such a pattern matches one or more segments there.
func goOpen(segs []string) bool { return len(segs) > 1 && segs[len(segs)-1] == "*" }

// GoMatch reports whether the lowercased module path matches the valid
// pattern. A modules entry serves every major version, so a trailing "/vN"
// (N >= 2, as module.SplitPathVersion splits it; not gopkg.in ".vN") is
// dropped before matching, and a path also matches when the pattern fits the
// path with its suffix: "go.acme.dev/sdk" matches "go.acme.dev/sdk/v2" but
// not "go.acme.dev/sdk/v1" or "go.acme.dev/sdkv2". It is goproxy.Match.
func GoMatch(pattern, p string) bool {
	if pattern == "*" {
		return true
	}
	if goMatchExact(pattern, p) {
		return true
	}
	prefix, major, ok := module.SplitPathVersion(p)
	return ok && strings.HasPrefix(major, "/") && goMatchExact(pattern, prefix)
}

func goMatchExact(pattern, p string) bool {
	ps, xs := strings.Split(pattern, "/"), strings.Split(p, "/")
	if goOpen(ps) {
		n := len(ps)
		if len(xs) < n {
			return false
		}
		ps, xs = ps[:n-1], xs[:n-1]
	}
	if len(ps) != len(xs) {
		return false
	}
	for i := range ps {
		if ok, err := path.Match(ps[i], xs[i]); err != nil || !ok {
			return false
		}
	}
	return true
}

// goClaimsOverlap reports whether some module path matches both valid
// claims. It mirrors GoMatch: claims overlap as written, or when one of them
// extended by a "/vN" segment overlaps the other. Claims ending in "/*"
// already cover the suffix and are not extended. It is conservative: it may
// report an overlap no real path has.
func goClaimsOverlap(a, b string) bool {
	if goOverlapExact(a, b) {
		return true
	}
	ext := func(c string) bool { return c != "*" && !goOpen(strings.Split(c, "/")) }
	return ext(a) && goOverlapExact(a+"/v*", b) || ext(b) && goOverlapExact(a, b+"/v*")
}

func goOverlapExact(a, b string) bool {
	if a == "*" || b == "*" {
		return true
	}
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	ao, bo := goOpen(as), goOpen(bs)
	prefixes := func(n int) bool {
		for i := range n {
			if !globsOverlap(as[i], bs[i]) {
				return false
			}
		}
		return true
	}
	switch {
	case ao && bo:
		return prefixes(min(len(as), len(bs)) - 1)
	case ao:
		return len(bs) >= len(as) && prefixes(len(as)-1)
	case bo:
		return len(as) >= len(bs) && prefixes(len(bs)-1)
	}
	return len(as) == len(bs) && prefixes(len(as))
}

// goGitClaimProblem returns why a git claim or module key would disable
// checksum verification too widely, or "".
func goGitClaimProblem(c string) string {
	segs := strings.Split(c, "/")
	switch {
	case c == "*":
		return "covers every module"
	case strings.Contains(segs[0], "*"):
		return "has a wildcard in the host"
	case slices.Contains(goPublicHosts, segs[0]) && (len(segs) < 2 || strings.Contains(segs[1], "*")):
		return "must name the owner under " + segs[0]
	}
	return ""
}

// GoHostWideClaims returns s's claims that cover one whole host
// ("<host>/*"), for the startup warning.
func GoHostWideClaims(s Source) []string {
	var out []string
	for _, c := range s.Claims {
		if segs := strings.Split(c, "/"); len(segs) == 2 && segs[1] == "*" && ValidGoPattern(c) && goGitClaimProblem(c) == "" {
			out = append(out, c)
		}
	}
	return out
}

func goSource(s Source, earlier []Source, opts ValidateOptions, add func(string, ...any)) {
	if len(s.Tags) > 0 {
		add("tags is only supported on pypi git sources")
	}
	if s.Type == "registry" {
		if u, err := url.Parse("https://sum.golang.org/"); err == nil && !HostAllowed(s.FetchHosts, u) {
			add("fetch_hosts must contain sum.golang.org: the checksum database verifier fetches through this source")
		}
		if len(s.Modules) > 0 {
			add("modules is only supported on go git sources")
		}
		if len(s.Branches) > 0 {
			add("branches is only supported on go git sources")
		}
		return
	}
	if len(s.Remotes) > 0 {
		add("remotes is not used by go sources; list modules")
	}
	if len(s.Claims) == 0 {
		add("claims are required for go git sources")
	}
	if len(s.Modules) == 0 {
		add("modules is required")
	}
	for _, c := range s.Claims {
		if !ValidGoPattern(c) {
			continue // reported as an invalid claim
		}
		if why := goGitClaimProblem(c); why != "" {
			add("claim %q %s; a git claim becomes GONOSUMDB on every client", c, why)
		}
		for _, e := range earlier {
			if e.Type != "registry" {
				continue
			}
			if i := slices.IndexFunc(e.Claims, func(ec string) bool { return ValidGoPattern(ec) && goClaimsOverlap(c, ec) }); i >= 0 {
				add("claim %q overlaps claim %q of earlier registry source %q; list the git source first", c, e.Claims[i], e.Name)
			}
		}
	}
	var remotes []string
	for _, key := range slices.Sorted(maps.Keys(s.Modules)) {
		m := s.Modules[key]
		if !slices.Contains(remotes, m.Remote) {
			remotes = append(remotes, m.Remote)
		}
		if err := module.CheckPath(key); err != nil {
			add("modules: %v", err)
			continue
		}
		if _, major, ok := module.SplitPathVersion(key); !ok || major != "" {
			add("modules: %q must not end in a major-version suffix (/vN or .vN); an entry serves every major version", key)
		}
		if strings.HasPrefix(key, "gopkg.in/") {
			add("modules: %q is not supported (gopkg.in paths use .vN)", key)
		}
		if why := goGitClaimProblem(strings.ToLower(key)); why != "" {
			add("modules: key %q %s", key, why)
		}
		if !slices.ContainsFunc(s.Claims, func(c string) bool { return ValidGoPattern(c) && GoMatch(c, strings.ToLower(key)) }) {
			add("modules: %q is matched by no claim of this source", key)
		}
		switch d := m.Dir; {
		case d == ".":
			add("modules: dir %q of %q: leave dir out for a module at the repository root", d, key)
		case d != "" && (path.IsAbs(d) || path.Clean(d) != d || d == ".." || strings.HasPrefix(d, "../")):
			add("modules: dir %q of %q must be a clean relative path", d, key)
		}
	}
	checkRemotes(s, remotes, opts, add)
}
