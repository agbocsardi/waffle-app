package config_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"net/netip"
	"strings"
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
		"WAFFLE_PUBLIC_URL",
		"WAFFLE_SNOWGLOBE_PROXY",
		"WAFFLE_SNOWGLOBE_CA",
		"WAFFLE_BLOB_CACHE_DIR",
		"WAFFLE_BLOB_CACHE_MAX_BYTES",
		"WAFFLE_BLOB_MAX_BYTES",
		"WAFFLE_ATPROTO_DEV_LOGIN",
		"WAFFLE_SECRET_KEY",
		"WAFFLE_ATPROTO_DEFAULT_PDS",
		"WAFFLE_ATPROTO_OAUTH_SCOPE",
		"WAFFLE_OAUTH_CLIENT_KEY",
		"WAFFLE_TRUSTED_PROXIES",
	} {
		t.Setenv(name, "")
	}
}

// testSecretKey is a valid 32-byte key in standard base64.
var testSecretKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32))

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
	t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")
	t.Setenv("WAFFLE_SECRET_KEY", testSecretKey)
	t.Setenv("WAFFLE_ATPROTO_DEFAULT_PDS", "https://pds.example.com")
	t.Setenv("WAFFLE_ADDR", "127.0.0.1:8080")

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
	if !cfg.ATProtoDevLogin {
		t.Fatal("expected dev login enabled")
	}
	if len(cfg.SecretKey) != 32 {
		t.Fatalf("expected 32-byte secret key, got %d", len(cfg.SecretKey))
	}
	if cfg.DefaultPDS != "https://pds.example.com" {
		t.Fatalf("unexpected default PDS %q", cfg.DefaultPDS)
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
	t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")
	t.Setenv("WAFFLE_SECRET_KEY", testSecretKey)
	t.Setenv("WAFFLE_ADDR", "127.0.0.1:8080")

	if err := config.Load().Validate(); err != nil {
		t.Fatalf("expected snowglobe pair to validate, got %v", err)
	}
}

func TestLoadATProtoDefaults(t *testing.T) {
	clearBackendEnv(t)

	cfg := config.Load()

	if cfg.ATProtoDevLogin {
		t.Fatal("dev login should default off")
	}
	if cfg.SecretKey != nil {
		t.Fatalf("secret key should default empty, got %d bytes", len(cfg.SecretKey))
	}
	if cfg.DefaultPDS != "" {
		t.Fatalf("default PDS should default empty, got %q", cfg.DefaultPDS)
	}
}

func TestValidateATProtoDevLoginRequiresSnowglobePair(t *testing.T) {
	for name, set := range map[string]func(*testing.T){
		"no proxy": func(*testing.T) {},
		"ca only":  func(t *testing.T) { t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem") },
	} {
		t.Run(name, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")
			set(t)

			if err := config.Load().Validate(); err == nil {
				t.Fatal("expected dev login without the snowglobe pair to be rejected")
			}
		})
	}
}

func TestValidateATProtoDevLoginRequiresSecureCookiesOffLoopback(t *testing.T) {
	cases := []struct {
		name     string
		addr     string
		secure   bool
		wantPass bool
	}{
		{"ipv4 loopback", "127.0.0.1:8080", false, true},
		{"localhost", "localhost:8080", false, true},
		{"ipv6 loopback", "[::1]:8080", false, true},
		{"all interfaces", ":8080", false, false},
		{"public", "0.0.0.0:8080", false, false},
		{"all interfaces secure", ":8080", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_ADDR", tc.addr)
			t.Setenv("WAFFLE_SNOWGLOBE_PROXY", "https://proxy.example:8443")
			t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem")
			t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")
			if tc.secure {
				t.Setenv("WAFFLE_SECURE_COOKIES", "true")
			}

			err := config.Load().Validate()
			if tc.wantPass && err != nil {
				t.Fatalf("expected config to validate, got %v", err)
			}
			if !tc.wantPass && err == nil {
				t.Fatal("expected insecure dev login off loopback to be rejected")
			}
		})
	}
}

func TestValidateSecretKey(t *testing.T) {
	valid := map[string]string{
		"standard base64": testSecretKey,
		"with padding":    testSecretKey,
	}
	for name, encoded := range valid {
		t.Run(name, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_SECRET_KEY", encoded)

			cfg := config.Load()
			if len(cfg.SecretKey) != 32 {
				t.Fatalf("secret key length = %d, want 32", len(cfg.SecretKey))
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("valid secret key should validate, got %v", err)
			}
		})
	}

	invalid := map[string]string{
		"short":          base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x01}, 31)),
		"long":           base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x01}, 33)),
		"invalid base64": "not base64!!",
	}
	for name, encoded := range invalid {
		t.Run(name, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_SECRET_KEY", encoded)

			if err := config.Load().Validate(); err == nil {
				t.Fatalf("expected secret key %q to be rejected", encoded)
			}
		})
	}
}

func TestValidateDefaultPDS(t *testing.T) {
	canceled := map[string]string{
		"http":         "http://pds.example.com",
		"missing host": "https://",
		"userinfo":     "https://user:pass@pds.example.com",
		"query":        "https://pds.example.com?x=1",
		"fragment":     "https://pds.example.com#frag",
		"path":         "https://pds.example.com/pds",
		"no scheme":    "pds.example.com",
	}
	for name, raw := range canceled {
		t.Run(name, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_ATPROTO_DEFAULT_PDS", raw)

			if err := config.Load().Validate(); err == nil {
				t.Fatalf("expected default PDS %q to be rejected", raw)
			}
		})
	}

	for _, raw := range []string{"https://pds.example.com", "https://pds.example.com:8443", "https://pds.example.com/"} {
		t.Run("accept "+raw, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_ATPROTO_DEFAULT_PDS", raw)

			if err := config.Load().Validate(); err != nil {
				t.Fatalf("expected default PDS %q to validate, got %v", raw, err)
			}
		})
	}
}

func TestValidateGroupHost(t *testing.T) {
	base := func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_BACKEND", "atproto")
		t.Setenv("WAFFLE_SNOWGLOBE_PROXY", "https://proxy.example:8443")
		t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem")
		t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")
		t.Setenv("WAFFLE_SECRET_KEY", testSecretKey)
		t.Setenv("WAFFLE_ADDR", "127.0.0.1:8080")
	}

	for name, raw := range map[string]string{
		"http":         "http://groups.example.com",
		"path":         "https://groups.example.com/atgrp",
		"query":        "https://groups.example.com?x=1",
		"fragment":     "https://groups.example.com#frag",
		"userinfo":     "https://user:pass@groups.example.com",
		"missing host": "https://",
		"no scheme":    "groups.example.com",
	} {
		t.Run("reject "+name, func(t *testing.T) {
			base(t)
			t.Setenv("WAFFLE_ATPROTO_GROUP_HOST", raw)

			err := config.Load().Validate()
			if err == nil {
				t.Fatalf("expected group host %q to be rejected", raw)
			}
			if !strings.Contains(err.Error(), "WAFFLE_ATPROTO_GROUP_HOST") {
				t.Fatalf("error %q does not name the setting", err)
			}
		})
	}

	for name, raw := range map[string]string{
		"empty":      "",
		"bare":       "https://groups.example.com",
		"port":       "https://groups.example.com:8443",
		"trailing /": "https://groups.example.com/",
	} {
		t.Run("accept "+name, func(t *testing.T) {
			base(t)
			t.Setenv("WAFFLE_ATPROTO_GROUP_HOST", raw)

			if err := config.Load().Validate(); err != nil {
				t.Fatalf("expected group host %q to validate, got %v", raw, err)
			}
		})
	}

	t.Run("ignored on the sqlite backend", func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_ATPROTO_GROUP_HOST", "http://not-an-origin/path?x=1")

		if err := config.Load().Validate(); err != nil {
			t.Fatalf("group host should be ignored on the sqlite backend, got %v", err)
		}
	})
}

func TestValidateATProtoBackendRequirements(t *testing.T) {
	base := func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_BACKEND", "atproto")
		t.Setenv("WAFFLE_SNOWGLOBE_PROXY", "https://proxy.example:8443")
		t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem")
	}

	t.Run("missing secret key", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")

		if err := config.Load().Validate(); err == nil {
			t.Fatal("expected atproto backend without a secret key to be rejected")
		}
	})

	t.Run("missing dev login", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_SECRET_KEY", testSecretKey)

		if err := config.Load().Validate(); err == nil {
			t.Fatal("expected atproto backend without dev login to be rejected")
		}
	})

	t.Run("missing snowglobe pair", func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_BACKEND", "atproto")
		t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")
		t.Setenv("WAFFLE_SECRET_KEY", testSecretKey)

		if err := config.Load().Validate(); err == nil {
			t.Fatal("expected atproto backend without the snowglobe pair to be rejected")
		}
	})

	t.Run("complete", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")
		t.Setenv("WAFFLE_SECRET_KEY", testSecretKey)
		t.Setenv("WAFFLE_ADDR", "127.0.0.1:8080")

		if err := config.Load().Validate(); err != nil {
			t.Fatalf("complete atproto config should validate, got %v", err)
		}
	})
}

// TestValidateATProtoOAuthOnlyStartup covers the OAuth-only ways in: a deployed
// port-free HTTPS origin, and a loopback development server. Both keep the
// password login off, so the Snowglobe pair is not required.
func TestValidateATProtoOAuthOnlyStartup(t *testing.T) {
	base := func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_BACKEND", "atproto")
		t.Setenv("WAFFLE_SECRET_KEY", testSecretKey)
	}

	t.Run("public https with secure cookies", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_PUBLIC_URL", "https://waffle.example.com")
		t.Setenv("WAFFLE_SECURE_COOKIES", "true")
		t.Setenv("WAFFLE_ADDR", "127.0.0.1:8080")

		if err := config.Load().Validate(); err != nil {
			t.Fatalf("public OAuth-only config should validate, got %v", err)
		}
	})

	for _, addr := range []string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080"} {
		t.Run("loopback "+addr, func(t *testing.T) {
			base(t)
			t.Setenv("WAFFLE_ADDR", addr)

			if err := config.Load().Validate(); err != nil {
				t.Fatalf("loopback OAuth config should validate, got %v", err)
			}
		})
	}

	t.Run("public https without secure cookies", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_PUBLIC_URL", "https://waffle.example.com")
		t.Setenv("WAFFLE_ADDR", "127.0.0.1:8080")

		if err := config.Load().Validate(); err == nil {
			t.Fatal("public OAuth config without secure cookies must be rejected")
		}
	})

	t.Run("no public url and not loopback", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_ADDR", ":8080")
		t.Setenv("WAFFLE_SECURE_COOKIES", "true")

		if err := config.Load().Validate(); err == nil {
			t.Fatal("OAuth config that can publish no client_id must be rejected")
		}
	})

	t.Run("missing secret key", func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_BACKEND", "atproto")
		t.Setenv("WAFFLE_PUBLIC_URL", "https://waffle.example.com")
		t.Setenv("WAFFLE_SECURE_COOKIES", "true")

		if err := config.Load().Validate(); err == nil {
			t.Fatal("OAuth-only atproto config without a secret key must be rejected")
		}
	})

	t.Run("dev login and oauth together", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")
		t.Setenv("WAFFLE_SNOWGLOBE_PROXY", "https://proxy.example:8443")
		t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem")
		t.Setenv("WAFFLE_PUBLIC_URL", "https://waffle.example.com")
		t.Setenv("WAFFLE_SECURE_COOKIES", "true")

		if err := config.Load().Validate(); err != nil {
			t.Fatalf("dev login plus OAuth should validate, got %v", err)
		}
	})
}

func TestValidateSQLiteDefaultPassesWithNoATProtoEnv(t *testing.T) {
	clearBackendEnv(t)

	if err := config.Load().Validate(); err != nil {
		t.Fatalf("default sqlite config should validate, got %v", err)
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

func TestLoadATProtoOAuthScope(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		clearBackendEnv(t)

		if got := config.Load().ATProtoOAuthScope; got != "atproto transition:generic" {
			t.Fatalf("ATProtoOAuthScope = %q, want the default scope", got)
		}
	})

	t.Run("from env", func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_ATPROTO_OAUTH_SCOPE", "atproto transition:generic blob:image/*")

		if got := config.Load().ATProtoOAuthScope; got != "atproto transition:generic blob:image/*" {
			t.Fatalf("ATProtoOAuthScope = %q", got)
		}
	})
}

// TestValidatePublicURLIsLaxForSQLite guards the invite links the SQLite backend
// builds from WAFFLE_PUBLIC_URL: they legitimately carry a port or a path.
func TestValidatePublicURLIsLaxForSQLite(t *testing.T) {
	for _, raw := range []string{
		"https://waffle.example.com",
		"http://localhost:8080",
		"http://192.168.1.20:8080/waffle",
	} {
		t.Run(raw, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_PUBLIC_URL", raw)

			if err := config.Load().Validate(); err != nil {
				t.Fatalf("sqlite config with public url %q should validate, got %v", raw, err)
			}
		})
	}
}

func TestValidateATProtoPublicURL(t *testing.T) {
	base := func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_BACKEND", "atproto")
		t.Setenv("WAFFLE_SNOWGLOBE_PROXY", "https://proxy.example:8443")
		t.Setenv("WAFFLE_SNOWGLOBE_CA", "/etc/waffle/proxy-ca.pem")
		t.Setenv("WAFFLE_ATPROTO_DEV_LOGIN", "true")
		t.Setenv("WAFFLE_SECRET_KEY", testSecretKey)
		t.Setenv("WAFFLE_ADDR", "127.0.0.1:8080")
	}

	for name, raw := range map[string]string{
		"port":         "https://waffle.example.com:8443",
		"http":         "http://waffle.example.com",
		"path":         "https://waffle.example.com/waffle",
		"query":        "https://waffle.example.com?x=1",
		"fragment":     "https://waffle.example.com#frag",
		"userinfo":     "https://user:pass@waffle.example.com",
		"missing host": "https://",
		"no scheme":    "waffle.example.com",
	} {
		t.Run("reject "+name, func(t *testing.T) {
			base(t)
			t.Setenv("WAFFLE_PUBLIC_URL", raw)

			if err := config.Load().Validate(); err == nil {
				t.Fatalf("expected public url %q to be rejected for the atproto backend", raw)
			}
		})
	}

	for name, raw := range map[string]string{
		"empty":      "",
		"bare":       "https://waffle.example.com",
		"trailing /": "https://waffle.example.com/",
	} {
		t.Run("accept "+name, func(t *testing.T) {
			base(t)
			t.Setenv("WAFFLE_PUBLIC_URL", raw)
			if raw != "" {
				t.Setenv("WAFFLE_SECURE_COOKIES", "true")
			}

			if err := config.Load().Validate(); err != nil {
				t.Fatalf("expected public url %q to validate, got %v", raw, err)
			}
		})
	}

	t.Run("reject public url with insecure cookies even when dev login is enabled", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_PUBLIC_URL", "https://waffle.example.com")
		t.Setenv("WAFFLE_SECURE_COOKIES", "false")
		if err := config.Load().Validate(); err == nil {
			t.Fatal("expected public url with insecure cookies to be rejected")
		}
	})
}

// testOAuthClientKey returns a standard-base64 PKCS#8 DER private key on curve.
func testOAuthClientKey(t *testing.T, curve elliptic.Curve) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	return base64.StdEncoding.EncodeToString(der)
}

func TestLoadTrustedProxies(t *testing.T) {
	clearBackendEnv(t)
	t.Setenv("WAFFLE_TRUSTED_PROXIES", " 127.0.0.1, 10.0.0.0/8,::1 , ::ffff:127.0.0.1/128,")

	cfg := config.Load()
	want := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("127.0.0.1/32"),
	}
	if len(cfg.TrustedProxies) != len(want) {
		t.Fatalf("TrustedProxies = %v, want %v", cfg.TrustedProxies, want)
	}
	for i := range want {
		if cfg.TrustedProxies[i] != want[i] {
			t.Fatalf("TrustedProxies[%d] = %v, want %v", i, cfg.TrustedProxies[i], want[i])
		}
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid proxy list should validate, got %v", err)
	}
}

func TestLoadTrustedProxiesEmpty(t *testing.T) {
	for _, raw := range []string{"", "   ", " , "} {
		t.Run(raw, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_TRUSTED_PROXIES", raw)

			cfg := config.Load()
			if len(cfg.TrustedProxies) != 0 {
				t.Fatalf("TrustedProxies = %v, want none", cfg.TrustedProxies)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("empty proxy list should validate, got %v", err)
			}
		})
	}
}

func TestValidateRejectsMalformedTrustedProxies(t *testing.T) {
	for name, raw := range map[string]string{
		"not an ip":     "127.0.0.1, nope.invalid",
		"bad prefix":    "10.0.0.0/33",
		"port":          "127.0.0.1:8080",
		"hostname":      "localhost",
		"bad ipv6 mask": "::1/129",
	} {
		t.Run(name, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_TRUSTED_PROXIES", raw)

			err := config.Load().Validate()
			if err == nil {
				t.Fatalf("expected %q to be rejected", raw)
			}
			if strings.Contains(err.Error(), raw) {
				t.Fatalf("error leaks the configured value: %v", err)
			}
		})
	}
}

func TestLoadOAuthClientKey(t *testing.T) {
	clearBackendEnv(t)
	encoded := testOAuthClientKey(t, elliptic.P256())
	t.Setenv("WAFFLE_OAUTH_CLIENT_KEY", encoded)

	cfg := config.Load()
	if cfg.OAuthClientKey == nil {
		t.Fatal("OAuthClientKey was not parsed")
	}
	if cfg.OAuthClientKey.Curve != elliptic.P256() {
		t.Fatalf("OAuthClientKey curve = %v, want P-256", cfg.OAuthClientKey.Curve)
	}
	// The SQLite backend never uses a confidential OAuth client.
	if err := cfg.Validate(); err != nil {
		t.Fatalf("sqlite config with a client key should validate, got %v", err)
	}
}

func TestValidateRejectsMalformedOAuthClientKey(t *testing.T) {
	nonP256 := testOAuthClientKey(t, elliptic.P384())

	cases := map[string]string{
		"invalid base64": "!!!not-base64!!!",
		"not a key":      base64.StdEncoding.EncodeToString([]byte("not a private key")),
		"non-p256 key":   nonP256,
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			clearBackendEnv(t)
			t.Setenv("WAFFLE_OAUTH_CLIENT_KEY", value)

			cfg := config.Load()
			if cfg.OAuthClientKey != nil {
				t.Fatal("malformed key should not produce a client key")
			}
			err := cfg.Validate()
			if err == nil {
				t.Fatal("expected the malformed key to be rejected")
			}
			if strings.Contains(err.Error(), value) {
				t.Fatalf("error leaks the configured value: %v", err)
			}
		})
	}
}

func TestValidateOAuthClientKeyRequiresPublicURL(t *testing.T) {
	base := func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_BACKEND", "atproto")
		t.Setenv("WAFFLE_SECRET_KEY", testSecretKey)
		t.Setenv("WAFFLE_OAUTH_CLIENT_KEY", testOAuthClientKey(t, elliptic.P256()))
	}

	t.Run("loopback without public url", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_ADDR", "127.0.0.1:8080")

		err := config.Load().Validate()
		if err == nil {
			t.Fatal("expected a client key without a public url to be rejected")
		}
		if !strings.Contains(err.Error(), "WAFFLE_OAUTH_CLIENT_KEY requires WAFFLE_PUBLIC_URL") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("public url with secure cookies", func(t *testing.T) {
		base(t)
		t.Setenv("WAFFLE_PUBLIC_URL", "https://waffle.example.com")
		t.Setenv("WAFFLE_SECURE_COOKIES", "true")
		t.Setenv("WAFFLE_ADDR", "127.0.0.1:8080")

		if err := config.Load().Validate(); err != nil {
			t.Fatalf("confidential OAuth client config should validate, got %v", err)
		}
	})

	t.Run("sqlite is unaffected", func(t *testing.T) {
		clearBackendEnv(t)
		t.Setenv("WAFFLE_OAUTH_CLIENT_KEY", testOAuthClientKey(t, elliptic.P256()))

		if err := config.Load().Validate(); err != nil {
			t.Fatalf("sqlite config with a client key should validate, got %v", err)
		}
	})
}
