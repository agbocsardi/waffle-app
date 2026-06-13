package config_test

import (
	"testing"
	"waffle-app/internal/config"
)

func TestLoadDefaults(t *testing.T) {
	cfg := config.Load()

	if cfg.Addr != ":8080" {
		t.Fatalf("expected default addr :8080, got %q", cfg.Addr)
	}
	if cfg.DBPath != "./waffle.db" {
		t.Fatalf("expected default db path, got %q", cfg.DBPath)
	}
	if cfg.VideosDir != "./videos" {
		t.Fatalf("expected default videos dir, got %q", cfg.VideosDir)
	}
	if cfg.SecureCookies {
		t.Fatal("secure cookies should default off for local HTTP dev")
	}
	if cfg.TranscodeWorkers != 2 {
		t.Fatalf("expected default transcode workers 2, got %d", cfg.TranscodeWorkers)
	}
	if cfg.TranscodeQueue != 10 {
		t.Fatalf("expected default transcode queue 10, got %d", cfg.TranscodeQueue)
	}
	if cfg.UploadRateLimit != 10 {
		t.Fatalf("expected default upload rate limit 10, got %d", cfg.UploadRateLimit)
	}
	if cfg.UploadRateWindow != 3600 {
		t.Fatalf("expected default upload rate window 3600, got %d", cfg.UploadRateWindow)
	}
	if cfg.UploadQuotaBytes != 1<<30 {
		t.Fatalf("expected default upload quota 1GB, got %d", cfg.UploadQuotaBytes)
	}
}

func TestLoadFromEnv(t *testing.T) {
	t.Setenv("WAFFLE_ADDR", "127.0.0.1:9090")
	t.Setenv("WAFFLE_DB", "/var/lib/waffle/waffle.db")
	t.Setenv("WAFFLE_VIDEOS_DIR", "/var/lib/waffle/videos")
	t.Setenv("WAFFLE_PUBLIC_URL", "https://waffle.example.com")
	t.Setenv("WAFFLE_SECURE_COOKIES", "true")
	t.Setenv("WAFFLE_SESSION_MAX_AGE", "86400")
	t.Setenv("WAFFLE_TRANSCODE_WORKERS", "4")
	t.Setenv("WAFFLE_TRANSCODE_QUEUE", "20")
	t.Setenv("WAFFLE_UPLOAD_RATE_LIMIT", "5")
	t.Setenv("WAFFLE_UPLOAD_RATE_WINDOW", "600")
	t.Setenv("WAFFLE_UPLOAD_QUOTA_BYTES", "5368709120")

	cfg := config.Load()

	if cfg.Addr != "127.0.0.1:9090" || cfg.DBPath != "/var/lib/waffle/waffle.db" || cfg.VideosDir != "/var/lib/waffle/videos" {
		t.Fatalf("env config not loaded: %+v", cfg)
	}
	if cfg.PublicURL != "https://waffle.example.com" {
		t.Fatalf("public url not loaded: %+v", cfg)
	}
	if !cfg.SecureCookies {
		t.Fatal("secure cookies should be enabled")
	}
	if cfg.SessionMaxAge != 86400 {
		t.Fatalf("expected max age 86400, got %d", cfg.SessionMaxAge)
	}
	if cfg.TranscodeWorkers != 4 {
		t.Fatalf("expected transcode workers 4, got %d", cfg.TranscodeWorkers)
	}
	if cfg.TranscodeQueue != 20 {
		t.Fatalf("expected transcode queue 20, got %d", cfg.TranscodeQueue)
	}
	if cfg.UploadRateLimit != 5 {
		t.Fatalf("expected upload rate limit 5, got %d", cfg.UploadRateLimit)
	}
	if cfg.UploadRateWindow != 600 {
		t.Fatalf("expected upload rate window 600, got %d", cfg.UploadRateWindow)
	}
	if cfg.UploadQuotaBytes != 5368709120 {
		t.Fatalf("expected upload quota 5368709120, got %d", cfg.UploadQuotaBytes)
	}
}
