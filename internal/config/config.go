package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
)

const (
	// BackendSQLite stores everything in the local SQLite database (default).
	BackendSQLite = "sqlite"
	// BackendATProto is reserved for the AT Protocol backend. Selecting it is
	// accepted by validation but the backend itself is not wired up yet.
	BackendATProto = "atproto"
)

type Config struct {
	Addr             string
	DBPath           string
	VideosDir        string
	PublicURL        string
	SecureCookies    bool
	SessionMaxAge    int
	TranscodeWorkers int
	TranscodeQueue   int
	UploadRateLimit  int
	UploadRateWindow int
	UploadQuotaBytes int64
	BackupDir        string
	BackupRetention  int

	Backend        string
	PLCURL         string
	SnowglobeProxy string
	SnowglobeCA    string
	BlobCacheDir   string
	// BlobCacheMaxBytes bounds the on-disk blob cache.
	BlobCacheMaxBytes int64
	// BlobMaxBytes bounds a single blob (upload or downloaded video).
	BlobMaxBytes int64

	// parseErr records numeric env vars that were set but could not be parsed.
	// Load falls back to the default so the value stays usable, and Validate
	// surfaces the mistake instead of silently ignoring it.
	parseErr error
}

func Load() Config {
	var parseErrs []error

	blobCacheMaxBytes, err := envInt64Checked("WAFFLE_BLOB_CACHE_MAX_BYTES", 5<<30) // 5 GiB
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	blobMaxBytes, err := envInt64Checked("WAFFLE_BLOB_MAX_BYTES", 100<<20) // 100 MiB
	if err != nil {
		parseErrs = append(parseErrs, err)
	}

	return Config{
		Addr:             envString("WAFFLE_ADDR", ":8080"),
		DBPath:           envString("WAFFLE_DB", "./waffle.db"),
		VideosDir:        envString("WAFFLE_VIDEOS_DIR", "./videos"),
		PublicURL:        envString("WAFFLE_PUBLIC_URL", ""),
		SecureCookies:    envBool("WAFFLE_SECURE_COOKIES", false),
		SessionMaxAge:    envInt("WAFFLE_SESSION_MAX_AGE", 30*24*60*60), // 30 days
		TranscodeWorkers: envInt("WAFFLE_TRANSCODE_WORKERS", 2),
		TranscodeQueue:   envInt("WAFFLE_TRANSCODE_QUEUE", 10),
		UploadRateLimit:  envInt("WAFFLE_UPLOAD_RATE_LIMIT", 10),
		UploadRateWindow: envInt("WAFFLE_UPLOAD_RATE_WINDOW", 3600),    // 1 hour
		UploadQuotaBytes: envInt64("WAFFLE_UPLOAD_QUOTA_BYTES", 1<<30), // 1 GB
		BackupDir:        envString("WAFFLE_BACKUP_DIR", ""),
		BackupRetention:  envInt("WAFFLE_BACKUP_RETENTION", 7),

		Backend:           envString("WAFFLE_BACKEND", BackendSQLite),
		PLCURL:            envString("WAFFLE_PLC_URL", "https://plc.directory"),
		SnowglobeProxy:    envString("WAFFLE_SNOWGLOBE_PROXY", ""),
		SnowglobeCA:       envString("WAFFLE_SNOWGLOBE_CA", ""),
		BlobCacheDir:      envString("WAFFLE_BLOB_CACHE_DIR", "./blobcache"),
		BlobCacheMaxBytes: blobCacheMaxBytes,
		BlobMaxBytes:      blobMaxBytes,

		parseErr: errors.Join(parseErrs...),
	}
}

// Validate reports configuration that would be unsafe or unusable at runtime.
func (c Config) Validate() error {
	if c.parseErr != nil {
		return fmt.Errorf("config: %w", c.parseErr)
	}

	switch c.Backend {
	case BackendSQLite, BackendATProto:
	default:
		return fmt.Errorf("config: unknown backend %q (want %q or %q)", c.Backend, BackendSQLite, BackendATProto)
	}

	if err := validateURL(c.PLCURL, "https"); err != nil {
		return fmt.Errorf("config: invalid WAFFLE_PLC_URL: %w", err)
	}

	proxySet, caSet := c.SnowglobeProxy != "", c.SnowglobeCA != ""
	if proxySet != caSet {
		return errors.New("config: WAFFLE_SNOWGLOBE_PROXY and WAFFLE_SNOWGLOBE_CA must be set together")
	}
	if proxySet {
		if err := validateURL(c.SnowglobeProxy, "http", "https"); err != nil {
			return fmt.Errorf("config: invalid WAFFLE_SNOWGLOBE_PROXY: %w", err)
		}
	}

	if c.BlobCacheMaxBytes <= 0 {
		return fmt.Errorf("config: WAFFLE_BLOB_CACHE_MAX_BYTES must be positive, got %d", c.BlobCacheMaxBytes)
	}
	if c.BlobMaxBytes <= 0 {
		return fmt.Errorf("config: WAFFLE_BLOB_MAX_BYTES must be positive, got %d", c.BlobMaxBytes)
	}
	if c.BlobMaxBytes > c.BlobCacheMaxBytes {
		return fmt.Errorf("config: WAFFLE_BLOB_MAX_BYTES (%d) exceeds WAFFLE_BLOB_CACHE_MAX_BYTES (%d)", c.BlobMaxBytes, c.BlobCacheMaxBytes)
	}

	return nil
}

func validateURL(raw string, schemes ...string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	allowed := false
	for _, scheme := range schemes {
		if u.Scheme == scheme {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("scheme %q not allowed, want %v", u.Scheme, schemes)
	}
	if u.Hostname() == "" {
		return errors.New("missing host")
	}
	if u.User != nil {
		return errors.New("credentials in URL are not allowed")
	}
	return nil
}

func envString(name, fallback string) string {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	return value
}

func envBool(name string, fallback bool) bool {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envInt(name string, fallback int) int {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envInt64(name string, fallback int64) int64 {
	parsed, err := envInt64Checked(name, fallback)
	if err != nil {
		return fallback
	}
	return parsed
}

// envInt64Checked is envInt64 but reports malformed values instead of silently
// falling back, so Validate can reject them.
func envInt64Checked(name string, fallback int64) (int64, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return fallback, fmt.Errorf("%s=%q is not an integer", name, value)
	}
	return parsed, nil
}
