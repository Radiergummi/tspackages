# Changelog

All notable changes to tspackages are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed

- A request for an upstream file that misses the cache while the file is
  being written to it joins that download instead of waiting for the
  write, which its own cancellation couldn't end.
- A request expecting bytes other than those of a download it waited for
  no longer drops what that download cached: it fetches its own, which
  replaces the cached file only if it matches.
- Shutdown waits up to 30 seconds for downloads still being written to the
  cache before releasing `work_dir`.

## [0.5.0] - 2026-12-14

### Added

- apt repositories at `/apt/<source>/`: hosted `.deb` uploads with
  per-caller signed indexes, and verified pass-through of upstream apt
  repositories. Clients install the key from `/apt/key.asc` and the pins
  from `/apt/preferences`, which keep claimed names on their repository.
  The setup guide at `/setup/apt` walks through the client setup and shows
  the signing key's fingerprint; the status page lists upstream files that
  changed. Uploaded packages are listed in the web interface, with their
  versions in the order `dpkg` sorts them, files, digests, dependencies,
  the suites each version is in, and the extended description as the
  readme.

### Security

- Built with Go 1.27.5 and `golang.org/x/net` v0.64.0, which fix excessive
  CPU and memory use in `net/http`, HTTP/2, `encoding/json` and
  `mime/multipart`, and HTTP/2 connections to an HTTPS proxy being reused
  for the wrong target (GO-2026-7037, GO-2026-7038, GO-2026-7039,
  GO-2026-7049, GO-2026-7051, GO-2026-7052).

## [0.4.0] - 2026-12-09

### Added

- A PyPI `github` source that serves the wheels and sdists attached to
  published GitHub releases, through a GitHub App (`contents: read`,
  `metadata: read`, no webhooks) on github.com or on GitHub Enterprise
  Server over the tailnet. The first repository seen publishing a name owns
  it, each download is verified against the SHA256 GitHub reports (older
  assets are hashed once and pinned), and the status page lists owners,
  skipped assets, withheld files and changed bytes, and names the
  installation, the repositories granted and the hashing backlog. New
  metrics:
  `tspackages_github_index_passes_total`,
  `tspackages_github_api_requests_total` and
  `tspackages_github_ratelimit_remaining`.
- An npm registry at `/npm/` for npm 11 and pnpm 12: packuments (full and
  abbreviated), tarballs, `npm publish`, `pnpm publish` and `npm dist-tag`.
  Sources: `storage`, whose version metadata comes from the `package.json`
  inside the published tarball (packuments of at most 64MiB), and
  `registry` for `registry.npmjs.org` pass-through. Clients need only `registry=` and a placeholder
  `_authToken` in `.npmrc`; lockfiles written against registry.npmjs.org
  install unchanged. Unpublish and deprecate answer `405`, and `npm audit`
  gets `404` so private names never reach registry.npmjs.org. Each
  dist-tag move is audited before it's written, with an `attempt` ID that
  a `dist-tag-commit` record confirms once the write took effect. The
  status page lists upstream tarballs that changed.
- The relay verifies SHA-512 digests: npm tarballs from a `registry`
  source are checked against the declared `integrity` (SHA-512, or SHA-1
  for old versions that declare nothing else) before they are cached.
- A Maven repository at `/maven/` for Maven 3 and Gradle 9: artifacts,
  POMs, `.module` files, signatures, checksums and `maven-metadata.xml`,
  `mvn deploy` and Gradle's `maven-publish`, releases and SNAPSHOT versions.
  Sources: `storage`, which writes release and timestamped SNAPSHOT files
  once, generates
  `maven-metadata.xml` and the `.sha1`, `.md5`, `.sha256` and `.sha512`
  files, and checks uploaded checksums and POM coordinates; and `registry`
  for Maven Central pass-through, whose files are checked against the
  upstream's `.sha1` before they are cached (a release file's `.sha1` is
  fetched once, as is a timestamped SNAPSHOT file's, and again only when
  the file's bytes don't match it). Clients need one
  mirror and no `<server>` entry or `credentials`. Reading group-level
  `maven-metadata.xml` (a group's plugin list) needs a rule for the whole
  group, `maven:<group>` or `maven:<group>:*`. The status page lists
  upstream release and timestamped files that changed.
- A web interface. `/` lists the private packages a device may read, per
  ecosystem, with a search over names, descriptions and keywords. A
  package's page shows how to add it, its versions, what it requires and
  which packages here require it; a version's page shows its files with
  sizes and digests and where they came from. Package pages show the
  readme with its images: the file at the pinned commit for Composer and
  Go versions built from git, the one in the archive for uploaded Composer
  and npm versions, the long description for PyPI. For packages built
  from a `git` source with `github_app: true`, pages also show what GitHub
  says about the repository (description, topics, last push, open issues
  and pull requests, contributors), a version's release notes, and readme
  links that lead to the file on GitHub at the version's commit; the
  source's existing token is used and no further permission is needed. A package a device may not
  read answers like one that doesn't exist. `/setup/<ecosystem>` is a setup
  guide per configured ecosystem, with the registry's host filled in:
  point the client at the registry, add a package, publish one, use it in
  CI. `/access` shows a device who the registry takes it for and which
  names it may read and publish. Code blocks are syntax-highlighted and get
  a copy button, guides with several clients (npm and pnpm, pip and uv,
  Maven and Gradle) remember the one you chose, and search shows results
  while you type; everything works without JavaScript. Fonts, icons,
  stylesheet and script are embedded in the binary.

### Changed

- The status page moved from `/` to `/status`. The client configuration it
  showed is now in the setup guides.
- Pages send a stricter `Content-Security-Policy` that allows only the
  registry's own origin, with no inline script or style. Images may also
  come from `https` hosts, for readmes.

## [0.3.1] - 2026-12-09

### Fixed

- Behind `tailscale.service`, Composer dist URLs and PyPI file URLs use
  `https://`. tsnet terminates TLS before the Service's listener, so the
  handlers took the requests for plain HTTP and handed out `http://` URLs
  that nothing serves.

## [0.3.0] - 2026-12-08

### Added

- `tailscale.service` serves a Tailscale Service (`svc:<name>`) instead of
  the node's own name. tsnet terminates TLS for the Service's name and opens
  each connection with a PROXY protocol header naming the caller, on whose
  address tspackages runs its WhoIs lookup as before. The node can then be
  ephemeral and move between hosts. A Service named like its node is a
  config error.
- A top-level `github_app` (client ID, installation ID, private key) whose
  installation tokens tspackages mints and renews. `github_app: true` on a
  `git` source fetches its `https://github.com` remotes with tokens narrowed
  to its repositories (`contents: read`); `api.github.com: {github_app: true}`
  in `download_credentials` sends tokens that may read `metadata` only.

## [0.2.0] - 2026-12-08

### Added

- A Go module proxy at `/go/` (the `GOPROXY` protocol) with a checksum
  database proxy at `/go/sumdb/sum.golang.org/`. Sources: `git`, which
  builds module zips from tagged versions and pseudo-versions of configured
  modules, and `registry` for `proxy.golang.org` pass-through, verified
  against sum.golang.org before caching. The status page lists the `go env`
  settings (`GONOSUMDB` from the git sources), skipped, refused and moved
  tags, and the checksum database's state.

### Changed

- The status page has a section per ecosystem, each with its client
  settings and tables; an ecosystem that isn't configured has no section.

### Fixed

- Composer zips and PyPI sdists built from `git` sources no longer depend
  on the host: git commands ignore the service user's and the system's
  git attributes files, which could change line endings in an archive.

## [0.1.0] - 2026-11-12

### Added

- A PyPI endpoint at `/pypi/simple/` (PEP 503 HTML and PEP 691 JSON) with
  legacy uploads at `/pypi/legacy/` for `twine` and `uv publish`. Sources:
  `storage` for uploaded wheels and sdists, `registry` for `pypi.org`
  pass-through, and `git`, which generates deterministic sdists from tagged
  `pyproject.toml` packages and uv workspace members, with an optional
  per-remote tag mapping. Releases are keyed by normalised name and PEP 440
  version and never change bytes once published. The status page lists
  PyPI client settings, git conflicts and skipped packages. Until every
  remote of a `git` source has been indexed since startup and every tag
  read, it builds no new release, and a name without a stored release
  answers `502` instead of falling through to a later source.
- A PyPI `git` source refuses a tag whose tree has more than 100,000
  entries, a path over 4KiB or 256 levels or a listing over 64MiB, or whose
  workspace has more than 1,000 members, and lists it on the status page; it
  no longer reads such trees whole. A release refused while building isn't
  built again until restart.

- A PyPI `git` source also refuses a `pyproject.toml` over 64KiB, whose
  table headers, `[`/`{` nesting and dotted keys nest deeper than 64 levels
  in all, or whose key paths exceed 1KiB each or 1MiB in all, a workspace
  member nested in another, a workspace with more than 1,000 globs or a glob
  or member directory over 4KiB, and a path listed twice or as both a file
  and a directory. Composer `git` archives with such a path are refused too.
  docs/security.md describes the threat model these caps enforce.
- A registry archive whose bytes differ from the ones first fetched for the
  same version and reference is logged at warn and listed on the status page.
  Packagist declares no checksum for most GitHub archives, so this is the
  only check on archives fetched again. Provenance records of registry
  archives now include the reference.
- `-version` prints the build, `-log-format text` switches the logs from
  JSON, and `tspackages_build_info` reports the running version.
- docs/operations.md: deploying with systemd or the container image, what
  to back up and how to restore it, upgrades, monitoring, removing a bad
  publish by hand, and what clients see while the registry is down.

### Changed

- `tspackages_git_last_sync_timestamp_seconds` has an `ecosystem` label, so
  a Composer and a PyPI `git` source of the same name no longer share one
  series. Queries and alerts that select on `source` alone may need it.
- Upstream artifact downloads stream: the first client gets bytes while the
  archive is still downloading, concurrent clients share one upstream fetch,
  and the archive is cached only after its digest matched. The last byte is
  held back until then, so a mismatch (or a cached copy that changed at rest)
  breaks the client's transfer short of its `Content-Length` instead of ending
  it like a complete file. Clients finish without waiting for the cache
  write. An
  upstream that sends nothing for two minutes fails the download; there is
  no longer a total download timeout.
- `max_artifact_bytes` defaults to 8GiB and no longer means memory use.
  Composer git-built archives are capped at 512MiB (or `max_artifact_bytes`,
  if lower), since they are built in memory.
- S3 stores upload objects above 64MiB in parts, without buffering them.
- Built with Go 1.27.4, which fixes an HTTP/1 server crash in `net/http`
  (GO-2026-6859).
- A Composer dist is served only by the source that resolution picks for the
  name: when several sources claim it, a dist URL naming a later source
  answers `404` while an earlier one knows the name. Lock files written
  before sources were reordered may need `composer update`.
- A `storage` source's claims must not overlap a claim of any earlier source.
  This used to be checked for identical claims only, and an overlapping
  pattern left uploads to the shared names answering `409`.
- Capability rules for Composer follow the claim grammar. A rule that uses `?`
  or `[...]` no longer matches anything, and a malformed rule is logged when a
  request it belongs to is denied.
- `fs` stores create directories mode 0700 and files 0600. They lock through a
  fixed set of files in `<path>/#locks` instead of one file per object, and
  temp files older than an hour are removed at startup. Don't run an earlier
  version against the same `fs` store at the same time.
- Numeric git branches are named as Composer names them: branch `1.2` is
  `1.2.x-dev`, not `1.2-dev`.
- A git remote too long to pin (over 156 bytes) fails validation at startup.
- Tailnet identity (WhoIs) failures log one warning per 10 seconds at most; the rest
  are logged at debug.
- An upstream's health is logged when it changes, not on every failure.
- Upstream fetches also refuse IPv6 site-local, SIIT (`::ffff:0:0:0/96`) and
  `3fff::/20` addresses.
- SSH remotes ignore the system's known hosts file.

### Security

- Archives built from git sources leave out symlinks, as uploads already
  must. Each one left out is logged at warn. Archives built before this
  change are served unchanged.
- Served Composer metadata drops upstream `dist.mirrors`,
  `transport-options` and `notification-url`. Before, a registry source passed
  them through, so Composer could download from a mirror the upstream named
  and send install notices to the upstream directly.
- `github.com/klauspost/compress` is v1.20.2, which fixes a reachable panic on
  two-block frames (GO-2026-6865).

### Fixed

- A dist request whose metadata declares a different digest than a download
  of the same artifact still in progress no longer joins that download. It
  waits for it to end, then fetches the artifact again if the bytes don't
  match its own digest. Before, it could be served bytes checked only against
  the other request's digest. When upstream declares a new checksum for a
  Composer dist whose old bytes are still being cached, the eviction now
  waits for that write, so their entry no longer outlives it. A request
  arriving just as such a download finishes can still find the old bytes
  cached; it then fails its transfer, as a mismatching cache hit always did.
- `tailscale.state_dir` inside an `fs` store, or an `fs` store inside it, now
  fails validation, as docs/security.md said it would. Before, the cache could
  evict the node's keys.
- An S3 store with only one of `access_key_id` and `secret_access_key` fails
  validation.
- A tag that moved upstream stays served when recording the move fails.
- A registry source's missing `~dev` file no longer lets dev versions come
  from a later source while stable versions come from the registry.
- A retried upload completes the publish record if the interrupted upload
  never wrote it, even when a reader indexed the version meanwhile.
- An index listing no versions is rebuilt from the stored archives instead of
  being trusted, so the next upload no longer drops the other versions.
- Upload versions with a trailing NUL or vertical tab are rejected.
- A request waiting on another request's upstream fetch stops waiting when
  its own client disconnects.
- On shutdown, the background git loops stop before the `work_dir` lock is
  released, and a second signal exits at once.
- The status page, `/readyz` and `/metrics` need a capability rule with at
  least one entry; an empty `{}` grant no longer opens them.

[Unreleased]: https://github.com/Radiergummi/tspackages/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/Radiergummi/tspackages/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/Radiergummi/tspackages/compare/v0.3.1...v0.4.0
[0.3.1]: https://github.com/Radiergummi/tspackages/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/Radiergummi/tspackages/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/Radiergummi/tspackages/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/Radiergummi/tspackages/releases/tag/v0.1.0
