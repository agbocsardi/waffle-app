package oauth

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
)

// dnsPort is the port every DNS query goes to. The app hands over the device's
// nameservers as IP addresses, which carry no port of their own.
const dnsPort = 53

// TXTLookup returns a Client.LookupTXT function that sends DNS queries to
// servers instead of to whatever the Go runtime read from the system.
//
// The mobile apps need it. Go has no cgo path for TXT (net/lookup_unix.go
// sends every TXT query through the pure Go client), so handle resolution
// depends on /etc/resolv.conf even where the cgo resolver is used for A/AAAA.
// Android has no /etc/resolv.conf, so the pure Go client falls back to the
// loopback nameservers in net/defaultNS and every _atproto lookup fails with
// "connection refused". Passing the network's own nameservers keeps resolution
// on the system's DNS, so splits, VPNs and private DNS keep working.
//
// servers must be literal IP addresses, with or without a zone. Hostnames are
// rejected: the core would have to resolve them through the resolver being
// replaced, and host:port forms are rejected because the port is always 53.
func TXTLookup(servers []string) (func(context.Context, string) ([]string, error), error) {
	addrs, err := dnsAddrPorts(servers)
	if err != nil {
		return nil, err
	}
	return txtLookup(addrs), nil
}

// dnsAddrPorts validates servers and fixes their port.
func dnsAddrPorts(servers []string) ([]netip.AddrPort, error) {
	addrs := make([]netip.AddrPort, 0, len(servers))
	for _, server := range servers {
		server = strings.TrimSpace(server)
		if server == "" {
			continue
		}
		ip, err := netip.ParseAddr(server)
		if err != nil {
			return nil, fmt.Errorf("oauth: DNS server %q is not an IP address: %w", server, ErrInvalidInput)
		}
		addrs = append(addrs, netip.AddrPortFrom(ip, dnsPort))
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("oauth: at least one DNS server is required: %w", ErrInvalidInput)
	}
	return addrs, nil
}

// txtLookup returns a LookupTXT that queries servers, taking explicit
// addresses so a test can point it at a server on an ephemeral port.
//
// The returned function dials through net.Resolver, which keeps the behaviour
// handle resolution needs: EDNS(0), the rooted name tried first, and the
// retry over TCP when a reply is truncated. Servers are tried in rotation, so
// a device that lists a broken nameserver first still resolves.
//
// Because Dial ignores the address net passes it, a resulting *net.DNSError
// names Go's fallback server (127.0.0.1:53 on Android), not the one dialled.
func txtLookup(servers []netip.AddrPort) func(context.Context, string) ([]string, error) {
	var next atomic.Uint64
	resolver := &net.Resolver{
		// TXT is always resolved by the Go client, and PreferGo states that the
		// Dial below is what answers, never libc.
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var (
				dialer  net.Dialer
				lastErr error
			)
			start := int(next.Add(1)-1) % len(servers)
			for i := range servers {
				conn, err := dialer.DialContext(ctx, network, servers[(start+i)%len(servers)].String())
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
	return resolver.LookupTXT
}
