package config

import (
	"crypto/ecdsa"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"waffle-app/internal/atproto/dpop"
)

const (
	// BackendSQLite stores everything in the local SQLite database (default).
	BackendSQLite = "sqlite"
	// BackendATProto stores conversations and videos in AT Protocol spaces. It
	// signs in with OAuth, or with a password behind the developer-only login.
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

	// ATProtoDevLogin enables username/password sign-in against a PDS. It is a
	// development aid and fails closed outside loopback without secure cookies.
	ATProtoDevLogin bool
	// SecretKey encrypts stored AT Protocol credentials. Exactly 32 bytes;
	// empty when unset.
	SecretKey []byte
	// DefaultPDS is the PDS origin suggested to users at sign-in.
	DefaultPDS string
	// ATProtoOAuthScope is the OAuth scope requested from the user's PDS.
	ATProtoOAuthScope string
	// ATProtoGroupHost is the optional atgrp group host origin used for new
	// group-owned conversations. Empty keeps conversations on personal Spaces.
	ATProtoGroupHost string
	// OAuthClientKey makes the OAuth client confidential (private_key_jwt).
	// Requires WAFFLE_PUBLIC_URL; nil means a public client.
	OAuthClientKey *ecdsa.PrivateKey
	// TrustedProxies are the peers whose X-Forwarded-For header is believed.
	// Empty means the peer address is always the client address.
	TrustedProxies []netip.Prefix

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
	secretKey, err := envSecretKey("WAFFLE_SECRET_KEY")
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	oauthClientKey, err := envOAuthClientKey("WAFFLE_OAUTH_CLIENT_KEY")
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	trustedProxies, err := envTrustedProxies("WAFFLE_TRUSTED_PROXIES")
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

		ATProtoDevLogin:   envBool("WAFFLE_ATPROTO_DEV_LOGIN", false),
		SecretKey:         secretKey,
		DefaultPDS:        envString("WAFFLE_ATPROTO_DEFAULT_PDS", ""),
		ATProtoOAuthScope: envString("WAFFLE_ATPROTO_OAUTH_SCOPE", "atproto transition:generic"),
		ATProtoGroupHost:  strings.TrimSpace(envString("WAFFLE_ATPROTO_GROUP_HOST", "")),
		OAuthClientKey:    oauthClientKey,
		TrustedProxies:    trustedProxies,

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

	if c.DefaultPDS != "" {
		if err := validateOrigin(c.DefaultPDS, "https"); err != nil {
			return fmt.Errorf("config: invalid WAFFLE_ATPROTO_DEFAULT_PDS: %w", err)
		}
	}

	if c.Backend == BackendATProto && c.ATProtoGroupHost != "" {
		if err := validateOrigin(c.ATProtoGroupHost, "https"); err != nil {
			return fmt.Errorf("config: invalid WAFFLE_ATPROTO_GROUP_HOST: %w", err)
		}
	}

	// AT Protocol OAuth derives its client_id from this origin, which must be a
	// bare host: no port, path, query or fragment. The SQLite backend keeps its
	// laxer invite-link use of the same setting.
	if c.Backend == BackendATProto && c.PublicURL != "" {
		if err := validatePortFreeOrigin(c.PublicURL, "https"); err != nil {
			return fmt.Errorf("config: invalid WAFFLE_PUBLIC_URL: %w", err)
		}
	}

	// Password sign-in handles real credentials, so it requires the Snowglobe
	// proxy pair and must never run over plaintext cookies on a public address.
	if c.ATProtoDevLogin {
		if !proxySet {
			return errors.New("config: WAFFLE_ATPROTO_DEV_LOGIN requires WAFFLE_SNOWGLOBE_PROXY and WAFFLE_SNOWGLOBE_CA")
		}
		if !isLoopbackAddr(c.Addr) && !c.SecureCookies {
			return fmt.Errorf("config: WAFFLE_ATPROTO_DEV_LOGIN on non-loopback address %q requires WAFFLE_SECURE_COOKIES=true", c.Addr)
		}
	}

	// The AT Protocol backend signs in either with a password (dev only) or with
	// OAuth. OAuth needs a client_id the authorization server can fetch back, so
	// it requires a port-free HTTPS public origin over secure cookies, or a
	// loopback listen address for local development.
	if c.Backend == BackendATProto {
		// A confidential client is authenticated by its published metadata
		// document, which only exists for a published HTTPS origin. Loopback
		// clients are public clients by specification.
		if c.OAuthClientKey != nil && strings.TrimSpace(c.PublicURL) == "" {
			return errors.New("config: WAFFLE_OAUTH_CLIENT_KEY requires WAFFLE_PUBLIC_URL (loopback clients cannot be confidential)")
		}
		if len(c.SecretKey) != 32 {
			return errors.New("config: WAFFLE_BACKEND=atproto requires WAFFLE_SECRET_KEY decoding to exactly 32 bytes")
		}
		if c.PublicURL != "" && !c.SecureCookies {
			return fmt.Errorf("config: WAFFLE_BACKEND=atproto OAuth via WAFFLE_PUBLIC_URL=%q requires WAFFLE_SECURE_COOKIES=true", c.PublicURL)
		}
		switch {
		case c.ATProtoDevLogin:
			// The password sign-in path is validated above; OAuth may also be on.
		case c.PublicURL != "":
		case isLoopbackAddr(c.Addr):
		default:
			return fmt.Errorf("config: WAFFLE_BACKEND=atproto requires WAFFLE_ATPROTO_DEV_LOGIN=true, or OAuth served from a port-free HTTPS WAFFLE_PUBLIC_URL with WAFFLE_SECURE_COOKIES=true, or a loopback WAFFLE_ADDR (got %q)", c.Addr)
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

// validateOrigin requires raw to be a bare scheme://host origin.
func validateOrigin(raw, scheme string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != scheme {
		return fmt.Errorf("scheme %q not allowed, want %q", u.Scheme, scheme)
	}
	if u.Hostname() == "" {
		return errors.New("missing host")
	}
	if u.User != nil {
		return errors.New("credentials in URL are not allowed")
	}
	if u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("must be a bare origin without a path, query or fragment")
	}
	return nil
}

// validatePortFreeOrigin requires raw to be a bare scheme://host origin without a
// port, so callers can derive an exact client identifier from it.
func validatePortFreeOrigin(raw, scheme string) error {
	if err := validateOrigin(raw, scheme); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Port() != "" || strings.HasSuffix(u.Host, ":") {
		return errors.New("must be a bare origin without a port")
	}
	return nil
}

// isLoopbackAddr reports whether addr binds only to the loopback interface. An
// empty host (as in ":8080") binds every interface and is not loopback.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(host, "[]")
	switch host {
	case "":
		return false
	case "localhost":
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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

// envSecretKey decodes a standard base64 secret of exactly 32 bytes. Unset is
// not an error; malformed values are reported so Validate can reject them.
func envSecretKey(name string) ([]byte, error) {
	value := os.Getenv(name)
	if value == "" {
		return nil, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid base64", name)
	}
	if len(decoded) != 32 {
		return nil, fmt.Errorf("%s must decode to exactly 32 bytes, got %d", name, len(decoded))
	}
	return decoded, nil
}

// envOAuthClientKey decodes a standard-base64 PKCS#8 P-256 private key. Unset
// is not an error; a malformed value is reported without ever echoing the key
// material back.
func envOAuthClientKey(name string) (*ecdsa.PrivateKey, error) {
	value := os.Getenv(name)
	if value == "" {
		return nil, nil
	}
	der, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid base64", name)
	}
	key, err := dpop.ParseKey(der)
	if err != nil {
		return nil, fmt.Errorf("%s is not a P-256 PKCS#8 private key", name)
	}
	return key, nil
}

// envTrustedProxies parses a comma-separated list of IPs and CIDR prefixes. A
// bare IP becomes a single-address prefix; IPv4-mapped IPv6 forms are
// normalized to IPv4. Malformed entries are reported without echoing them.
func envTrustedProxies(name string) ([]netip.Prefix, error) {
	value := os.Getenv(name)
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var prefixes []netip.Prefix
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		prefix, err := parseTrustedProxy(entry)
		if err != nil {
			return nil, fmt.Errorf("%s contains an invalid IP or CIDR prefix", name)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

// parseTrustedProxy accepts either a bare IP or a CIDR prefix.
func parseTrustedProxy(raw string) (netip.Prefix, error) {
	if strings.Contains(raw, "/") {
		prefix, err := netip.ParsePrefix(raw)
		if err != nil {
			return netip.Prefix{}, err
		}
		return normalizeProxyPrefix(prefix), nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Prefix{}, err
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// normalizeProxyPrefix maps IPv4-mapped IPv6 prefixes onto IPv4. Prefixes
// shorter than /96 cover more than the mapped range and are kept as they are.
func normalizeProxyPrefix(prefix netip.Prefix) netip.Prefix {
	addr := prefix.Addr()
	if !addr.Is4In6() || prefix.Bits() < 96 {
		return prefix
	}
	return netip.PrefixFrom(addr.Unmap(), prefix.Bits()-96)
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
