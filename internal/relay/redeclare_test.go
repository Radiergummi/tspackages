package relay

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/storage"
)

// newHeldRelay returns a relay whose verified downloads wait to start their
// cache write until release runs.
func newHeldRelay(t *testing.T) (r *Relay, cache *storage.Cache, release func()) {
	t.Helper()
	r, cache, _ = newRelay(t)
	held := make(chan struct{})
	r.beforeCommit = func() { <-held }
	release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(release) // registered after newRelay's Wait, so it runs first
	return r, cache, release
}

// readAllOf opens "k" with want and reads it to the end.
func readAllOf(t *testing.T, r *Relay, want Digest, fetch Fetch) []byte {
	t.Helper()
	rc, _, _, err := r.Open(context.Background(), "k", want, fetch, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %q: %v", got, err)
	}
	return got
}

// TestJoinerWithOtherDigestGetsItsOwnBytes: a request expecting other bytes
// than a download still committing doesn't join it; it waits for that run to
// end and fetches its own, which replaces what the run cached.
func TestJoinerWithOtherDigestGetsItsOwnBytes(t *testing.T) {
	r, cache, release := newHeldRelay(t)
	old, fresh := []byte("old artifact"), []byte("fresh artifact")
	var oldCalls, freshCalls atomic.Int32
	if got := readAllOf(t, r, digestOf(old), bytesFetch(old, &oldCalls)); !bytes.Equal(got, old) {
		t.Fatalf("first read %q", got)
	}
	// The first download is verified and its cache write held: release it
	// once the second request waits for that run to end.
	r.beforeWait = release
	if got := readAllOf(t, r, digestOf(fresh), bytesFetch(fresh, &freshCalls)); !bytes.Equal(got, fresh) {
		t.Fatalf("second read %q", got)
	}
	if oldCalls.Load() != 1 || freshCalls.Load() != 1 {
		t.Fatalf("fetches: old %d, fresh %d", oldCalls.Load(), freshCalls.Load())
	}
	r.Wait()
	rc, _, err := cache.Get(context.Background(), "k")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if got, _ := io.ReadAll(rc); !bytes.Equal(got, fresh) {
		t.Fatalf("cached %q", got)
	}
}

// TestSameDigest: only equal digests join; a field set on one side and not
// the other makes them differ.
func TestSameDigest(t *testing.T) {
	s1, s2 := Digest{SHA1: "AB"}, Digest{SHA256: "cd"}
	for _, c := range []struct {
		a, b Digest
		same bool
	}{
		{Digest{}, Digest{}, true},
		{s1, Digest{SHA1: "ab"}, true},
		{s1, Digest{}, false},
		{Digest{}, s2, false},
		{s1, s2, false},
		{Digest{SHA1: "ab", SHA256: "cd"}, s1, false},
	} {
		if got := sameDigest(c.a, c.b); got != c.same {
			t.Errorf("sameDigest(%+v, %+v) = %v", c.a, c.b, got)
		}
	}
}

// TestEvictWaitsForCommit: an eviction while a download of other bytes is
// still being cached takes effect after that write, not before it.
func TestEvictWaitsForCommit(t *testing.T) {
	r, cache, release := newHeldRelay(t)
	old := []byte("redeclared")
	var calls atomic.Int32
	readAllOf(t, r, digestOf(old), bytesFetch(old, &calls))
	r.beforeWait = release
	if err := r.Evict(context.Background(), "k", digestOf([]byte("new"))); err != nil {
		t.Fatal(err)
	}
	r.Wait()
	if _, _, err := cache.Get(context.Background(), "k"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("after eviction: %v", err)
	}
}

// TestEvictKeepsDownloadOfWantedBytes: an eviction for the digest a download
// in flight already expects neither waits for it nor drops what it caches.
func TestEvictKeepsDownloadOfWantedBytes(t *testing.T) {
	r, cache, release := newHeldRelay(t)
	fresh := []byte("fresh")
	var calls atomic.Int32
	readAllOf(t, r, digestOf(fresh), bytesFetch(fresh, &calls))
	r.beforeWait = func() { t.Error("Evict waited for a download of the wanted bytes"); release() }
	if err := r.Evict(context.Background(), "k", digestOf(fresh)); err != nil {
		t.Fatal(err)
	}
	release()
	r.Wait()
	if _, _, err := cache.Get(context.Background(), "k"); err != nil {
		t.Fatalf("after eviction: %v", err)
	}
}

// TestEvictKeepsCommittedWantedBytes: an eviction that waits out a download
// expecting another digest keeps what it cached when that matches want.
func TestEvictKeepsCommittedWantedBytes(t *testing.T) {
	r, cache, release := newHeldRelay(t)
	fresh := []byte("fresh")
	var calls atomic.Int32
	readAllOf(t, r, Digest{}, bytesFetch(fresh, &calls))
	r.beforeWait = release
	if err := r.Evict(context.Background(), "k", digestOf(fresh)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cache.Get(context.Background(), "k"); err != nil {
		t.Fatalf("after eviction: %v", err)
	}
}

// TestEvictSHA512: an eviction keeps what a download expecting the same
// SHA-512 caches, and drops it when only the SHA-256 matches.
func TestEvictSHA512(t *testing.T) {
	data := []byte("npm tarball")
	have := Digest{SHA256: digestOf(data).SHA256, SHA512: sha512Hex(data)}
	other := Digest{SHA256: have.SHA256, SHA512: hex.EncodeToString(make([]byte, 64))}
	for _, c := range []struct {
		name     string
		dl, want Digest
		kept     bool
	}{
		{"same", have, have, true},
		{"other sha512", have, other, false},
		// A download that declared no SHA-512 didn't compute one: the entry
		// is kept, and reads expecting a SHA-512 verify it themselves.
		{"not computed", Digest{SHA256: have.SHA256}, have, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, cache, release := newHeldRelay(t)
			var calls atomic.Int32
			readAllOf(t, r, c.dl, bytesFetch(data, &calls))
			r.beforeWait = release
			if err := r.Evict(context.Background(), "k", c.want); err != nil {
				t.Fatal(err)
			}
			release()
			r.Wait()
			_, _, err := cache.Get(context.Background(), "k")
			if c.kept != (err == nil) {
				t.Fatalf("kept = %v, want %v (err %v)", err == nil, c.kept, err)
			}
		})
	}
}

// TestStaleWaiterKeepsFreshBytes: a request expecting bytes the upstream no
// longer serves, waiting out a download of the bytes it does serve, fails
// without dropping what that download cached.
func TestStaleWaiterKeepsFreshBytes(t *testing.T) {
	r, cache, release := newHeldRelay(t)
	old, fresh := []byte("old artifact"), []byte("fresh artifact")
	var calls atomic.Int32
	readAllOf(t, r, digestOf(fresh), bytesFetch(fresh, &calls))
	r.beforeWait = release
	rc, _, _, err := r.Open(context.Background(), "k", digestOf(old), bytesFetch(fresh, &calls), nil)
	if err == nil {
		_, err = io.ReadAll(rc)
		rc.Close()
	}
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("stale request: %v", err)
	}
	r.Wait()
	rc2, _, err := cache.Get(context.Background(), "k")
	if err != nil {
		t.Fatalf("fresh bytes dropped: %v", err)
	}
	defer rc2.Close()
	if got, _ := io.ReadAll(rc2); !bytes.Equal(got, fresh) {
		t.Fatalf("cached %q", got)
	}
}

// TestWaiterAfterFailedOpenUsesCache: a request that waited out a download
// of other bytes whose upstream never answered looks in the cache again.
func TestWaiterAfterFailedOpenUsesCache(t *testing.T) {
	r, cache, _ := newRelay(t)
	want := []byte("cached meanwhile")
	gate := make(chan struct{})
	failing := func(context.Context) (io.ReadCloser, int64, error) {
		<-gate
		return nil, 0, errors.New("upstream down")
	}
	go func() {
		if _, _, _, err := r.Open(context.Background(), "k", digestOf([]byte("other")), failing, nil); err == nil {
			t.Error("the failing download opened")
		}
	}()
	waitInflight(t, r, "k")
	r.afterMiss = func() {
		r.afterMiss = nil
		if err := cache.Put(context.Background(), "k", bytes.NewReader(want)); err != nil {
			t.Error(err)
		}
	}
	r.beforeWait = func() { close(gate) }
	var calls atomic.Int32
	rc, _, hit, err := r.Open(context.Background(), "k", digestOf(want), bytesFetch(want, &calls), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, want) || !hit || calls.Load() != 0 {
		t.Fatalf("read %q, %v; hit %v, %d fetches", got, err, hit, calls.Load())
	}
}

// waitInflight waits until a download of key is in flight.
func waitInflight(t *testing.T, r *Relay, key string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		_, ok := r.inflight[key]
		r.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no download in flight")
		}
	}
}

// TestDrain: Drain waits for a cache write in progress, gives up when its
// context ends, and returns at once when no download runs.
func TestDrain(t *testing.T) {
	r, _, release := newHeldRelay(t)
	if err := r.Drain(context.Background()); err != nil {
		t.Fatalf("idle: %v", err)
	}
	body := []byte("held in its cache write")
	var calls atomic.Int32
	readAllOf(t, r, digestOf(body), bytesFetch(body, &calls))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := r.Drain(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("while writing: %v", err)
	}
	release()
	if err := r.Drain(context.Background()); err != nil {
		t.Fatalf("after the write: %v", err)
	}
}
