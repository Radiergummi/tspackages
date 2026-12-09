package web_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/radiergummi/tspackages/internal/web"
)

// A version whose content changes (a branch that moved, a second upload)
// shows the readme of what it is now.
func TestReadmeFollowsTheVersionsContent(t *testing.T) {
	w, cat := readmeWeb(t)
	const page = "/packages/composer/acme/schema?version=2.4.0"
	if body := serve(t, w, page, acme).Body.String(); !strings.Contains(body, "<h3>Older</h3>") {
		t.Fatalf("no readme:\n%s", body)
	}
	v := cat.vers["acme/schema@2.4.0"]
	v.Origin.Commit = strings.Repeat("9", 40)
	cat.vers["acme/schema@2.4.0"] = v
	cat.readmes["acme/schema@2.4.0"] = web.Readme{Name: "README.md", Body: []byte("# Moved on\n")}
	if body := serve(t, w, page, acme).Body.String(); !strings.Contains(body, "<h3>Moved on</h3>") || strings.Contains(body, "Older") {
		t.Errorf("the readme of the earlier commit is still shown:\n%s", body)
	}
	// An upload is told apart by its files.
	up := cat.vers["acme/app@1.0.0"]
	if body := serve(t, w, "/packages/composer/acme/app?version=1.0.0", acme).Body.String(); !strings.Contains(body, "<pre>App") {
		t.Fatalf("no readme:\n%s", body)
	}
	up.Files = append(up.Files, web.File{Name: "second.whl", Digests: []web.Digest{{Label: "sha256", Value: "ee"}}})
	cat.vers["acme/app@1.0.0"] = up
	cat.readmes["acme/app@1.0.0"] = web.Readme{Name: "README.md", Body: []byte("# From the second file\n")}
	if body := serve(t, w, "/packages/composer/acme/app?version=1.0.0", acme).Body.String(); !strings.Contains(body, "From the second file") {
		t.Errorf("the readme read before the second file is still shown:\n%s", body)
	}
}

// Only a definite miss is remembered: a readme that couldn't be read is
// looked for again.
func TestReadmeThatCouldNotBeReadIsAskedForAgain(t *testing.T) {
	w, cat := readmeWeb(t)
	cat.failing = errors.New("store down")
	if rec := serve(t, w, "/packages/composer/acme/schema", acme); rec.Code != 200 || strings.Contains(rec.Body.String(), `<article class="readme">`) {
		t.Fatalf("code %d, or a readme while the catalog fails", rec.Code)
	}
	cat.failing = nil
	if body := serve(t, w, "/packages/composer/acme/schema", acme).Body.String(); !strings.Contains(body, "<h2>Schema</h2>") {
		t.Errorf("the readme is not shown once it can be read:\n%s", body)
	}
}

// The image route serves what the readme shows and nothing else, and looks
// nothing else up.
func TestReadmeImageOnlyWhatTheReadmeShows(t *testing.T) {
	w, cat := readmeWeb(t)
	// No page was viewed before: the route finds out what the readme shows.
	if rec := serve(t, w, "/packages/composer/acme/schema?version=2.4.1&file=img%2Fa.png", acme); rec.Code != 200 {
		t.Fatalf("an image of the readme: code %d", rec.Code)
	}
	before := cat.calls.file.Load()
	for _, q := range []string{"version=2.4.1&file=img%2Funlisted.png", "version=2.4.1&file=img%2Fnever.png", "version=2.4.0&file=img%2Fa.png", "version=1.0%232&file=img%2Fa.png"} {
		if rec := serve(t, w, "/packages/composer/acme/schema?"+q, acme); rec.Code != 404 {
			t.Errorf("%s: code %d, want 404", q, rec.Code)
		}
	}
	if n := cat.calls.file.Load() - before; n != 0 {
		t.Errorf("the catalog was asked for %d files no readme shows", n)
	}
	// Asking again for a version without a readme doesn't look for one again.
	readmes := cat.calls.readme.Load()
	for range 3 {
		serve(t, w, "/packages/composer/acme/schema?version=1.0%232&file=img%2Fa.png", acme)
	}
	if n := cat.calls.readme.Load() - readmes; n != 0 {
		t.Errorf("a missing readme was looked up %d more times for its images", n)
	}
}

// A readme that takes long to render doesn't hold its page, is rendered
// once whoever asks, and shows when it is done.
func TestSlowReadmeDoesNotHoldThePage(t *testing.T) {
	w, cat := readmeWeb(t)
	w.SetRenderBudget(20 * time.Millisecond)
	// Unclosed links: parsing them takes time quadratic in their number.
	cat.readmes["acme/schema@2.4.0"] = web.Readme{Name: "README.md", Body: []byte("# Slow\n\n" + strings.Repeat("[a](", 12<<10))}
	const page = "/packages/composer/acme/schema?version=2.4.0"
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			start := time.Now()
			rec := serve(t, w, page, acme)
			if d := time.Since(start); rec.Code != 200 || d > 5*time.Second {
				t.Errorf("code %d after %v", rec.Code, d)
			}
		})
	}
	wg.Wait()
	if body := serve(t, w, page, acme).Body.String(); !strings.Contains(body, "still being rendered") && !strings.Contains(body, "<h3>Slow</h3>") {
		t.Errorf("the page says nothing about its readme:\n%s", body)
	}
	deadline := time.Now().Add(60 * time.Second)
	for !strings.Contains(serve(t, w, page, acme).Body.String(), "<h3>Slow</h3>") {
		if time.Now().After(deadline) {
			t.Fatal("the readme never showed")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := cat.calls.readme.Load(); n != 1 {
		t.Errorf("the readme was read %d times", n)
	}
}
