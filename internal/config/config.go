// Package config loads and validates the tspackages configuration file.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Tailscale Tailscale `yaml:"tailscale"`
	// GitHubApp, if set, is the GitHub App whose installation tokens git
	// sources and download_credentials with github_app: true use.
	GitHubApp  *GitHubApp           `yaml:"github_app"`
	Storage    Storage              `yaml:"storage"`
	Limits     Limits               `yaml:"limits"`
	Ecosystems map[string]Ecosystem `yaml:"ecosystems"`

	envRefs []string // names referenced via ${env:}, sorted
}

// EnvRefs returns the environment variables the file referenced via ${env:},
// sorted, so the caller can unset them once the config is in use.
func (c *Config) EnvRefs() []string { return slices.Clone(c.envRefs) }

type Tailscale struct {
	Hostname   string   `yaml:"hostname"`
	StateDir   string   `yaml:"state_dir"`
	Capability string   `yaml:"capability"`
	Tags       []string `yaml:"tags"`
	// Service, if set, is the Tailscale Service (svc:<name>) to serve on
	// instead of the node's own name.
	Service string `yaml:"service"`
}

type StoreConfig struct {
	Driver          string   `yaml:"driver"` // "fs" or "s3"
	Path            string   `yaml:"path"`
	Bucket          string   `yaml:"bucket"`
	Endpoint        string   `yaml:"endpoint"`
	Region          string   `yaml:"region"`
	Prefix          string   `yaml:"prefix"`
	AccessKeyID     string   `yaml:"access_key_id"`
	SecretAccessKey string   `yaml:"secret_access_key"`
	MaxSize         ByteSize `yaml:"max_size"`
}

type Storage struct {
	// WorkDir holds git mirrors and SSH key material; it must be private and
	// separate from every store and the tsnet state dir.
	WorkDir string                 `yaml:"work_dir"`
	Cache   StoreConfig            `yaml:"cache"`
	State   StoreConfig            `yaml:"state"`
	Stores  map[string]StoreConfig `yaml:"stores"`
}

// NamedStore is one configured store.
type NamedStore struct {
	Path   string // "storage.cache", "storage.state" or "storage.stores.<Name>"
	Name   string // key in Storage.Stores; "" for the cache and the state store
	Config StoreConfig
}

// Named lists the cache, the state store and the hosted stores sorted by
// name, in that order.
func (s *Storage) Named() []NamedStore {
	out := []NamedStore{{Path: "storage.cache", Config: s.Cache}, {Path: "storage.state", Config: s.State}}
	for _, name := range slices.Sorted(maps.Keys(s.Stores)) {
		out = append(out, NamedStore{Path: "storage.stores." + name, Name: name, Config: s.Stores[name]})
	}
	return out
}

type Limits struct {
	MaxUploadBytes       ByteSize `yaml:"max_upload_bytes"`
	MaxDecompressedBytes ByteSize `yaml:"max_decompressed_bytes"`
	// MaxArtifactBytes caps an upstream artifact download, which streams
	// through the relay. Composer git-built archives are built in memory and
	// capped at min(MaxArtifactBytes, composer.MaxGitArchiveBytes).
	MaxArtifactBytes         ByteSize `yaml:"max_artifact_bytes"`
	MaxArchiveEntries        int      `yaml:"max_archive_entries"`
	RequestsPerSecond        float64  `yaml:"requests_per_second"`
	Burst                    int      `yaml:"burst"`
	UpstreamFetchesPerSecond float64  `yaml:"upstream_fetches_per_second"`
}

type Ecosystem struct {
	Sources []Source `yaml:"sources"`
	// SigningKey is an armored private key that signs generated apt Release
	// files; SigningKeyPassphrase unlocks it. apt only.
	SigningKey           string `yaml:"signing_key"`
	SigningKeyPassphrase string `yaml:"signing_key_passphrase"`
}

type Source struct {
	Name       string   `yaml:"name"`
	Type       string   `yaml:"type"` // "git", "storage", "registry" or "github"
	Claims     []string `yaml:"claims"`
	Remotes    []string `yaml:"remotes"`
	Branches   []string `yaml:"branches"`
	SSHKey     string   `yaml:"ssh_key"`
	KnownHosts string   `yaml:"known_hosts"`
	Token      string   `yaml:"token"`
	// GitHubApp authenticates a git source's https://github.com remotes with
	// installation tokens of the top-level github_app, each narrowed to the
	// source's repositories with contents: read.
	GitHubApp           bool                  `yaml:"github_app"`
	Store               string                `yaml:"store"`
	URL                 string                `yaml:"url"`
	FetchHosts          []string              `yaml:"fetch_hosts"`
	Credentials         *Credential           `yaml:"credentials"`
	DownloadCredentials map[string]Credential `yaml:"download_credentials"`
	MetadataTTL         time.Duration         `yaml:"metadata_ttl"`
	PollInterval        time.Duration         `yaml:"poll_interval"`
	// Tags maps a remote (as listed in Remotes) to tag patterns and the
	// package directories each releases ("*" = all, "." = the root
	// package). pypi git sources only.
	Tags map[string]map[string][]string `yaml:"tags"`
	// Modules maps a module path (without a major-version suffix) to its
	// repository. go git sources only.
	Modules map[string]GoModule `yaml:"modules"`
	// AppID, InstallationID and PrivateKey (a PEM RSA private key)
	// identify the GitHub App of a pypi github source.
	AppID          int64  `yaml:"app_id"`
	InstallationID int64  `yaml:"installation_id"`
	PrivateKey     string `yaml:"private_key"`
		// Keyring is the path of the file of public keys an apt registry source's Release
	// signatures are verified against; Suites, Components and Architectures
	// list what it mirrors. apt registry sources only.
	Keyring       string   `yaml:"keyring"`
	Suites        []string `yaml:"suites"`
	Components    []string `yaml:"components"`
	Architectures []string `yaml:"architectures"`
}

// GoModule locates a Go module in a repository.
type GoModule struct {
	Remote string `yaml:"remote"`
	Dir    string `yaml:"dir"` // the path's directory in the repository; "" = root
}

// UnmarshalYAML accepts a scalar (the remote) or a mapping {remote, dir}.
func (m *GoModule) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		*m = GoModule{Remote: n.Value}
		return nil
	case yaml.MappingNode:
		// Node.Decode starts a decoder without KnownFields, so check by hand.
		for i := 0; i < len(n.Content); i += 2 {
			if k := n.Content[i].Value; k != "remote" && k != "dir" {
				return fmt.Errorf("line %d: field %s not found in a go module (use remote and dir)", n.Content[i].Line, k)
			}
		}
		type plain GoModule
		var p plain
		if err := n.Decode(&p); err != nil {
			return err
		}
		*m = GoModule(p)
		return nil
	default: // documents, sequences and aliases are not modules
	}
	return fmt.Errorf("line %d: a go module is a remote or a mapping of remote and dir", n.Line)
}

type Credential struct {
	Bearer   string `yaml:"bearer"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	// GitHubApp sends an installation token of the GitHub App that may read
	// metadata only: public repositories, at the App's rate limit.
	GitHubApp bool `yaml:"github_app"`
}

// GitHubApp is one installation of a GitHub App.
type GitHubApp struct {
	// ClientID is the App's client ID (or its numeric App ID).
	ClientID       string `yaml:"client_id"`
	InstallationID int64  `yaml:"installation_id"`
	// PrivateKey is the App's PEM private key; use ${file:}.
	PrivateKey string `yaml:"private_key"`
}

// GitHubRepository returns "owner/name" for an https://github.com/<owner>/<name>
// remote (with or without .git), or "" for anything else.
func GitHubRepository(remote string) string {
	u, err := url.Parse(remote)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil || u.RawQuery != "" {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || strings.TrimSuffix(parts[1], ".git") == "" {
		return ""
	}
	return parts[0] + "/" + strings.TrimSuffix(parts[1], ".git")
}

// ByteSize is a size in bytes. YAML accepts plain integers or an integer
// with a KiB, MiB, GiB or TiB suffix.
type ByteSize int64

var byteSizeRe = regexp.MustCompile(`^(\d+)\s*(KiB|MiB|GiB|TiB)?$`)

var byteUnits = map[string]int64{"": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40}

func (b *ByteSize) UnmarshalYAML(n *yaml.Node) error {
	m := byteSizeRe.FindStringSubmatch(strings.TrimSpace(n.Value))
	if n.Kind != yaml.ScalarNode || m == nil {
		return fmt.Errorf("line %d: invalid byte size %q (use e.g. 100MiB, 50GiB or a plain integer)", n.Line, n.Value)
	}
	v, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || v > (1<<63-1)/byteUnits[m[2]] {
		return fmt.Errorf("line %d: invalid byte size %q: out of range", n.Line, n.Value)
	}
	*b = ByteSize(v * byteUnits[m[2]])
	return nil
}

// Load reads, decodes, expands secrets in, defaults and validates the file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	refs := map[string]bool{}
	if err := expand(reflect.ValueOf(&c).Elem(), refs); err != nil {
		return nil, err
	}
	c.envRefs = slices.Sorted(maps.Keys(refs))
	ApplyDefaults(&c)
	if err := Validate(&c); err != nil {
		return nil, err
	}
	return &c, nil
}

// ApplyDefaults fills unset fields with their defaults. Load calls it.
func ApplyDefaults(c *Config) {
	setStr(&c.Tailscale.Hostname, "registry")
	setNum(&c.Storage.Cache.MaxSize, 10<<30)
	setStr(&c.Tailscale.Capability, "github.com/radiergummi/tspackages")
	l := &c.Limits
	setNum(&l.MaxUploadBytes, 100<<20)
	setNum(&l.MaxDecompressedBytes, 500<<20)
	setNum(&l.MaxArtifactBytes, 8<<30)
	setNum(&l.MaxArchiveEntries, 20000)
	setNum(&l.RequestsPerSecond, 50)
	setNum(&l.Burst, 100)
	setNum(&l.UpstreamFetchesPerSecond, 10)
	for eco, e := range c.Ecosystems {
		for i := range e.Sources {
			setNum(&e.Sources[i].MetadataTTL, 5*time.Minute)
			if e.Sources[i].Type == "github" {
				setStr(&e.Sources[i].URL, DefaultGitHubURL)
				setNum(&e.Sources[i].PollInterval, 5*time.Minute)
			}
			setNum(&e.Sources[i].PollInterval, time.Minute)
		}
		c.Ecosystems[eco] = e
	}
}

func setStr(p *string, def string) {
	if *p == "" {
		*p = def
	}
}

func setNum[T ~int | ~int64 | ~float64](p *T, def T) {
	if *p == 0 {
		*p = def
	}
}

var refRe = regexp.MustCompile(`\$\{(env|file):([^}]*)\}`)

// expand replaces ${env:NAME} and ${file:/path} in every string reachable
// from v, collecting all failures and recording ${env:} names in refs.
func expand(v reflect.Value, refs map[string]bool) error {
	var errs []error
	switch v.Kind() {
	case reflect.String:
		s, err := expandString(v.String(), refs)
		if err != nil {
			return err
		}
		v.SetString(s)
	case reflect.Pointer:
		if !v.IsNil() {
			return expand(v.Elem(), refs)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				errs = append(errs, expand(v.Field(i), refs))
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			errs = append(errs, expand(v.Index(i), refs))
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			elem := reflect.New(v.Type().Elem()).Elem()
			elem.Set(v.MapIndex(k))
			errs = append(errs, expand(elem, refs))
			v.SetMapIndex(k, elem)
		}
	default: // no other kind holds strings
	}
	return errors.Join(errs...)
}

func expandString(s string, refs map[string]bool) (string, error) {
	var errs []error
	out := refRe.ReplaceAllStringFunc(s, func(ref string) string {
		m := refRe.FindStringSubmatch(ref)
		if m[1] == "env" {
			refs[m[2]] = true
			val, ok := os.LookupEnv(m[2])
			if !ok {
				errs = append(errs, fmt.Errorf("environment variable %s is not set", m[2]))
			}
			return val
		}
		data, err := os.ReadFile(m[2])
		if err != nil {
			errs = append(errs, fmt.Errorf("read secret file: %w", err))
			return ""
		}
		return strings.TrimSuffix(string(data), "\n")
	})
	return out, errors.Join(errs...)
}
