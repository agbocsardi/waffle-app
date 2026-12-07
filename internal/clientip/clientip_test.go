package clientip_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"waffle-app/internal/clientip"
)

// prefixes builds a trusted-prefix list from its string forms.
func prefixes(t *testing.T, raws ...string) []netip.Prefix {
	t.Helper()
	out := make([]netip.Prefix, 0, len(raws))
	for _, raw := range raws {
		out = append(out, netip.MustParsePrefix(raw))
	}
	return out
}

// request builds a request with a peer address and, when xff is non-empty, the
// runtime's combined X-Forwarded-For header value.
func request(remoteAddr string, xff ...string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	r.RemoteAddr = remoteAddr
	for _, value := range xff {
		r.Header.Add("X-Forwarded-For", value)
	}
	return r
}

func TestClientIP(t *testing.T) {
	cases := []struct {
		name      string
		trusted   []string
		remoteAdd string
		xff       []string
		want      string
	}{
		{
			name:      "untrusted peer ignores spoofed xff",
			trusted:   []string{"127.0.0.1/32"},
			remoteAdd: "203.0.113.9:5555",
			xff:       []string{"198.51.100.7"},
			want:      "203.0.113.9",
		},
		{
			name:      "nil trusted list",
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"198.51.100.7"},
			want:      "127.0.0.1",
		},
		{
			name:      "empty trusted list",
			trusted:   []string{},
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"198.51.100.7"},
			want:      "127.0.0.1",
		},
		{
			name:      "trusted peer returns rightmost untrusted hop",
			trusted:   []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8"},
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"198.51.100.7, 10.0.0.5"},
			want:      "198.51.100.7",
		},
		{
			name:      "multi proxy chain stops at first untrusted hop",
			trusted:   []string{"127.0.0.1/32", "10.0.0.0/8"},
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"198.51.100.7, 10.0.0.5, 10.0.0.6"},
			want:      "198.51.100.7",
		},
		{
			name:      "all hops trusted returns leftmost",
			trusted:   []string{"127.0.0.1/32", "10.0.0.0/8"},
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"10.0.0.9, 10.0.0.5"},
			want:      "10.0.0.9",
		},
		{
			name:      "malformed rightmost hop falls back to peer",
			trusted:   []string{"127.0.0.1/32"},
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"198.51.100.7, not-an-ip"},
			want:      "127.0.0.1",
		},
		{
			name:      "empty hop falls back to peer",
			trusted:   []string{"127.0.0.1/32"},
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"198.51.100.7, "},
			want:      "127.0.0.1",
		},
		{
			name:      "malformed hop left of first untrusted is ignored",
			trusted:   []string{"127.0.0.1/32"},
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"not-an-ip, 198.51.100.7"},
			want:      "198.51.100.7",
		},
		{
			name:      "absent xff returns peer",
			trusted:   []string{"127.0.0.1/32"},
			remoteAdd: "127.0.0.1:5555",
			want:      "127.0.0.1",
		},
		{
			name:      "ipv6 peer and hop",
			trusted:   []string{"::1/128"},
			remoteAdd: "[::1]:5555",
			xff:       []string{"2001:db8::1"},
			want:      "2001:db8::1",
		},
		{
			name:      "ipv4 mapped peer is normalized",
			trusted:   []string{"127.0.0.1/32"},
			remoteAdd: "[::ffff:127.0.0.1]:5555",
			xff:       []string{"198.51.100.7"},
			want:      "198.51.100.7",
		},
		{
			name:      "ipv4 mapped hop is normalized",
			trusted:   []string{"127.0.0.1/32"},
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"::ffff:198.51.100.7"},
			want:      "198.51.100.7",
		},
		{
			name:      "ipv4 mapped peer with mapped trusted prefix",
			trusted:   []string{"::ffff:127.0.0.1/128"},
			remoteAdd: "[::ffff:127.0.0.1]:5555",
			xff:       []string{"198.51.100.7"},
			want:      "198.51.100.7",
		},
		{
			name:      "ipv4 mapped cidr trusted prefix",
			trusted:   []string{"::ffff:10.0.0.0/104"},
			remoteAdd: "10.0.0.5:5555",
			xff:       []string{"10.0.0.6, 198.51.100.7"},
			want:      "198.51.100.7",
		},
		{
			name:      "multiple xff headers are joined",
			trusted:   []string{"127.0.0.1/32", "10.0.0.0/8"},
			remoteAdd: "127.0.0.1:5555",
			xff:       []string{"198.51.100.7", "10.0.0.5"},
			want:      "198.51.100.7",
		},
		{
			name:      "bare remote addr without port",
			trusted:   []string{"::1/128"},
			remoteAdd: "::1",
			xff:       []string{"198.51.100.7"},
			want:      "198.51.100.7",
		},
		{
			name:      "empty remote addr",
			trusted:   []string{"127.0.0.1/32"},
			remoteAdd: "",
			want:      "unknown",
		},
		{
			name:      "garbage remote addr",
			trusted:   []string{"127.0.0.1/32"},
			remoteAdd: "not-an-address",
			want:      "unknown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resolver := clientip.New(prefixes(t, tc.trusted...))
			if got := resolver.ClientIP(request(tc.remoteAdd, tc.xff...)); got != tc.want {
				t.Fatalf("ClientIP(%q, %v) = %q, want %q", tc.remoteAdd, tc.xff, got, tc.want)
			}
		})
	}
}

// TestNewCopiesAndNormalizesTrusted guards the defensive copy: mutating the
// caller's slice afterwards must not change the resolver's view.
func TestNewCopiesAndNormalizesTrusted(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("::ffff:127.0.0.1/128")}
	resolver := clientip.New(trusted)
	trusted[0] = netip.MustParsePrefix("192.0.2.0/24")

	if got := resolver.ClientIP(request("[::ffff:127.0.0.1]:5555", "198.51.100.7")); got != "198.51.100.7" {
		t.Fatalf("ClientIP = %q, want the trusted proxy to be honoured", got)
	}
}
