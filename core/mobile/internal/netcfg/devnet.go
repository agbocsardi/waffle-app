// Package netcfg owns the process-wide network overrides the apps install
// before building core clients: the development Snowglobe network and the
// device's DNS nameservers for TXT handle resolution.
package netcfg

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"tangled.org/agbocsardi.com/sippy/core/atproto/identity"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
)

// PLCDirectory is the production DID directory the identity resolver reads.
const PLCDirectory = "https://plc.directory"

// devNetwork is a development-only network override: a local AT Protocol test
// network ("Snowglobe") whose hosts only answer through an HTTP proxy and whose
// TLS chains to a private CA.
type devNetwork struct {
	proxyURL string
	caPEM    []byte
	plcURL   string
}

var devNetState struct {
	mu  sync.RWMutex
	cfg devNetwork
}

// SetDevNetwork points OAuth clients created from now on at a development AT
// Protocol network.
func SetDevNetwork(proxyURL string, caPEM []byte, plcURL string) error {
	cfg := devNetwork{
		proxyURL: strings.TrimSpace(proxyURL),
		plcURL:   strings.TrimSpace(plcURL),
		caPEM:    append([]byte(nil), caPEM...),
	}
	if len(bytes.TrimSpace(cfg.caPEM)) == 0 {
		cfg.caPEM = nil
	}

	if cfg.proxyURL == "" && cfg.caPEM == nil && cfg.plcURL == "" {
		devNetState.mu.Lock()
		devNetState.cfg = devNetwork{}
		devNetState.mu.Unlock()
		return nil
	}

	// Validate by building the same pieces NewOAuthClient builds, so the rules
	// (proxy scheme and shape, CA pairing, PEM content, PLC origin) live in one
	// place and an accepted call cannot fail later.
	httpClient, err := transport.NewClient(transport.Options{ProxyURL: cfg.proxyURL, CAPEM: cfg.caPEM})
	if err != nil {
		return fmt.Errorf("mobile: dev network: %w", err)
	}
	if err := validatePLC(httpClient, cfg.plcURL); err != nil {
		return err
	}

	devNetState.mu.Lock()
	devNetState.cfg = cfg
	devNetState.mu.Unlock()
	return nil
}

func validatePLC(httpClient *http.Client, plcURL string) error {
	if plcURL == "" {
		return nil
	}
	if _, err := identity.NewResolver(httpClient, plcURL); err != nil {
		return fmt.Errorf("mobile: dev network PLC directory: %w", err)
	}
	return nil
}

// Config returns the transport options and PLC directory a new OAuth client
// should use: production defaults unless SetDevNetwork set something else. The
// PEM is copied so a client cannot be affected by a later call.
func Config() (transport.Options, string) {
	devNetState.mu.RLock()
	defer devNetState.mu.RUnlock()

	cfg := devNetState.cfg
	plc := cfg.plcURL
	if plc == "" {
		plc = PLCDirectory
	}
	opts := transport.Options{ProxyURL: cfg.proxyURL}
	if len(cfg.caPEM) > 0 {
		opts.CAPEM = append([]byte(nil), cfg.caPEM...)
	}
	return opts, plc
}
