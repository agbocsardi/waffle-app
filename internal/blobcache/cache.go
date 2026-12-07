// Package blobcache provides a verified, size-bounded, on-disk blob cache keyed
// by raw CIDv1 (sha2-256), plus range-aware HTTP serving for the cached blobs.
package blobcache

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	// ErrTooLarge is returned when a blob exceeds the configured blob budget.
	ErrTooLarge = errors.New("blob too large")
	// ErrIntegrity is returned when fetched bytes do not match the requested
	// CID or declared size.
	ErrIntegrity = errors.New("blob integrity mismatch")

	errInvalidConfig = errors.New("blobcache: invalid configuration")
	errInvalidSize   = errors.New("blobcache: invalid blob size")
	errNilFetch      = errors.New("blobcache: nil fetch func")
)

// FetchFunc opens the upstream representation of a blob. The cache always
// closes the returned ReadCloser.
type FetchFunc func(context.Context) (io.ReadCloser, error)

const (
	// maxConcurrentFills bounds simultaneous fills for distinct CIDs.
	maxConcurrentFills = 2

	blobSuffix = ".blob"
	tmpSuffix  = ".tmp"
)

// Cache is a bounded on-disk blob cache with an in-memory LRU index. It starts
// cold: leftover cache-owned files are removed on construction.
type Cache struct {
	dir          string
	maxBytes     int64
	maxBlobBytes int64

	// sem bounds concurrent fills (including upstream downloads).
	sem chan struct{}

	mu    sync.Mutex
	used  int64
	lru   *list.List
	files map[string]*list.Element // cid -> element holding *entry
	fills map[fillKey]*fill
}

// entry is one cached blob. id is the storage key and cid the raw content CID.
type entry struct {
	id   string
	cid  string
	size int64
}

// fillKey identifies an in-flight fill. Content for a given cache entry is
// fixed, but the declared size participates so mismatched callers cannot join.
// id is the storage key (the CID, or a namespace-scoped digest of it) and cid
// is the raw blob CID that the bytes are verified against.
type fillKey struct {
	id   string
	cid  string
	size int64
}

// fill is an in-flight download that waiters block on. It deliberately carries
// no error: waiters never inherit a failed leader's error, they retry.
type fill struct {
	done chan struct{}
}

// New creates a cache rooted at dir, evicting least recently used blobs so that
// published bytes never exceed maxBytes, and refusing any single blob larger
// than maxBlobBytes. Leftover temp/partial files are removed.
func New(dir string, maxBytes, maxBlobBytes int64) (*Cache, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: empty directory", errInvalidConfig)
	}
	if maxBytes <= 0 {
		return nil, fmt.Errorf("%w: maxBytes must be positive", errInvalidConfig)
	}
	if maxBlobBytes <= 0 {
		return nil, fmt.Errorf("%w: maxBlobBytes must be positive", errInvalidConfig)
	}
	if maxBlobBytes > maxBytes {
		return nil, fmt.Errorf("%w: maxBlobBytes %d exceeds maxBytes %d", errInvalidConfig, maxBlobBytes, maxBytes)
	}

	info, err := os.Lstat(dir)
	switch {
	case err == nil && info.Mode()&os.ModeSymlink != 0:
		return nil, fmt.Errorf("%w: %s is a symlink", errInvalidConfig, dir)
	case err == nil && !info.IsDir():
		return nil, fmt.Errorf("%w: %s is not a directory", errInvalidConfig, dir)
	case err == nil:
		// existing directory, nothing to create
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("blobcache: stat %s: %w", dir, err)
	default:
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("blobcache: create %s: %w", dir, err)
		}
	}

	if err := removeCacheFiles(dir); err != nil {
		return nil, err
	}

	return &Cache{
		dir:          dir,
		maxBytes:     maxBytes,
		maxBlobBytes: maxBlobBytes,
		sem:          make(chan struct{}, maxConcurrentFills),
		lru:          list.New(),
		files:        make(map[string]*list.Element),
		fills:        make(map[fillKey]*fill),
	}, nil
}

// removeCacheFiles deletes cache-owned leftovers (*.blob, *.tmp) directly inside
// dir. Directories are left alone and symlinks are unlinked, never followed.
func removeCacheFiles(dir string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("blobcache: read %s: %w", dir, err)
	}
	for _, de := range ents {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !strings.HasSuffix(name, blobSuffix) && !isTempName(name) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("blobcache: remove %s: %w", name, err)
		}
	}
	return nil
}

func isTempName(name string) bool {
	return strings.HasSuffix(name, tmpSuffix)
}

// Open returns a handle to the blob for cid, fetching and verifying it on a miss.
// The caller owns the returned file and must close it.
func (c *Cache) Open(ctx context.Context, cid string, size int64, fetch FetchFunc) (*os.File, error) {
	return c.OpenScoped(ctx, "", cid, size, fetch)
}

// OpenScoped is Open for a blob read through namespace (a space URI). Blobs are
// keyed by namespace and CID, so two spaces claiming the same CID never share a
// warm cache hit. They still share the one global maxBytes budget, and fetched
// bytes are still verified against cid and size.
func (c *Cache) OpenScoped(ctx context.Context, namespace, cid string, size int64, fetch FetchFunc) (*os.File, error) {
	if err := validateCID(cid); err != nil {
		return nil, err
	}
	if size < 0 {
		return nil, fmt.Errorf("%w: negative size %d", errInvalidSize, size)
	}
	if size > c.maxBlobBytes {
		return nil, fmt.Errorf("%w: %d exceeds limit %d", ErrTooLarge, size, c.maxBlobBytes)
	}
	if fetch == nil {
		return nil, errNilFetch
	}

	id := cacheID(namespace, cid)
	key := fillKey{id: id, cid: cid, size: size}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		c.mu.Lock()
		f, ok, err := c.hitLocked(id, cid, size)
		if err != nil {
			c.mu.Unlock()
			return nil, err
		}
		if ok {
			c.mu.Unlock()
			return f, nil
		}
		if wait, ok := c.fills[key]; ok {
			done := wait.done
			c.mu.Unlock()
			// Wait for the leader (success publishes a hit) or give up on our
			// own cancellation. A failed leader just wakes us to retry.
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		leader := &fill{done: make(chan struct{})}
		c.fills[key] = leader
		c.mu.Unlock()

		return c.fill(ctx, key, leader, fetch)
	}
}

// hitLocked opens a cached blob and promotes it in the LRU. The file is opened
// while the lock is held, so an eviction immediately afterwards cannot
// invalidate the returned descriptor on POSIX.
func (c *Cache) hitLocked(id, cid string, size int64) (*os.File, bool, error) {
	el, ok := c.files[id]
	if !ok {
		return nil, false, nil
	}
	e := el.Value.(*entry)
	if e.size != size {
		// Published entries are verified against the CID digest and byte count,
		// so a caller passing a different size is rejected without evicting the
		// valid cached blob.
		return nil, false, fmt.Errorf("%w: cached size %d != requested %d for %s", ErrIntegrity, e.size, size, cid)
	}
	f, err := os.Open(c.pathFor(id))
	if err != nil {
		c.dropEntryLocked(el)
		return nil, false, nil
	}
	if info, err := f.Stat(); err != nil || info.Size() != size {
		f.Close()
		c.dropEntryLocked(el)
		return nil, false, nil
	}
	c.lru.MoveToFront(el)
	return f, true, nil
}

// fill leads one download for key and publishes the verified result.
func (c *Cache) fill(ctx context.Context, key fillKey, f *fill, fetch FetchFunc) (*os.File, error) {
	defer c.finishFill(key, f)

	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		// Hand leadership on rather than failing waiters with our cancellation.
		return nil, ctx.Err()
	}
	defer func() { <-c.sem }()

	tmpPath, err := c.stage(ctx, key, fetch)
	if err != nil {
		return nil, err
	}

	return c.publish(key, tmpPath)
}

// stage downloads key into a temp file, verifying length and digest.
func (c *Cache) stage(ctx context.Context, key fillKey, fetch FetchFunc) (string, error) {
	rc, err := fetch(ctx)
	if err != nil {
		if rc != nil {
			rc.Close()
		}
		return "", err
	}
	defer rc.Close()

	tmp, err := os.CreateTemp(c.dir, ".fill-*.tmp")
	if err != nil {
		return "", fmt.Errorf("blobcache: create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			tmp.Close()
			os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(rc, key.size+1))
	switch {
	case err != nil:
		return "", err
	case n != key.size:
		return "", fmt.Errorf("%w: read %d bytes, want %d for %s", ErrIntegrity, n, key.size, key.cid)
	case encodeRawCID(hasher.Sum(nil)) != key.cid:
		return "", fmt.Errorf("%w: digest does not match %s", ErrIntegrity, key.cid)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("blobcache: close temp file: %w", err)
	}
	keep = true
	return tmpPath, nil
}

// publish evicts until the blob fits, moves the staged file into place and
// registers a freshly opened handle under the cache lock.
func (c *Cache) publish(key fillKey, tmpPath string) (*os.File, error) {
	c.mu.Lock()

	if el, ok := c.files[key.id]; ok {
		c.dropEntryLocked(el)
	}

	for c.used+key.size > c.maxBytes && c.evictOldestLocked() {
	}
	if c.used+key.size > c.maxBytes {
		c.mu.Unlock()
		os.Remove(tmpPath)
		return nil, fmt.Errorf("%w: %d bytes do not fit in %d", ErrTooLarge, key.size, c.maxBytes)
	}

	finalPath := c.pathFor(key.id)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		c.mu.Unlock()
		os.Remove(tmpPath)
		return nil, fmt.Errorf("blobcache: publish %s: %w", key.cid, err)
	}
	file, err := os.Open(finalPath)
	if err != nil {
		os.Remove(finalPath)
		c.mu.Unlock()
		return nil, fmt.Errorf("blobcache: open %s: %w", key.cid, err)
	}

	c.files[key.id] = c.lru.PushFront(&entry{id: key.id, cid: key.cid, size: key.size})
	c.used += key.size
	c.mu.Unlock()
	return file, nil
}

// finishFill clears the in-flight marker and wakes waiters.
func (c *Cache) finishFill(key fillKey, f *fill) {
	c.mu.Lock()
	if c.fills[key] == f {
		delete(c.fills, key)
	}
	c.mu.Unlock()
	close(f.done)
}

// evictOldestLocked drops the least recently used blob, if any.
func (c *Cache) evictOldestLocked() bool {
	el := c.lru.Back()
	if el == nil {
		return false
	}
	c.dropEntryLocked(el)
	return true
}

// dropEntryLocked forgets an entry and unlinks its file. Open descriptors stay
// valid on POSIX.
func (c *Cache) dropEntryLocked(el *list.Element) {
	e := el.Value.(*entry)
	c.lru.Remove(el)
	if cur, ok := c.files[e.id]; ok && cur == el {
		delete(c.files, e.id)
	}
	c.used -= e.size
	os.Remove(c.pathFor(e.id))
}

// cacheID returns the storage key for a blob. Without a namespace it is the CID
// itself; with one it is a digest binding the namespace to the CID so equal CIDs
// in different namespaces are independent entries and files.
func cacheID(namespace, cid string) string {
	if namespace == "" {
		return cid
	}
	sum := sha256.Sum256([]byte(namespace + "\x00" + cid))
	return hex.EncodeToString(sum[:])
}

func (c *Cache) pathFor(id string) string {
	return filepath.Join(c.dir, id+blobSuffix)
}

// hasTypeSubtype reports whether mediaType looks like "type/subtype".
func hasTypeSubtype(mediaType string) bool {
	parts := strings.Split(mediaType, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != ""
}

// Serve writes the blob for cid to w, supporting GET/HEAD with range requests
// and conditional requests. Errors from Open are returned before any header or
// body is written so callers can map them to a response.
func (c *Cache) Serve(w http.ResponseWriter, r *http.Request, cid string, size int64, contentType string, fetch FetchFunc) error {
	return c.ServeScoped(w, r, "", cid, size, contentType, fetch)
}

// ServeScoped is Serve for a blob read through namespace. The blob is fetched
// through OpenScoped, so a namespace never serves another namespace's cached
// bytes. The ETag stays the content CID: the bytes are identical either way.
func (c *Cache) ServeScoped(w http.ResponseWriter, r *http.Request, namespace, cid string, size int64, contentType string, fetch FetchFunc) error {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return nil
	}

	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return fmt.Errorf("blobcache: invalid content type %q: %w", contentType, err)
	}
	if !hasTypeSubtype(mediaType) {
		return fmt.Errorf("blobcache: invalid content type %q: missing subtype", contentType)
	}

	f, err := c.OpenScoped(r.Context(), namespace, cid, size, fetch)
	if err != nil {
		return err
	}
	defer f.Close()

	h := w.Header()
	h.Set("Content-Type", mediaType)
	h.Set("ETag", `"`+cid+`"`)
	// private, no-cache lets a browser keep the bytes yet revalidate every time,
	// so revocation still takes effect on the next request while a 304 moves no
	// body bytes.
	h.Set("Cache-Control", "private, no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Del("Content-Disposition")

	// ServeContent supplies Accept-Ranges, 206/416 handling, If-None-Match
	// (304) and HEAD support. Zero modtime avoids Last-Modified.
	http.ServeContent(w, r, "", time.Time{}, f)
	return nil
}
