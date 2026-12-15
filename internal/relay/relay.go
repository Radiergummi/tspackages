// Package relay fetches an upstream artifact once, streams it to every
// client asking for it while it downloads, and caches it only after its
// digest matched.
package relay

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/radiergummi/tspackages/internal/storage"
	"github.com/radiergummi/tspackages/internal/workdir"
)

// Digest is the expected digest of an artifact, as hex; empty fields are not
// checked.
type Digest struct{ SHA1, SHA256, SHA512 string }

// Result is what a completed download observed. SHA512 is computed only
// when the download's Digest declares one.
type Result struct {
	SHA1, SHA256, SHA512 string
	Size                 int64
	Path                 string // the completed temp file; readable only while onCommit runs, "" on cache hits
}

// Fetch opens the upstream artifact, returning its body and declared size
// (-1 if unknown).
type Fetch func(ctx context.Context) (io.ReadCloser, int64, error)

// ErrStalled is returned by readers of a download whose upstream sent nothing
// for the idle timeout.
var ErrStalled = errors.New("relay: upstream stalled")

// defaultIdle is how long an upstream may send nothing before its download
// fails. There is no total timeout: multi-GB artifacts take as long as they
// take while bytes keep arriving.
const defaultIdle = 2 * time.Minute

// ErrDigestMismatch is returned by a reader whose artifact did not match
// the expected digest.
var ErrDigestMismatch = errors.New("relay: digest mismatch")

// Relay shares one fetch per key among concurrent readers.
type Relay struct {
	cache  *storage.Cache
	tmpDir string
	log    *slog.Logger
	idle   time.Duration

	mu       sync.Mutex
	inflight map[string]*download
	finished uint64 // downloads that left inflight after starting to stream

	// Fetches still running, cache writes included; guarded by mu. drained
	// is closed when running drops to zero. Not a sync.WaitGroup: a download
	// may start while Drain waits.
	running int
	drained chan struct{}

	afterMiss    func() // test hook: runs after Open's first cache miss
	beforeWait   func() // test hook: runs before Open or Evict waits for a download to end
	beforeCommit func() // test hook: runs once a download is verified, before its cache write
}

// sameDigest reports whether a and b expect the same bytes: every field
// equal, ignoring case. A field set on one side only makes them differ.
func sameDigest(a, b Digest) bool {
	return strings.EqualFold(a.SHA1, b.SHA1) && strings.EqualFold(a.SHA256, b.SHA256) &&
		strings.EqualFold(a.SHA512, b.SHA512)
}

// Evict removes key from the cache unless it holds, or is about to hold,
// bytes matching want. A download of key in flight expecting want is left
// alone: it started on a cache miss. One expecting another digest is waited
// out first, so its cache write can't land after the eviction, and what it
// cached is kept if it matches want.
func (r *Relay) Evict(ctx context.Context, key string, want Digest) error {
	r.mu.Lock()
	dl := r.inflight[key]
	r.mu.Unlock()
	if dl != nil {
		if sameDigest(dl.want, want) {
			return nil
		}
		if err := r.awaitEnd(ctx, dl); err != nil {
			return err
		}
		dl.mu.Lock()
		keep := dl.err == nil && check(computed(want, dl.res), dl.res) == nil
		dl.mu.Unlock()
		if keep {
			return nil
		}
	}
	return r.cache.Delete(ctx, key)
}

// awaitEnd waits until dl's run has ended, its cache write included.
func (r *Relay) awaitEnd(ctx context.Context, dl *download) error {
	if r.beforeWait != nil {
		r.beforeWait()
	}
	select {
	case <-dl.ended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// New returns a Relay keeping downloads in progress in tmpDir, which it
// creates (mode 0700) and empties. log nil means slog.Default().
func New(cache *storage.Cache, tmpDir string, log *slog.Logger) (*Relay, error) {
	if log == nil {
		log = slog.Default()
	}
	if err := workdir.EnsurePrivateDir(tmpDir); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(tmpDir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if err := os.RemoveAll(filepath.Join(tmpDir, e.Name())); err != nil {
			return nil, fmt.Errorf("relay: remove leftover %s: %w", e.Name(), err)
		}
	}
	return &Relay{cache: cache, tmpDir: tmpDir, log: log, idle: defaultIdle, inflight: map[string]*download{}}, nil
}

// Open returns the cached object under key, or starts (or joins) the one
// fetch for key and returns a reader that streams it as it arrives. A failure
// to open the upstream is returned here; anything later comes from Read.
//
// The reader withholds the artifact's last byte until the digest matched and
// onCommit (if any) succeeded, so a client never gets the whole artifact
// before it is verified; then it hands the byte out and returns io.EOF. The
// cache write runs on in the background and doesn't hold readers up. On a
// mismatch the reader returns ErrDigestMismatch and nothing is cached. A cache
// hit is re-checked against want while it streams, its last byte likewise
// withheld until the check passed: a mismatch fails the read and drops the
// entry. The returned size is -1 when unknown; hit reports a cache hit.
//
// Only a download expecting the same digest (sameDigest) is joined. One
// found in flight expecting another is waited out instead; if what it cached
// doesn't match want, the artifact is fetched again without dropping it, and
// that fetch replaces it only if the upstream's bytes match want.
// A download that left the in-flight set between the cache miss and that
// check isn't seen: its entry is a cache hit like any other, and a mismatch
// fails that read as above.
func (r *Relay) Open(ctx context.Context, key string, want Digest, fetch Fetch, onCommit func(context.Context, Result) error) (body io.ReadCloser, size int64, hit bool, err error) {
	var dl *download
	joined := false
	skipCache := false // what is cached doesn't match want: fetch, don't drop it
	// A download expecting want is joined before the cache is asked: one
	// still writing to the cache holds the verified bytes already, and a
	// cache lookup would wait for that write. A download that finished
	// between the cache miss and the in-flight check has committed (or
	// failed) and left the in-flight set: look in the cache once more before
	// starting a second fetch.
	for retried := false; ; retried = true {
		r.mu.Lock()
		gen := r.finished
		if d, ok := r.inflight[key]; ok && sameDigest(d.want, want) {
			d.readers++
			r.mu.Unlock()
			dl = d
			break
		}
		r.mu.Unlock()
		if !skipCache {
			rc, size, err := r.cache.Open(ctx, key)
			if err == nil {
				return r.verifying(rc, key, want, size), size, true, nil
			}
			if !errors.Is(err, storage.ErrNotFound) {
				return nil, 0, false, err
			}
		}
		if r.afterMiss != nil {
			r.afterMiss()
		}

		r.mu.Lock()
		dl, joined = r.inflight[key]
		if joined && !sameDigest(dl.want, want) {
			r.mu.Unlock()
			if err := r.awaitEnd(ctx, dl); err != nil {
				return nil, 0, false, err
			}
			dl.mu.Lock()
			// What it cached is left alone: a fetch of our own is cached only
			// if the upstream's bytes match want, so whichever digest the
			// upstream serves ends up cached.
			skipCache = dl.err == nil && check(computed(want, dl.res), dl.res) != nil
			dl.mu.Unlock()
			continue
		}
		if !joined && r.finished != gen && !retried {
			r.mu.Unlock()
			continue
		}
		var runCtx context.Context
		if joined {
			dl.readers++
		} else {
			// The fetch outlives this request (others may join) but not its
			// last reader: leave cancels it.
			runCtx, dl = r.newDownload(ctx, key, want)
		}
		r.mu.Unlock()
		if !joined {
			go func() {
				defer r.runEnded()
				r.run(runCtx, dl, want, fetch, onCommit)
			}()
		}
		break
	}
	select {
	case <-dl.ready:
	case <-ctx.Done():
		r.leave(dl)
		return nil, 0, false, ctx.Err()
	}
	if dl.openErr != nil {
		r.leave(dl)
		return nil, 0, false, dl.openErr
	}
	rd := &reader{r: r, dl: dl, ctx: ctx}
	// Wake a Read waiting for bytes when the request ends.
	rd.stop = context.AfterFunc(ctx, func() {
		dl.mu.Lock()
		dl.cond.Broadcast()
		dl.mu.Unlock()
	})
	return rd, dl.size, false, nil
}

// Wait blocks until no fetch is running, cache writes included: readers
// finish before that write does.
func (r *Relay) Wait() { _ = r.Drain(context.Background()) }

// Drain waits until no fetch is running, cache writes included, or ctx ends.
// A fetch that starts while others still run is waited for too; one that
// starts after the last ended is not.
func (r *Relay) Drain(ctx context.Context) error {
	r.mu.Lock()
	drained := r.drained
	r.mu.Unlock()
	if drained == nil {
		return nil
	}
	select {
	case <-drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// runEnded counts a fetch out; the last one marks the relay idle.
func (r *Relay) runEnded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running--; r.running == 0 {
		close(r.drained)
		r.drained = nil
	}
}

// newDownload registers a download for key with one reader and counts its
// fetch as running. r.mu is held.
func (r *Relay) newDownload(ctx context.Context, key string, want Digest) (context.Context, *download) {
	if r.running++; r.running == 1 {
		r.drained = make(chan struct{})
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	dl := &download{key: key, want: want, readers: 1, ready: make(chan struct{}), ended: make(chan struct{}), cancel: cancel}
	dl.cond = sync.NewCond(&dl.mu)
	r.inflight[key] = dl
	return runCtx, dl
}

type download struct {
	key   string
	want  Digest        // what the run checks the bytes against
	ready chan struct{} // closed once the upstream answered (openErr or file set)
	ended chan struct{} // closed once the run ended, its cache write included

	openErr error
	file    *os.File // temp file; read with ReadAt, closed once run ended and no reader is left
	size    int64
	cancel  context.CancelFunc // cancels the fetch; set before the download is shared

	mu         sync.Mutex
	cond       *sync.Cond
	written    int64
	committing bool // digest matched; the last reader leaving no longer cancels
	verified   bool // digest matched and onCommit succeeded: readers may finish
	done       bool
	err        error  // final outcome once done; nil = verified and committed
	res        Result // what the run observed, once done without err

	// Guarded by Relay.mu.
	readers    int
	runEnded   bool
	fileClosed bool
}

func (r *Relay) run(ctx context.Context, dl *download, want Digest, fetch Fetch, onCommit func(context.Context, Result) error) {
	defer close(dl.ended)
	cancel := dl.cancel
	body, size, err := fetch(ctx)
	if err == nil {
		dl.file, err = os.CreateTemp(r.tmpDir, "dl-*")
		if err != nil {
			body.Close()
		}
	}
	dl.size = size
	if err != nil {
		cancel()
		dl.openErr = err
		dl.mu.Lock()
		dl.done, dl.err = true, err
		dl.mu.Unlock()
		r.mu.Lock()
		r.forget(dl)
		dl.runEnded = true
		r.mu.Unlock()
		close(dl.ready)
		return
	}
	close(dl.ready)

	path := dl.file.Name()
	h1, h256, h512 := sha1.New(), sha256.New(), sha512For(want)
	var stalled atomic.Bool
	timer := time.AfterFunc(r.idle, func() { stalled.Store(true); cancel() })
	res, err := dl.copy(body, h1, h256, h512, func() { timer.Reset(r.idle) })
	timer.Stop()
	body.Close()
	if err != nil && stalled.Load() {
		err = ErrStalled
	}
	if err == nil {
		err = check(want, res)
	}
	if err == nil {
		// Under dl.mu, as leave cancels under it: either leave saw this
		// flag, or the cancellation is visible here.
		dl.mu.Lock()
		if err = ctx.Err(); err == nil {
			dl.committing = true
		}
		dl.mu.Unlock()
	}
	if err == nil && onCommit != nil {
		res.Path = path
		err = onCommit(ctx, res)
		res.Path = ""
	}
	if err == nil {
		dl.mu.Lock()
		dl.verified = true
		dl.cond.Broadcast()
		dl.mu.Unlock()
		if r.beforeCommit != nil {
			r.beforeCommit()
		}
		err = r.commit(ctx, dl.key, path)
	}
	cancel()
	// Commit or not, the key is free for a new fetch from here on.
	r.mu.Lock()
	r.forget(dl)
	r.finished++
	dl.runEnded = true
	r.closeIfIdle(dl)
	r.mu.Unlock()
	dl.mu.Lock()
	dl.done, dl.err, dl.res = true, err, res
	dl.cond.Broadcast()
	dl.mu.Unlock()
	// The path is no longer needed: readers hold the open file.
	os.Remove(path)
	if err != nil && !errors.Is(err, context.Canceled) {
		r.log.Warn("relay: download failed", "key", dl.key, "error", err)
	}
}

// sha512For returns a SHA-512 hash when want declares one, else nil: no
// other caller needs it, and it is the costliest of the three.
func sha512For(want Digest) hash.Hash {
	if want.SHA512 == "" {
		return nil
	}
	return sha512.New()
}

// sumHex is h's sum as hex, or "" for a nil h.
func sumHex(h hash.Hash) string {
	if h == nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// copy writes body to the temp file and the hashes (h512 may be nil),
// waking readers after every chunk.
func (dl *download) copy(body io.Reader, h1, h256, h512 hash.Hash, progress func()) (Result, error) {
	buf := make([]byte, 256<<10)
	var total int64
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			progress()
			if _, err := dl.file.WriteAt(buf[:n], total); err != nil {
				return Result{}, err
			}
			h1.Write(buf[:n])
			h256.Write(buf[:n])
			if h512 != nil {
				h512.Write(buf[:n])
			}
			total += int64(n)
			dl.mu.Lock()
			dl.written = total
			dl.cond.Broadcast()
			dl.mu.Unlock()
		}
		if errors.Is(rerr, io.EOF) {
			return Result{SHA1: hex.EncodeToString(h1.Sum(nil)), SHA256: hex.EncodeToString(h256.Sum(nil)), SHA512: sumHex(h512), Size: total}, nil
		}
		if rerr != nil {
			return Result{}, rerr
		}
	}
}

// computed is want without the SHA-512 when got has none: a download that
// declared no SHA-512 didn't compute one, and a cache read expecting it
// verifies it itself.
func computed(want Digest, got Result) Digest {
	if got.SHA512 == "" {
		want.SHA512 = ""
	}
	return want
}

func check(want Digest, got Result) error {
	if want.SHA256 != "" && !strings.EqualFold(want.SHA256, got.SHA256) {
		return fmt.Errorf("%w: sha256 want %s, got %s", ErrDigestMismatch, want.SHA256, got.SHA256)
	}
	if want.SHA1 != "" && !strings.EqualFold(want.SHA1, got.SHA1) {
		return fmt.Errorf("%w: sha1 want %s, got %s", ErrDigestMismatch, want.SHA1, got.SHA1)
	}
	if want.SHA512 != "" && !strings.EqualFold(want.SHA512, got.SHA512) {
		return fmt.Errorf("%w: sha512 want %s, got %s", ErrDigestMismatch, want.SHA512, got.SHA512)
	}
	return nil
}

// commit copies the verified temp file into the cache through its own file
// handle, so readers' offsets are untouched.
func (r *Relay) commit(ctx context.Context, key, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := r.cache.Put(ctx, key, f); err != nil {
		return fmt.Errorf("relay: cache %s: %w", key, err)
	}
	return nil
}

// leave drops one reader without waiting for anything. The last one cancels
// an unfinished fetch that isn't committing yet and takes it out of the
// in-flight set, so a later reader starts afresh instead of joining it.
func (r *Relay) leave(dl *download) {
	r.mu.Lock()
	defer r.mu.Unlock()
	dl.readers--
	if dl.readers > 0 {
		return
	}
	dl.mu.Lock()
	if !dl.done && !dl.committing {
		dl.cancel()
		r.forget(dl)
	}
	dl.mu.Unlock()
	r.closeIfIdle(dl)
}

// forget takes dl out of the in-flight set unless a newer download for its
// key replaced it. r.mu is held.
func (r *Relay) forget(dl *download) {
	if r.inflight[dl.key] == dl {
		delete(r.inflight, dl.key)
	}
}

// closeIfIdle closes the temp file once run has ended and no reader is
// left. r.mu is held; runEnded orders run's file assignment before this.
func (r *Relay) closeIfIdle(dl *download) {
	if dl.readers == 0 && dl.runEnded && !dl.fileClosed && dl.file != nil {
		dl.fileClosed = true
		dl.file.Close()
	}
}

// reader follows a download's temp file as it grows.
type reader struct {
	r      *Relay
	dl     *download
	ctx    context.Context // the request; Read gives up when it ends
	stop   func() bool     // unregisters the wake-up on ctx
	off    int64
	closed bool
}

// Read hands out what was written so far, except the last byte until the
// download is verified. Once verified it reads to the end, whatever the cache
// write's outcome.
func (rd *reader) Read(p []byte) (int, error) {
	dl := rd.dl
	dl.mu.Lock()
	var limit int64
	for {
		limit = dl.written
		if !dl.verified {
			limit--
		}
		if rd.off < limit || dl.verified || dl.done || rd.ctx.Err() != nil {
			break
		}
		dl.cond.Wait()
	}
	verified, done, err := dl.verified, dl.done, dl.err
	dl.mu.Unlock()
	switch {
	case !verified && done:
		return 0, err
	case rd.off < limit:
		n, rerr := dl.file.ReadAt(p[:min(int64(len(p)), limit-rd.off)], rd.off)
		rd.off += int64(n)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return n, rerr
		}
		return n, nil
	case verified:
		return 0, io.EOF
	}
	return 0, rd.ctx.Err()
}

func (rd *reader) Close() error {
	if rd.closed {
		return nil
	}
	rd.closed = true
	rd.stop()
	rd.r.leave(rd.dl)
	return nil
}

// verifying wraps a cache hit of size bytes: read in order from the start to
// the end, its bytes must match want, else the last Read fails and the entry
// is dropped. The last byte is handed out only after the check passed. A Seek
// away from the current position turns the check off (ranged requests read
// only part of the object).
func (r *Relay) verifying(rc io.ReadCloser, key string, want Digest, size int64) io.ReadCloser {
	if want == (Digest{}) {
		return rc
	}
	v := &verifier{rc: rc, relay: r, key: key, want: want, size: size, h1: sha1.New(), h256: sha256.New(), h512: sha512For(want), on: true}
	if _, ok := rc.(io.Seeker); ok {
		return &seekingVerifier{v}
	}
	return v
}

type verifier struct {
	rc             io.ReadCloser
	relay          *Relay
	key            string
	want           Digest
	size           int64
	h1, h256, h512 hash.Hash
	n              int64
	on             bool
}

func (v *verifier) Read(p []byte) (int, error) {
	if !v.on {
		return v.rc.Read(p)
	}
	// Read the last byte on its own, so it can be held back until checked.
	if v.n < v.size-1 {
		p = p[:min(int64(len(p)), v.size-1-v.n)]
	} else if v.n == v.size-1 && len(p) > 1 {
		p = p[:1]
	}
	n, err := v.rc.Read(p)
	v.h1.Write(p[:n])
	v.h256.Write(p[:n])
	if v.h512 != nil {
		v.h512.Write(p[:n])
	}
	v.n += int64(n)
	last := n > 0 && v.n == v.size
	if last || errors.Is(err, io.EOF) {
		if cerr := v.check(); cerr != nil {
			if last {
				n = 0
			}
			return n, cerr
		}
	}
	return n, err
}

// check compares what was read with want, dropping the entry on a mismatch.
func (v *verifier) check() error {
	got := Result{SHA1: hex.EncodeToString(v.h1.Sum(nil)), SHA256: hex.EncodeToString(v.h256.Sum(nil)), SHA512: sumHex(v.h512), Size: v.n}
	err := check(v.want, got)
	if err != nil {
		if derr := v.relay.cache.Delete(context.Background(), v.key); derr != nil {
			v.relay.log.Warn("relay: dropping a corrupt cache entry failed", "key", v.key, "error", derr)
		}
	}
	return err
}

func (v *verifier) Close() error { return v.rc.Close() }

type seekingVerifier struct{ *verifier }

func (s *seekingVerifier) Seek(offset int64, whence int) (int64, error) {
	abs, err := s.rc.(io.Seeker).Seek(offset, whence)
	if err == nil && abs != s.n {
		s.on = false
	}
	if err == nil && abs == 0 && s.n == 0 {
		s.on = true // http.ServeContent seeks to the end and back before reading
	}
	return abs, err
}
