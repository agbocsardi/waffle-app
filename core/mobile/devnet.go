package mobile

import (
	"bytes"
	"fmt"
	"strings"
	"sync"

	"github.com/agbocsardi/waffle-app/core/atproto/identity"
	"github.com/agbocsardi/waffle-app/core/atproto/transport"
)

// devNetwork is a development-only network override: a local AT Protocol test
// network ("Snowglobe") whose hosts only answer through an HTTP proxy and whose
// TLS chains to a private CA.
type devNetwork struct {
	proxyURL string
	caPEM    []byte
	// plcURL overrides the PLC directory. An empty value keeps the production
	// directory, which is still reachable through the proxy.
	plcURL string
}

// devNetState is the process-wide override SetDevNetwork installs. It is
// process-wide because the apps have no constructor to hand a transport to:
// they call NewOAuthClient, which reads this instead.
var devNetState struct {
	mu  sync.RWMutex
	cfg devNetwork
}

// SetDevNetwork points OAuth clients created from now on at a development AT
// Protocol network. proxyURL is the HTTP(S) proxy that alone can reach the
// network's hosts, caPEM is the PEM bundle their TLS chains to, and plcURL
// replaces the PLC directory (empty keeps https://plc.directory, which the
// proxy still serves).
//
// Passing three empty values restores production behaviour. Tuning is all or
// nothing: a proxy needs its CA, and every value is validated here so a bad
// hook fails at the call rather than inside a sign-in.
//
// transport.NewClient sends only *.waffle.local.snowglobe.at and plc.directory
// through a proxy and trusts the extra CA only on that route, so TLS to a real
// PDS or relay is always checked against the system roots. But with a proxy
// installed, the proxy and its CA become a trust root for DID resolution: it
// answers plc.directory, so it could point a production DID at another PDS.
// That is why only development builds may call this. Clients that already
// exist keep the transport they were built with.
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
	if cfg.plcURL != "" {
		if _, err := identity.NewResolver(httpClient, cfg.plcURL); err != nil {
			return fmt.Errorf("mobile: dev network PLC directory: %w", err)
		}
	}

	devNetState.mu.Lock()
	devNetState.cfg = cfg
	devNetState.mu.Unlock()
	return nil
}

// devNetworkConfig returns the transport options and PLC directory a new OAuth
// client should use: production defaults unless SetDevNetwork set something
// else. The PEM is copied so a client cannot be affected by a later call.
func devNetworkConfig() (transport.Options, string) {
	devNetState.mu.RLock()
	defer devNetState.mu.RUnlock()

	cfg := devNetState.cfg
	plc := cfg.plcURL
	if plc == "" {
		plc = plcDirectory
	}
	opts := transport.Options{ProxyURL: cfg.proxyURL}
	if len(cfg.caPEM) > 0 {
		opts.CAPEM = append([]byte(nil), cfg.caPEM...)
	}
	return opts, plc
}
