package gitmirror

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/resolve"
	"github.com/radiergummi/tspackages/internal/testutil"
)

// makeRepo builds a work tree with a commit and returns its path.
func makeRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	testutil.Git(t, dir, "init", "-q")
	write(t, dir, "composer.json", `{"name":"a/b"}`)
	write(t, dir, "src/a.php", "<?php")
	write(t, dir, "tests/t.php", "<?php")
	write(t, dir, ".gitattributes", "tests/ export-ignore\n")
	testutil.Git(t, dir, "add", ".")
	testutil.Git(t, dir, "commit", "-q", "-m", "one")
	return dir
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newMirror(t *testing.T, remote string) *Mirror {
	t.Helper()
	m, err := New(Options{Remote: remote, BaseDir: t.TempDir(), AllowFileRemotesForTesting: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSyncAndRefs(t *testing.T) {
	src := makeRepo(t)
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	testutil.Git(t, src, "tag", "-a", "v1.0.0", "-m", "rel")
	testutil.Git(t, src, "tag", "v1.1.0")
	testutil.Git(t, src, "tag", "-a", "treetag", "-m", "x", "HEAD^{tree}")
	testutil.Git(t, src, "-c", "advice.nestedTag=false", "tag", "-a", "nested", "-m", "n", "v1.0.0")

	m := newMirror(t, src)
	if m.LastSync().IsZero() {
		t.Error("LastSync not set")
	}
	refs, err := m.Refs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Ref{}
	for _, r := range refs {
		got[r.Name] = r
	}
	if len(got) != 4 {
		t.Fatalf("want 4 refs (tree tag skipped), got %+v", refs)
	}
	for _, n := range []string{"refs/tags/v1.0.0", "refs/tags/v1.1.0", "refs/heads/main", "refs/tags/nested"} {
		r, ok := got[n]
		if !ok || r.Commit != commit {
			t.Errorf("%s: %+v want commit %s", n, r, commit)
		}
	}
	if !got["refs/tags/v1.0.0"].IsTag || got["refs/heads/main"].IsTag {
		t.Error("IsTag wrong")
	}
	if got["refs/tags/v1.0.0"].Short != "v1.0.0" || got["refs/heads/main"].Short != "main" {
		t.Error("Short wrong")
	}
	b, err := m.DefaultBranch(context.Background())
	if err != nil || b != "main" {
		t.Errorf("DefaultBranch = %q, %v", b, err)
	}
}

func TestResyncSeesMovedTag(t *testing.T) {
	src := makeRepo(t)
	testutil.Git(t, src, "tag", "v1.0.0")
	m := newMirror(t, src)
	write(t, src, "x", "x")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "two")
	testutil.Git(t, src, "tag", "-f", "v1.0.0")
	want := testutil.Git(t, src, "rev-parse", "HEAD")
	if err := m.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	refs, _ := m.Refs(context.Background())
	for _, r := range refs {
		if r.Short == "v1.0.0" && r.Commit != want {
			t.Errorf("tag not updated: %s", r.Commit)
		}
	}
}

func TestRefsWithSlashTag(t *testing.T) {
	src := makeRepo(t)
	testutil.Git(t, src, "tag", "release/2026-01")
	m := newMirror(t, src)
	refs, _ := m.Refs(context.Background())
	for _, r := range refs {
		if r.Name == "refs/tags/release/2026-01" {
			if r.Short != "release/2026-01" {
				t.Errorf("Short = %q", r.Short)
			}
			return
		}
	}
	t.Fatal("tag missing")
}

func TestReadFile(t *testing.T) {
	src := makeRepo(t)
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	ctx := context.Background()
	b, err := m.ReadFile(ctx, commit, "composer.json")
	if err != nil || string(b) != `{"name":"a/b"}` {
		t.Fatalf("got %q, %v", b, err)
	}
	if _, err := m.ReadFile(ctx, commit, "nope.json"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	for _, p := range []string{"../x", "a/../b", "/etc/passwd", "", "./composer.json", "a/./b", "a//b", "a\nb"} {
		if _, err := m.ReadFile(ctx, commit, p); err == nil || errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("path %q: %v", p, err)
		}
	}
	for _, c := range []string{"HEAD", "main", commit[:39], commit + "; rm", "--help"} {
		if _, err := m.ReadFile(ctx, c, "composer.json"); err == nil {
			t.Errorf("commit %q accepted", c)
		}
	}
	if _, err := m.ReadFile(ctx, commit, "src"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("directory: %v", err)
	}
	zeros := strings.Repeat("0", 40)
	if _, err := m.ReadFile(ctx, zeros, "composer.json"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("unknown commit: %v", err)
	}
}

func TestArchiveExportIgnore(t *testing.T) {
	src := makeRepo(t)
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	var buf bytes.Buffer
	if err := m.ArchiveZip(context.Background(), commit, &buf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		if strings.HasPrefix(f.Name, "tests/") {
			t.Errorf("tests/ not ignored: %s", f.Name)
		}
	}
	if !slices.Contains(names, "composer.json") || !slices.Contains(names, "src/a.php") {
		t.Errorf("entries: %v", names)
	}
	if err := m.ArchiveZip(context.Background(), "main", &buf); err == nil {
		t.Error("non-sha commit accepted")
	}
}

func TestNewRemoteValidation(t *testing.T) {
	bad := []string{"https://u:p@example.com/x.git", "https://tok@example.com/x.git", "ssh://u:p@example.com/x.git", "file:///tmp/x", "/tmp/x", "ext::sh -c id", "http://example.com/x.git", "-oProxyCommand=x", "relative/path"}
	for _, r := range bad {
		if _, err := New(Options{Remote: r, BaseDir: t.TempDir()}); err == nil {
			t.Errorf("remote %q accepted", r)
		}
	}
	if _, err := New(Options{Remote: "ext::sh -c id", BaseDir: t.TempDir(), AllowFileRemotesForTesting: true}); err == nil {
		t.Error("ext:: accepted even with test hatch")
	}
	kh := filepath.Join(t.TempDir(), "kh")
	key := filepath.Join(t.TempDir(), "key")
	good := []Options{
		{Remote: "https://github.com/a/b.git"},
		{Remote: "https://github.com/a/b.git", Token: "tok"},
		{Remote: "ssh://git@github.com/a/b.git", SSHKeyPath: key, KnownHostsPath: kh},
		{Remote: "git@github.com:a/b.git", SSHKeyPath: key, KnownHostsPath: kh},
	}
	for _, o := range good {
		o.BaseDir = filepath.Join(t.TempDir(), "nested", "base")
		if _, err := New(o); err != nil {
			t.Errorf("%q: %v", o.Remote, err)
		}
	}
	// ssh needs known_hosts; unsafe paths are rejected
	if _, err := New(Options{Remote: "git@github.com:a/b.git", SSHKeyPath: key, BaseDir: t.TempDir()}); err == nil {
		t.Error("ssh without known_hosts accepted")
	}
	for _, p := range []string{"/a b/key", `/a"b/key`, "/a'b/key", "/k/kh#", "/k/id;id", "/k/*", "/k/a|b", "rel/key", "-oFoo"} {
		if _, err := New(Options{Remote: "git@github.com:a/b.git", SSHKeyPath: p, KnownHostsPath: kh, BaseDir: t.TempDir()}); err == nil {
			t.Errorf("key path %q accepted", p)
		}
	}
}

func TestBaseDirPerms(t *testing.T) {
	base := filepath.Join(t.TempDir(), "b")
	if _, err := New(Options{Remote: "https://x.example/a.git", BaseDir: base}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(base)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("base: %v %v", st, err)
	}
}

func TestTokenNotInArgv(t *testing.T) {
	bin := t.TempDir()
	rec := filepath.Join(t.TempDir(), "rec")
	script := "#!/bin/sh\n{ echo \"ARGV: $*\"; env; } >> " + rec + "\necho 'fatal: token=s3cret-tok' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_DIR", "/should/be/dropped")

	m, err := New(Options{Remote: "https://example.com/a/b.git", BaseDir: t.TempDir(), Token: "s3cret-tok"})
	if err != nil {
		t.Fatal(err)
	}
	err = m.Sync(context.Background())
	if err == nil {
		t.Fatal("fake git exits 1; want error")
	}
	if strings.Contains(err.Error(), "s3cret-tok") {
		t.Errorf("token leaked in error: %v", err)
	}
	if !strings.Contains(err.Error(), "***") {
		t.Errorf("expected redaction marker: %v", err)
	}
	b, _ := os.ReadFile(rec)
	out := string(b)
	var argv, env []string
	for l := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(l, "ARGV: ") {
			argv = append(argv, l)
		} else {
			env = append(env, l)
		}
	}
	if strings.Contains(strings.Join(argv, "\n"), "s3cret-tok") {
		t.Errorf("token in argv: %v", argv)
	}
	e := strings.Join(env, "\n")
	for _, want := range []string{"LC_ALL=C", "LANGUAGE=", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "} {
		if !strings.Contains(e, want) {
			t.Errorf("env missing %q", want)
		}
	}
	if strings.Contains(e, "GIT_DIR=") {
		t.Error("inherited GIT_DIR not dropped")
	}
	a := strings.Join(argv, "\n")
	for _, want := range []string{"protocol.file.allow=never", "protocol.ext.allow=never", "core.hooksPath=/dev/null",
		"credential.helper=", "http.followRedirects=false", "protocol.allow=never", "protocol.https.allow=always",
		"protocol.ssh.allow=always", "gc.auto=0", "maintenance.auto=false", " -- "} {
		if !strings.Contains(a, want) {
			t.Errorf("argv missing %q: %s", want, a)
		}
	}
}

func TestSSHCommandEnv(t *testing.T) {
	bin := t.TempDir()
	rec := filepath.Join(t.TempDir(), "rec")
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nenv >> "+rec+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	m, err := New(Options{Remote: "git@github.com:a/b.git", BaseDir: t.TempDir(), SSHKeyPath: "/k/id", KnownHostsPath: "/k/kh"})
	if err != nil {
		t.Fatal(err)
	}
	_ = m.Sync(context.Background())
	b, _ := os.ReadFile(rec)
	want := "GIT_SSH_COMMAND=ssh -F /dev/null -i /k/id -o IdentitiesOnly=yes -o UserKnownHostsFile=/k/kh -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o BatchMode=yes"
	if !strings.Contains(string(b), want) {
		t.Errorf("env:\n%s", b)
	}
}

func TestReadFileSizeCap(t *testing.T) {
	src := makeRepo(t)
	write(t, src, "big", strings.Repeat("x", maxReadFile+1))
	write(t, src, "ok", strings.Repeat("x", maxReadFile))
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "big")
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	if _, err := m.ReadFile(context.Background(), commit, "big"); err == nil || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("big: %v", err)
	}
	if b, err := m.ReadFile(context.Background(), commit, "ok"); err != nil || len(b) != maxReadFile {
		t.Errorf("ok: %d %v", len(b), err)
	}
}

func TestOnlyHeadsAndTagsAndDefaultBranchFollows(t *testing.T) {
	src := makeRepo(t)
	testutil.Git(t, src, "update-ref", "refs/pull/1/head", "HEAD")
	testutil.Git(t, src, "update-ref", "refs/merge-requests/1/head", "HEAD")
	testutil.Git(t, src, "checkout", "-q", "-b", "dev")
	m := newMirror(t, src)
	ctx := context.Background()
	if out := testutil.Git(t, m.dir, "for-each-ref", "refs/pull", "refs/merge-requests", "refs/remotes"); out != "" {
		t.Errorf("unexpected refs:\n%s", out)
	}
	if b, err := m.DefaultBranch(ctx); err != nil || b != "dev" {
		t.Errorf("DefaultBranch = %q, %v", b, err)
	}
	testutil.Git(t, src, "checkout", "-q", "main")
	if err := m.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if b, _ := m.DefaultBranch(ctx); b != "main" {
		t.Errorf("after switch DefaultBranch = %q", b)
	}
	if out := testutil.Git(t, m.dir, "for-each-ref", "refs/pull", "refs/merge-requests", "refs/remotes"); out != "" {
		t.Errorf("unexpected refs after resync:\n%s", out)
	}
}

func TestStaleLocksRemoved(t *testing.T) {
	src := makeRepo(t)
	m := newMirror(t, src)
	write(t, src, "x", "x")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "two")
	// Locks left by a killed process: the next process's first Sync removes them.
	write(t, m.dir, "refs/heads/main.lock", "")
	write(t, m.dir, "packed-refs.lock", "")
	m, err := New(m.opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(m.dir, "refs/heads/main.lock")); !os.IsNotExist(err) {
		t.Errorf("lock remains: %v", err)
	}
}

func TestStaleLocksRemovedAfterFailedFetch(t *testing.T) {
	src := makeRepo(t)
	m := newMirror(t, src)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.Sync(ctx); err == nil {
		t.Fatal("Sync with a cancelled context succeeded")
	}
	write(t, m.dir, "refs/heads/main.lock", "")
	testutil.Git(t, src, "commit", "-q", "--allow-empty", "-m", "two")
	if err := m.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(m.dir, "refs/heads/main.lock")); !os.IsNotExist(err) {
		t.Errorf("lock remains: %v", err)
	}
}

type rotating struct{ n int }

func (r *rotating) Token(context.Context) (string, error) {
	r.n++
	return fmt.Sprintf("ghs-tok-%d", r.n), nil
}

// With a token source, each network command authenticates with the source's
// current token, errors redact whichever token was used, and the mirror stays
// in one directory while the tokens change.
func TestTokenSourceRotates(t *testing.T) {
	bin := t.TempDir()
	rec := filepath.Join(t.TempDir(), "rec")
	// Local commands succeed; the first that reaches the remote records its
	// credential and fails, echoing it.
	script := "#!/bin/sh\ncase \" $* \" in *\" fetch \"*|*\" ls-remote \"*)\n" +
		"  env | grep '^GIT_CONFIG_VALUE_0=' >> " + rec + "\n  echo \"fatal: $GIT_CONFIG_VALUE_0\" >&2\n  exit 1;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	base := t.TempDir()
	src := &rotating{}
	m, err := New(Options{Remote: "https://github.com/a/b.git", BaseDir: base, Tokens: src, TokenSourceID: "github-app:42"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		err := m.Sync(context.Background())
		if err == nil {
			t.Fatal("fake git exits 1; want error")
		}
		basic := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("x-access-token:ghs-tok-%d", i)))
		if strings.Contains(err.Error(), basic) || strings.Contains(err.Error(), "ghs-tok-") {
			t.Errorf("sync %d: token leaked in error: %v", i, err)
		}
		b, _ := os.ReadFile(rec)
		if !strings.Contains(string(b), "Authorization: Basic "+basic) {
			t.Errorf("sync %d: git did not get the current token; env:\n%s", i, b)
		}
	}

	again, err := New(Options{Remote: "https://github.com/a/b.git", BaseDir: base, Tokens: &rotating{}, TokenSourceID: "github-app:42"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(Options{Remote: "https://github.com/a/b.git", BaseDir: base, Tokens: &rotating{}, TokenSourceID: "github-app:43"})
	if err != nil {
		t.Fatal(err)
	}
	if again.dir != m.dir || other.dir == m.dir {
		t.Error("mirror dir does not follow the token source's identity")
	}
	if _, err := New(Options{Remote: "https://github.com/a/b.git", BaseDir: base, Tokens: src}); err == nil {
		t.Error("a token source without an ID was accepted")
	}
	if _, err := New(Options{Remote: "https://github.com/a/b.git", BaseDir: base, Tokens: src, TokenSourceID: "x", Token: "t"}); err == nil {
		t.Error("a token source with a static token was accepted")
	}
}

func TestDirDependsOnCredentials(t *testing.T) {
	base := t.TempDir()
	mk := func(tok string) string {
		m, err := New(Options{Remote: "https://x.example/a.git", BaseDir: base, Token: tok})
		if err != nil {
			t.Fatal(err)
		}
		return m.dir
	}
	a1, a2 := mk("a"), mk("a")
	if a1 != a2 || a1 == mk("b") || a1 == mk("") {
		t.Error("mirror dir does not track credential identity")
	}
}

func TestCancelKillsProcessGroup(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nsleep 30 &\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	m, err := New(Options{Remote: "https://example.com/a.git", BaseDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := m.Sync(ctx); err == nil {
		t.Fatal("want error")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("cancel took %v", d)
	}
}

// A hung git that ignores SIGTERM (and has a child that does too) is ended by
// the per-Sync timeout and the group SIGKILL after killDelay.
func TestSyncTimeoutKillsHungGroup(t *testing.T) {
	bin := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "child")
	script := "#!/bin/sh\ntrap '' TERM\nsleep 30 &\necho $! > " + pidFile + "\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	m, err := New(Options{Remote: "https://example.com/a.git", BaseDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	m.syncTimeout, m.killDelay = 300*time.Millisecond, 300*time.Millisecond
	start := time.Now()
	if err := m.Sync(context.Background()); err == nil {
		t.Fatal("want error")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("hung sync took %v", d)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	deadline := time.Now().Add(2 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("child of hung git survived")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTransportTimeoutOptions(t *testing.T) {
	bin := t.TempDir()
	rec := filepath.Join(t.TempDir(), "rec")
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n{ echo \"ARGV: $*\"; env; } >> "+rec+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	m, err := New(Options{Remote: "git@github.com:a/b.git", BaseDir: t.TempDir(), KnownHostsPath: "/k/kh"})
	if err != nil {
		t.Fatal(err)
	}
	if m.syncTimeout != 10*time.Minute {
		t.Errorf("syncTimeout = %v", m.syncTimeout)
	}
	_ = m.Sync(context.Background())
	b, _ := os.ReadFile(rec)
	for _, want := range []string{"http.lowSpeedLimit=1000", "http.lowSpeedTime=60",
		"-o ConnectTimeout=30 -o ServerAliveInterval=15 -o ServerAliveCountMax=4"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in:\n%s", want, b)
		}
	}
}

// A failing ls-remote after a successful fetch keeps the HEAD, warns and still
// counts as a sync.
func TestLsRemoteFailureKeepsHead(t *testing.T) {
	src := makeRepo(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	m, err := New(Options{Remote: src, BaseDir: t.TempDir(), AllowFileRemotesForTesting: true,
		Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := m.LastSync()
	bin := t.TempDir()
	script := "#!/bin/sh\nfor a; do [ \"$a\" = ls-remote ] && { echo 'fatal: unable to access' >&2; exit 128; }; done\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	time.Sleep(10 * time.Millisecond)
	if err := m.Sync(context.Background()); err != nil {
		t.Fatalf("transient ls-remote failure failed the sync: %v", err)
	}
	if !m.LastSync().After(first) {
		t.Error("lastSync not updated")
	}
	if b, err := m.DefaultBranch(context.Background()); err != nil || b != "main" {
		t.Errorf("default branch = %q, %v", b, err)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("no warning logged: %s", logs.String())
	}
}

func TestSCPUserMustNotStartWithDash(t *testing.T) {
	if scpRe.MatchString("-u@github.com:a/b.git") {
		t.Error("user starting with - accepted")
	}
	if !scpRe.MatchString("git@github.com:a/b.git") || !scpRe.MatchString("_x.y-z@github.com:a/b.git") {
		t.Error("valid user rejected")
	}
}

func TestListTree(t *testing.T) {
	src := makeRepo(t)
	write(t, src, "packages/a/pyproject.toml", "[project]\n")
	testutil.Git(t, src, "add", ".")
	head := testutil.Git(t, src, "rev-parse", "HEAD")
	testutil.Git(t, src, "update-index", "--add", "--cacheinfo", "160000,"+head+",packages/a/vendored")
	testutil.Git(t, src, "commit", "-q", "-m", "two")
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)

	all, err := m.ListTree(context.Background(), commit, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(all, func(e TreeEntry) bool {
		return e.Path == "src/a.php" && e.Type == "blob" && e.Mode == "100644" && len(e.Object) == 40
	}) {
		t.Fatalf("whole tree: %+v", all)
	}
	sub, err := m.ListTree(context.Background(), commit, "packages/a")
	if err != nil {
		t.Fatal(err)
	}
	if len(sub) != 2 || !slices.ContainsFunc(sub, func(e TreeEntry) bool { return e.Path == "packages/a/vendored" && e.Type == "commit" }) {
		t.Fatalf("subdir: %+v", sub)
	}
}

func TestArchiveTar(t *testing.T) {
	src := makeRepo(t)
	write(t, src, "packages/a/x.py", "x")
	write(t, src, "packages/a/secret.txt", "s")
	write(t, src, ".gitattributes", "tests/ export-ignore\npackages/a/secret.txt export-ignore\n")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "two")
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	var buf bytes.Buffer
	if err := m.ArchiveTar(context.Background(), commit, []string{"packages/a", "composer.json"}, &buf); err != nil {
		t.Fatal(err)
	}
	var names []string
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag == tar.TypeReg {
			names = append(names, h.Name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"composer.json", "packages/a/x.py"}) {
		t.Fatalf("entries: %v (secret.txt must be export-ignored, src/ not requested)", names)
	}
}

// Repository paths are literal: glob characters and ":" magic in a directory
// name select only that directory.
// The service user's attributes file must not change archive bytes: git
// reads $XDG_CONFIG_HOME/git/attributes even with GIT_CONFIG_GLOBAL set.
func TestArchivesIgnoreUserAttributes(t *testing.T) {
	src := makeRepo(t)
	write(t, src, "src/b.php", "a\nb\n")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "two")
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	ctx := context.Background()
	archives := func() (zipped, tarred []byte) {
		t.Helper()
		var z, tr bytes.Buffer
		if err := m.ArchiveZip(ctx, commit, &z); err != nil {
			t.Fatal(err)
		}
		if err := m.ArchiveTar(ctx, commit, []string{"src"}, &tr); err != nil {
			t.Fatal(err)
		}
		return z.Bytes(), tr.Bytes()
	}
	wantZip, wantTar := archives()

	home := t.TempDir()
	write(t, home, ".config/git/attributes", "*.php eol=crlf\n")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	gotZip, gotTar := archives()
	if !bytes.Equal(gotZip, wantZip) {
		t.Error("ArchiveZip bytes depend on the user's attributes file")
	}
	if !bytes.Equal(gotTar, wantTar) {
		t.Error("ArchiveTar bytes depend on the user's attributes file")
	}
}

func TestPathsAreLiteral(t *testing.T) {
	src := makeRepo(t)
	write(t, src, "pkg[ab]/x.py", "x")
	write(t, src, "pkga/y.py", "y")
	write(t, src, ":(top)pkga/z.py", "z")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "two")
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	for _, dir := range []string{"pkg[ab]", ":(top)pkga"} {
		entries, err := m.ListTree(context.Background(), commit, dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || !strings.HasPrefix(entries[0].Path, dir+"/") {
			t.Errorf("ListTree(%q): %+v", dir, entries)
		}
		var buf bytes.Buffer
		if err := m.ArchiveTar(context.Background(), commit, []string{dir}, &buf); err != nil {
			t.Fatal(err)
		}
		var names []string
		tr := tar.NewReader(&buf)
		for h, err := tr.Next(); err == nil; h, err = tr.Next() {
			if h.Typeflag == tar.TypeReg {
				names = append(names, h.Name)
			}
		}
		if len(names) != 1 || !strings.HasPrefix(names[0], dir+"/") {
			t.Errorf("ArchiveTar(%q): %v", dir, names)
		}
	}
}

func TestIsAncestorAndCommitTime(t *testing.T) {
	src := makeRepo(t)
	base := testutil.Git(t, src, "rev-parse", "HEAD")
	testutil.Git(t, src, "checkout", "-q", "-b", "left")
	write(t, src, "l", "l")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "left")
	left := testutil.Git(t, src, "rev-parse", "HEAD")
	testutil.Git(t, src, "checkout", "-q", "-b", "right", base)
	write(t, src, "r", "r")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "right")
	right := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	ctx := context.Background()
	for _, c := range []struct {
		a, b string
		want bool
	}{{base, left, true}, {left, base, false}, {left, right, false}, {right, left, false}, {base, base, true}} {
		got, err := m.IsAncestor(ctx, c.a, c.b)
		if err != nil || got != c.want {
			t.Errorf("IsAncestor(%.7s, %.7s) = %v, %v; want %v", c.a, c.b, got, err, c.want)
		}
	}
	ts, err := m.CommitTime(ctx, left)
	if err != nil || time.Since(ts) > time.Hour || ts.After(time.Now().Add(time.Minute)) {
		t.Fatalf("CommitTime = %v, %v", ts, err)
	}
}

func TestTreePathValidation(t *testing.T) {
	src := makeRepo(t)
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	for _, p := range []string{"-x", "../x", "a/../b", "/abs", "a//b"} {
		if _, err := m.ListTree(context.Background(), commit, p); err == nil {
			t.Errorf("ListTree(%q) accepted", p)
		}
		if err := m.ArchiveTar(context.Background(), commit, []string{p}, io.Discard); err == nil {
			t.Errorf("ArchiveTar(%q) accepted", p)
		}
	}
	if _, err := m.IsAncestor(context.Background(), "main", commit); err == nil {
		t.Error("non-sha commit accepted")
	}
}

// TestDecomposedPaths: a path stored in NFD (as on Linux) is read and
// archived as listed; git on macOS would otherwise precompose it into a
// path the tree does not have.
func TestDecomposedPaths(t *testing.T) {
	src := makeRepo(t)
	run := func(in string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir, cmd.Stdin = src, strings.NewReader(in)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	dir := "pkg/é" // NFD
	blob := run("x\n", "hash-object", "-w", "--stdin")
	inner := run("100644 blob "+blob+"\tx.py\n", "mktree")
	mid := run("040000 tree "+inner+"\té\n", "mktree")
	top := run("040000 tree "+mid+"\tpkg\n", "mktree")
	commit := run("", "commit-tree", "-m", "nfd", top)
	run("", "update-ref", "refs/tags/nfd", commit)
	m := newMirror(t, src)
	if b, err := m.ReadFile(context.Background(), commit, dir+"/x.py"); err != nil || string(b) != "x\n" {
		t.Fatalf("ReadFile: %q %v", b, err)
	}
	var buf bytes.Buffer
	if err := m.ArchiveTar(context.Background(), commit, []string{dir}, &buf); err != nil {
		t.Fatalf("ArchiveTar: %v", err)
	}
	if !bytes.Contains(buf.Bytes(), []byte(dir+"/x.py")) {
		t.Fatal("archive lacks the file")
	}
}

// TestListTreeBytesCapped: ls-tree repeats each entry's full path, so a
// small tree can list gigabytes; a path over 4KiB, or a listing over
// 64MiB, is ErrTreeTooLarge.
func TestListTreeBytesCapped(t *testing.T) {
	src := makeRepo(t)
	run := func(in string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir, cmd.Stdin = src, strings.NewReader(in)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	blob := run("x\n", "hash-object", "-w", "--stdin")
	var sb strings.Builder
	for i := range 17000 {
		fmt.Fprintf(&sb, "100644 blob %s\tf%05d\n", blob, i)
	}
	wide := run(sb.String(), "mktree")
	deep := run("100644 blob "+blob+"\tf\n", "mktree")
	for range 300 {
		deep = run("040000 tree "+deep+"\td\n", "mktree")
	}
	for name, top := range map[string]string{
		"deep path": deep,
		"long path": run("100644 blob "+blob+"\t"+strings.Repeat("n", 5000)+"\n", "mktree"),
		"listing":   run("040000 tree "+wide+"\t"+strings.Repeat("d", 4000)+"\n", "mktree"),
	} {
		t.Run(name, func(t *testing.T) {
			commit := run("", "commit-tree", "-m", name, top)
			run("", "update-ref", "refs/tags/"+strings.ReplaceAll(name, " ", "-"), commit)
			m := newMirror(t, src)
			if _, err := m.ListTree(context.Background(), commit, ""); !errors.Is(err, ErrTreeTooLarge) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// moduleRepo builds a repository whose attributes would change a module
// archive if honoured.
func moduleRepo(t *testing.T) (src, commit string) {
	t.Helper()
	src = t.TempDir()
	testutil.Git(t, src, "init", "-q")
	write(t, src, ".gitattributes", "secret export-ignore\nv.txt export-subst\n")
	write(t, src, "secret", "s")
	write(t, src, "v.txt", "$Format:%H$")
	write(t, src, "tools/x.go", "package x")
	write(t, src, "top.go", "package top")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "one")
	return src, testutil.Git(t, src, "rev-parse", "HEAD")
}

func readZip(t *testing.T, b []byte) map[string]*zip.File {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*zip.File{}
	for _, f := range zr.File {
		out[f.Name] = f
	}
	return out
}

func zipContent(t *testing.T, f *zip.File) string {
	t.Helper()
	r, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestModuleArchiveEnv(t *testing.T) {
	m := newMirror(t, makeRepo(t))
	args, env := m.moduleArchiveCmd(strings.Repeat("a", 40), "")
	for _, want := range []string{"core.attributesFile=/dev/null", "core.autocrlf=input", "core.eol=lf", "-0", "--prefix=prefix/"} {
		if !slices.Contains(args, want) {
			t.Errorf("args lack %q: %v", want, args)
		}
	}
	for _, want := range []string{"GIT_ATTR_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"} {
		if !slices.Contains(env, want) {
			t.Errorf("env lacks %q", want)
		}
	}
}

func TestModuleArchiveIgnoresExportIgnore(t *testing.T) {
	src, commit := moduleRepo(t)
	m := newMirror(t, src)
	var buf bytes.Buffer
	if err := m.ArchiveModuleZip(context.Background(), commit, "", &buf); err != nil {
		t.Fatal(err)
	}
	files := readZip(t, buf.Bytes())
	if files["prefix/secret"] == nil {
		t.Errorf("export-ignore honoured: %v", files)
	}
	if f := files["prefix/v.txt"]; f == nil || zipContent(t, f) != "$Format:%H$" {
		t.Errorf("export-subst expanded")
	}
	buf.Reset()
	if err := m.ArchiveZip(context.Background(), commit, &buf); err != nil {
		t.Fatal(err)
	}
	if readZip(t, buf.Bytes())["secret"] != nil {
		t.Error("ArchiveZip no longer honours export-ignore")
	}
}

func TestModuleArchiveStored(t *testing.T) {
	src, commit := moduleRepo(t)
	m := newMirror(t, src)
	var buf bytes.Buffer
	if err := m.ArchiveModuleZip(context.Background(), commit, "", &buf); err != nil {
		t.Fatal(err)
	}
	for n, f := range readZip(t, buf.Bytes()) {
		if f.Method != zip.Store {
			t.Errorf("%s: method %d", n, f.Method)
		}
	}
}

func TestModuleArchiveSubdir(t *testing.T) {
	src, commit := moduleRepo(t)
	m := newMirror(t, src)
	var buf bytes.Buffer
	if err := m.ArchiveModuleZip(context.Background(), commit, "tools", &buf); err != nil {
		t.Fatal(err)
	}
	var files int
	for n, f := range readZip(t, buf.Bytes()) {
		if !f.FileInfo().IsDir() {
			files++
		}
		if n != "prefix/" && !strings.HasPrefix(n, "prefix/tools/") {
			t.Errorf("entry %q outside prefix/tools/", n)
		}
	}
	if files != 1 {
		t.Errorf("files: %d", files)
	}
	for _, bad := range []string{"../x", "-x", "/x", "a\nb"} {
		if err := m.ArchiveModuleZip(context.Background(), commit, bad, &buf); err == nil {
			t.Errorf("subdir %q accepted", bad)
		}
	}
}

func TestModuleArchiveFailures(t *testing.T) {
	src, commit := moduleRepo(t)
	m := newMirror(t, src)
	ctx := context.Background()
	err := m.ArchiveModuleZip(ctx, strings.Repeat("0", 40), "", io.Discard)
	if !errors.Is(err, ErrArchiveFailed) {
		t.Errorf("unknown commit: %v", err)
	}
	if err := m.ArchiveModuleZip(ctx, commit, "nope", io.Discard); !errors.Is(err, ErrArchiveFailed) {
		t.Errorf("missing subdir: %v", err)
	}
	// A writer that refuses (the caller's size cap) surfaces as its own error.
	errCap := errors.New("cap")
	if err := m.ArchiveModuleZip(ctx, commit, "", errWriter{errCap}); !errors.Is(err, errCap) || errors.Is(err, ErrArchiveFailed) {
		t.Errorf("writer error: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := m.ArchiveModuleZip(cctx, commit, "", io.Discard); errors.Is(err, ErrArchiveFailed) {
		t.Errorf("cancelled: %v", err)
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

func TestScratchRecreatedAfterPrune(t *testing.T) {
	src, commit := moduleRepo(t)
	m := newMirror(t, src)
	ctx := context.Background()
	if err := m.ArchiveModuleZip(ctx, commit, "", io.Discard); err != nil {
		t.Fatal(err)
	}
	scratch := strings.TrimSuffix(m.Dir(), ".git") + ".go-archive"
	if _, err := os.Stat(filepath.Join(scratch, "objects", "info", "alternates")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(scratch); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := m.ArchiveModuleZip(ctx, commit, "", &buf); err != nil {
		t.Fatal(err)
	}
	if readZip(t, buf.Bytes())["prefix/secret"] == nil {
		t.Error("recreated scratch repository lost its attributes")
	}
}

func TestReadFileMax(t *testing.T) {
	src := makeRepo(t)
	write(t, src, "big", strings.Repeat("x", 2<<20))
	if err := os.WriteFile(filepath.Join(src, "COPYING"), []byte("terms"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("COPYING", filepath.Join(src, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "big")
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	ctx := context.Background()
	if b, err := m.ReadFileMax(ctx, commit, "big", 16<<20); err != nil || len(b) != 2<<20 {
		t.Errorf("16 MiB cap: %d, %v", len(b), err)
	}
	if _, err := m.ReadFileMax(ctx, commit, "big", 1<<20); !errors.Is(err, ErrTooLarge) {
		t.Errorf("1 MiB cap: %v", err)
	}
	if _, err := m.ReadFileMax(ctx, commit, "src", 16<<20); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("directory: %v", err)
	}
	if _, err := m.ReadFileMax(ctx, commit, "nope", 16<<20); !errors.Is(err, resolve.ErrNotFound) || errors.Is(err, ErrNoCommit) {
		t.Errorf("missing path: %v", err)
	}
	// A missing commit is told apart from a missing path, and still wraps
	// resolve.ErrNotFound for callers that don't care.
	if _, err := m.ReadFileMax(ctx, strings.Repeat("0", 40), "LICENSE", 16<<20); !errors.Is(err, ErrNoCommit) || !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("missing commit: %v", err)
	}
	if b, err := m.ReadFileMax(ctx, commit, "LICENSE", 16<<20); err != nil || string(b) != "COPYING" {
		t.Errorf("symlink: %q, %v", b, err)
	}
	if _, err := m.ReadFileMax(ctx, commit, "a\rb", 16<<20); err == nil || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("CR path: %v", err)
	}
	if _, err := m.ReadFile(ctx, commit, "big"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("ReadFile keeps 1 MiB: %v", err)
	}
}

func TestResolveCommit(t *testing.T) {
	src := makeRepo(t)
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	ctx := context.Background()
	for _, hex := range []string{commit, commit[:7], commit[:12]} {
		got, err := m.ResolveCommit(ctx, hex)
		if err != nil || got != commit {
			t.Errorf("ResolveCommit(%s) = %q, %v; want %s", hex, got, err, commit)
		}
	}
	unknown := "0000000"
	if commit[:7] == unknown {
		unknown = "1111111"
	}
	if _, err := m.ResolveCommit(ctx, unknown); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("unknown prefix: %v, want ErrNotFound", err)
	}
	// An annotated tag object peels to its commit, whose id differs.
	testutil.Git(t, src, "tag", "-a", "v1.0.0", "-m", "rel")
	tagObj := testutil.Git(t, src, "rev-parse", "v1.0.0")
	if err := m.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	for _, hex := range []string{tagObj, tagObj[:12]} {
		if got, err := m.ResolveCommit(ctx, hex); !errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("a tag object's id %s = %q, %v; want ErrNotFound", hex, got, err)
		}
	}
	tree := testutil.Git(t, src, "rev-parse", "HEAD^{tree}")
	if _, err := m.ResolveCommit(ctx, tree); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("a tree: %v, want ErrNotFound", err)
	}
	for _, bad := range []string{"xyz", commit[:6], strings.ToUpper(commit[:7]), "-" + commit[:7]} {
		_, err := m.ResolveCommit(ctx, bad)
		if err == nil || errors.Is(err, resolve.ErrNotFound) {
			t.Errorf("ResolveCommit(%q) = %v, want an invalid-revision error", bad, err)
		}
	}
}

func TestParseBatchCheckAmbiguous(t *testing.T) {
	if _, err := parseBatchCheck("abcdef0^{commit} ambiguous"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("ambiguous: %v, want ErrNotFound", err)
	}
	if _, err := parseBatchCheck("abcdef0^{commit} missing"); !errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("missing: %v, want ErrNotFound", err)
	}
	sha := strings.Repeat("a", 40)
	if got, err := parseBatchCheck(sha + " commit 200"); err != nil || got != sha {
		t.Errorf("found: %q, %v", got, err)
	}
	if _, err := parseBatchCheck("garbage"); err == nil || errors.Is(err, resolve.ErrNotFound) {
		t.Errorf("garbage: %v, want a non-miss error", err)
	}
}

// sideCommit commits on a new branch side of src and returns to main.
func sideCommit(t *testing.T, src string) string {
	t.Helper()
	testutil.Git(t, src, "checkout", "-q", "-b", "side")
	write(t, src, "side", "s")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "side")
	c := testutil.Git(t, src, "rev-parse", "HEAD")
	testutil.Git(t, src, "checkout", "-q", "main")
	return c
}

func showRefs(t *testing.T, m *Mirror) string {
	t.Helper()
	return testutil.Git(t, m.Dir(), "show-ref")
}

func TestContainingRefs(t *testing.T) {
	src := makeRepo(t)
	base := testutil.Git(t, src, "rev-parse", "HEAD")
	side := sideCommit(t, src)
	m := newMirror(t, src)
	ctx := context.Background()

	got, err := m.ContainingRefs(ctx, base)
	if err != nil || !slices.Equal(got, []string{"refs/heads/main", "refs/heads/side"}) {
		t.Fatalf("ContainingRefs(base) = %v, %v", got, err)
	}
	got, err = m.ContainingRefs(ctx, side)
	if err != nil || !slices.Equal(got, []string{"refs/heads/side"}) {
		t.Fatalf("ContainingRefs(side) = %v, %v", got, err)
	}

	// The branch goes; the stored ref keeps the commit reachable.
	if err := m.EnsureStoredRefs(ctx, []string{side}); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, src, "branch", "-q", "-D", "side")
	if err := m.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = m.ContainingRefs(ctx, side)
	if err != nil || !slices.Equal(got, []string{StoredRefPrefix + side}) {
		t.Fatalf("ContainingRefs(side) after the branch went = %v, %v", got, err)
	}
	if _, err := m.ContainingRefs(ctx, "main"); err == nil {
		t.Error("a non-commit-id argument was accepted")
	}
}

func TestMergedTags(t *testing.T) {
	src := makeRepo(t)
	base := testutil.Git(t, src, "rev-parse", "HEAD")
	testutil.Git(t, src, "tag", "-a", "v1.0.0", "-m", "rel")
	testutil.Git(t, src, "tag", "v1.0.1")
	write(t, src, "x", "x")
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "two")
	head := testutil.Git(t, src, "rev-parse", "HEAD")
	testutil.Git(t, src, "tag", "v1.1.0")
	m := newMirror(t, src)
	ctx := context.Background()

	got, err := m.MergedTags(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	want := []Ref{
		{Name: "refs/tags/v1.0.0", Short: "v1.0.0", Commit: base, IsTag: true},
		{Name: "refs/tags/v1.0.1", Short: "v1.0.1", Commit: base, IsTag: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("MergedTags(base) = %+v, want %+v", got, want)
	}
	got, err = m.MergedTags(ctx, head)
	if err != nil || len(got) != 3 || got[2].Commit != head {
		t.Fatalf("MergedTags(head) = %+v, %v", got, err)
	}
}

func TestStoredRefsSurviveSync(t *testing.T) {
	src := makeRepo(t)
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	ctx := context.Background()
	if err := m.EnsureStoredRefs(ctx, []string{commit}); err != nil {
		t.Fatal(err)
	}
	if err := m.EnsureStoredRefs(ctx, []string{commit}); err != nil {
		t.Fatalf("a second EnsureStoredRefs: %v", err)
	}
	if err := m.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(showRefs(t, m), StoredRefPrefix+commit) {
		t.Fatal("the stored ref did not survive a pruning fetch")
	}
	refs, err := m.Refs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		if strings.HasPrefix(r.Name, StoredRefPrefix) {
			t.Fatalf("Refs lists a stored ref: %+v", r)
		}
	}
}

func TestEnsureStoredRefsSkipsAbsent(t *testing.T) {
	src := makeRepo(t)
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	ctx := context.Background()
	absent := strings.Repeat("0", 40)
	if err := m.EnsureStoredRefs(ctx, []string{absent, commit}); err != nil {
		t.Fatal(err)
	}
	refs := showRefs(t, m)
	if strings.Contains(refs, absent) || !strings.Contains(refs, StoredRefPrefix+commit) {
		t.Fatalf("refs = %s", refs)
	}
	if err := m.EnsureStoredRefs(ctx, []string{"HEAD"}); err == nil {
		t.Error("a non-commit-id argument was accepted")
	}
	ok, err := m.HasCommit(ctx, commit)
	if err != nil || !ok {
		t.Errorf("HasCommit(present) = %v, %v", ok, err)
	}
	ok, err = m.HasCommit(ctx, absent)
	if err != nil || ok {
		t.Errorf("HasCommit(absent) = %v, %v", ok, err)
	}
}

func TestListDirAndEntry(t *testing.T) {
	src := makeRepo(t)
	write(t, src, "README.md", "# r")
	write(t, src, "docs/a.png", "png")
	write(t, src, "docs/deep/b.png", "png")
	if err := os.Symlink("a.png", filepath.Join(src, "docs", "link.png")); err != nil {
		t.Fatal(err)
	}
	testutil.Git(t, src, "add", ".")
	testutil.Git(t, src, "commit", "-q", "-m", "two")
	commit := testutil.Git(t, src, "rev-parse", "HEAD")
	m := newMirror(t, src)
	ctx := context.Background()

	names := func(es []TreeEntry) []string {
		var out []string
		for _, e := range es {
			out = append(out, e.Type+" "+e.Path)
		}
		slices.Sort(out)
		return out
	}
	root, err := m.ListDir(ctx, commit, "")
	if err != nil {
		t.Fatal(err)
	}
	// Only what is directly in the directory: a subdirectory is one entry.
	if got := names(root); !slices.Contains(got, "blob README.md") || !slices.Contains(got, "tree docs") || slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "/") }) {
		t.Errorf("root = %v", got)
	}
	docs, err := m.ListDir(ctx, commit, "docs")
	if err != nil {
		t.Fatal(err)
	}
	if got := names(docs); !slices.Equal(got, []string{"blob docs/a.png", "blob docs/link.png", "tree docs/deep"}) {
		t.Errorf("docs = %v", got)
	}
	for _, dir := range []string{"missing", "README.md", "docs/a.png"} {
		if es, err := m.ListDir(ctx, commit, dir); err != nil || len(es) != 0 {
			t.Errorf("%q: %v, %v, want nothing", dir, es, err)
		}
	}
	for p, want := range map[string]string{"README.md": "100644 blob", "docs/link.png": "120000 blob", "docs": "040000 tree", "docs/deep/b.png": "100644 blob"} {
		e, ok, err := m.Entry(ctx, commit, p)
		if err != nil || !ok || e.Mode+" "+e.Type != want || e.Path != p {
			t.Errorf("%q: %+v, %v, %v, want %s", p, e, ok, err, want)
		}
	}
	// A path through a symlink or a file, or one that isn't there, has no entry.
	for _, p := range []string{"missing.png", "docs/link.png/x", "README.md/x", "doc"} {
		if e, ok, err := m.Entry(ctx, commit, p); err != nil || ok {
			t.Errorf("%q: %+v, %v, %v, want none", p, e, ok, err)
		}
	}
	for _, p := range []string{"", "../x", "/etc/passwd", "-x", "a/../b"} {
		if _, _, err := m.Entry(ctx, commit, p); err == nil {
			t.Errorf("Entry(%q): no error", p)
		}
	}
}
