package health_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"waffle-app/internal/health"
	"waffle-app/internal/storage"
)

type healthBody struct {
	Status  string   `json:"status"`
	Backend string   `json:"backend"`
	Failed  []string `json:"failed"`
}

// newDB opens a throwaway database.
func newDB(t *testing.T) *storage.DB {
	t.Helper()
	db, err := storage.New(filepath.Join(t.TempDir(), "waffle.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func serve(t *testing.T, handler http.HandlerFunc) (*http.Response, healthBody) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))

	res := rec.Result()
	var body healthBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return res, body
}

func TestHandlerHealthy(t *testing.T) {
	db := newDB(t)
	dir := t.TempDir()

	res, body := serve(t, health.Handler("sqlite", db.DB, health.Dir{Name: "videos_dir", Path: dir}))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if body.Status != "ok" || body.Backend != "sqlite" || len(body.Failed) != 0 {
		t.Fatalf("body = %+v", body)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := res.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
}

func TestHandlerClosedDatabase(t *testing.T) {
	db := newDB(t)
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	res, body := serve(t, health.Handler("sqlite", db.DB))
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", res.StatusCode)
	}
	if body.Status != "degraded" || body.Backend != "sqlite" {
		t.Fatalf("body = %+v", body)
	}
	if len(body.Failed) != 1 || body.Failed[0] != "database" {
		t.Fatalf("failed = %v, want [database]", body.Failed)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

func TestHandlerMissingDir(t *testing.T) {
	db := newDB(t)
	missing := filepath.Join(t.TempDir(), "missing")

	res, body := serve(t, health.Handler("atproto", db.DB, health.Dir{Name: "blob_cache_dir", Path: missing}))
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", res.StatusCode)
	}
	if body.Status != "degraded" || len(body.Failed) != 1 || body.Failed[0] != "blob_cache_dir" {
		t.Fatalf("body = %+v", body)
	}
}

func TestHandlerReadOnlyDir(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions are not enforceable here")
	}
	db := newDB(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	res, body := serve(t, health.Handler("sqlite", db.DB, health.Dir{Name: "videos_dir", Path: dir}))
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", res.StatusCode)
	}
	if len(body.Failed) != 1 || body.Failed[0] != "videos_dir" {
		t.Fatalf("failed = %v, want [videos_dir]", body.Failed)
	}
}

// TestHandlerDoesNotLeakPathsOrErrors keeps the probe details out of the body:
// a failing directory must be named only by its logical name.
func TestHandlerDoesNotLeakPathsOrErrors(t *testing.T) {
	db := newDB(t)
	missing := filepath.Join(t.TempDir(), "secret-missing-dir")

	rec := httptest.NewRecorder()
	health.Handler("atproto", db.DB, health.Dir{Name: "blob_cache_dir", Path: missing})(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))

	body := rec.Body.String()
	if strings.Contains(body, missing) || strings.Contains(body, "secret-missing-dir") {
		t.Fatalf("body leaks the filesystem path: %s", body)
	}
	if strings.Contains(strings.ToLower(body), "no such file") || strings.Contains(strings.ToLower(body), "permission denied") {
		t.Fatalf("body leaks an error string: %s", body)
	}
}

func TestHandlerEmptyDirPath(t *testing.T) {
	db := newDB(t)
	res, body := serve(t, health.Handler("sqlite", db.DB, health.Dir{Name: "videos_dir", Path: "  "}))
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", res.StatusCode)
	}
	if body.Status != "degraded" || len(body.Failed) != 1 || body.Failed[0] != "videos_dir" {
		t.Fatalf("body = %+v", body)
	}
}
