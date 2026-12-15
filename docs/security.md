# Security notes

tspackages authorizes by Tailscale identity and is only as strict as your
tailnet. Read this before you deploy.

## Threat model

- **Who is trusted.** Tailnet identities, for what the grants give them, and
  anyone who can push to a configured git remote, to publish code: they could
  publish anything anyway.
- **What holds regardless.** No push, accidental or malicious, may change
  the bytes of a published release, make served metadata disagree with the
  artifact it describes, or crash the process, run it out of memory or make
  it crash on every start. A push may make an index pass slow, within
  minutes, not hours.
- **How it holds.** Content that can't be served is refused, reported on the
  status page and remembered for the commit, never retried as if it were an
  outage. The caps behind this for `git` sources: trees of at most 100,000
  entries, paths of at most 4KiB and 256 levels and a tree listing of at
  most 64MiB, files read whole of at most 1MiB, a `pyproject.toml` of at
  most 64KiB whose table headers, `[`/`{` nesting and dotted keys nest at
  most 64 levels deep in all and whose key paths, which the TOML decoder
  stores in full for every key and dotted prefix, are at most 1KiB each and
  1MiB in all, at most 1,000 workspace members and globs (globs and member
  directories of at most 4KiB), no nested members, no path listed twice or
  as both file and directory, and git archives held in memory up to
  `max_artifact_bytes` (512MiB at most). Finding a version's earliest tag
  takes at most two ancestry checks per commit.

## Identity

- **Any process on a node has that node's rights.** A tagged CI node's
  capabilities are available to everything that runs on it, including a
  malicious `postinstall` script. This is why the examples give humans read
  access only and give each publishing repo its own CI tag with write on its
  own packages.
- **Subnet routers and shared proxy nodes carry their own identity.** Traffic
  through them is attributed to the router or proxy, so never grant such nodes
  registry capabilities. Requests whose `WhoIs` fails are denied.
- Being on the tailnet isn't enough: no matching capability means `403`.
- Client `Authorization` headers are stripped and never forwarded.
- Every page of the web interface, `/readyz` and `/metrics` need at least
  one capability rule; only `/healthz` and the pages' static assets answer
  any tailnet identity. Metrics carry source names, never
  remote URLs, and the status page shows a git remote only to callers allowed
  to read the package that remote declares.
- tspackages must see the original connection, so it can't sit behind
  Tailscale Serve or a reverse proxy. The one exception is its own Tailscale
  Service (`tailscale.service`): tsnet serves it through a loopback listener
  in the same process and opens each connection with a PROXY protocol header
  naming the caller. tspackages takes the caller's address only from that
  header, never from an HTTP header, and still runs WhoIs on it against its
  own node; a connection without a header naming a caller is closed without
  being served.
  Grant the capability on the host node's tag, not only on the Service.

## Secrets and state

- **The tsnet state dir is a secret.** It holds the node and TLS keys;
  whoever has it can impersonate the registry. It is mode 0700 and separate
  from the cache, the state store and `storage.work_dir` (config validation
  enforces the separation). Enable Tailnet Lock.
- tsnet uploads its logs to Tailscale's log service by default. Set
  `TS_NO_LOGS_NO_SUPPORT=1` to disable that.
- `storage.work_dir` holds git mirrors and SSH key material, mode 0700, and is
  cleared of key files and of mirrors no longer configured at every start.
  Run **one instance per `work_dir` and per state dir**; there is no high
  availability. A second instance on the same `work_dir` waits up to 60 seconds
  for its lock (`<work_dir>/.lock`) and then exits; two instances sharing only
  a state dir aren't detected and fight over indexes.
- Tailscale credentials (`TS_AUTHKEY`, `TS_AUTH_KEY`, `TS_CLIENT_SECRET`,
  `TS_ID_TOKEN`) and every variable the config references via `${env:}` are
  removed from the environment once read, so git and ssh never inherit them
  (`PATH`, `HOME`, `USER`, `TMPDIR`, `LANG` and `LC_*` are kept).
- `fs` stores are owner-only: directories are created mode 0700 and files
  0600, since they hold private packages and audit records. Files written by
  earlier versions keep their modes; tighten them with
  `chmod -R go-rwx <path>`.
- Turn on **S3 versioning or Object Lock on the state bucket**. The state
  store holds tag pins, git-built archives and the audit records (one JSON
  record per publish: caller, node, time, package, version, digest). Without
  versioning those records can be silently rewritten.
- `download_credentials` must be **public-only tokens**. Upstream metadata
  decides which URLs are fetched with them, so give them no scope beyond what
  anonymous access allows (they exist to lift rate limits). Credentials are
  attached only to requests to their exact host and never after a redirect.
  `api.github.com: {github_app: true}` meets this by construction: its
  installation tokens are minted with `metadata: read` only, so they can't
  read a private repository's contents even where the App is installed.
- **The GitHub App's private key** mints tokens for every repository the
  installation reaches; keep it in a file (`${file:}`) readable by the service
  user only. Tokens for a git source are narrowed to that source's
  repositories with `contents: read`, and mint requests go through the same
  allowlist and address checks as every upstream request. The web interface
  reads those repositories' data from `api.github.com` with the same token
  ([Web interface](#web-interface)).

## Git sources

- Remotes must be **canonical URLs**: redirects aren't followed
  (`http.followRedirects=false`), so a moved repository must be updated in the
  config.
- Remotes must not embed credentials; use `token` or `github_app` (HTTPS,
  passed through `GIT_CONFIG_*`, never argv) or `ssh_key`. SSH remotes require `known_hosts`
  and use `StrictHostKeyChecking=yes`; the system's known hosts file is
  ignored, so only the configured host keys count. Prompts, `file`, `ext` and
  other transports are disabled.
- **Tag pinning is trust on first use.** The first time a tag is served, its
  commit is recorded in the state store and the tag resolves to that commit
  forever, even if it is force-pushed. A move is logged at warn and listed on
  the status page. If the first push of a tag was malicious, the pin keeps it.
  To accept a moved tag, delete its pin; a deleted pin is **re-pinned on next
  sight** to whatever the tag points at then.
- Archives built from git leave out symlinks, which uploads may not contain
  either; each one left out is logged at warn. Archives built earlier are kept
  as they are.
- Versions that were served stay served (and byte-identical, so Composer's
  `shasum` stays valid) even if the tag is deleted upstream. A remote that is
  unreachable at startup is indexed from its local mirror, or, without one (or
  with a broken `composer.json` on the default branch), its pinned tags are
  served from the stored archives; it shows as failing on the status page.
- Only branches matching the source's `branches` allowlist (default: the
  default branch) become `dev-*` versions; any branch push would otherwise
  publish to every reader. Archives built for dev branch heads accumulate in
  the state store: there is no garbage collection in v1.

## Resolution and artifacts

- Claimed names are resolved only from the sources that claim them, in order,
  with no fall-through. A source error is a `502`/`504`, never a lookup in
  another source. Claims and authorization rules support only `*` wildcards and
  match the lowercase name.
- Artifact URLs returned to clients point at tspackages and are opaque routes,
  never an encoded upstream URL. Upstream fetches go only to the source's
  `fetch_hosts` and never to private, loopback, link-local or CGNAT addresses.
- Upstream artifacts stream to clients while they download and are checked
  against the upstream-declared hash before they are cached. On a mismatch
  nothing is cached and the client's transfer is broken off, so it never
  looks like a complete file: the last byte is held back until the hash
  matched, for cached copies too. A range request for such an artifact gets
  the whole file, so no part of it is served unchecked. Packagist declares none for most
  GitHub archives, so the first SHA256 seen for a version and reference is
  kept in the provenance records. A later fetch with other bytes is still
  served, but logged at warn and listed on the status page.
- Composer `source` blocks are stripped from served metadata, so
  `--prefer-source` can't reach upstream VCS locations. Only dist archives are
  served. Dist `mirrors`, `transport-options` and `notification-url` are
  stripped too, so clients download and report installs only through
  tspackages.
- Uploads are inspected in memory: names in the URL and the zip's
  `composer.json` must agree, entries with `..`, absolute paths or symlinks are
  rejected, and size, decompressed size and entry count are capped. Hosted
  artifacts are immutable.

## PyPI

- Names are normalised (PEP 503) before claim matching, authorization and
  storage, so `Acme_Utils` can't slip past an `acme-*` claim. Claims and
  `pypi:` rules accept only `[a-z0-9-]` and `*`, with no leading, trailing or
  doubled `-` (no normalised name has one); anything else is a config
  error, or a rule that grants nothing. `acme-*` doesn't cover `acme`.
- Configure clients with tspackages as their **only** index. An extra index
  next to it (`--extra-index-url`, a second uv index) lets pip and uv pick a
  public package that shadows a private name.
- A published release never changes bytes: versions are compared by PEP 440
  equality (`1.0` is `1.0.0`), an upload of an existing filename, a second
  sdist or a second wheel with the same tags is rejected, and a git release
  that changed without a version bump keeps its first sdist. This keeps
  hash-pinned lock files (`uv.lock`, `pip --require-hashes`) valid.
- Uploads are content-bound: the form's name and version, the filename and
  the metadata inside the wheel or sdist must agree. Sdists get the same
  path, symlink, size and entry-count checks as zips.
- **Back up the state store.** It holds the sdists generated from git.
  Regenerating them after a loss reproduces the same bytes only while the
  generator's format is unchanged and the same tagged commit wins, so lock
  files pinned to the old hashes may break.
- The git source runs no repository code: it reads `pyproject.toml` and
  builds the sdist itself. Git LFS files, submodules and `readme` or
  `license` files outside the package directory make a release refused, not
  served broken. When several tags offer a release that isn't stored yet,
  the one whose commit is an ancestor of the others wins (commit times are
  author-controlled and ignored); on divergent histories the release is
  withheld until an operator removes the extra tags or maps them.
- Uploaded PEP 740 attestations are stored and recorded in provenance but
  not served: nothing verifies them yet, and unverified publisher claims
  could mislead the tools that read them. Provenance from the `registry`
  source is passed through.
- Upstream file entries without a SHA256 are dropped from served pages, so
  nothing upstream is served unverified.
- **The `github` source.** A repository the App installation grants can
  publish any claimed name nobody owns yet, and the first one seen wins and
  is pinned by repository ID. Grant the App only repositories that publish
  packages, and claim narrowly. Whoever can create a release in the owning
  repository publishes that project. A compromised owning repository can add
  versions or replace assets of its own names; a replacement is served and
  reported, an addition can't be told from a release. Assets of a name
  another repository owns are never served.
- GitHub's reported SHA256 is the declared hash for `github` assets, as
  PyPI's is for `registry` sources. For older assets without one, the first
  download is trusted and pinned (trust on first use, as for git tag pins):
  a tampered download before the first pass would be pinned as genuine. The
  window is the time between upload and the first pass.
- The App private key is a long-lived credential on the node, like the S3
  keys; protect it likewise. Installation tokens are short-lived, and
  tspackages requests them with only `contents: read` and `metadata: read`;
  register the App with only those too, so the key itself can't mint
  more. Tokens are never logged and are sent only to the API
  host, never to the download host a release asset redirects to.
- A `github` source for GitHub Enterprise Server dials the API host and the
  `fetch_hosts` through tspackages' tailnet node and accepts Tailscale
  addresses (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`) for exactly those
  hosts. 4via6 addresses (`fd7a:115c:a1e0:b1a::/64`) are refused: they
  reach the IPv4 networks behind subnet routers, not tailnet nodes. Every
  other private address stays refused, and so does a redirect to any other
  tailnet address. The tailnet policy decides which hosts the
  node can reach, so allow only the GitHub Enterprise Server.

## Go

- Module paths are case-sensitive, but claims and `go:` rules match the
  lowercase path, so `github.com/Acme/x` can't slip past a
  `github.com/acme/*` claim. Claims and rules accept `*` or `/`-separated
  segments of `[a-z0-9._~-]` and `*`; anything else is a config error, or a
  rule that grants nothing. A claim covers every major version of its
  module, and `github.com/acme/*` doesn't cover `github.com/acme`.
- A `git` source's claims become every client's `GONOSUMDB`, so claims that
  would turn off checksum verification for public modules are config
  errors: `*`, a wildcard in the host, and under `github.com`, `gitlab.com`
  or `bitbucket.org` the bare host or a wildcard in the owner segment. Every
  `modules` key must match a claim. A whole-host claim (`go.acme.dev/*`)
  is allowed with a warning at startup.
- **Tag versions are durable.** A tag version's zip is built once, stored
  in the state store with its `h1:` hashes and served from there for good,
  even after the tag moves or the remote is gone. A zip missing from the
  store is rebuilt from the recorded commit and kept only if its `h1:`
  equals the record's. The zip has the `h1:` that `go mod download` computes
  from the repository, so it matches `go.sum` files written without
  tspackages.
- Pseudo-versions are built into the cache on demand, and the first build
  records the commit and `h1:` in the state store; every rebuild must match
  the record. This is the one exception to "served git versions stay
  served": a pseudo-version whose commit is gone from the mirror becomes
  unavailable (`502`), even with its zip still cached.
- Only allowlisted branches and commits reachable from them or from a
  stored tag can be queried; any other commit answers `404`, even if it is
  in the mirror.
- Registry `.mod` and `.zip` files are verified against sum.golang.org
  before they are cached, and the zip's last byte is held back until its
  `h1:` matched. A cached zip is checked against its recorded SHA256 while
  it streams. The latest verified tree head is kept in the state store, so
  a rolled-back or forked database is detected across restarts, and from
  then on registry fetches fail closed until restart.
- **Private paths never reach sum.golang.org.** A checksum lookup for a path
  that any `git` source claims answers `404` with "add it to GONOSUMDB"
  without leaving the node; any other lookup is forwarded only for a path that
  resolves to a `registry` source. A `registry` source answers a path any
  `git` source claims with `404` before any request, so a git miss that falls
  through to a later claiming `registry` source reaches neither its upstream
  nor sum.golang.org.
- The git source runs no repository code: it reads `go.mod` and runs
  `git archive` with the module zip rules of the go command, with user and
  system git attributes turned off. Module roots over 100,000 files,
  archives over 500MiB, and `go.mod` or `LICENSE` files over 16MiB are
  refused and reported. Builds run in a queue of 2 workers with a 10-minute
  limit each, so a push can't block other modules.

## npm

- Names are lowercased before claim matching, authorization and routing,
  so `@Acme/x` can't slip past an `@acme/*` claim. Claims and `npm:` rules
  accept `*`, `@<scope>/<name>` or an unscoped `<name>` of `[a-z0-9._-]`
  and `*`; anything else is a config error, or a rule that grants nothing.
  A `*` inside a pattern matches within one part, so `acme*` doesn't cover
  `@acme/x`. Prefer scoped names for private packages: an unscoped private
  name is one typo away from a public one.
- Configure clients with tspackages as their only `registry=` and no
  `@scope:registry=` lines that point elsewhere. A scope sent to another
  registry is outside tspackages' claims.
- **Private names never reach registry.npmjs.org.** A claimed name is looked
  up only on its claiming sources. `npm audit` would send every dependency
  name, private ones included, so `/-/npm/v1/security/advisories/bulk`
  answers `404` instead of being forwarded.
- **Served metadata comes from the tarball.** A storage version's manifest
  is built from the `package/package.json` inside the published tarball,
  through an allowlist of fields; of the publish body, only `gitHead`,
  `_nodeVersion` and `_npmVersion` are kept. A publish whose URL, body and
  tarball names or versions disagree, or whose declared `integrity` or
  `shasum` doesn't match the tarball, is rejected.
- A published version never changes bytes. The same bytes published again
  succeed; other bytes for an existing version, or a version that differs
  from an existing one only in build metadata (`1.0.0+a`, `1.0.0+b`), are
  `409`. There is no unpublish and no deprecate (`405`).
- **No response is a `401`.** npm turns a `401` into a one-time password or
  web login prompt. A caller without a matching rule gets `403` with
  `forbidden: no npm:<name> read rule` (or `write`), and an upstream `401`
  becomes a `502`. The `_authToken` clients send is stripped and ignored.
- Upstream tarballs are checked against the version's declared `integrity`
  before they are cached, by SHA-512 when it declares one and otherwise by
  SHA-1 (an `integrity` with only `sha1`, or a hex `shasum`). Versions with neither
  are dropped from served packuments. Old versions that declare only SHA-1
  are therefore verified by SHA-1 alone, which trusts the upstream not to
  serve a crafted collision. A tarball whose SHA256 differs from the first
  one recorded for its version is served, logged at warn and listed on the
  status page.
- Tarball URLs from upstream must be on the source's `fetch_hosts`, or the
  version is dropped. Served `dist.tarball` URLs point at tspackages and
  carry no source.
- No package code runs on the server. Lifecycle scripts and
  `bundleDependencies` are stored as published. Publish-time provenance
  bundles (`--provenance`) are stored and recorded, not served; a
  `registry` source passes `dist.attestations` and the signing keys through.

Upstream packuments and publish bodies aren't held whole in memory: they
are parsed as streams, one version object at a time. A storage source's
packument is rendered in memory, full and abbreviated, once per change and
shared by concurrent reads; past 64MiB either way, reads of the package
fail and the status page names it. The caps:

| Parser | Input | Caps |
|---|---|---|
| Names and paths | request paths | names of at most 156 bytes (one escaped storage key segment), fixed segment counts |
| Versions | publish, request paths | strict SemVer 2.0.0, 156 bytes |
| dist-tags | publish body, `npm dist-tag` | 64 bytes of `[a-z0-9._-]`, not a version or range; 100 tags per package |
| Upstream packument | registry source | 256MiB, 200,000 versions, 4MiB per version, nesting 64, keys of 1KiB |
| Upstream `dist-tags`, `time` | registry source | `dist-tags` 2MiB and 1,000 entries, `time` 32MiB; over either, the packument fails |
| Storage packument | storage source | 64MiB rendered, full and abbreviated, 4MiB per version |
| Publish body | client | `max_upload_bytes` × 4/3 + 2MiB, one version, one tarball of at most `max_upload_bytes`, a provenance bundle of at most 1MiB |
| `package.json` | published tarball | 1MiB, nesting 64 |
| Tarball | publish | the `archive` limits of every upload |
| `integrity` | upstream, client | 1KiB, `sha512` and `sha1` only |

## Maven

- Coordinates are case-sensitive, but claims and `maven:` rules match the
  lowercased `groupId:artifactId`, so `com.Acme:lib` can't slip past a
  `com.acme` claim. Claims and rules accept `*`, `<group>` or
  `<group>:<artifact>`: the group dotted segments of `[a-z0-9_-]` whose
  last segment may be `*`, the artifact `[a-z0-9._-]` and `*`; anything
  else is a config error, or a rule that grants nothing. `com.acme.*`
  doesn't cover `com.acme`. A storage source refuses a deploy whose
  coordinates differ from an existing artifact's only in case (`409`).
- Configure clients with tspackages as their only repository (Maven
  `<mirrorOf>*</mirrorOf>`, a single Gradle `maven { }` repository, or
  `exclusiveContent` for private groups). Both clients try the next
  repository after a `403`, so a second repository with the same
  coordinates would serve a denied caller the public artifact.
- **Private coordinates never reach an upstream.** A claimed artifact is
  looked up only on its claiming sources, through files, POMs, checksums
  and metadata alike. A `maven-metadata.xml` path names either an
  artifact (`com/acme/lib`: `com.acme:lib`) or a group (`com.acme.lib`);
  it counts as claimed when either reading matches a claim, or when it
  sits in a version directory of a claimed artifact
  (`com/acme/lib/1.0/maven-metadata.xml` under a `com.acme:lib` claim).
  Group-level metadata lists a group's plugins, so reading it needs a rule
  for the whole group (`maven:com.acme.lib`, `maven:com.acme.lib:*`,
  `maven:com.acme.*`); when both readings are claimed, the group level's
  sources are asked only for a caller that may read the group too. An
  unclaimed path is granted by a rule for either reading. A one-segment
  group's `acme/maven-metadata.xml` has only the group reading. A
  `storage` claim whose metadata paths an earlier non-storage source
  claims through the other reading is a config error, since that source
  would take their deploys. Upstream
  URLs are built only from a parsed and re-serialized path.
- **Checksums describe the bytes served.** tspackages generates `.sha1`,
  `.md5`, `.sha256`, `.sha512` and the `X-Checksum-Sha1`, `X-Checksum-Md5`
  and `ETag` headers from the bytes it stores or verified; uploaded
  checksums are compared with the file (`400` on a mismatch) and
  discarded. Uploaded `maven-metadata.xml` is checked for the deployed
  coordinates and discarded; tspackages serves metadata it generates from
  stored POMs. Checksums of uploaded metadata are checked for form only,
  since the metadata they describe is gone by the time they arrive.
- A release file never changes bytes. The same bytes deployed again
  succeed; other bytes are `409`. Timestamped SNAPSHOT files
  (`lib-1.0-20261123.101010-3.jar`) are served immutable, so they are
  written once the same way. Other SNAPSHOT files may be overwritten, and
  each overwrite is audited with the replaced SHA256. There is no delete
  (`405`).
- **Deployed POMs bind their coordinates.** A POM's `groupId`,
  `artifactId` and `version` (or its parent's) must equal the path's, and
  a `${…}` in them is refused. Elements with a namespace prefix or a
  namespace other than Maven's are refused, since Maven's own reader
  ignores them and could see other coordinates than tspackages. A
  `.module` file must name the same coordinates, and its files must be in
  the same version directory. Everything else (jars, sources, signatures)
  is stored as uploaded, without inspection.
- **No response is a `401`.** A caller without a matching rule gets `403`
  with `forbidden: no maven:<groupId>:<artifactId> read rule` (or `write`),
  and an upstream `401` becomes a `502`. Clients need no `<server>` entry or
  `credentials`, and any `Authorization` header is stripped. A deploy
  needs a read rule as well as a write rule, because both clients read
  `maven-metadata.xml` while they deploy; write still doesn't imply read.
- Upstream files are verified against the upstream's `<file>.sha1` by the
  relay before they are cached: by SHA-1 alone, which trusts the upstream
  not to serve a crafted collision. A file whose SHA256 differs from the
  first one recorded for it is served, logged at warn and listed on the
  status page. Without an upstream `.sha1`, a missing file is `404`, any
  other file `502`, except signatures (`.asc`, `.sigstore`,
  `.sigstore.json`), for which Maven Central often publishes no checksum,
  are streamed uncached and unverified, up to 64KiB, without
  checksum headers. A signature is checked by the client against its
  signer's key; tspackages can't vouch for one.
- No XML document can expand, recurse or load anything. POMs and
  `maven-metadata.xml`, uploaded or upstream, are refused with a DTD, an
  entity declaration or a processing instruction other than the XML
  declaration, before they are decoded. Upstream metadata is passed
  through byte for byte once it has been checked.
- No artifact code runs on the server, and no plugin or build either.

Uploads are spooled to disk before inspection, and XML and JSON are read
whole only up to their caps. The caps:

| Parser | Input | Caps |
|---|---|---|
| Paths | request paths | segments and coordinate parts of at most 156 bytes, a `groupId` of at most 156, classifiers 64, extensions 32 |
| Storage keys | deploys to a storage source | file names of at most 153 bytes, `groupId:artifactId` of at most 156 (each is one escaped key segment) |
| XML (POM, `maven-metadata.xml`) | deploys, upstream metadata | 1MiB uploaded, 4MiB upstream; depth 32, 10,000 elements, no DTD, entities or processing instructions |
| `.module` JSON | deploys | 1MiB, nesting 32 |
| Checksum files | deploys, upstream `.sha1` | 1KiB, first line |
| Signatures | deploys, upstream without `.sha1` | 64KiB |
| Other files | deploys, upstream | `max_upload_bytes`, `max_artifact_bytes` |
| Version ordering | generated metadata | versions of at most 156 bytes |

## apt

- **Each source is its own repository, so resolution happens on the
  client.** apt merges the versions of every repository it knows, ranked by
  pin priority, so tspackages can't apply its usual rule that a claimed
  name is resolved only from claiming sources. `/apt/preferences` renders
  that rule for the client: each claimed name is pinned to
  `o=tspackages,l=<source>` at priority 1001 and blocked (priority -1)
  everywhere else. **A client without the preferences file isn't
  protected** against a claimed name being shadowed by another repository,
  which may offer a higher version. Pins match the Release's `Origin` and
  `Label`, which a repository declares itself: a malicious repository the
  client already trusts with root could claim `tspackages`, and nothing
  here defends against that. Upstream `Release` files pass through
  unchanged, so they carry tspackages' `Origin` only if the upstream is
  hostile. Pins can't match the host, because `storage` and `registry`
  sources share it. Pins match package names only: when a claimed
  package has no candidate for a client (no read rule, or no version for
  its architecture), a public package that declares `Provides: <claimed
  name>` can satisfy a dependency on it.
- **A name claimed by a `storage` source is never fetched upstream.** It
  is `404` on every `registry` source, so clients that use the mirror
  without the pins still don't get a public package of that name.
  Registry sources take no claims, and apt has no unclaimed-source rule.
- **Claims are public.** `/apt/preferences` lists every claim to any
  caller with an `apt:` read rule, and the `404` on registry sources can be
  probed. Claims and `apt:` rules are `*` or patterns of `[a-z0-9+.-]` and
  `*` matched against the package name; a malformed claim is a config
  error, a malformed rule grants nothing. A `storage` claim can't be made
  only of `*`, since its pin would block every package of every other repository.
  What stays hidden is which packages exist.
- **Reads are per package.** A `storage` source's indexes need any `apt:`
  read rule and list only the packages the caller's rules match, and the
  signed `Release` names only the components that hold one of them (apt
  warns about a listed component the caller can read nothing in); a
  download needs a rule for its package and answers `404` otherwise, like
  a missing file. A `registry` source needs any `apt:` read rule for
  indexes and downloads: the content is public, and `apt:*` would open
  every hosted package. Uploads need a write rule for the name, checked
  before the body is read; write doesn't imply read, and it covers every
  suite.
- **The signing key signs only what tspackages generated.** `signing_key`
  is loaded once at startup and never logged or served; only the public
  key is, at `/apt/key.asc`. It must be a legacy Ed25519 or an RSA key of
  3072 bits or more; a v6 key is refused. The key is the root of trust for
  every `storage` source of every client that installed it: keep the
  private key out of the repository and back it up as a secret. A signed
  `Release` is rendered and cached per client node, and rendered again
  when what the node may see changes or the key does, so a changed key is
  never answered with an old signature. Its `Date` only rises for a node,
  because apt ignores an older `Release`. A request is served only a
  rendering of what its own rules allow, even one that waits on a
  rendering for the same node started under other rules. A caller whose
  WhoIs names no node stable ID is refused with `403`.
- **Verification chain for `registry` sources.** The upstream's `Release`
  (or `InRelease` and the detached signature) is checked against the
  configured `keyring`, and any one valid signature is enough. It is
  rejected when `Valid-Until` has passed, when `Suite` or `Codename`
  differs from the configured suite, when its `Date` is more than a day
  ahead of the clock, or when its `Date` is older than the newest accepted
  one, which is kept in the state store so that a lost
  cache doesn't allow a rollback; the previous copy is served meanwhile.
  The `Release` is passed through byte for byte and the client verifies it
  again against its own keyring. Index files are served only when the
  verified `Release` lists them, pool files only when a verified `Packages`
  index does, and both are checked by SHA-256 before they are cached. A
  pool file whose SHA-256 differs from the first one recorded for it is
  served, logged at warn and listed on the status page. Only configured
  suites, components and architectures are served, without asking the
  upstream; an architecture counts wherever a path names it, in a
  directory (`binary-<arch>`, `installer-<arch>`) or a file name
  (`Contents-<arch>`, `Components-<arch>`, `Commands-<arch>`).
- **Uploads can't inject index entries.** The `.deb`'s `control` file is
  parsed as one deb822 stanza: no empty line, NUL or CR, valid UTF-8,
  field names of `[A-Za-z0-9-]`, continuation lines starting with a space
  or tab. Anything else is `400`. Only an allowlist of fields
  (`apt.PublishableFields`) reaches the generated index, and tspackages
  sets `Filename`, `Size` and `SHA256` itself. The name, version and
  architecture must equal those in the file name, and a published file
  never changes bytes (`409`). `data.tar` is never read, and no package
  script runs on the server.
- **No response is a `401`.** Deny is `403` (or `404` for a hidden
  download), an upstream `401` becomes a `502`, and any `Authorization`
  header is stripped.

Uploads are spooled to disk before inspection. The caps:

| Parser | Input | Caps |
|---|---|---|
| Paths | request paths | at most 16 segments; names and versions of at most 156 bytes, architectures 32, suites and components 64 |
| `ar` | uploads | at most 16 members, validated headers |
| Control tarball | uploads | 4MiB decompressed, `control` file 256KiB, `xz` dictionary 64MiB |
| `Packages.xz` | upstream indexes | `xz` dictionary 64MiB |
| deb822 | control files, upstream `Release` and `Packages` | stanza 1MiB, field 256KiB, `Release` 4MiB |
| OpenPGP | upstream `Release`, `InRelease`, `Release.gpg` | `Release` and `InRelease` 4MiB, `Release.gpg` 64KiB, at most 32 signature packets |
| Other files | uploads, upstream | `max_upload_bytes`, `max_artifact_bytes` |
| Suite index | `storage` suites | 64MiB; an upload that would exceed it is `409` before anything is written |
## Web interface

- The pages are for callers with at least one capability rule; anyone else
  gets a `403` page that names the capability to grant. The stylesheet,
  script and fonts under `/assets/` answer any tailnet identity, so that
  page has its styles. They are the same files for everyone and hold
  nothing about the registry's contents.
- Every asset is embedded in the binary and served from the registry's own
  origin. The pages load nothing from another origin, except images a
  package's readme names.
- Every page carries `Content-Security-Policy: default-src 'none'`, with
  script, style, font and connection sources limited to the registry's own
  origin, images to it, `https:` and `data:`, `form-action 'self'`,
  `base-uri 'none'` and `frame-ancestors 'none'`. There is no inline script and no inline style,
  so injected markup can't run either. Pages also send
  `Referrer-Policy: no-referrer` and `X-Content-Type-Options: nosniff`, and
  are never cached (`private, no-store`).
- The request's `Host` header is echoed into the setup guides' code blocks,
  escaped. A caller who sends a false `Host` sees it in their own page
  only.
- The catalog shows a package, a version, a file, a dependency link or a
  "used by" entry only to a caller whose rules let them read that package,
  with the same check the ecosystem's own endpoint applies. The check runs
  before any source is asked, and a package the caller may not read gets
  the same `404` page, byte for byte, as one that doesn't exist. Lists,
  counts and search results are built after filtering.
- No page causes an upstream request. Lists and search read a snapshot of
  the `git` and `storage` sources that a background loop refreshes every 30
  seconds; a package's page reads the source's own stored data. Describing
  a Go version never builds one.
- Whoever may read a package sees who published each version: the login
  or tags and the device name from the provenance record. A git remote is
  shown with its credentials removed.
- A manifest's homepage and repository are shown as links only when they
  are `http` or `https` URLs, and are never fetched.
- When a `registry` source that claims a private package's name is listed
  before the source that serves it, the package's page says so: clients
  get that registry's package of the name whenever it has one. The notice
  comes from the configuration alone.
- Code blocks are syntax-highlighted on the server (`internal/highlight`,
  with chroma). The output is the escaped text in `<span>` elements that
  carry a class each and never a style, so the policy above stays as strict.
  A block is highlighted only when its language is named and known and it
  is at most 64KiB; highlighting one block is cut off after half a second,
  and the block is then shown as plain text.
- A package's page shows its readme, written by whoever can push to the
  repository or publish the package. Markdown is rendered and then reduced
  to an allowlist (`internal/readme`): text structure, tables, links,
  images and the checkboxes of task lists, with no script, style, frame,
  form, `id`, event handler or `javascript:` URL. A readme in another
  format is shown as plain text, as written.
- What a readme can cost is bounded, because a small Markdown file can
  render to a page of hundreds of megabytes or take minutes to parse. A readme over
  256KiB, or one that renders to more than 8MiB, isn't shown. A table
  that would have more than 200,000 cells is shown as its text. Two
  readmes render at a time, each once per version and content however
  many callers ask, and a page waits two seconds for its readme: after
  that it says the readme is still being rendered and shows it once it
  is.
- Where a readme comes from: for Composer and Go versions built from git,
  the file at the pinned commit (for a Go module in a directory, that
  directory); for uploaded Composer and npm versions, the file in the
  stored archive; for PyPI, the long description in the stored core
  metadata, or in the sdist's `PKG-INFO` when none is stored; for apt, the
  extended description in the stored file's control fields, shown as
  plain text. Maven has none. A readme is read from what the registry already holds and never
  from the remote. While a mirror or the commit in it is gone, a version
  built from git shows no readme.
- Readme images: a relative one is served by the registry from the same
  commit or archive, to callers allowed to read the package, only when
  the version's readme shows it, only for image file extensions, at most
  5MiB, never through a symlink or out of the package's directory, and
  with `Content-Security-Policy: default-src 'none'; sandbox`, so an SVG
  can't run script in the registry's origin. Two are read at a time. For
  a version built from git the directory is the repository's (for a Go
  module in a directory, that directory) at the pinned commit, so a
  readme can show an image that isn't in the version's archive: one
  `export-ignore` leaves out, or one in a nested Go module. Whoever can
  push to the repository decides that.
  An absolute `https` one is loaded by the reader's browser from its host,
  which then sees the reader's address (no `Referer`). Such images and
  contributor avatars are all a page loads from another origin, and
  `img-src` is the only directive that allows it; whoever writes a readme can use it to learn
  who opens the page.
- Repository data from GitHub: for a package built from a remote of a
  `git` source with `github_app: true`, the package's page shows what
  GitHub says about that repository: description, homepage, topics,
  license, last push, whether it is archived, the open issue and pull
  request count, the top five contributors, and on a version's page the
  notes of the release of its tag. A package that another `git` source
  builds from the same `https://github.com/...` remote shows it too.
  - The repository is always the remote the operator configured. A
    repository or homepage URL in a package's own metadata is shown as a
    link and never looked up: otherwise whoever may publish one package
    could read any repository the installation reaches through these
    pages.
  - The requests carry the source's own installation token: narrowed to
    that source's repositories with `contents: read`, the same token its
    mirrors fetch with. No other permission is requested. They go to
    `api.github.com` only, through the allowlist and address checks of
    every upstream request, for the configured repositories only: nothing
    in an answer's body is followed. A redirect is followed only within
    `api.github.com` and without the token, so a renamed private
    repository reads as gone until its remote is updated.
  - A background loop refreshes the data every ten minutes with conditional
    requests and keeps it in memory. No page waits for GitHub or asks it
    anything. Each response is size-bounded, and release notes are cut at
    64KiB.
  - Whoever may read a package of a repository sees that repository's
    data, as they see its remote. In a repository of several packages that
    includes the repository's description and contributors, but only the
    release notes of the version's own tag.
  - Release notes are Markdown and pass the same allowlist and bounds as
    a readme. An absolute `https` image in them is loaded by the reader's
    browser from its host, as in a readme. Everything else is shown as
    text.
  - Contributor avatars are loaded by the reader's browser from
    `avatars.githubusercontent.com`, so GitHub sees the reader's address;
    an avatar URL on any other host is dropped. A readme's relative links
    become links to the file on GitHub at the version's commit.
  - When GitHub can't be read, pages show what was read last, or no
    repository data; `/status` reports a source after three failed
    refreshes, by kind of failure and count, without a repository's name.
- `/access` shows a caller their own login or tags, device name and rules,
  and those of no other caller.
