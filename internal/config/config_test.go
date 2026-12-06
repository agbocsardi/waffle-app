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

func clearBackendEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"WAFFLE_BACKEND",
		"WAFFLE_PLC_URL",
		"WAFFLE_SNOWGLOBE_PROXY",
		"WAFFLE_SNOWGLOBE_CA",
		"WAFFLE_BLOB_CACHE_DIR",
		"WAFFLE_BLOB_CACHE_MAX_BYTES",
		"WAFFLE_BLOB_MAX_BYTES",
	} {
		t.Setenv(name, "")
	}
}

func TestLoadBackendDefaults(t *testing.T) {
	clearBackendEnv(t)

	cfg := config.Load()

	if cfg.Backend != "sqlite" {
		t.Fatalf("expected default backend sqlite, got %q", cfg.Backend)
	}
	if cfg.PLCURL != "https://plc.directory" {
		t.Fatalf("expected default PLC URL, got %q", cfg.PLCURL)
	}
	if cfg.SnowglobeProxy != "" || cfg.SnowglobeCA != "" {
		t.Fatalf("expected empty snowglobe config, got proxy=%q ca=%q", cfg.SnowglobeProxy, cfg.SnowglobeCA)
	}
	if cfg.BlobCacheDir != "./blobcache" {
		t.Fatalf("expected default blob cache dir, got %q", cfg.BlobCacheDir)
	}
	if cfg.BlobCacheMaxBytes != 5<<30 {
		t.Fatalf("expected default blob cache budget 5GiB, got %d", cfg.BlobCacheMaxBytes)
	}
	if cfg.BlobMaxBytes != 100<<20 {
		t.Fatalf("expected default blob max 100MiB, got %d", cfg.BlobMaxBytes)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config should validate, got %v", err)
	}
}

func TestLoadBackendFromEnv(t *testing.T) {
	clearBackendEnv(t)
	t.Setenv("WAFFLE_BACKEND", "atproto")
	t.Setenv("WAFFLE_PLC_URL", "https://plc.internal.example")
	t.Setenv("WAFFLE_SNOWGLOBE_PROXY", "http://127.0.0.1:9000")
	t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem")
	t.Setenv("WAFFLE_BLOB_CACHE_DIR", "/var/cache/waffle/blobs")
	t.Setenv("WAFFLE_BLOB_CACHE_MAX_BYTES", "1073741824")
	t.Setenv("WAFFLE_BLOB_MAX_BYTES", "10485760")

	cfg := config.Load()

	if cfg.Backend != "atproto" {
		t.Fatalf("expected backend atproto, got %q", cfg.Backend)
	}
	if cfg.PLCURL != "https://plc.internal.example" {
		t.Fatalf("unexpected PLC URL %q", cfg.PLCURL)
	}
	if cfg.SnowglobeProxy != "http://127.0.0.1:9000" {
		t.Fatalf("unexpected proxy %q", cfg.SnowglobeProxy)
	}
	if cfg.SnowglobeCA != "/etc/waffle/proxy-ca.pem" {
		t.Fatalf("unexpected CA file %q", cfg.SnowglobeCA)
	}
	if cfg.BlobCacheDir != "/var/cache/waffle/blobs" {
		t.Fatalf("unexpected blob cache dir %q", cfg.BlobCacheDir)
	}
	if cfg.BlobCacheMaxBytes != 1<<30 {
		t.Fatalf("expected 1GiB cache budget, got %d", cfg.BlobCacheMaxBytes)
	}
	if cfg.BlobMaxBytes != 10<<20 {
		t.Fatalf("expected 10MiB blob max, got %d", cfg.BlobMaxBytes)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("env config should validate, got %v", err)
	}
}

func TestValidateRejectsUnknownBackend(t *testing.T) {
	clearBackendEnv(t)
	t.Setenv("WAFFLE_BACKEND", "postgres")

	if err := config.Load().Validate(); err == nil {
		t.Fatal("expected unknown backend to be rejected")
	}
}

func TestValidateRejectsBadPLCURL(t *testing.T) {
	for _, raw := range []string{
		"http://plc.directory",
		"https://",
		"https://user:pass@plc.directory",
		"ftp://plc.directory",
		"plc.directory",
	} {
		t.Run(raw, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_PLC_URL", raw)

			if err := config.Load().Validate(); err == nil {
				t.Fatalf("expected PLC URL %q to be rejected", raw)
			}
		})
	}
}

func TestValidateRejectsIncompleteSnowglobeConfig(t *testing.T) {
	t.Run("proxy only", func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_SNOWGLOBE_PROXY", "http://127.0.0.1:9000")

		if err := config.Load().Validate(); err == nil {
			t.Fatal("expected proxy without CA to be rejected")
		}
	})

	t.Run("ca only", func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem")

		if err := config.Load().Validate(); err == nil {
			t.Fatal("expected CA without proxy to be rejected")
		}
	})
}

func TestValidateRejectsBadSnowglobeProxyURL(t *testing.T) {
	for _, raw := range []string{
		"ftp://proxy.example",
		"https://",
		"proxy.example:9000",
		"http://user:pass@proxy.example",
	} {
		t.Run(raw, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_SNOWGLOBE_PROXY", raw)
			t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem")

			if err := config.Load().Validate(); err == nil {
				t.Fatalf("expected proxy URL %q to be rejected", raw)
			}
		})
	}
}

func TestValidateAcceptsSnowglobePair(t *testing.T) {
	clearBackendEnv(t)
	t.Setenv("WAFFLE_BACKEND", "atproto")
	t.Setenv("WAFFLE_SNOWGLOBE_PROXY", "https://proxy.example:8443")
	t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem")

	if err := config.Load().Validate(); err != nil {
		t.Fatalf("expected snowglobe pair to validate, got %v", err)
	}
}

func TestValidateRejectsBadBlobBudgets(t *testing.T) {
	cases := map[string]struct {
		cache string
		max   string
	}{
		"zero cache":      {"0", "10485760"},
		"negative cache":  {"-1", "10485760"},
		"zero max":        {"1073741824", "0"},
		"negative max":    {"1073741824", "-5"},
		"inverted budget": {"1048576", "2097152"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_BLOB_CACHE_MAX_BYTES", env.cache)
			t.Setenv("WAFFLE_BLOB_MAX_BYTES", env.max)

			if err := config.Load().Validate(); err == nil {
				t.Fatal("expected budget to be rejected")
			}
		})
	}
}

func TestValidateRejectsMalformedBlobBudgetEnv(t *testing.T) {
	for _, name := range []string{"WAFFLE_BLOB_CACHE_MAX_BYTES", "WAFFLE_BLOB_MAX_BYTES"} {
		t.Run(name, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv(name, "5GB")

			cfg := config.Load()
			if err := cfg.Validate(); err == nil {
				t.Fatal("expected malformed numeric env var to be rejected")
			}

			// Fallback keeps the process bootable enough to log the error.
			if name == "WAFFLE_BLOB_CACHE_MAX_BYTES" && cfg.BlobCacheMaxBytes != 5<<30 {
				t.Fatalf("expected fallback cache budget, got %d", cfg.BlobCacheMaxBytes)
			}
			if name == "WAFFLE_BLOB_MAX_BYTES" && cfg.BlobMaxBytes != 100<<20 {
				t.Fatalf("expected fallback blob max, got %d", cfg.BlobMaxBytes)
			}
		})
	}
}

func TestValidateIgnoresMalformedUnrelatedEnv(t *testing.T) {
	clearBackendEnv(t)
	t.Setenv("WAFFLE_TRANSCODE_WORKERS", "many")

	if err := config.Load().Validate(); err != nil {
		t.Fatalf("unrelated malformed env should not fail validation, got %v", err)
	}
}
