// Package identity resolves AT Protocol DIDs (did:plc and did:web) to the
// HTTPS origin of their personal data server (PDS).
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// cacheTTL is how long a successful resolution is reused.
	cacheTTL = 10 * time.Minute
	// maxDocumentBytes bounds how much of a DID document we will read.
	maxDocumentBytes = 1 << 20
	// serviceType is the DID document service type for an AT Protocol PDS.
	serviceType = "AtprotoPersonalDataServer"
	// serviceID is the fragment identifying the PDS service entry.
	serviceID = "#atproto_pds"
)

type cacheEntry struct {
	endpoint string
	expires  time.Time
}

// Resolver resolves DIDs to PDS origins, caching successful lookups.
type Resolver struct {
	http *http.Client
	plc  string
	ttl  time.Duration
	now  func() time.Time

	mu    sync.RWMutex
	cache map[string]cacheEntry
}

// NewResolver builds a resolver that uses httpClient for requests and plcURL
// (an https origin) as the PLC directory.
func NewResolver(httpClient *http.Client, plcURL string) (*Resolver, error) {
	if httpClient == nil {
		return nil, errors.New("identity: http client is required")
	}
	plc, err := httpsOrigin(plcURL, "PLC directory URL")
	if err != nil {
		return nil, err
	}
	return &Resolver{
		http:  httpClient,
		plc:   plc,
		ttl:   cacheTTL,
		now:   time.Now,
		cache: make(map[string]cacheEntry),
	}, nil
}

// PDSEndpoint returns the HTTPS origin of the PDS hosting did.
func (r *Resolver) PDSEndpoint(ctx context.Context, did string) (string, error) {
	if did == "" {
		return "", errors.New("identity: DID is required")
	}
	if endpoint, ok := r.cached(did); ok {
		return endpoint, nil
	}
	endpoint, err := r.resolve(ctx, did)
	if err != nil {
		return "", err
	}
	const maxCacheEntries = 1024
	now := r.now()
	r.mu.Lock()
	if len(r.cache) >= maxCacheEntries {
		for k, v := range r.cache {
			if !now.Before(v.expires) {
				delete(r.cache, k)
			}
		}
		if len(r.cache) >= maxCacheEntries {
			var oldestKey string
			var oldestExp time.Time
			for k, v := range r.cache {
				if oldestKey == "" || v.expires.Before(oldestExp) {
					oldestKey, oldestExp = k, v.expires
				}
			}
			if oldestKey != "" {
				delete(r.cache, oldestKey)
			}
		}
	}
	r.cache[did] = cacheEntry{endpoint: endpoint, expires: now.Add(r.ttl)}
	r.mu.Unlock()
	return endpoint, nil
}

func (r *Resolver) cached(did string) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.cache[did]
	if !ok || !r.now().Before(entry.expires) {
		return "", false
	}
	return entry.endpoint, true
}

func (r *Resolver) resolve(ctx context.Context, did string) (string, error) {
	if strings.ContainsAny(did, "#?") {
		return "", fmt.Errorf("identity: malformed DID %q", did)
	}
	switch {
	case strings.HasPrefix(did, "did:plc:"):
		return r.resolvePLC(ctx, did)
	case strings.HasPrefix(did, "did:web:"):
		return r.resolveWeb(ctx, did)
	default:
		return "", fmt.Errorf("identity: unsupported DID method in %q", did)
	}
}

func (r *Resolver) resolvePLC(ctx context.Context, did string) (string, error) {
	id := strings.TrimPrefix(did, "did:plc:")
	if !validPLCID(id) {
		return "", fmt.Errorf("identity: malformed did:plc DID %q", did)
	}
	return r.fetchEndpoint(ctx, r.plc+"/"+url.PathEscape(did), did)
}

func (r *Resolver) resolveWeb(ctx context.Context, did string) (string, error) {
	target, err := webDIDURL(did)
	if err != nil {
		return "", err
	}
	return r.fetchEndpoint(ctx, target, did)
}

func (r *Resolver) fetchEndpoint(ctx context.Context, target, did string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", fmt.Errorf("identity: build DID document request: %w", err)
	}
	req.Header.Set("Accept", "application/did+ld+json, application/json")
	resp, err := r.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("identity: fetch DID document for %q: %w", did, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("identity: DID document for %q: unexpected status %d", did, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDocumentBytes+1))
	if err != nil {
		return "", fmt.Errorf("identity: read DID document for %q: %w", did, err)
	}
	if len(body) > maxDocumentBytes {
		return "", fmt.Errorf("identity: DID document for %q exceeds %d bytes", did, maxDocumentBytes)
	}
	return pdsEndpoint(body, did)
}

type didDocument struct {
	ID      string          `json:"id"`
	Service []didDocService `json:"service"`
}

type didDocService struct {
	ID              string `json:"id"`
	Type            string `json:"type"`
	ServiceEndpoint string `json:"serviceEndpoint"`
}

func pdsEndpoint(body []byte, did string) (string, error) {
	var doc didDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("identity: decode DID document for %q: %w", did, err)
	}
	if doc.ID != did {
		return "", fmt.Errorf("identity: DID document ID %q does not match %q", doc.ID, did)
	}
	var endpoints []string
	for _, svc := range doc.Service {
		if svc.Type != serviceType {
			continue
		}
		if svc.ID != serviceID && svc.ID != did+serviceID {
			continue
		}
		endpoints = append(endpoints, svc.ServiceEndpoint)
	}
	switch len(endpoints) {
	case 0:
		return "", fmt.Errorf("identity: DID %q has no %s service", did, serviceID)
	case 1:
		return httpsOrigin(endpoints[0], "PDS service endpoint")
	default:
		return "", fmt.Errorf("identity: DID %q has %d ambiguous %s services", did, len(endpoints), serviceID)
	}
}

// httpsOrigin validates raw as a bare https origin (no userinfo, path, query
// or fragment) and returns it without a trailing slash.
func httpsOrigin(raw, label string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("identity: %s is required", label)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("identity: parse %s: %w", label, err)
	}
	switch {
	case u.Scheme != "https":
		return "", fmt.Errorf("identity: %s must use https", label)
	case u.Host == "":
		return "", fmt.Errorf("identity: %s must include a host", label)
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return "", fmt.Errorf("identity: %s must be a bare origin", label)
	case u.Path != "" && u.Path != "/":
		return "", fmt.Errorf("identity: %s must not include a path", label)
	}
	return "https://" + u.Host, nil
}

func validPLCID(id string) bool {
	if id == "" {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// webDIDURL turns a did:web DID into the URL of its DID document.
func webDIDURL(did string) (string, error) {
	rest := strings.TrimPrefix(did, "did:web:")
	if rest == "" {
		return "", fmt.Errorf("identity: malformed did:web DID %q", did)
	}
	parts := strings.Split(rest, ":")
	host, err := decodeSegment(parts[0])
	if err != nil {
		return "", fmt.Errorf("identity: malformed did:web host in %q: %w", did, err)
	}
	if !validDIDWebHost(host) {
		return "", fmt.Errorf("identity: malformed did:web host in %q", did)
	}
	if len(parts) == 1 {
		return "https://" + host + "/.well-known/did.json", nil
	}
	segments := make([]string, 0, len(parts)-1)
	for _, part := range parts[1:] {
		segment, err := decodeSegment(part)
		if err != nil {
			return "", fmt.Errorf("identity: malformed did:web path in %q: %w", did, err)
		}
		if !validDIDWebSegment(segment) {
			return "", fmt.Errorf("identity: malformed did:web path segment %q in %q", segment, did)
		}
		segments = append(segments, segment)
	}
	return "https://" + host + "/" + strings.Join(segments, "/") + "/did.json", nil
}

func decodeSegment(raw string) (string, error) {
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return "", err
	}
	if decoded == "" {
		return "", errors.New("empty segment")
	}
	for _, r := range decoded {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("control character in segment")
		}
	}
	return decoded, nil
}

func validDIDWebHost(host string) bool {
	if host == "" {
		return false
	}
	return !strings.ContainsAny(host, "/\\?#@ \t")
}

func validDIDWebSegment(segment string) bool {
	switch segment {
	case ".", "..":
		return false
	}
	return !strings.ContainsAny(segment, "/\\?#")
}
