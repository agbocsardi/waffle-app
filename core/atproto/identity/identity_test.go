package identity

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // test servers use self-signed certs
		},
	}
}

type testService struct {
	ID       string
	Type     string
	Endpoint string
}

func didDocJSON(id string, services ...testService) string {
	type serviceJSON struct {
		ID              string `json:"id"`
		Type            string `json:"type"`
		ServiceEndpoint string `json:"serviceEndpoint,omitempty"`
	}
	doc := struct {
		ID      string        `json:"id"`
		Service []serviceJSON `json:"service"`
	}{ID: id}
	for _, svc := range services {
		doc.Service = append(doc.Service, serviceJSON{
			ID:              svc.ID,
			Type:            svc.Type,
			ServiceEndpoint: svc.Endpoint,
		})
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func pdsService(id, endpoint string) testService {
	return testService{ID: id, Type: serviceType, Endpoint: endpoint}
}

func newTestResolver(t *testing.T, plcURL string) *Resolver {
	t.Helper()
	resolver, err := NewResolver(testHTTPClient(), plcURL)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	return resolver
}

func TestNewResolverValidation(t *testing.T) {
	tests := []struct {
		name   string
		client *http.Client
		plcURL string
		ok     bool
	}{
		{name: "nil client", client: nil, plcURL: "https://plc.example.com", ok: false},
		{name: "empty plc url", client: testHTTPClient(), plcURL: "", ok: false},
		{name: "http plc url", client: testHTTPClient(), plcURL: "http://plc.example.com", ok: false},
		{name: "relative plc url", client: testHTTPClient(), plcURL: "plc.example.com", ok: false},
		{name: "plc url with query", client: testHTTPClient(), plcURL: "https://plc.example.com?x=1", ok: false},
		{name: "valid plc url", client: testHTTPClient(), plcURL: "https://plc.example.com/", ok: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resolver, err := NewResolver(test.client, test.plcURL)
			if test.ok {
				if err != nil {
					t.Fatalf("NewResolver: %v", err)
				}
				if strings.HasSuffix(resolver.plc, "/") {
					t.Fatalf("plc URL not trimmed: %q", resolver.plc)
				}
				return
			}
			if err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestPDSEndpointPLC(t *testing.T) {
	const did = "did:plc:abc123"
	var requests int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if got, want := r.URL.EscapedPath(), "/"+url.PathEscape(did); got != want {
			t.Errorf("path = %q, want %q", got, want)
		}
		fmt.Fprint(w, didDocJSON(did, pdsService("#atproto_pds", "https://pds.example.com/")))
	}))
	defer server.Close()

	resolver := newTestResolver(t, server.URL)
	endpoint, err := resolver.PDSEndpoint(context.Background(), did)
	if err != nil {
		t.Fatalf("PDSEndpoint: %v", err)
	}
	if endpoint != "https://pds.example.com" {
		t.Fatalf("endpoint = %q, want https://pds.example.com", endpoint)
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestPDSEndpointServiceIDForms(t *testing.T) {
	const did = "did:plc:abc123"
	forms := map[string]func(string) string{
		"relative fragment": func(string) string { return "#atproto_pds" },
		"did qualified":     func(did string) string { return did + "#atproto_pds" },
	}
	for name, idFor := range forms {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, didDocJSON(did, pdsService(idFor(did), "https://pds.example.com")))
			}))
			defer server.Close()

			resolver := newTestResolver(t, server.URL)
			endpoint, err := resolver.PDSEndpoint(context.Background(), did)
			if err != nil {
				t.Fatalf("PDSEndpoint: %v", err)
			}
			if endpoint != "https://pds.example.com" {
				t.Fatalf("endpoint = %q", endpoint)
			}
		})
	}
}

func TestPDSEndpointWebRoot(t *testing.T) {
	var did string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/did.json" {
			t.Errorf("path = %q, want /.well-known/did.json", r.URL.Path)
		}
		fmt.Fprint(w, didDocJSON(did, pdsService("#atproto_pds", "https://pds.example.com")))
	}))
	defer server.Close()

	did = "did:web:" + strings.Replace(strings.TrimPrefix(server.URL, "https://"), ":", "%3A", 1)
	resolver := newTestResolver(t, "https://plc.example.com")
	endpoint, err := resolver.PDSEndpoint(context.Background(), did)
	if err != nil {
		t.Fatalf("PDSEndpoint: %v", err)
	}
	if endpoint != "https://pds.example.com" {
		t.Fatalf("endpoint = %q", endpoint)
	}
}

func TestPDSEndpointWebPath(t *testing.T) {
	var did string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.Path, "/user/alice/did.json"; got != want {
			t.Errorf("path = %q, want %q", got, want)
		}
		fmt.Fprint(w, didDocJSON(did, pdsService("#atproto_pds", "https://pds.example.com")))
	}))
	defer server.Close()

	did = "did:web:" + strings.Replace(strings.TrimPrefix(server.URL, "https://"), ":", "%3A", 1) + ":user:alice"
	resolver := newTestResolver(t, "https://plc.example.com")
	endpoint, err := resolver.PDSEndpoint(context.Background(), did)
	if err != nil {
		t.Fatalf("PDSEndpoint: %v", err)
	}
	if endpoint != "https://pds.example.com" {
		t.Fatalf("endpoint = %q", endpoint)
	}
}

func TestPDSEndpointRejectsBadDIDs(t *testing.T) {
	resolver := newTestResolver(t, "https://plc.example.com")
	dids := []string{
		"",
		"not-a-did",
		"did:key:z6Mk",
		"did:plc:",
		"did:plc:ab/cd",
		"did:plc:abc#frag",
		"did:plc:abc?x=1",
		"did:web:",
		"did:web:example.com:",
		"did:web:example.com:..:alice",
		"did:web:example.com:user..",
		"did:web:example.com:a%2Fb",
		"did:web:example.com::alice",
	}
	for _, did := range dids {
		t.Run(did, func(t *testing.T) {
			if _, err := resolver.PDSEndpoint(context.Background(), did); err == nil {
				t.Fatalf("expected an error for %q", did)
			}
		})
	}
}

func TestPDSEndpointRejectsBadDocuments(t *testing.T) {
	const did = "did:plc:abc123"
	tests := []struct {
		name string
		body string
	}{
		{name: "invalid json", body: "{"},
		{name: "id mismatch", body: didDocJSON("did:plc:other", pdsService("#atproto_pds", "https://pds.example.com"))},
		{name: "missing service", body: didDocJSON(did)},
		{name: "wrong type", body: didDocJSON(did, testService{ID: "#atproto_pds", Type: "OtherService", Endpoint: "https://pds.example.com"})},
		{name: "wrong fragment", body: didDocJSON(did, pdsService("#other", "https://pds.example.com"))},
		{
			name: "duplicate services",
			body: didDocJSON(did,
				pdsService("#atproto_pds", "https://pds.example.com"),
				pdsService(did+"#atproto_pds", "https://other.example.com"),
			),
		},
		{name: "http endpoint", body: didDocJSON(did, pdsService("#atproto_pds", "http://pds.example.com"))},
		{name: "empty endpoint", body: didDocJSON(did, pdsService("#atproto_pds", ""))},
		{name: "endpoint with query", body: didDocJSON(did, pdsService("#atproto_pds", "https://pds.example.com?x=1"))},
		{name: "endpoint with path", body: didDocJSON(did, pdsService("#atproto_pds", "https://pds.example.com/xrpc"))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, test.body)
			}))
			defer server.Close()

			resolver := newTestResolver(t, server.URL)
			if _, err := resolver.PDSEndpoint(context.Background(), did); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestPDSEndpointRejectsOversizedDocument(t *testing.T) {
	const did = "did:plc:abc123"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"` + did + `","padding":"`))
		_, _ = w.Write([]byte(strings.Repeat("a", maxDocumentBytes)))
		_, _ = w.Write([]byte(`"}`))
	}))
	defer server.Close()

	resolver := newTestResolver(t, server.URL)
	if _, err := resolver.PDSEndpoint(context.Background(), did); err == nil {
		t.Fatal("expected an error for an oversized document")
	}
}

func TestPDSEndpointCache(t *testing.T) {
	const did = "did:plc:abc123"
	var requests int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		fmt.Fprint(w, didDocJSON(did, pdsService("#atproto_pds", "https://pds.example.com")))
	}))
	defer server.Close()

	resolver := newTestResolver(t, server.URL)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	resolver.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if _, err := resolver.PDSEndpoint(context.Background(), did); err != nil {
			t.Fatalf("PDSEndpoint: %v", err)
		}
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("requests = %d after cached lookups, want 1", got)
	}

	now = now.Add(9 * time.Minute)
	if _, err := resolver.PDSEndpoint(context.Background(), did); err != nil {
		t.Fatalf("PDSEndpoint: %v", err)
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("requests = %d before TTL expiry, want 1", got)
	}

	now = now.Add(11 * time.Minute)
	if _, err := resolver.PDSEndpoint(context.Background(), did); err != nil {
		t.Fatalf("PDSEndpoint: %v", err)
	}
	if got := atomic.LoadInt32(&requests); got != 2 {
		t.Fatalf("requests = %d after TTL expiry, want 2", got)
	}
}

func TestPDSEndpointDoesNotCacheErrors(t *testing.T) {
	const did = "did:plc:abc123"
	var requests int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&requests, 1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, didDocJSON(did, pdsService("#atproto_pds", "https://pds.example.com")))
	}))
	defer server.Close()

	resolver := newTestResolver(t, server.URL)
	if _, err := resolver.PDSEndpoint(context.Background(), did); err == nil {
		t.Fatal("expected an error for status 500")
	}
	endpoint, err := resolver.PDSEndpoint(context.Background(), did)
	if err != nil {
		t.Fatalf("PDSEndpoint retry: %v", err)
	}
	if endpoint != "https://pds.example.com" {
		t.Fatalf("endpoint = %q", endpoint)
	}
	if got := atomic.LoadInt32(&requests); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
}

func TestPDSEndpointConcurrent(t *testing.T) {
	const did = "did:plc:abc123"
	var requests int32
	var waiters int32
	ready := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if atomic.AddInt32(&waiters, 1) == 2 {
			close(ready)
		}
		<-release
		fmt.Fprint(w, didDocJSON(did, pdsService("#atproto_pds", "https://pds.example.com")))
	}))
	defer server.Close()

	resolver := newTestResolver(t, server.URL)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			endpoint, err := resolver.PDSEndpoint(context.Background(), did)
			if err != nil {
				t.Errorf("PDSEndpoint: %v", err)
				return
			}
			if endpoint != "https://pds.example.com" {
				t.Errorf("endpoint = %q", endpoint)
			}
		}()
	}
	<-ready
	close(release)
	wg.Wait()
	if got := atomic.LoadInt32(&requests); got < 2 {
		t.Fatalf("requests = %d, want at least 2 concurrent fetches", got)
	}
}
