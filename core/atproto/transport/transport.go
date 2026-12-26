// Package transport builds outbound HTTP clients for the AT Protocol backend.
//
// The client speaks HTTPS only, never follows redirects, ignores ambient proxy
// environment variables, and supports an optional Snowglobe proxy for the
// Waffle/PLC hosts. Everything else dials directly through an SSRF guard that
// resolves the host once, checks every address, and dials the checked IP.
package transport

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	dialTimeout           = 10 * time.Second
	tlsHandshakeTimeout   = 10 * time.Second
	responseHeaderTimeout = 30 * time.Second
	idleConnTimeout       = 90 * time.Second

	proxyZoneHost   = "waffle.local.snowglobe.at"
	proxyZoneSuffix = ".waffle.local.snowglobe.at"
	plcHost         = "plc.directory"
)

// ErrInsecureScheme rejects plain HTTP requests.
var ErrInsecureScheme = errors.New("transport: only https requests are allowed")

// ErrForbiddenAddress rejects dials to loopback, private, link-local, CGNAT,
// multicast, and other non-public addresses.
var ErrForbiddenAddress = errors.New("transport: forbidden address")

// Options configures the outbound client. ProxyURL and a CA must be set
// together; the CA is trusted only on the proxy route. The CA is either a file
// (CAFile) or a PEM bundle the caller already holds (CAPEM), never both.
type Options struct {
	ProxyURL string
	// CAFile is a path to a PEM bundle of extra root certificates.
	CAFile string
	// CAPEM is the same bundle as bytes, for a caller that has no readable file
	// to point at, such as an app shipping the dev proxy CA as an asset.
	CAPEM []byte
}

// NewClient returns an HTTP client with the transport policy described in the
// package documentation. The caller bounds body reads with a request context;
// the client has no overall Timeout.
func NewClient(opts Options) (*http.Client, error) {
	return newClient(opts, hooks{})
}

// hooks lets tests inject DNS resolution and the underlying TCP dialer.
type hooks struct {
	resolver ipResolver
	dial     dialFunc
}

type ipResolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

func newClient(opts Options, h hooks) (*http.Client, error) {
	proxyURL, caPool, err := parseOptions(opts)
	if err != nil {
		return nil, err
	}

	if h.resolver == nil {
		h.resolver = net.DefaultResolver
	}
	if h.dial == nil {
		dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
		h.dial = dialer.DialContext
	}

	direct := &http.Transport{
		// No Proxy field: ambient HTTP(S)_PROXY must never apply.
		DialContext:           guardedDial(h.resolver, h.dial),
		TLSHandshakeTimeout:   tlsHandshakeTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
		IdleConnTimeout:       idleConnTimeout,
	}

	var proxy http.RoundTripper
	if proxyURL != nil {
		proxyDialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
		proxy = &http.Transport{
			Proxy:                 http.ProxyURL(proxyURL),
			DialContext:           proxyDialer.DialContext,
			TLSClientConfig:       &tls.Config{RootCAs: caPool, MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   tlsHandshakeTimeout,
			ResponseHeaderTimeout: responseHeaderTimeout,
			IdleConnTimeout:       idleConnTimeout,
		}
	}

	return &http.Client{
		Transport: newRoutingTransport(direct, proxy),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func parseOptions(opts Options) (*url.URL, *x509.CertPool, error) {
	proxyRaw, caFile := strings.TrimSpace(opts.ProxyURL), strings.TrimSpace(opts.CAFile)
	if caFile != "" && len(opts.CAPEM) > 0 {
		return nil, nil, errors.New("transport: CA file and CA PEM are mutually exclusive")
	}
	hasCA := caFile != "" || len(opts.CAPEM) > 0
	if (proxyRaw == "") != !hasCA {
		return nil, nil, errors.New("transport: proxy URL and CA must be configured together")
	}
	if proxyRaw == "" {
		return nil, nil, nil
	}

	proxyURL, err := url.Parse(proxyRaw)
	if err != nil {
		return nil, nil, fmt.Errorf("transport: invalid proxy URL: %w", err)
	}
	if proxyURL.Scheme != "http" && proxyURL.Scheme != "https" {
		return nil, nil, fmt.Errorf("transport: invalid proxy URL scheme %q, want http or https", proxyURL.Scheme)
	}
	if proxyURL.Hostname() == "" {
		return nil, nil, errors.New("transport: proxy URL is missing a host")
	}
	if proxyURL.User != nil {
		return nil, nil, errors.New("transport: proxy URL must not contain credentials")
	}

	var pool *x509.CertPool
	if caFile != "" {
		pool, err = loadCAFile(caFile)
	} else {
		pool, err = trustCAPEM(opts.CAPEM, "CA PEM")
	}
	if err != nil {
		return nil, nil, err
	}

	return proxyURL, pool, nil
}

func loadCAFile(path string) (*x509.CertPool, error) {
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("transport: read CA file: %w", err)
	}
	return trustCAPEM(pemBytes, fmt.Sprintf("CA file %q", path))
}

// trustCAPEM builds the proxy route's root pool from the system roots plus
// pemBytes, so the extra CA widens trust only where it is needed.
func trustCAPEM(pemBytes []byte, label string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("transport: %s contains no valid PEM certificates", label)
	}
	return pool, nil
}

// routingTransport sends allowlisted hosts through the Snowglobe proxy and
// everything else directly. The proxy trusts the extra CA; the direct route
// uses the system roots only.
type routingTransport struct {
	direct http.RoundTripper
	proxy  http.RoundTripper // nil when no proxy is configured
}

func newRoutingTransport(direct, proxy http.RoundTripper) *routingTransport {
	t := &routingTransport{direct: direct}
	t.proxy = proxy
	return t
}

func (t *routingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil {
		return nil, errors.New("transport: request has no URL")
	}
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("%w: got scheme %q", ErrInsecureScheme, req.URL.Scheme)
	}
	if req.URL.Hostname() == "" {
		return nil, errors.New("transport: request URL has no host")
	}

	if t.proxy != nil && isProxyHost(req.URL.Hostname()) {
		return t.proxy.RoundTrip(req)
	}
	return t.direct.RoundTrip(req)
}

// isProxyHost reports whether host may use the Snowglobe proxy. Only
// waffle.local.snowglobe.at (with subdomains) and plc.directory qualify.
func isProxyHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == proxyZoneHost || h == plcHost {
		return true
	}
	return strings.HasSuffix(h, proxyZoneSuffix) && len(h) > len(proxyZoneSuffix)
}

// guardedDial resolves the host once, rejects forbidden addresses, and dials
// the checked IP so there is no second DNS lookup to rebind.
func guardedDial(resolver ipResolver, dial dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch network {
		case "tcp", "tcp4", "tcp6":
		default:
			return nil, fmt.Errorf("transport: unsupported network %q", network)
		}

		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("transport: invalid dial address %q: %w", addr, err)
		}

		ips, err := resolveAllowedIPs(ctx, resolver, host)
		if err != nil {
			return nil, err
		}

		var lastErr error
		for _, ip := range ips {
			conn, err := dial(ctx, "tcp", net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}
}

func resolveAllowedIPs(ctx context.Context, resolver ipResolver, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if isForbiddenIP(ip) {
			return nil, fmt.Errorf("%w: %s", ErrForbiddenAddress, ip)
		}
		return []netip.Addr{ip}, nil
	}

	resolved, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("transport: resolve %q: %w", host, err)
	}
	if len(resolved) == 0 {
		return nil, fmt.Errorf("transport: resolved no addresses for %q", host)
	}

	ips := make([]netip.Addr, 0, len(resolved))
	for _, entry := range resolved {
		ip, ok := netip.AddrFromSlice(entry.IP)
		if !ok {
			return nil, fmt.Errorf("transport: invalid address for %q: %v", host, entry.IP)
		}
		ip = ip.Unmap()
		if isForbiddenIP(ip) {
			return nil, fmt.Errorf("%w: %q resolves to %s", ErrForbiddenAddress, host, ip)
		}
		ips = append(ips, ip)
	}
	return ips, nil
}

var forbiddenPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // "this network"
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),   // reserved + broadcast
	netip.MustParsePrefix("2001:db8::/32"), // documentation
	netip.MustParsePrefix("64:ff9b::/96"),  // NAT64
	netip.MustParsePrefix("100::/64"),      // discard-only
}

func isForbiddenIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return true
	}
	for _, prefix := range forbiddenPrefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}
