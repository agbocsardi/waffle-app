package netcfg

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"

	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
)

// The device's nameservers, as the app last reported them. A nil resolver
// means the app never had any, so the core resolves TXT the way it always did.
var (
	dnsMu  sync.RWMutex
	dnsTXT func(context.Context, string) ([]string, error)
)

// SetDNSServers tells the core which DNS servers the device is using, for AT
// Protocol handle resolution. servers is a comma-separated list of IP
// addresses, as Android's ConnectivityManager reports them; ports and
// hostnames are rejected, and every query goes to port 53.
//
// Handle resolution needs it because Go resolves DNS TXT records through its
// pure Go client, which reads /etc/resolv.conf: a file Android apps do not
// have. Without the device's servers, a handle like "bsky.app" that publishes
// a _atproto TXT record fails with "connection refused" while DID sign-in keeps
// working.
//
// Call it before StartLogin, and again whenever the network changes (Android:
// on the default network's LinkProperties changing), because the servers
// belong to the network. An empty list clears the override and returns to the
// system resolver. The setting applies to clients created earlier too: a
// client reads it on each lookup.
func setDNSServers(servers string) error {
	var lookup func(context.Context, string) ([]string, error)
	if list := splitDNSServers(servers); len(list) > 0 {
		configured, err := oauth.TXTLookup(list)
		if err != nil {
			return fmt.Errorf("mobile: %w", err)
		}
		lookup = configured
	}
	setTXT(lookup)
	return nil
}

// splitDNSServers splits a comma-separated list and drops blank entries, so
// "1.1.1.1, 8.8.8.8" and "" are both handled without the app pre-cleaning.
func splitDNSServers(servers string) []string {
	var list []string
	for _, server := range strings.Split(servers, ",") {
		if server = strings.TrimSpace(server); server != "" {
			list = append(list, server)
		}
	}
	return list
}

// setTXT installs the resolver the next lookup uses.
func setTXT(lookup func(context.Context, string) ([]string, error)) {
	dnsMu.Lock()
	defer dnsMu.Unlock()
	dnsTXT = lookup
}

// configuredTXT returns the installed resolver, nil when the system one is used.
func configuredTXT() func(context.Context, string) ([]string, error) {
	dnsMu.RLock()
	defer dnsMu.RUnlock()
	return dnsTXT
}

// lookupTXT resolves a DNS TXT record with the device's nameservers when the
// app supplied them, and with the system resolver otherwise. It is the
// oauth.Client.LookupTXT the OAuth client is built with.
func lookupTXT(ctx context.Context, name string) ([]string, error) {
	if configured := configuredTXT(); configured != nil {
		return configured(ctx, name)
	}
	return net.DefaultResolver.LookupTXT(ctx, name)
}

// SetDNSServers sets the device nameservers used for TXT handle resolution.
func SetDNSServers(servers string) error { return setDNSServers(servers) }

// ConfiguredTXT returns the installed resolver, nil when the system one is used.
func ConfiguredTXT() func(context.Context, string) ([]string, error) { return configuredTXT() }

// SetTXT installs the resolver the next lookup uses.
func SetTXT(lookup func(context.Context, string) ([]string, error)) { setTXT(lookup) }

// LookupTXT resolves a DNS TXT record with the configured resolver.
func LookupTXT(ctx context.Context, name string) ([]string, error) { return lookupTXT(ctx, name) }
