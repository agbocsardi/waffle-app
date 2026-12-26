package netcfg_test

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	. "tangled.org/agbocsardi.com/sippy/core/mobile"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/netcfg"
	"testing"
	"time"
)

const (
	devPLCURL   = "https://plc.waffle.local.snowglobe.at"
	devPDSURL   = "https://pds-a.waffle.local.snowglobe.at"
	devAliceDID = "did:plc:alice123devnet"
	devClientID = "https://agbocsardi.github.io/waffle/oauth/android/client-metadata.json"
	devRedirect = "https://agbocsardi.github.io/waffle/oauth/android/callback"
)

// clearDevNetwork restores production networking when a test ends, so the
// process-wide hook cannot leak into another test.
func clearDevNetwork(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if err := SetDevNetwork("", nil, ""); err != nil {
			t.Fatalf("reset dev network: %v", err)
		}
	})
}

func TestSetDevNetworkValidation(t *testing.T) {
	clearDevNetwork(t)

	ca := newDevCA(t)
	if err := SetDevNetwork("http://127.0.0.1:9000", ca.pem, devPLCURL); err != nil {
		t.Fatalf("set a valid dev network: %v", err)
	}
	baseline, baselinePLC := netcfg.Config()

	cases := []struct {
		name    string
		proxy   string
		caPEM   []byte
		plc     string
		wantErr bool
	}{
		{name: "empty clears", proxy: "", plc: ""},
		{name: "whitespace clears", proxy: "  ", caPEM: []byte(" \n"), plc: "\t"},
		{name: "proxy without CA", proxy: "http://127.0.0.1:9000", wantErr: true},
		{name: "CA without proxy", caPEM: ca.pem, wantErr: true},
		{name: "unsupported proxy scheme", proxy: "socks5://127.0.0.1:9000", caPEM: ca.pem, wantErr: true},
		{name: "proxy without host", proxy: "http://", caPEM: ca.pem, wantErr: true},
		{name: "proxy with credentials", proxy: "http://user:pw@127.0.0.1:9000", caPEM: ca.pem, wantErr: true},
		{name: "garbage CA PEM", proxy: "http://127.0.0.1:9000", caPEM: []byte("not a certificate"), wantErr: true},
		{name: "http PLC", proxy: "http://127.0.0.1:9000", caPEM: ca.pem, plc: "http://plc.waffle.local.snowglobe.at", wantErr: true},
		{name: "PLC with path", proxy: "http://127.0.0.1:9000", caPEM: ca.pem, plc: devPLCURL + "/api", wantErr: true},
		{name: "PLC with query", proxy: "http://127.0.0.1:9000", caPEM: ca.pem, plc: devPLCURL + "?a=1", wantErr: true},
		{name: "PLC without host", proxy: "http://127.0.0.1:9000", caPEM: ca.pem, plc: "https://", wantErr: true},
		{name: "PLC only", plc: devPLCURL},
		{name: "valid triple", proxy: "http://127.0.0.1:9000", caPEM: ca.pem, plc: devPLCURL},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := SetDevNetwork("http://127.0.0.1:9000", ca.pem, devPLCURL); err != nil {
				t.Fatalf("reset to the baseline: %v", err)
			}

			err := SetDevNetwork(tc.proxy, tc.caPEM, tc.plc)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				// A rejected call must leave the previous configuration alone.
				opts, plc := netcfg.Config()
				if opts.ProxyURL != baseline.ProxyURL || string(opts.CAPEM) != string(baseline.CAPEM) || plc != baselinePLC {
					t.Fatalf("a rejected call changed the dev network: %+v %q", opts, plc)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestDevNetworkConfig(t *testing.T) {
	clearDevNetwork(t)

	opts, plc := netcfg.Config()
	if opts.ProxyURL != "" || len(opts.CAPEM) != 0 || opts.CAFile != "" {
		t.Fatalf("unset dev network must leave transport at its defaults, got %+v", opts)
	}
	if plc != netcfg.PLCDirectory {
		t.Fatalf("unset dev network must keep the production PLC directory, got %q", plc)
	}

	ca := newDevCA(t)
	if err := SetDevNetwork("http://127.0.0.1:9000", ca.pem, devPLCURL); err != nil {
		t.Fatalf("SetDevNetwork: %v", err)
	}
	opts, plc = netcfg.Config()
	if opts.ProxyURL != "http://127.0.0.1:9000" {
		t.Fatalf("proxy = %q", opts.ProxyURL)
	}
	if string(opts.CAPEM) != string(ca.pem) {
		t.Fatal("CA PEM was not carried through")
	}
	if opts.CAFile != "" {
		t.Fatalf("dev network must not name a CA file, got %q", opts.CAFile)
	}
	if plc != devPLCURL {
		t.Fatalf("PLC directory = %q, want %q", plc, devPLCURL)
	}

	// The stored PEM is a copy: mutating the caller's slice must not change it.
	ca.pem[0] ^= 0xff
	if after, _ := netcfg.Config(); string(after.CAPEM) == string(ca.pem) {
		t.Fatal("dev network aliases the caller's CA slice")
	}

	if err := SetDevNetwork("", nil, ""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	opts, plc = netcfg.Config()
	if opts.ProxyURL != "" || len(opts.CAPEM) != 0 || plc != netcfg.PLCDirectory {
		t.Fatalf("clearing did not restore production defaults: %+v %q", opts, plc)
	}
}

// TestDevNetworkDrivesLoginThroughProxy proves the hook is wired into
// NewOAuthClient end to end: a login reaches the dev PLC directory, the dev PDS
// and its authorization server only through the proxy, over TLS signed by the
// CA the hook installed.
func TestDevNetworkDrivesLoginThroughProxy(t *testing.T) {
	clearDevNetwork(t)

	ca := newDevCA(t)
	leaf := ca.leaf(t, "plc.waffle.local.snowglobe.at", "pds-a.waffle.local.snowglobe.at")
	proxy := newDevProxy(t, leaf, http.HandlerFunc(devNetworkHandler))

	if err := SetDevNetwork(proxy.URL(), ca.pem, devPLCURL); err != nil {
		t.Fatalf("SetDevNetwork: %v", err)
	}

	client, err := NewOAuthClient(devClientID, devRedirect)
	if err != nil {
		t.Fatalf("NewOAuthClient: %v", err)
	}
	signer := newPlatformSigner(t)
	start, err := client.StartLogin(devAliceDID, signer)
	if err != nil {
		t.Fatalf("StartLogin through the dev network: %v", err)
	}
	if !strings.HasPrefix(start.AuthorizeURL, devPDSURL+"/oauth/authorize") {
		t.Fatalf("authorize URL = %q", start.AuthorizeURL)
	}

	callback := devRedirect + "?code=dev-code&state=" + url.QueryEscape(start.State) + "&iss=" + url.QueryEscape(devPDSURL)
	session, err := client.CompleteLogin(callback, start.StoredState, signer)
	if err != nil {
		t.Fatalf("CompleteLogin through the dev network: %v", err)
	}
	if session.DID != devAliceDID {
		t.Fatalf("session DID = %q, want %q", session.DID, devAliceDID)
	}
	if session.PDSURL != devPDSURL {
		t.Fatalf("session PDS = %q, want %q", session.PDSURL, devPDSURL)
	}
	if !strings.Contains(session.Scope, "atproto") {
		t.Fatalf("session scope = %q", session.Scope)
	}

	seen := proxy.seenHosts()
	for _, want := range []string{"plc.waffle.local.snowglobe.at:443", "pds-a.waffle.local.snowglobe.at:443"} {
		if !contains(seen, want) {
			t.Fatalf("proxy saw %v, want %q among them", seen, want)
		}
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// devNetworkHandler serves the three answers a login needs on the dev network:
// a DID document, the PDS's OAuth metadata, a pushed authorization request and
// the token exchange.
func devNetworkHandler(w http.ResponseWriter, r *http.Request) {
	writeDevJSON := func(status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}

	switch {
	case strings.HasPrefix(r.Host, "plc.") && r.URL.Path == "/"+devAliceDID:
		writeDevJSON(http.StatusOK, map[string]any{
			"id": devAliceDID,
			"service": []map[string]any{{
				"id":              "#atproto_pds",
				"type":            "AtprotoPersonalDataServer",
				"serviceEndpoint": devPDSURL,
			}},
		})
	case r.URL.Path == "/.well-known/oauth-protected-resource":
		writeDevJSON(http.StatusOK, map[string]any{
			"resource":              devPDSURL,
			"authorization_servers": []string{devPDSURL},
		})
	case r.URL.Path == "/.well-known/oauth-authorization-server":
		writeDevJSON(http.StatusOK, map[string]any{
			"issuer":                                devPDSURL,
			"authorization_endpoint":                devPDSURL + "/oauth/authorize",
			"token_endpoint":                        devPDSURL + "/oauth/token",
			"pushed_authorization_request_endpoint": devPDSURL + "/oauth/par",
			"scopes_supported":                      []string{"atproto", "transition:generic"},
			"dpop_signing_alg_values_supported":     []string{"ES256"},
			"code_challenge_methods_supported":      []string{"S256"},
			"require_pushed_authorization_requests": true,
		})
	case r.URL.Path == "/oauth/par":
		writeDevJSON(http.StatusCreated, map[string]any{
			"request_uri": "urn:ietf:params:oauth:request_uri:dev-1",
			"expires_in":  60,
		})
	case r.URL.Path == "/oauth/token":
		writeDevJSON(http.StatusOK, map[string]any{
			"access_token":  "dev-access",
			"token_type":    "DPoP",
			"expires_in":    3600,
			"refresh_token": "dev-refresh",
			"scope":         "atproto transition:generic",
			"sub":           devAliceDID,
		})
	default:
		http.NotFound(w, r)
	}
}

// --- test PKI and a loopback CONNECT proxy ----------------------------------

var (
	devCertNotBefore = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	devCertNotAfter  = time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC)
)

type devCA struct {
	pem  []byte
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newDevCA(t *testing.T) *devCA {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "waffle dev network CA"},
		NotBefore:             devCertNotBefore,
		NotAfter:              devCertNotAfter,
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
	return &devCA{pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), cert: cert, key: key}
}

func (ca *devCA) leaf(t *testing.T, hosts ...string) tls.Certificate {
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
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: hosts[0]},
		DNSNames:     hosts,
		NotBefore:    devCertNotBefore,
		NotAfter:     devCertNotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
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

// devProxy is a plain HTTP CONNECT proxy that terminates TLS itself, standing in
// for the Snowglobe proxy: the dev hosts are reachable only through it, and only
// a client trusting the test CA can complete the handshake.
type devProxy struct {
	t       *testing.T
	ln      net.Listener
	cert    tls.Certificate
	handler http.Handler

	mu   sync.Mutex
	seen []string
}

func newDevProxy(t *testing.T, cert tls.Certificate, handler http.Handler) *devProxy {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	p := &devProxy{t: t, ln: ln, cert: cert, handler: handler}
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return p
}

func (p *devProxy) URL() string { return "http://" + p.ln.Addr().String() }

func (p *devProxy) seenHosts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

func (p *devProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	rec := httptest.NewRecorder()
	p.handler.ServeHTTP(rec, req)
	result := rec.Result()
	body, _ := io.ReadAll(result.Body)

	var out bytes.Buffer
	fmt.Fprintf(&out, "HTTP/1.1 %d %s\r\n", result.StatusCode, http.StatusText(result.StatusCode))
	result.Header.Set("Content-Length", strconv.Itoa(len(body)))
	result.Header.Set("Connection", "close")
	_ = result.Header.Write(&out)
	out.WriteString("\r\n")
	out.Write(body)
	_, _ = tlsConn.Write(out.Bytes())
}
