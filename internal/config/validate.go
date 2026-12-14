package config

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"tailscale.com/tailcfg"
)

// ValidateOptions loosen validation for tests. Configuration never sets them.
type ValidateOptions struct {
	AllowFileRemotes   bool // git remotes may be local paths or file:// URLs
	AllowHTTPUpstreams bool // registry urls may use http
}

// Validate returns every problem found in c, joined with errors.Join.
func Validate(c *Config) error { return ValidateWith(c, ValidateOptions{}) }

// ValidateWith is Validate with test-only loosening.
func ValidateWith(c *Config, opts ValidateOptions) error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if c.Tailscale.StateDir == "" {
		add("tailscale.state_dir is required") // it holds the node and TLS keys
	}
	if s := c.Tailscale.Service; s != "" {
		if tailcfg.ServiceName(s).Validate() != nil {
			add("tailscale.service %q must be svc:<name>, the name a lowercase DNS label", s)
		} else if strings.EqualFold(tailcfg.ServiceName(s).WithoutPrefix(), c.Tailscale.Hostname) {
			// MagicDNS would resolve the node for the Service's name.
			add("tailscale.service %q must not have the node's name (tailscale.hostname)", s)
		}
	}
	errs = append(errs, validateGitHubApp(c)...)
	errs = append(errs, validateStores(&c.Storage)...)
	errs = append(errs, validateStateDir(c)...)
	errs = append(errs, validateWorkDir(c)...)
	errs = append(errs, validateLimits(&c.Limits)...)

	for _, eco := range slices.Sorted(maps.Keys(c.Ecosystems)) {
		e := c.Ecosystems[eco]
		if _, ok := ecosystems[eco]; !ok {
			add("ecosystem %q is not supported yet", eco)
			continue
		}
		errs = append(errs, validateSources(eco, e.Sources, c.Storage.Stores, opts)...)
		switch {
		case eco != "apt" && (e.SigningKey != "" || e.SigningKeyPassphrase != ""):
			add("%s: signing_key is only supported for apt", eco)
		case eco == "apt" && e.SigningKey == "" && slices.ContainsFunc(e.Sources, func(s Source) bool { return s.Type == "storage" }):
			add("apt: signing_key is required for apt storage sources")
		}
	}
	return errors.Join(errs...)
}

func validateStores(s *Storage) []error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	all := s.Named()
	for _, n := range all {
		name, sc := n.Path, n.Config
		switch sc.Driver {
		case "fs":
			if sc.Path == "" {
				add("%s: path is required for the fs driver", name)
			}
		case "s3":
			if sc.Bucket == "" {
				add("%s: bucket is required for the s3 driver", name)
			}
			if (sc.AccessKeyID == "") != (sc.SecretAccessKey == "") {
				add("%s: access_key_id and secret_access_key must be set together", name)
			}
			// Keys are lowercase so they stay unique on case-insensitive stores.
			if sc.Prefix != strings.ToLower(sc.Prefix) {
				add("%s: prefix %q must be lowercase", name, sc.Prefix)
			}
		default:
			add("%s: driver must be fs or s3, got %q", name, sc.Driver)
		}
	}
	for _, n := range all {
		if n.Config.MaxSize < 0 {
			add("%s: max_size must not be negative", n.Path)
		}
	}
	for i := range all {
		for j := i + 1; j < len(all); j++ {
			if overlaps(all[i].Config, all[j].Config) {
				add("%s and %s must not share a location", all[i].Path, all[j].Path)
			}
		}
	}
	return errs
}

func validateWorkDir(c *Config) []error {
	w := c.Storage.WorkDir
	switch {
	case w == "":
		return []error{errors.New("storage.work_dir is required")}
	case !filepath.IsAbs(w):
		return []error{fmt.Errorf("storage.work_dir must be absolute, got %q", w)}
	}
	w = filepath.Clean(w)
	type named struct{ name, path string }
	others := []named{{"tailscale.state_dir", c.Tailscale.StateDir}}
	for _, n := range c.Storage.Named() {
		if n.Config.Driver == "fs" {
			others = append(others, named{n.Path, n.Config.Path})
		}
	}
	var errs []error
	for _, o := range others {
		if o.path == "" {
			continue
		}
		p, err := filepath.Abs(o.path)
		if err != nil {
			continue
		}
		if pathContains(w, p) || pathContains(p, w) {
			errs = append(errs, fmt.Errorf("storage.work_dir and %s must not share a location", o.name))
		}
	}
	return errs
}

// validateStateDir keeps the tsnet node and TLS keys out of every fs store:
// a cache evicting them or a store serving them would be fatal.
func validateStateDir(c *Config) []error {
	if c.Tailscale.StateDir == "" {
		return nil
	}
	sd, err := filepath.Abs(c.Tailscale.StateDir)
	if err != nil {
		return nil
	}
	var errs []error
	for _, n := range c.Storage.Named() {
		if n.Config.Driver != "fs" || n.Config.Path == "" {
			continue
		}
		p, err := filepath.Abs(n.Config.Path)
		if err != nil {
			continue
		}
		if pathContains(sd, p) || pathContains(p, sd) {
			errs = append(errs, fmt.Errorf("%s and tailscale.state_dir must not share a location", n.Path))
		}
	}
	return errs
}

func validateLimits(l *Limits) []error {
	var errs []error
	neg := func(name string, negative bool) {
		if negative {
			errs = append(errs, fmt.Errorf("limits.%s must not be negative", name))
		}
	}
	neg("max_upload_bytes", l.MaxUploadBytes < 0)
	neg("max_decompressed_bytes", l.MaxDecompressedBytes < 0)
	neg("max_archive_entries", l.MaxArchiveEntries < 0)
	neg("max_artifact_bytes", l.MaxArtifactBytes < 0)
	neg("burst", l.Burst < 0)
	rate := func(name string, v float64) {
		if !(v > 0) || math.IsInf(v, 0) {
			errs = append(errs, fmt.Errorf("limits.%s must be a positive number", name))
		}
	}
	rate("requests_per_second", l.RequestsPerSecond)
	rate("upstream_fetches_per_second", l.UpstreamFetchesPerSecond)
	return errs
}

// overlaps reports whether two stores could read or write each other's data.
// Stores with an invalid or incomplete location are skipped; check reports those.
func overlaps(a, b StoreConfig) bool {
	if a.Driver != b.Driver {
		return false
	}
	switch a.Driver {
	case "fs":
		if a.Path == "" || b.Path == "" {
			return false
		}
		pa, errA := filepath.Abs(a.Path)
		pb, errB := filepath.Abs(b.Path)
		if errA != nil || errB != nil {
			return false
		}
		return pathContains(pa, pb) || pathContains(pb, pa)
	case "s3":
		if a.Bucket == "" || a.Bucket != b.Bucket || normEndpoint(a.Endpoint) != normEndpoint(b.Endpoint) {
			return false
		}
		pa, pb := normPrefix(a.Prefix), normPrefix(b.Prefix)
		return strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)
	}
	return false
}

// pathContains reports whether clean absolute path child is parent or below it.
func pathContains(child, parent string) bool {
	if child == parent {
		return true
	}
	if !strings.HasSuffix(parent, string(filepath.Separator)) {
		parent += string(filepath.Separator)
	}
	return strings.HasPrefix(child, parent)
}

func normEndpoint(e string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(e)), "/")
}

// normPrefix returns "" for the bucket root, else a prefix ending in "/".
func normPrefix(p string) string {
	p = strings.Trim(p, "/")
	if p == "" {
		return ""
	}
	return p + "/"
}

func validateSources(eco string, sources []Source, stores map[string]StoreConfig, opts ValidateOptions) []error {
	var errs []error
	seen := map[string]bool{}
	type claim struct {
		pattern, source string
		storage         bool
	}
	var earlier []claim // claims of the sources before s
	unclaimed := 0
	rules := ecosystems[eco]
	for i, s := range sources {
		add := func(format string, a ...any) {
			errs = append(errs, fmt.Errorf("%s source %q: %s", eco, s.Name, fmt.Sprintf(format, a...)))
		}
		if s.Name == "" {
			errs = append(errs, fmt.Errorf("%s: source name is required", eco))
		} else if !sourceNameRe.MatchString(s.Name) {
			add("invalid source name (use [a-z0-9._-], starting with a letter or digit)")
		} else if seen[s.Name] {
			add("duplicate source name")
		}
		seen[s.Name] = true
		for _, c := range s.Claims {
			if !rules.validClaim(c) {
				add("invalid claim %q (%s)", c, rules.hint)
				continue
			}
			// Uploads go to the first claiming source, so a name that an
			// earlier source also claims could never be uploaded here.
			if !hostsNames(s.Type) {
				continue
			}
			for _, e := range earlier {
				if rules.overlap(c, e.pattern) {
					add("claim %q overlaps claim %q of earlier source %q; uploads matching both would never be served (list the storage source first)", c, e.pattern, e.source)
					break
				}
				// A storage source accepts and discards an uploaded
				// maven-metadata.xml; any other source refuses it.
				if !e.storage && rules.readingsOverlap != nil && rules.readingsOverlap(c, e.pattern) {
					add("claim %q and claim %q of earlier source %q both claim some maven-metadata.xml paths, as group and as artifact; deploys of those would fail (list the storage source first)", c, e.pattern, e.source)
					break
				}
			}
		}
		for _, c := range s.Claims {
			if rules.validClaim(c) {
				earlier = append(earlier, claim{c, s.Name, s.Type == "storage"})
			}
		}
		if slices.Contains(rules.types, s.Type) {
			rules.source(s, sources[:i], opts, add)
		}

		if len(s.Claims) == 0 && !hostsNames(s.Type) && !rules.perRepository {
			unclaimed++
		}
		if s.Type != "github" && (s.AppID != 0 || s.InstallationID != 0 || s.PrivateKey != "") {
			add("app_id, installation_id and private_key are only supported on github sources")
		}
		if eco != "apt" && (s.Keyring != "" || len(s.Suites) > 0 || len(s.Components) > 0 || len(s.Architectures) > 0) {
			add("keyring, suites, components and architectures are only supported on apt registry sources")
		}
		if s.MetadataTTL < 0 {
			add("metadata_ttl must not be negative")
		}
		if s.PollInterval < 0 {
			add("poll_interval must not be negative")
		}
		if s.GitHubApp && s.Type != "git" {
			add("github_app: true is only for git sources")
		}
		switch s.Type {
		case "git", "storage", "registry", "github":
			if !slices.Contains(rules.types, s.Type) {
				add("type %q is not supported for %s", s.Type, eco)
				continue
			}
		}
		if hostsNames(s.Type) && len(s.Claims) == 0 {
			errs = append(errs, fmt.Errorf("%s: %s source %q must have claims", eco, s.Type, s.Name))
		}
		switch s.Type {
		case "storage":
			if _, ok := stores[s.Store]; !ok {
				add("unknown store %q", s.Store)
			}
		case "registry":
			if s.URL == "" {
				add("url is required")
			}
			if len(s.FetchHosts) == 0 {
				add("fetch_hosts is required")
			}
			allowed := map[string]bool{}
			for _, h := range s.FetchHosts {
				allowed[h] = true
			}
			if u, err := url.Parse(s.URL); s.URL != "" && (err != nil || u.Host == "") {
				add("url %q is not a valid URL", s.URL)
			} else if s.URL != "" {
				if u.Scheme != "https" && (u.Scheme != "http" || !opts.AllowHTTPUpstreams) {
					add("url %q must use https", s.URL)
				}
				if !HostAllowed(s.FetchHosts, u) {
					add("url host %q is not in fetch_hosts", u.Host)
				}
				if s.Credentials != nil {
					for host := range s.DownloadCredentials {
						if credHost(host) == credHost(u.Host) {
							add("host %q has both credentials and download_credentials", u.Host)
						}
					}
				}
			}
			for host := range s.DownloadCredentials {
				if !allowed[host] {
					add("download_credentials host %q is not in fetch_hosts", host)
				}
			}
			if s.Credentials != nil && s.Credentials.GitHubApp {
				add("credentials: github_app is only for download_credentials")
			}
			for host, cr := range s.DownloadCredentials {
				if !cr.GitHubApp {
					continue
				}
				// Its tokens are GitHub's: sent anywhere else, they would leak.
				if credHost(host) != "api.github.com" {
					add("download_credentials host %q: github_app is only for api.github.com", host)
				}
				if cr.Bearer != "" || cr.Username != "" || cr.Password != "" {
					add("download_credentials host %q: github_app excludes bearer, username and password", host)
				}
			}
		case "git", "github": // checked by the ecosystem's source hook
		default:
			add("type must be git, storage, registry or github, got %q", s.Type)
		}
	}
	if unclaimed > 1 {
		errs = append(errs, fmt.Errorf("%s: at most one unclaimed source is allowed, found %d", eco, unclaimed))
	}
	return errs
}

// hostsNames reports whether a source of type t is where its names live
// (storage, github): it must have claims, and they must not overlap a claim
// of an earlier source.
func hostsNames(t string) bool { return t == "storage" || t == "github" }

// sourceNameRe keeps source names safe as storage key segments, file names
// and URL path segments.
var sourceNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

var (
	claimRe = regexp.MustCompile(`^[a-z0-9_.*-]+/[a-z0-9_.*-]+$`)
	// pypiClaimRe is pypi.ValidPattern's grammar: normalised name characters
	// and "*", with at least one character that is not "*", and "-" only
	// between two non-empty parts, as in every normalised name.
	pypiClaimRe = regexp.MustCompile(`^([a-z0-9*]+(-[a-z0-9*]+)+|\**[a-z0-9][a-z0-9*]*)$`)
	// npmClaimRe is npm.ValidPattern's grammar without the "*" alternative:
	// "@scope/name" or "name" in lowercase [a-z0-9._*-].
	npmClaimRe = regexp.MustCompile(`^(@[a-z0-9._*-]+/[a-z0-9._*-]+|[a-z0-9._*-]+)$`)
	// mavenClaimRe is maven.ValidPattern's grammar without the "*"
	// alternative: a dotted group whose last segment may be "*", then an
	// optional ":<artifact>".
	mavenClaimRe = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*(\.\*)?(:[a-z0-9._*-]+)?$`)
)

// validClaim accepts "*" or a pattern in the ecosystem's normalised name
// grammar (Composer: exactly two lowercase segments), so a claim can never be
// a pattern that matches no name or uses path.Match classes.
func validClaim(eco, c string) bool {
	if c == "*" {
		return true
	}
	if eco == "pypi" {
		return pypiClaimRe.MatchString(c)
	}
	if eco == "npm" {
		return npmClaimRe.MatchString(c)
	}
	return claimRe.MatchString(c)
}

// claimsOverlap reports whether some package name matches both valid claims.
// "*" matches every name; otherwise only "*" is special within a segment (it
// matches any run of characters). Composer claims have two segments, pypi
// claims one, npm claims one or, with a "@scope/" prefix, two.
func claimsOverlap(eco, a, b string) bool {
	if a == "*" || b == "*" {
		return true
	}
	if eco == "pypi" {
		return globsOverlap(a, b)
	}
	if eco == "npm" {
		as, aScoped := strings.CutPrefix(a, "@")
		bs, bScoped := strings.CutPrefix(b, "@")
		if aScoped != bScoped {
			return false
		}
		if !aScoped {
			return globsOverlap(a, b)
		}
		a, b = as, bs
	}
	av, an, _ := strings.Cut(a, "/")
	bv, bn, _ := strings.Cut(b, "/")
	return globsOverlap(av, bv) && globsOverlap(an, bn)
}

// mavenOverlap reports whether some group:artifact matches both valid Maven
// claims: their groups can match a common group and, when both name an
// artifact pattern, so can the artifacts.
func mavenOverlap(a, b string) bool {
	ag, aa, aHas := strings.Cut(a, ":")
	bg, ba, bHas := strings.Cut(b, ":")
	if !mavenGroupsOverlap(ag, bg) {
		return false
	}
	return !aHas || !bHas || globsOverlap(aa, ba)
}

// mavenReadingsOverlap reports whether some maven-metadata.xml path matches
// claim a in its artifact reading ("<g>:<a>") and claim b in its group
// reading ("<g>.<a>", matched by b's group part alone). Neither is "*".
func mavenReadingsOverlap(a, b string) bool {
	ag, aa, ok := strings.Cut(a, ":")
	if !ok {
		aa = "*"
	}
	bg, _, _ := strings.Cut(b, ":")
	return globsOverlap(ag+"."+aa, bg)
}

// mavenGroupsOverlap reports whether some group matches both group patterns:
// literal dotted segments, the last of which may be "*" for one or more
// further segments.
func mavenGroupsOverlap(a, b string) bool {
	ap, aOpen := strings.CutSuffix(a, ".*")
	bp, bOpen := strings.CutSuffix(b, ".*")
	as, bs := strings.Split(ap, "."), strings.Split(bp, ".")
	switch {
	case aOpen && bOpen:
		n := min(len(as), len(bs))
		return slices.Equal(as[:n], bs[:n])
	case aOpen:
		return len(bs) > len(as) && slices.Equal(as, bs[:len(as)])
	case bOpen:
		return len(as) > len(bs) && slices.Equal(bs, as[:len(bs)])
	}
	return slices.Equal(as, bs)
}

// globsOverlap reports whether some string matches both patterns, in which
// "*" matches any run of characters and every other byte is literal.
func globsOverlap(p, q string) bool {
	seen := map[[2]int]bool{} // states already explored, all of them dead ends
	var walk func(i, j int) bool
	walk = func(i, j int) bool {
		if seen[[2]int{i, j}] {
			return false
		}
		seen[[2]int{i, j}] = true
		switch {
		case i == len(p) && j == len(q):
			return true
		case i < len(p) && p[i] == '*':
			// The star matches nothing, or also covers q's next byte or star.
			return walk(i+1, j) || (j < len(q) && walk(i, j+1))
		case j < len(q) && q[j] == '*':
			return walk(i, j+1) || (i < len(p) && walk(i+1, j))
		case i < len(p) && j < len(q) && p[i] == q[j]:
			return walk(i+1, j+1)
		}
		return false
	}
	return walk(0, 0)
}

// credHost normalises a credential host for comparison: lowercase, with the
// https default port dropped.
func credHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(h), ":443")
}

// HostAllowed reports whether u's host is on the allowlist hosts: an entry
// matches the URL's hostname case-insensitively and exactly (no wildcards); an
// entry written as host:port additionally requires that port.
func HostAllowed(hosts []string, u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	hostPort := ""
	if port := u.Port(); port != "" {
		hostPort = net.JoinHostPort(host, port)
	}
	return slices.ContainsFunc(hosts, func(h string) bool {
		h = strings.ToLower(h)
		return h == host || (hostPort != "" && h == hostPort)
	})
}

// validateTags checks a pypi git source's tag mapping: every remote is listed
// in remotes, every pattern is a valid glob, and every entry is "*" alone or
// clean relative paths.
func validateTags(s Source, add func(string, ...any)) {
	for remote, patterns := range s.Tags {
		if !slices.Contains(s.Remotes, remote) {
			add("tags: remote %q is not listed in remotes", remote)
		}
		for pattern, dirs := range patterns {
			if _, err := path.Match(pattern, ""); err != nil {
				add("tags: invalid pattern %q", pattern)
			}
			if slices.Contains(dirs, "*") {
				if len(dirs) != 1 {
					add(`tags: pattern %q lists "*" with other directories`, pattern)
				}
				continue
			}
			for _, d := range dirs {
				if d == "" || path.IsAbs(d) || path.Clean(d) != d || d == ".." || strings.HasPrefix(d, "../") {
					add("tags: directory %q of pattern %q must be a clean relative path", d, pattern)
				}
			}
		}
	}
}

// validateGitHubApp checks the github_app block and that every github_app:
// true has one to use.
func validateGitHubApp(c *Config) []error {
	var errs []error
	if a := c.GitHubApp; a != nil && (a.ClientID == "" || a.InstallationID <= 0 || a.PrivateKey == "") {
		errs = append(errs, errors.New("github_app: client_id, installation_id and private_key are required"))
	}
	if c.GitHubApp != nil {
		return errs
	}
	for _, eco := range slices.Sorted(maps.Keys(c.Ecosystems)) {
		for _, s := range c.Ecosystems[eco].Sources {
			uses := s.GitHubApp
			for _, cr := range s.DownloadCredentials {
				uses = uses || cr.GitHubApp
			}
			if uses {
				errs = append(errs, fmt.Errorf("%s source %q: github_app: true needs the top-level github_app", eco, s.Name))
			}
		}
	}
	return errs
}
