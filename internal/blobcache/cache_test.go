package blobcache

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testBlob is a blob whose CID has been computed from its content.
type testBlob struct {
	cid  string
	data []byte
	size int64
}

func makeBlob(t *testing.T, seed byte, size int) testBlob {
	t.Helper()
	data := bytes.Repeat([]byte{seed}, size)
	cid, err := CIDForRaw(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("CIDForRaw: %v", err)
	}
	return testBlob{cid: cid, data: data, size: int64(size)}
}

// fetcher counts calls and serves fixed data.
type fetcher struct {
	mu    sync.Mutex
	calls int
}

func (f *fetcher) fetch(data []byte) FetchFunc {
	return func(ctx context.Context) (io.ReadCloser, error) {
		f.mu.Lock()
		f.calls++
		f.mu.Unlock()
		return io.NopCloser(bytes.NewReader(data)), nil
	}
}

func (f *fetcher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func newTestCache(t *testing.T, maxBytes, maxBlobBytes int64) *Cache {
	t.Helper()
	c, err := New(t.TempDir(), maxBytes, maxBlobBytes)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func readFile(t *testing.T, f *os.File) []byte {
	t.Helper()
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read cached file: %v", err)
	}
	return got
}

func openBlob(t *testing.T, c *Cache, bl testBlob, fetch FetchFunc) *os.File {
	t.Helper()
	f, err := c.Open(context.Background(), bl.cid, bl.size, fetch)
	if err != nil {
		t.Fatalf("Open(%s): %v", bl.cid, err)
	}
	return f
}

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func TestNewValidatesConfig(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name         string
		dir          string
		maxBytes     int64
		maxBlobBytes int64
	}{
		{"empty dir", "", 100, 10},
		{"zero maxBytes", dir, 0, 10},
		{"negative maxBytes", dir, -1, 10},
		{"zero maxBlobBytes", dir, 100, 0},
		{"negative maxBlobBytes", dir, 100, -5},
		{"blob budget above cache budget", dir, 10, 11},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if c, err := New(tc.dir, tc.maxBytes, tc.maxBlobBytes); err == nil {
				t.Fatalf("New = %v, want error", c)
			}
		})
	}
}

func TestNewCreatesDirectory0700(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "cache")
	if _, err := New(dir, 1024, 512); err != nil {
		t.Fatalf("New: %v", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", dir)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("perm = %04o, want 0700", perm)
	}
}

func TestNewRefusesSymlinkDir(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if _, err := New(link, 1024, 512); err == nil {
		t.Fatal("New on symlinked dir = nil error, want error")
	}
}

func TestNewRefusesRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := New(path, 1024, 512); err == nil {
		t.Fatal("New on regular file = nil error, want error")
	}
}

func TestNewCleansLeftoverCacheFiles(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", name, err)
		}
	}
	mustWrite(emptyCID+".blob", "stale blob")
	mustWrite(".fill-123456.tmp", "partial")
	mustWrite("notes.txt", "keep me")

	// A directory that merely looks like a cache file must survive untouched.
	sub := filepath.Join(dir, "dir.blob")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	mustWrite(filepath.Join("dir.blob", "inner"), "inner")

	// A symlink must be unlinked, never followed.
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatalf("WriteFile outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.tmp")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	c, err := New(dir, 1<<20, 1<<20)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.used != 0 || c.lru.Len() != 0 {
		t.Fatalf("cache did not start cold: used=%d lru=%d", c.used, c.lru.Len())
	}

	for _, gone := range []string{emptyCID + ".blob", ".fill-123456.tmp", "link.tmp"} {
		if _, err := os.Lstat(filepath.Join(dir, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still present (err=%v), want removed", gone, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "notes.txt")); err != nil || string(b) != "keep me" {
		t.Errorf("unrelated file damaged: %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(sub, "inner")); err != nil || string(b) != "inner" {
		t.Errorf("directory contents damaged: %q, %v", b, err)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "secret" {
		t.Errorf("symlink target followed: %q, %v", b, err)
	}
}

func TestOpenHitDoesNotFetch(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'a', 4096)
	f := &fetcher{}

	first := openBlob(t, c, bl, f.fetch(bl.data))
	if got := readFile(t, first); !bytes.Equal(got, bl.data) {
		t.Fatalf("first read mismatch: got %d bytes", len(got))
	}
	first.Close()
	if f.count() != 1 {
		t.Fatalf("fetch calls = %d, want 1", f.count())
	}

	second, err := c.Open(context.Background(), bl.cid, bl.size, func(context.Context) (io.ReadCloser, error) {
		t.Error("fetch called on cache hit")
		return nil, errors.New("unexpected fetch")
	})
	if err != nil {
		t.Fatalf("hit Open: %v", err)
	}
	defer second.Close()
	if got := readFile(t, second); !bytes.Equal(got, bl.data) {
		t.Fatal("hit read mismatch")
	}
	if f.count() != 1 {
		t.Fatalf("fetch calls = %d, want 1", f.count())
	}
}

func TestOpenPromotesLRUAndEvictsOldest(t *testing.T) {
	c := newTestCache(t, 300, 100)
	a := makeBlob(t, 'a', 100)
	b := makeBlob(t, 'b', 100)
	d := makeBlob(t, 'd', 100)
	f := &fetcher{}

	for _, bl := range []testBlob{a, b, d} {
		openBlob(t, c, bl, f.fetch(bl.data)).Close()
	}
	if c.used != 300 {
		t.Fatalf("used = %d, want 300", c.used)
	}

	// Touch a so b becomes the least recently used entry.
	openBlob(t, c, a, f.fetch(a.data)).Close()

	e := makeBlob(t, 'e', 100)
	openBlob(t, c, e, f.fetch(e.data)).Close()

	if _, err := os.Stat(c.pathFor(b.cid)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("least recently used blob not evicted (err=%v)", err)
	}
	for _, bl := range []testBlob{a, d, e} {
		if _, err := os.Stat(c.pathFor(bl.cid)); err != nil {
			t.Fatalf("recent blob missing: %v", err)
		}
	}
	if c.used != 300 || c.used > c.maxBytes {
		t.Fatalf("used = %d, want 300 (max %d)", c.used, c.maxBytes)
	}
}

func TestEvictedOpenFileStaysReadable(t *testing.T) {
	c := newTestCache(t, 100, 100)
	a := makeBlob(t, 'a', 60)
	b := makeBlob(t, 'b', 60)
	f := &fetcher{}

	fa := openBlob(t, c, a, f.fetch(a.data))
	// Filling b cannot fit next to a, so a is evicted while fa stays open.
	openBlob(t, c, b, f.fetch(b.data)).Close()

	if _, err := os.Stat(c.pathFor(a.cid)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("blob a should have been evicted from disk (err=%v)", err)
	}
	if got := readFile(t, fa); !bytes.Equal(got, a.data) {
		t.Fatal("already-opened file unreadable after eviction")
	}
	fa.Close()
}

func TestOpenRefetchesWhenCachedFileVanishes(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'a', 512)
	f := &fetcher{}

	openBlob(t, c, bl, f.fetch(bl.data)).Close()
	if err := os.Remove(c.pathFor(bl.cid)); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	got := openBlob(t, c, bl, f.fetch(bl.data))
	defer got.Close()
	if !bytes.Equal(readFile(t, got), bl.data) {
		t.Fatal("refetched content mismatch")
	}
	if f.count() != 2 {
		t.Fatalf("fetch calls = %d, want 2", f.count())
	}
}

func TestConcurrentMissFetchesOnce(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'c', 8192)
	var calls int32
	fetch := func(context.Context) (io.ReadCloser, error) {
		atomic.AddInt32(&calls, 1)
		time.Sleep(30 * time.Millisecond)
		return io.NopCloser(bytes.NewReader(bl.data)), nil
	}

	const goroutines = 20
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			f, err := c.Open(context.Background(), bl.cid, bl.size, fetch)
			if err != nil {
				errs <- err
				return
			}
			defer f.Close()
			got, err := io.ReadAll(f)
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(got, bl.data) {
				errs <- errors.New("content mismatch")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Open: %v", err)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("fetch calls = %d, want 1", n)
	}
	if c.used != bl.size {
		t.Fatalf("used = %d, want %d", c.used, bl.size)
	}
}

func TestCanceledWaiterDoesNotCancelLeader(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'd', 1024)

	entered := make(chan struct{})
	release := make(chan struct{})
	leaderDone := make(chan error, 1)

	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	defer leaderCancel()

	go func() {
		f, err := c.Open(leaderCtx, bl.cid, bl.size, func(ctx context.Context) (io.ReadCloser, error) {
			close(entered)
			<-release
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return io.NopCloser(bytes.NewReader(bl.data)), nil
		})
		if err == nil {
			f.Close()
		}
		leaderDone <- err
	}()

	<-entered

	waiterCtx, waiterCancel := context.WithCancel(context.Background())
	waiterDone := make(chan error, 1)
	go func() {
		f, err := c.Open(waiterCtx, bl.cid, bl.size, func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bl.data)), nil
		})
		if err == nil {
			f.Close()
		}
		waiterDone <- err
	}()

	// Let the waiter register on the in-flight fill, then cancel only it.
	time.Sleep(20 * time.Millisecond)
	waiterCancel()

	if err := <-waiterDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiter error = %v, want context.Canceled", err)
	}

	close(release)
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader error = %v, want nil", err)
	}
}

func TestCanceledLeaderLetsWaiterRetry(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'e', 2048)

	entered := make(chan struct{})
	leaderDone := make(chan error, 1)
	leaderCtx, leaderCancel := context.WithCancel(context.Background())

	go func() {
		f, err := c.Open(leaderCtx, bl.cid, bl.size, func(ctx context.Context) (io.ReadCloser, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		if err == nil {
			f.Close()
		}
		leaderDone <- err
	}()

	<-entered

	waiterDone := make(chan error, 1)
	go func() {
		f, err := c.Open(context.Background(), bl.cid, bl.size, func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bl.data)), nil
		})
		if err != nil {
			waiterDone <- err
			return
		}
		defer f.Close()
		if got := readFile(t, f); !bytes.Equal(got, bl.data) {
			waiterDone <- errors.New("waiter content mismatch")
			return
		}
		waiterDone <- nil
	}()

	time.Sleep(20 * time.Millisecond)
	leaderCancel()

	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader error = %v, want context.Canceled", err)
	}
	if err := <-waiterDone; err != nil {
		t.Fatalf("surviving waiter: %v", err)
	}
	if c.used != bl.size {
		t.Fatalf("used = %d, want %d", c.used, bl.size)
	}
}

func TestFailedLeaderErrorNotSharedWithWaiter(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'f', 4096)

	upstreamErr := errors.New("upstream exploded")
	entered := make(chan struct{})
	release := make(chan struct{})
	leaderDone := make(chan error, 1)

	go func() {
		_, err := c.Open(context.Background(), bl.cid, bl.size, func(context.Context) (io.ReadCloser, error) {
			close(entered)
			<-release
			return nil, upstreamErr
		})
		leaderDone <- err
	}()

	<-entered

	waiterDone := make(chan error, 1)
	go func() {
		f, err := c.Open(context.Background(), bl.cid, bl.size, func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bl.data)), nil
		})
		if err != nil {
			waiterDone <- err
			return
		}
		defer f.Close()
		if got := readFile(t, f); !bytes.Equal(got, bl.data) {
			waiterDone <- errors.New("waiter content mismatch")
			return
		}
		waiterDone <- nil
	}()

	time.Sleep(20 * time.Millisecond)
	close(release)

	if err := <-leaderDone; !errors.Is(err, upstreamErr) {
		t.Fatalf("leader error = %v, want upstream error", err)
	}
	if err := <-waiterDone; err != nil {
		t.Fatalf("waiter inherited leader failure: %v", err)
	}
}

func TestOpenRejectsInvalidArguments(t *testing.T) {
	c := newTestCache(t, 1<<20, 1024)
	ok := makeBlob(t, 'g', 16)

	t.Run("invalid cid", func(t *testing.T) {
		f := &fetcher{}
		if _, err := c.Open(context.Background(), "../etc/passwd", 16, f.fetch(nil)); !errors.Is(err, ErrInvalidCID) {
			t.Fatalf("err = %v, want ErrInvalidCID", err)
		}
		if f.count() != 0 {
			t.Fatalf("fetch calls = %d, want 0", f.count())
		}
	})

	t.Run("negative size", func(t *testing.T) {
		f := &fetcher{}
		if _, err := c.Open(context.Background(), ok.cid, -1, f.fetch(ok.data)); !errors.Is(err, errInvalidSize) {
			t.Fatalf("err = %v, want errInvalidSize", err)
		}
		if f.count() != 0 {
			t.Fatalf("fetch calls = %d, want 0", f.count())
		}
	})

	t.Run("above blob budget", func(t *testing.T) {
		f := &fetcher{}
		if _, err := c.Open(context.Background(), ok.cid, 2048, f.fetch(ok.data)); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v, want ErrTooLarge", err)
		}
		if f.count() != 0 {
			t.Fatalf("fetch calls = %d, want 0", f.count())
		}
		if names := dirEntries(t, c.dir); len(names) != 0 {
			t.Fatalf("refused blob left files: %v", names)
		}
	})
}

func TestFillRejectsIntegrityMismatch(t *testing.T) {
	cases := []struct {
		name     string
		declared int
		fetch    func(t *testing.T, bl testBlob) FetchFunc
	}{
		{
			name:     "short read",
			declared: 100,
			fetch: func(t *testing.T, bl testBlob) FetchFunc {
				return (&fetcher{}).fetch(bytes.Repeat([]byte{'x'}, 50))
			},
		},
		{
			name:     "long read",
			declared: 100,
			fetch: func(t *testing.T, bl testBlob) FetchFunc {
				return (&fetcher{}).fetch(bytes.Repeat([]byte{'x'}, 101))
			},
		},
		{
			name:     "digest mismatch",
			declared: 100,
			fetch: func(t *testing.T, bl testBlob) FetchFunc {
				wrong := make([]byte, 100)
				copy(wrong, bytes.Repeat([]byte{'y'}, 100))
				return (&fetcher{}).fetch(wrong)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCache(t, 1<<20, 1<<20)
			bl := makeBlob(t, 'h', tc.declared)

			if _, err := c.Open(context.Background(), bl.cid, bl.size, tc.fetch(t, bl)); !errors.Is(err, ErrIntegrity) {
				t.Fatalf("err = %v, want ErrIntegrity", err)
			}
			if names := dirEntries(t, c.dir); len(names) != 0 {
				t.Fatalf("failed fill left files: %v", names)
			}
			if c.used != 0 || len(c.files) != 0 {
				t.Fatalf("failed fill published entry: used=%d files=%d", c.used, len(c.files))
			}

			// A correct fetch must still be able to fill afterwards.
			f := openBlob(t, c, bl, (&fetcher{}).fetch(bl.data))
			defer f.Close()
			if !bytes.Equal(readFile(t, f), bl.data) {
				t.Fatal("recovery fill content mismatch")
			}
		})
	}
}

func TestFillRemovesTempFileOnUpstreamError(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'i', 256)

	upstreamErr := errors.New("network down")
	closed := false
	_, err := c.Open(context.Background(), bl.cid, bl.size, func(context.Context) (io.ReadCloser, error) {
		return &trackedReadCloser{r: bytes.NewReader(bl.data[:10]), closed: &closed}, upstreamErr
	})
	if !errors.Is(err, upstreamErr) {
		t.Fatalf("err = %v, want upstream error", err)
	}
	if !closed {
		t.Fatal("fetch ReadCloser was not closed")
	}
	if names := dirEntries(t, c.dir); len(names) != 0 {
		t.Fatalf("failed fill left files: %v", names)
	}
}

type trackedReadCloser struct {
	r      io.Reader
	closed *bool
}

func (t *trackedReadCloser) Read(p []byte) (int, error) { return t.r.Read(p) }
func (t *trackedReadCloser) Close() error {
	*t.closed = true
	return nil
}

func TestFillClosesFetchReadCloser(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'j', 300)

	closed := false
	f, err := c.Open(context.Background(), bl.cid, bl.size, func(context.Context) (io.ReadCloser, error) {
		return &trackedReadCloser{r: bytes.NewReader(bl.data), closed: &closed}, nil
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer f.Close()
	if !closed {
		t.Fatal("fetch ReadCloser left open")
	}
}

func TestConcurrentFillsAreBounded(t *testing.T) {
	c := newTestCache(t, 1<<30, 1<<20)

	var current, peak int32
	blobs := make([]testBlob, 6)
	for i := range blobs {
		blobs[i] = makeBlob(t, byte('k'+i), 4096)
	}

	var wg sync.WaitGroup
	errs := make(chan error, len(blobs))
	for _, bl := range blobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := c.Open(context.Background(), bl.cid, bl.size, func(context.Context) (io.ReadCloser, error) {
				now := atomic.AddInt32(&current, 1)
				for {
					old := atomic.LoadInt32(&peak)
					if now <= old || atomic.CompareAndSwapInt32(&peak, old, now) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				atomic.AddInt32(&current, -1)
				return io.NopCloser(bytes.NewReader(bl.data)), nil
			})
			if err != nil {
				errs <- err
				return
			}
			f.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("Open: %v", err)
	}
	if p := atomic.LoadInt32(&peak); p > maxConcurrentFills {
		t.Fatalf("peak concurrent fills = %d, want <= %d", p, maxConcurrentFills)
	}
}

// serve runs one Serve call against a cache holding bl.
func serve(t *testing.T, c *Cache, bl testBlob, method, target, contentType string, header http.Header, fetch FetchFunc) (*httptest.ResponseRecorder, error) {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	err := c.Serve(rec, req, bl.cid, bl.size, contentType, fetch)
	return rec, err
}

func TestServeGET(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'm', 1024)
	f := &fetcher{}

	rec, err := serve(t, c, bl, http.MethodGet, "/x", "video/mp4", nil, f.fetch(bl.data))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", rec.Code)
	}
	if body := rec.Body.Bytes(); !bytes.Equal(body, bl.data) {
		t.Fatalf("body = %d bytes, want %d", len(body), len(bl.data))
	}
	wantHeaders := map[string]string{
		"Content-Type":           "video/mp4",
		"Etag":                   `"` + bl.cid + `"`,
		"Cache-Control":          "private, no-cache",
		"X-Content-Type-Options": "nosniff",
		"Accept-Ranges":          "bytes",
	}
	for k, want := range wantHeaders {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if got := rec.Header().Get("Content-Disposition"); got != "" {
		t.Errorf("Content-Disposition = %q, want empty", got)
	}
}

func TestServeHEAD(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'n', 777)
	f := &fetcher{}

	rec, err := serve(t, c, bl, http.MethodHead, "/x", "image/jpeg", nil, f.fetch(bl.data))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD returned %d body bytes, want 0", rec.Body.Len())
	}
	if got, want := rec.Header().Get("Content-Length"), "777"; got != want {
		t.Fatalf("Content-Length = %q, want %q", got, want)
	}
	if got := f.count(); got != 1 {
		t.Fatalf("fetch calls = %d, want 1", got)
	}
}

func TestServeRangeRequest(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'o', 1024)
	openBlob(t, c, bl, (&fetcher{}).fetch(bl.data)).Close()

	cases := []struct {
		rangeHeader string
		start, end  int
	}{
		{"bytes=10-19", 10, 20},
		{"bytes=0-0", 0, 1},
		{"bytes=-5", len(bl.data) - 5, len(bl.data)},
	}
	for _, tc := range cases {
		t.Run(tc.rangeHeader, func(t *testing.T) {
			header := http.Header{"Range": []string{tc.rangeHeader}}
			rec, err := serve(t, c, bl, http.MethodGet, "/x", "video/mp4", header, noFetch(t))
			if err != nil {
				t.Fatalf("Serve: %v", err)
			}
			if rec.Code != http.StatusPartialContent {
				t.Fatalf("code = %d, want 206", rec.Code)
			}
			wantRange := "bytes " + strconv.Itoa(tc.start) + "-" + strconv.Itoa(tc.end-1) + "/" + strconv.Itoa(len(bl.data))
			if got := rec.Header().Get("Content-Range"); got != wantRange {
				t.Fatalf("Content-Range = %q, want %q", got, wantRange)
			}
			if body := rec.Body.Bytes(); !bytes.Equal(body, bl.data[tc.start:tc.end]) {
				t.Fatalf("range body mismatch: got %d bytes, want %d", len(body), tc.end-tc.start)
			}
			if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(tc.end-tc.start) {
				t.Fatalf("Content-Length = %q, want %d", got, tc.end-tc.start)
			}
		})
	}
}

func TestServeUnsatisfiableRange(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'p', 64)
	openBlob(t, c, bl, (&fetcher{}).fetch(bl.data)).Close()

	header := http.Header{"Range": []string{"bytes=2000-2100"}}
	rec, err := serve(t, c, bl, http.MethodGet, "/x", "video/mp4", header, noFetch(t))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("code = %d, want 416", rec.Code)
	}
	if got, want := rec.Header().Get("Content-Range"), "bytes */64"; got != want {
		t.Fatalf("Content-Range = %q, want %q", got, want)
	}
}

func TestServeNotModified(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'q', 100)
	openBlob(t, c, bl, (&fetcher{}).fetch(bl.data)).Close()

	header := http.Header{"If-None-Match": []string{`"` + bl.cid + `"`}}
	rec, err := serve(t, c, bl, http.MethodGet, "/x", "video/mp4", header, noFetch(t))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if rec.Code != http.StatusNotModified {
		t.Fatalf("code = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("304 returned %d body bytes, want 0", rec.Body.Len())
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control = %q on 304", got)
	}
}

// TestServeNotModifiedWithRangeKeeps304 pins that revalidation wins over a
// Range header: a matching ETag transfers no bytes even for a range request.
func TestServeNotModifiedWithRangeKeeps304(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'u', 128)
	openBlob(t, c, bl, (&fetcher{}).fetch(bl.data)).Close()

	header := http.Header{
		"If-None-Match": []string{`"` + bl.cid + `"`},
		"Range":         []string{"bytes=0-31"},
	}
	rec, err := serve(t, c, bl, http.MethodGet, "/x", "video/mp4", header, noFetch(t))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if rec.Code != http.StatusNotModified {
		t.Fatalf("code = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("304 returned %d body bytes, want 0", rec.Body.Len())
	}
	if got := rec.Header().Get("ETag"); got != `"`+bl.cid+`"` {
		t.Fatalf("ETag = %q, want strong cid tag", got)
	}
}

// TestServeIfRange covers resuming a partially downloaded video: a matching
// strong If-Range yields the requested range, a stale one yields the whole body.
func TestServeIfRange(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'v', 256)
	openBlob(t, c, bl, (&fetcher{}).fetch(bl.data)).Close()

	t.Run("matching tag serves the range", func(t *testing.T) {
		header := http.Header{
			"Range":    []string{"bytes=10-19"},
			"If-Range": []string{`"` + bl.cid + `"`},
		}
		rec, err := serve(t, c, bl, http.MethodGet, "/x", "video/mp4", header, noFetch(t))
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
		if rec.Code != http.StatusPartialContent {
			t.Fatalf("code = %d, want 206", rec.Code)
		}
		if body := rec.Body.Bytes(); !bytes.Equal(body, bl.data[10:20]) {
			t.Fatalf("range body = %d bytes, want 10", len(body))
		}
	})

	t.Run("stale tag serves the whole body", func(t *testing.T) {
		header := http.Header{
			"Range":    []string{"bytes=10-19"},
			"If-Range": []string{`"stale-tag"`},
		}
		rec, err := serve(t, c, bl, http.MethodGet, "/x", "video/mp4", header, noFetch(t))
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("code = %d, want 200", rec.Code)
		}
		if body := rec.Body.Bytes(); !bytes.Equal(body, bl.data) {
			t.Fatalf("body = %d bytes, want the whole blob", len(body))
		}
	})
}

func TestServeRejectsWrongMethod(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'r', 16)
	f := &fetcher{}

	rec, err := serve(t, c, bl, http.MethodPost, "/x", "video/mp4", nil, f.fetch(bl.data))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("code = %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q, want %q", got, "GET, HEAD")
	}
	if f.count() != 0 {
		t.Fatalf("fetch calls = %d, want 0", f.count())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("405 returned %d body bytes", rec.Body.Len())
	}
}

func TestServeRejectsBadInputBeforeHeaders(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 's', 32)

	t.Run("invalid content type", func(t *testing.T) {
		for _, ct := range []string{"", "not a type", "video"} {
			f := &fetcher{}
			rec, err := serve(t, c, bl, http.MethodGet, "/x", ct, nil, f.fetch(bl.data))
			if err == nil {
				t.Fatalf("content type %q: nil error, want error", ct)
			}
			if rec.Body.Len() != 0 || len(rec.Header()) != 0 {
				t.Fatalf("content type %q: wrote response (headers=%v body=%d)", ct, rec.Header(), rec.Body.Len())
			}
			if f.count() != 0 {
				t.Fatalf("content type %q: fetch calls = %d, want 0", ct, f.count())
			}
		}
	})

	t.Run("invalid cid", func(t *testing.T) {
		f := &fetcher{}
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		rec := httptest.NewRecorder()
		err := c.Serve(rec, req, emptyCID[:58]+"v", bl.size, "video/mp4", f.fetch(bl.data))
		if !errors.Is(err, ErrInvalidCID) {
			t.Fatalf("err = %v, want ErrInvalidCID", err)
		}
		if rec.Body.Len() != 0 || len(rec.Header()) != 0 {
			t.Fatalf("wrote response before failing (headers=%v body=%d)", rec.Header(), rec.Body.Len())
		}
	})

	t.Run("upstream failure", func(t *testing.T) {
		fresh := newTestCache(t, 1<<20, 1<<20)
		upstreamErr := errors.New("upstream down")
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		rec := httptest.NewRecorder()
		err := fresh.Serve(rec, req, bl.cid, bl.size, "video/mp4", func(context.Context) (io.ReadCloser, error) {
			return nil, upstreamErr
		})
		if !errors.Is(err, upstreamErr) {
			t.Fatalf("err = %v, want upstream error", err)
		}
		if rec.Body.Len() != 0 || len(rec.Header()) != 0 {
			t.Fatalf("wrote response before failing (headers=%v body=%d)", rec.Header(), rec.Body.Len())
		}
	})
}

// noFetch fails the test if a fetch is attempted.
func noFetch(t *testing.T) FetchFunc {
	t.Helper()
	return func(context.Context) (io.ReadCloser, error) {
		t.Error("fetch attempted on served cache hit")
		return nil, errors.New("unexpected fetch")
	}
}

func TestOpen_MismatchedSizePreservesCachedEntry(t *testing.T) {
	c := newTestCache(t, 1024, 1024)
	data := []byte("verified-blob-payload")
	cid, err := CIDForRaw(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	fetch := func(context.Context) (io.ReadCloser, error) {
		calls.Add(1)
		return io.NopCloser(bytes.NewReader(data)), nil
	}

	f, err := c.Open(context.Background(), cid, int64(len(data)), fetch)
	if err != nil {
		t.Fatalf("initial Open: %v", err)
	}
	f.Close()

	// Wrong size for an already-cached CID must fail with ErrIntegrity and keep the entry.
	if _, err := c.Open(context.Background(), cid, int64(len(data))+1, fetch); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("Open with wrong size = %v, want ErrIntegrity", err)
	}

	// Subsequent valid Open must still hit without re-fetching.
	f2, err := c.Open(context.Background(), cid, int64(len(data)), fetch)
	if err != nil {
		t.Fatalf("second valid Open: %v", err)
	}
	f2.Close()
	if got := calls.Load(); got != 1 {
		t.Fatalf("fetch calls = %d, want 1", got)
	}
}

func TestOpenAndServe_ZeroLengthBlob(t *testing.T) {
	c := newTestCache(t, 16, 16)
	emptyCID, err := CIDForRaw(bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	f, err := c.Open(context.Background(), emptyCID, 0, fetch)
	if err != nil {
		t.Fatalf("Open empty blob: %v", err)
	}
	f.Close()

	req := httptest.NewRequest(http.MethodGet, "/blob", nil)
	rec := httptest.NewRecorder()
	if err := c.Serve(rec, req, emptyCID, 0, "video/mp4", fetch); err != nil {
		t.Fatalf("Serve empty blob: %v", err)
	}
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("got status %d len %d, want 200 len 0", rec.Code, rec.Body.Len())
	}
}

// countingErrFetcher counts calls and always fails.
type countingErrFetcher struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (f *countingErrFetcher) fetch() FetchFunc {
	return func(context.Context) (io.ReadCloser, error) {
		f.mu.Lock()
		f.calls++
		f.mu.Unlock()
		return nil, f.err
	}
}

func (f *countingErrFetcher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestOpenScopedNamespacesDoNotShareHits(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'p', 4096)

	goodA := &fetcher{}
	fa, err := c.OpenScoped(context.Background(), "at://did:plc:alice/space/app.waffle.conversation/a", bl.cid, bl.size, goodA.fetch(bl.data))
	if err != nil {
		t.Fatalf("OpenScoped namespace A: %v", err)
	}
	if got := readFile(t, fa); !bytes.Equal(got, bl.data) {
		t.Fatal("namespace A content mismatch")
	}
	fa.Close()
	if goodA.count() != 1 {
		t.Fatalf("namespace A fetches = %d, want 1", goodA.count())
	}

	// Namespace B carries the same CID but must run its own fetch. Its failure
	// must surface instead of being masked by namespace A's warm entry.
	boom := errors.New("namespace B upstream down")
	failingB := &countingErrFetcher{err: boom}
	if _, err := c.OpenScoped(context.Background(), "at://did:plc:bob/space/app.waffle.conversation/b", bl.cid, bl.size, failingB.fetch()); !errors.Is(err, boom) {
		t.Fatalf("namespace B OpenScoped = %v, want %v", err, boom)
	}
	if failingB.count() != 1 {
		t.Fatalf("namespace B fetches = %d, want 1", failingB.count())
	}

	// An unfetched namespace must not hit either, even when fetches are refused.
	if _, err := c.OpenScoped(context.Background(), "", bl.cid, bl.size, (&countingErrFetcher{err: boom}).fetch()); !errors.Is(err, boom) {
		t.Fatalf("unscoped Open = %v, want %v", err, boom)
	}

	// A successful namespace B fill is stored under its own key alongside A.
	goodB := &fetcher{}
	fb, err := c.OpenScoped(context.Background(), "at://did:plc:bob/space/app.waffle.conversation/b", bl.cid, bl.size, goodB.fetch(bl.data))
	if err != nil {
		t.Fatalf("OpenScoped namespace B: %v", err)
	}
	fb.Close()
	if goodB.count() != 1 {
		t.Fatalf("namespace B fetches = %d, want 1", goodB.count())
	}

	if names := dirEntries(t, c.dir); len(names) != 2 {
		t.Fatalf("cache files = %v, want one file per namespace", names)
	}
	if c.used != 2*bl.size {
		t.Fatalf("used = %d, want %d", c.used, 2*bl.size)
	}

	// A's entry is still a hit for A.
	goodA2 := &countingErrFetcher{err: errors.New("must not fetch")}
	fa2, err := c.OpenScoped(context.Background(), "at://did:plc:alice/space/app.waffle.conversation/a", bl.cid, bl.size, goodA2.fetch())
	if err != nil {
		t.Fatalf("namespace A hit: %v", err)
	}
	fa2.Close()
	if goodA2.count() != 0 {
		t.Fatalf("namespace A refetched %d times", goodA2.count())
	}
}

func TestServeScopedUsesNamespace(t *testing.T) {
	c := newTestCache(t, 1<<20, 1<<20)
	bl := makeBlob(t, 'q', 512)

	fetch := (&fetcher{}).fetch(bl.data)
	rec := httptest.NewRecorder()
	if err := c.ServeScoped(rec, httptest.NewRequest(http.MethodGet, "/x", nil), "ns-a", bl.cid, bl.size, "video/mp4", fetch); err != nil {
		t.Fatalf("ServeScoped ns-a: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", rec.Code)
	}

	// A different namespace must fetch on its own, so a failing fetch is an error.
	boom := errors.New("other namespace down")
	err := c.ServeScoped(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil), "ns-b", bl.cid, bl.size, "video/mp4", (&countingErrFetcher{err: boom}).fetch())
	if !errors.Is(err, boom) {
		t.Fatalf("ServeScoped ns-b = %v, want %v", err, boom)
	}
}

func TestScopedNamespacesShareGlobalBudget(t *testing.T) {
	// The global budget fits exactly two 100-byte blobs.
	c := newTestCache(t, 200, 100)
	a := makeBlob(t, 'r', 100)
	b := makeBlob(t, 's', 100)
	d := makeBlob(t, 't', 100)
	f := &fetcher{}

	openScoped := func(namespace string, bl testBlob, fetch FetchFunc) (*os.File, error) {
		return c.OpenScoped(context.Background(), namespace, bl.cid, bl.size, fetch)
	}

	fa, err := openScoped("ns-1", a, f.fetch(a.data))
	if err != nil {
		t.Fatalf("fill ns-1: %v", err)
	}
	fa.Close()
	fb, err := openScoped("ns-2", b, f.fetch(b.data))
	if err != nil {
		t.Fatalf("fill ns-2: %v", err)
	}
	fb.Close()
	if c.used != 200 {
		t.Fatalf("used = %d, want 200", c.used)
	}

	// A third fill in a different namespace evicts from the same global budget.
	fd, err := openScoped("ns-3", d, f.fetch(d.data))
	if err != nil {
		t.Fatalf("fill ns-3: %v", err)
	}
	fd.Close()
	if c.used != 200 || c.used > c.maxBytes {
		t.Fatalf("used = %d, want 200 (max %d)", c.used, c.maxBytes)
	}
	if names := dirEntries(t, c.dir); len(names) != 2 {
		t.Fatalf("cache files = %v, want 2", names)
	}

	// The evicted blob's namespace must fetch again rather than hit.
	boom := errors.New("evicted")
	if _, err := openScoped("ns-1", a, (&countingErrFetcher{err: boom}).fetch()); !errors.Is(err, boom) {
		t.Fatalf("evicted ns-1 OpenScoped = %v, want %v", err, boom)
	}
}
