package transport

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// --- test PKI ---------------------------------------------------------------

type testCA struct {
	pem  []byte
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "waffle test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}

	return &testCA{
		pem:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		cert: cert,
		key:  key,
	}
}

func (ca *testCA) writeFile(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "proxy-ca.pem")
	if err := os.WriteFile(path, ca.pem, 0o600); err != nil {
		t.Fatalf("write CA file: %v", err)
	}
	return path
}

func (ca *testCA) leaf(t *testing.T, hosts ...string) tls.Certificate {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatalf("generate serial: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: hosts[0]},
		DNSNames:              hosts,
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse leaf cert: %v", err)
	}

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}
}

// --- test doubles -----------------------------------------------------------

type fakeResolver struct {
	ips map[string][]netip.Addr
	err error
}

func (r fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if r.err != nil {
		return nil, r.err
	}
	addrs, ok := r.ips[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	out := make([]net.IPAddr, 0, len(addrs))
	for _, addr := range addrs {
		out = append(out, net.IPAddr{IP: net.IP(addr.AsSlice())})
	}
	return out, nil
}

type dialRecorder struct {
	mu    sync.Mutex
	addrs []string
	err   error
}

func (d *dialRecorder) record(ctx context.Context, _ string, addr string) (net.Conn, error) {
	d.mu.Lock()
	d.addrs = append(d.addrs, addr)
	d.mu.Unlock()
	if d.err != nil {
		return nil, d.err
	}
	return nil, errors.New("dial not expected")
}

func (d *dialRecorder) calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

// proxyResponse is what a fake proxy returns for a tunneled request.
type proxyResponse struct {
	status   int
	location string
	body     string
}

// fakeProxy is a plain HTTP CONNECT proxy that terminates TLS itself, standing
// in for the Snowglobe proxy: it presents certificates signed by the test CA,
// which is the only reason a proxied host can be reached at all.
type fakeProxy struct {
	t       *testing.T
	ln      net.Listener
	cert    tls.Certificate
	handler func(*http.Request) proxyResponse

	mu   sync.Mutex
	seen []string
}

func newFakeProxy(t *testing.T, cert tls.Certificate, handler func(*http.Request) proxyResponse) *fakeProxy {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	p := &fakeProxy{t: t, ln: ln, cert: cert, handler: handler}
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	return p
}

func (p *fakeProxy) URL() string { return "http://" + p.ln.Addr().String() }

func (p *fakeProxy) seenHosts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

func (p *fakeProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
		return
	}

	p.mu.Lock()
	p.seen = append(p.seen, r.Host)
	p.mu.Unlock()

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	conn, buf, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()

	if _, err := buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if err := buf.Flush(); err != nil {
		return
	}

	tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{p.cert}, NextProtos: []string{"http/1.1"}})
	defer tlsConn.Close()

	req, err := http.ReadRequest(bufio.NewReader(tlsConn))
	if err != nil {
		return
	}
	resp := p.handler(req)

	body := resp.body
	if resp.status == 0 {
		resp.status = http.StatusOK
	}
	header := fmt.Sprintf(
		"HTTP/1.1 %d %s\r\nContent-Length: %d\r\nConnection: close\r\n",
		resp.status, http.StatusText(resp.status), len(body),
	)
	if resp.location != "" {
		header += "Location: " + resp.location + "\r\n"
	}
	_, _ = fmt.Fprintf(tlsConn, "%s\r\n%s", header, body)
}

// tlsServer serves a single happy-path HTTP response over TLS on loopback.
func tlsServer(t *testing.T, cert tls.Certificate) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tls server: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				req, err := http.ReadRequest(bufio.NewReader(tlsConn))
				if err != nil {
					return
				}
				body := "direct:" + req.URL.Path
				_, _ = fmt.Fprintf(tlsConn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
			}()
		}
	}()

	return ln.Addr().String()
}

// --- isProxyHost ------------------------------------------------------------

func TestIsProxyHost(t *testing.T) {
	t.Parallel()

	cases := map[string]bool{
		"waffle.local.snowglobe.at":                   true,
		"WAFFLE.LOCAL.SNOWGLOBE.AT":                   true,
		"pds-a.waffle.local.snowglobe.at":             true,
		"deep.pds-a.waffle.local.snowglobe.at":        true,
		"plc.directory":                               true,
		"PLC.Directory":                               true,
		"waffle.local.snowglobe.at.":                  true,
		"example.com":                                 false,
		"snowglobe.at":                                false,
		".waffle.local.snowglobe.at":                  false,
		"notwaffle.local.snowglobe.at":                false,
		"waffle.local.snowglobe.at.evil.com":          false,
		"evil.waffle.local.snowglobe.at.attacker.com": false,
		"plc.directory.evil.com":                      false,
		"evilplc.directory":                           false,
		"":                                            false,
	}

	for host, want := range cases {
		if got := isProxyHost(host); got != want {
			t.Errorf("isProxyHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// --- option validation ------------------------------------------------------

func TestNewClientOptionValidation(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	caFile := ca.writeFile(t)
	garbageFile := filepath.Join(t.TempDir(), "garbage.pem")
	if err := os.WriteFile(garbageFile, []byte("not a pem certificate"), 0o600); err != nil {
		t.Fatalf("write garbage CA file: %v", err)
	}
	missingFile := filepath.Join(t.TempDir(), "missing.pem")

	cases := []struct {
		name    string
		opts    Options
		wantErr bool
	}{
		{name: "empty", opts: Options{}},
		{name: "proxy without ca", opts: Options{ProxyURL: "http://127.0.0.1:9000"}, wantErr: true},
		{name: "ca without proxy", opts: Options{CAFile: caFile}, wantErr: true},
		{name: "bad scheme", opts: Options{ProxyURL: "ftp://127.0.0.1:9000", CAFile: caFile}, wantErr: true},
		{name: "no host", opts: Options{ProxyURL: "http://", CAFile: caFile}, wantErr: true},
		{name: "missing ca file", opts: Options{ProxyURL: "http://127.0.0.1:9000", CAFile: missingFile}, wantErr: true},
		{name: "garbage ca file", opts: Options{ProxyURL: "http://127.0.0.1:9000", CAFile: garbageFile}, wantErr: true},
		{name: "https proxy", opts: Options{ProxyURL: "https://proxy.example:8443", CAFile: caFile}},
		{name: "valid pair", opts: Options{ProxyURL: "http://127.0.0.1:9000", CAFile: caFile}},
		{name: "ca pem without proxy", opts: Options{CAPEM: ca.pem}, wantErr: true},
		{name: "proxy with ca pem", opts: Options{ProxyURL: "http://127.0.0.1:9000", CAPEM: ca.pem}},
		{name: "garbage ca pem", opts: Options{ProxyURL: "http://127.0.0.1:9000", CAPEM: []byte("not a pem certificate")}, wantErr: true},
		{name: "file and pem together", opts: Options{ProxyURL: "http://127.0.0.1:9000", CAFile: caFile, CAPEM: ca.pem}, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewClient(tc.opts)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				if client != nil {
					t.Fatal("expected nil client on error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if client == nil {
				t.Fatal("expected client")
			}
			if client.Timeout != 0 {
				t.Fatalf("client.Timeout must stay zero so callers own body deadlines, got %v", client.Timeout)
			}
		})
	}
}

// --- routing ----------------------------------------------------------------

func TestHTTPSOnly(t *testing.T) {
	t.Parallel()

	dialer := &dialRecorder{}
	client, err := newClient(Options{}, hooks{dial: dialer.record})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	resp, err := client.Get("http://example.com/hello")
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected plain HTTP request to be rejected")
	}
	if !errors.Is(err, ErrInsecureScheme) {
		t.Fatalf("expected ErrInsecureScheme, got %v", err)
	}
	if calls := dialer.calls(); len(calls) != 0 {
		t.Fatalf("plain HTTP request must not dial, dialed %v", calls)
	}
}

func TestProxyRouteServesAllowlistedHostsOnly(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	leaf := ca.leaf(t, "waffle.local.snowglobe.at", "pds-a.waffle.local.snowglobe.at", "plc.directory")
	proxy := newFakeProxy(t, leaf, func(r *http.Request) proxyResponse {
		return proxyResponse{status: http.StatusOK, body: "proxied:" + r.Host + r.URL.Path}
	})

	// Direct routes fail: nothing but the proxy can answer for these hosts.
	dialer := &dialRecorder{err: errors.New("direct dial attempted")}
	client, err := newClient(
		Options{ProxyURL: proxy.URL(), CAFile: ca.writeFile(t)},
		hooks{
			resolver: fakeResolver{ips: map[string][]netip.Addr{
				"example.com":                     {netip.MustParseAddr("93.184.216.34")},
				"pds-a.waffle.local.snowglobe.at": {netip.MustParseAddr("93.184.216.34")},
			}},
			dial: dialer.record,
		},
	)
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	for _, rawURL := range []string{
		"https://pds-a.waffle.local.snowglobe.at/hello",
		"https://waffle.local.snowglobe.at/hello",
		"https://plc.directory/hello",
	} {
		resp, err := client.Get(rawURL)
		if err != nil {
			t.Fatalf("GET %s: %v", rawURL, err)
		}
		body := make([]byte, 512)
		n, _ := resp.Body.Read(body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", rawURL, resp.StatusCode)
		}
		if !strings.HasPrefix(string(body[:n]), "proxied:") {
			t.Fatalf("GET %s: unexpected body %q", rawURL, body[:n])
		}
	}

	for _, rawURL := range []string{
		"https://example.com/hello",
		"https://evil.waffle.local.snowglobe.at.attacker.com/hello",
	} {
		resp, err := client.Get(rawURL)
		if err == nil {
			resp.Body.Close()
			t.Fatalf("GET %s must not succeed off the proxy route", rawURL)
		}
	}

	want := []string{
		"pds-a.waffle.local.snowglobe.at:443",
		"waffle.local.snowglobe.at:443",
		"plc.directory:443",
	}
	got := proxy.seenHosts()
	if len(got) != len(want) {
		t.Fatalf("proxy saw %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("proxy saw %v, want %v", got, want)
		}
	}
	if calls := dialer.calls(); len(calls) == 0 {
		t.Fatal("expected non-allowlisted hosts to be attempted on the direct route")
	}
}

func TestDirectRouteDoesNotTrustProxyCA(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	addr := tlsServer(t, ca.leaf(t, "example.com"))

	client, err := newClient(
		// Proxy is configured so the extra CA is loaded, but example.com is
		// never allowlisted for it.
		Options{ProxyURL: "http://127.0.0.1:1", CAFile: ca.writeFile(t)},
		hooks{
			resolver: fakeResolver{ips: map[string][]netip.Addr{
				"example.com": {netip.MustParseAddr("93.184.216.34")},
			}},
			dial: func(ctx context.Context, _ string, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", addr)
			},
		},
	)
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	resp, err := client.Get("https://example.com/hello")
	if err == nil {
		resp.Body.Close()
		t.Fatal("direct route must not trust the proxy CA")
	}
	if !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("expected certificate verification failure, got %v", err)
	}
}

func TestProxyRouteTrustsExtraCA(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	proxy := newFakeProxy(t, ca.leaf(t, "waffle.local.snowglobe.at"), func(*http.Request) proxyResponse {
		return proxyResponse{status: http.StatusOK, body: "ok"}
	})

	client, err := newClient(
		Options{ProxyURL: proxy.URL(), CAFile: ca.writeFile(t)},
		hooks{dial: (&dialRecorder{err: errors.New("no direct dial")}).record},
	)
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	// A client without the extra CA must fail on the very same proxy route.
	untrusting, err := newClient(Options{ProxyURL: proxy.URL(), CAFile: newTestCA(t).writeFile(t)}, hooks{})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}
	resp, err := untrusting.Get("https://waffle.local.snowglobe.at/hello")
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected certificate failure without the proxy CA")
	}

	resp, err = client.Get("https://waffle.local.snowglobe.at/hello")
	if err != nil {
		t.Fatalf("proxied request should trust the configured CA: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

// TestProxyRouteTrustsCAPEM covers the path a mobile dev-network hook uses: the
// CA arrives as bytes (a build asset, not a file the app can read).
func TestProxyRouteTrustsCAPEM(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	proxy := newFakeProxy(t, ca.leaf(t, "waffle.local.snowglobe.at"), func(*http.Request) proxyResponse {
		return proxyResponse{status: http.StatusOK, body: "ok"}
	})

	client, err := newClient(
		Options{ProxyURL: proxy.URL(), CAPEM: ca.pem},
		hooks{dial: (&dialRecorder{err: errors.New("no direct dial")}).record},
	)
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	untrusting, err := newClient(Options{ProxyURL: proxy.URL(), CAPEM: newTestCA(t).pem}, hooks{})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}
	resp, err := untrusting.Get("https://waffle.local.snowglobe.at/hello")
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected certificate failure without the proxy CA")
	}

	resp, err = client.Get("https://waffle.local.snowglobe.at/hello")
	if err != nil {
		t.Fatalf("proxied request should trust the configured CA PEM: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestNoRedirectsFollowed(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	proxy := newFakeProxy(t, ca.leaf(t, "waffle.local.snowglobe.at", "pds-a.waffle.local.snowglobe.at"), func(r *http.Request) proxyResponse {
		if r.URL.Path == "/redirect" {
			return proxyResponse{
				status:   http.StatusFound,
				location: "https://pds-a.waffle.local.snowglobe.at/final",
			}
		}
		return proxyResponse{status: http.StatusOK, body: "final"}
	})

	client, err := newClient(Options{ProxyURL: proxy.URL(), CAFile: ca.writeFile(t)}, hooks{})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	resp, err := client.Get("https://waffle.local.snowglobe.at/redirect")
	if err != nil {
		t.Fatalf("redirect response should be returned, not chased: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 to be returned to the caller, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "https://pds-a.waffle.local.snowglobe.at/final" {
		t.Fatalf("unexpected location %q", got)
	}
	if seen := proxy.seenHosts(); len(seen) != 1 {
		t.Fatalf("redirect must not be followed, proxy saw %v", seen)
	}
}

func TestAmbientProxyEnvIgnored(t *testing.T) {

	var accepted atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			conn.Close()
		}
	}()

	t.Setenv("HTTP_PROXY", "http://"+ln.Addr().String())
	t.Setenv("HTTPS_PROXY", "http://"+ln.Addr().String())
	t.Setenv("NO_PROXY", "")

	sentinel := errors.New("direct dial reached")
	client, err := newClient(Options{}, hooks{
		resolver: fakeResolver{ips: map[string][]netip.Addr{
			"example.com": {netip.MustParseAddr("93.184.216.34")},
		}},
		dial: (&dialRecorder{err: sentinel}).record,
	})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	if tr, ok := client.Transport.(*http.Transport); ok && tr.Proxy != nil {
		t.Fatal("direct transport must not consult proxy settings")
	}

	resp, err := client.Get("https://example.com/")
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected dial failure")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected direct dial error, got %v", err)
	}

	time.Sleep(100 * time.Millisecond)
	if n := accepted.Load(); n != 0 {
		t.Fatalf("ambient proxy env must be ignored, but %d connection(s) reached it", n)
	}
}

// --- SSRF guard -------------------------------------------------------------

func TestForbiddenResolvedAddressesNeverDialed(t *testing.T) {
	t.Parallel()

	forbidden := []string{
		"127.0.0.1",
		"127.1.2.3",
		"::1",
		"10.0.0.5",
		"172.16.4.4",
		"192.168.1.1",
		"fd00::1",
		"169.254.169.254",
		"fe80::1",
		"0.0.0.0",
		"100.64.0.1",
		"::ffff:127.0.0.1",
		"::ffff:10.1.2.3",
		"224.0.0.1",
		"255.255.255.255",
	}

	for _, raw := range forbidden {
		t.Run(raw, func(t *testing.T) {
			dialer := &dialRecorder{err: errors.New("should not dial")}
			client, err := newClient(Options{}, hooks{
				resolver: fakeResolver{ips: map[string][]netip.Addr{
					"internal.example": {netip.MustParseAddr(raw)},
				}},
				dial: dialer.record,
			})
			if err != nil {
				t.Fatalf("newClient: %v", err)
			}

			resp, err := client.Get("https://internal.example/")
			if err == nil {
				resp.Body.Close()
				t.Fatalf("%s must be rejected", raw)
			}
			if !errors.Is(err, ErrForbiddenAddress) {
				t.Fatalf("%s: expected ErrForbiddenAddress, got %v", raw, err)
			}
			if calls := dialer.calls(); len(calls) != 0 {
				t.Fatalf("%s must never be dialed, dialed %v", raw, calls)
			}
		})
	}
}

func TestMixedResolutionRejectsWholeHost(t *testing.T) {
	t.Parallel()

	dialer := &dialRecorder{err: errors.New("should not dial")}
	client, err := newClient(Options{}, hooks{
		resolver: fakeResolver{ips: map[string][]netip.Addr{
			"rebind.example": {
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("10.0.0.7"),
			},
		}},
		dial: dialer.record,
	})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	resp, err := client.Get("https://rebind.example/")
	if err == nil {
		resp.Body.Close()
		t.Fatal("host with any private address must be rejected")
	}
	if !errors.Is(err, ErrForbiddenAddress) {
		t.Fatalf("expected ErrForbiddenAddress, got %v", err)
	}
	if calls := dialer.calls(); len(calls) != 0 {
		t.Fatalf("no address should be dialed, dialed %v", calls)
	}
}

func TestAllowedPublicAddressDialedByCheckedIP(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("dial reached")
	dialer := &dialRecorder{err: sentinel}
	client, err := newClient(Options{}, hooks{
		resolver: fakeResolver{ips: map[string][]netip.Addr{
			"pds.example": {netip.MustParseAddr("93.184.216.34")},
		}},
		dial: dialer.record,
	})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	resp, err := client.Get("https://pds.example:8443/hello")
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected dial failure")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected dial sentinel, got %v", err)
	}

	calls := dialer.calls()
	if len(calls) != 1 {
		t.Fatalf("expected exactly one dial, got %v", calls)
	}
	if calls[0] != "93.184.216.34:8443" {
		t.Fatalf("expected dial to the checked IP, got %q", calls[0])
	}
}

func TestLiteralForbiddenIPRejected(t *testing.T) {
	t.Parallel()

	dialer := &dialRecorder{err: errors.New("should not dial")}
	client, err := newClient(Options{}, hooks{dial: dialer.record})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	resp, err := client.Get("https://127.0.0.1/")
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected literal loopback IP to be rejected")
	}
	if !errors.Is(err, ErrForbiddenAddress) {
		t.Fatalf("expected ErrForbiddenAddress, got %v", err)
	}
	if calls := dialer.calls(); len(calls) != 0 {
		t.Fatalf("literal loopback must not be dialed, dialed %v", calls)
	}
}

func TestResolverFailureIsReported(t *testing.T) {
	t.Parallel()

	client, err := newClient(Options{}, hooks{
		resolver: fakeResolver{err: errors.New("dns down")},
		dial:     (&dialRecorder{}).record,
	})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	resp, err := client.Get("https://example.com/")
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected resolution failure")
	}
	if !strings.Contains(err.Error(), "dns down") {
		t.Fatalf("expected resolver error to surface, got %v", err)
	}
}

func TestDirectTransportHasNoCustomRoots(t *testing.T) {
	t.Parallel()

	ca := newTestCA(t)
	client, err := newClient(Options{ProxyURL: "http://127.0.0.1:9000", CAFile: ca.writeFile(t)}, hooks{})
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}

	router, ok := client.Transport.(*routingTransport)
	if !ok {
		t.Fatalf("expected routing transport, got %T", client.Transport)
	}
	direct, ok := router.direct.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport for direct route, got %T", router.direct)
	}
	if direct.TLSClientConfig != nil && direct.TLSClientConfig.RootCAs != nil {
		t.Fatal("direct route must use system roots only")
	}
	proxyTransport, ok := router.proxy.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport for proxy route, got %T", router.proxy)
	}
	if proxyTransport.TLSClientConfig == nil || proxyTransport.TLSClientConfig.RootCAs == nil {
		t.Fatal("proxy route must trust the configured CA")
	}
	if direct.TLSHandshakeTimeout == 0 || proxyTransport.TLSHandshakeTimeout == 0 {
		t.Fatal("expected finite TLS handshake timeouts")
	}
	if direct.ResponseHeaderTimeout == 0 || proxyTransport.ResponseHeaderTimeout == 0 {
		t.Fatal("expected finite response header timeouts")
	}
}
