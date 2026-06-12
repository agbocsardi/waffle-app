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
}

func TestLoadFromEnv(t *testing.T) {
	t.Setenv("WAFFLE_ADDR", "127.0.0.1:9090")
	t.Setenv("WAFFLE_DB", "/var/lib/waffle/waffle.db")
	t.Setenv("WAFFLE_VIDEOS_DIR", "/var/lib/waffle/videos")
	t.Setenv("WAFFLE_PUBLIC_URL", "https://waffle.example.com")
	t.Setenv("WAFFLE_SECURE_COOKIES", "true")
	t.Setenv("WAFFLE_SESSION_MAX_AGE", "86400")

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
}
