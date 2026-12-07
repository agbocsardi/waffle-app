// Package clientip resolves the originating client address of a request,
// honouring X-Forwarded-For only from proxies the operator trusts.
package clientip

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Resolver resolves client addresses from a fixed set of trusted proxy
// prefixes. The zero value trusts nobody and reports the peer address.
type Resolver struct {
	trusted []netip.Prefix
}

// New returns a Resolver that trusts the given proxy prefixes. The prefixes are
// copied and IPv4-mapped IPv6 forms are normalized to plain IPv4, so a caller
// can build the list from configuration and keep mutating it.
func New(trusted []netip.Prefix) Resolver {
	if len(trusted) == 0 {
		return Resolver{}
	}
	copied := make([]netip.Prefix, 0, len(trusted))
	for _, prefix := range trusted {
		copied = append(copied, normalizePrefix(prefix))
	}
	return Resolver{trusted: copied}
}

// normalizePrefix converts a prefix on the IPv4-mapped IPv6 range into its IPv4
// equivalent. Mapped prefixes shorter than /96 have no IPv4 counterpart and are
// left alone.
func normalizePrefix(prefix netip.Prefix) netip.Prefix {
	addr := prefix.Addr()
	if !addr.Is4In6() || prefix.Bits() < 96 {
		return prefix
	}
	return netip.PrefixFrom(addr.Unmap(), prefix.Bits()-96)
}

// ClientIP returns the originating client address for req. X-Forwarded-For is
// read only when the peer is a trusted proxy; the walk runs right to left and
// stops at the first address that is not a trusted proxy, because everything
// further left could have been spoofed by the client.
func (r Resolver) ClientIP(req *http.Request) string {
	peer, ok := parsePeer(strings.TrimSpace(req.RemoteAddr))
	if !ok {
		return "unknown"
	}
	if !r.trusts(peer) {
		return peer.String()
	}

	header := strings.Join(req.Header.Values("X-Forwarded-For"), ",")
	if strings.TrimSpace(header) == "" {
		return peer.String()
	}

	var leftmost netip.Addr
	hops := strings.Split(header, ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			// A malformed hop is not attributable, so the whole chain is
			// untrustworthy from here on.
			return peer.String()
		}
		hop = hop.Unmap()
		if !r.trusts(hop) {
			return hop.String()
		}
		leftmost = hop
	}
	if !leftmost.IsValid() {
		return peer.String()
	}
	return leftmost.String()
}

// trusts reports whether addr is one of the configured proxy prefixes.
func (r Resolver) trusts(addr netip.Addr) bool {
	for _, prefix := range r.trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// parsePeer reads the peer from a RemoteAddr that is either "host:port" or a
// bare address.
func parsePeer(remoteAddr string) (netip.Addr, bool) {
	if remoteAddr == "" {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return netip.Addr{}, false
		}
		return addr.Unmap(), true
	}
	addr, err := netip.ParseAddr(remoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}
