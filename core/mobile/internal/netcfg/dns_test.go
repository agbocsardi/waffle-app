package netcfg_test

import (
	"context"
	"errors"
	. "tangled.org/agbocsardi.com/sippy/core/mobile"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/netcfg"
	"testing"
)

// clearDNSServers resets the package state a test may have changed.
func clearDNSServers(t *testing.T) {
	t.Helper()
	if err := SetDNSServers(""); err != nil {
		t.Fatalf("clear DNS servers: %v", err)
	}
}

func TestSetDNSServersAcceptsTheDeviceResolvers(t *testing.T) {
	t.Cleanup(func() { clearDNSServers(t) })

	for _, servers := range []string{
		"1.1.1.1",
		"1.1.1.1,8.8.8.8",
		"1.1.1.1, 8.8.8.8 , 2606:4700:4700::1111",
		"fe80::1%wlan0",
	} {
		t.Run(servers, func(t *testing.T) {
			if err := SetDNSServers(servers); err != nil {
				t.Fatalf("SetDNSServers(%q): %v", servers, err)
			}
			if netcfg.ConfiguredTXT() == nil {
				t.Fatal("no resolver was configured")
			}
		})
	}
}

func TestSetDNSServersRejectsNonAddresses(t *testing.T) {
	t.Cleanup(func() { clearDNSServers(t) })

	for _, servers := range []string{
		"dns.google",
		"1.1.1.1:53",
		"https://1.1.1.1/dns-query",
		"1.1.1.1,dns.google",
	} {
		t.Run(servers, func(t *testing.T) {
			// A rejected value keeps the resolver the app set last time.
			if err := SetDNSServers("1.1.1.1"); err != nil {
				t.Fatalf("SetDNSServers: %v", err)
			}
			if err := SetDNSServers(servers); err == nil {
				t.Fatalf("SetDNSServers(%q) accepted a value that is not an IP address", servers)
			}
			if netcfg.ConfiguredTXT() == nil {
				t.Fatal("a rejected value dropped the working resolver")
			}
		})
	}
}

func TestSetDNSServersClearsWithAnEmptyList(t *testing.T) {
	t.Cleanup(func() { clearDNSServers(t) })

	if err := SetDNSServers("1.1.1.1"); err != nil {
		t.Fatalf("SetDNSServers: %v", err)
	}
	for _, empty := range []string{"", "  ", ",", " , "} {
		if err := SetDNSServers("1.1.1.1"); err != nil {
			t.Fatalf("SetDNSServers: %v", err)
		}
		if err := SetDNSServers(empty); err != nil {
			t.Fatalf("SetDNSServers(%q): %v", empty, err)
		}
		if netcfg.ConfiguredTXT() != nil {
			t.Fatalf("SetDNSServers(%q) did not clear the resolver", empty)
		}
	}
}

func TestLookupTXTUsesTheConfiguredResolver(t *testing.T) {
	t.Cleanup(func() { clearDNSServers(t) })

	var got string
	netcfg.SetTXT(func(_ context.Context, name string) ([]string, error) {
		got = name
		return []string{"did=did:plc:alice123"}, nil
	})
	records, err := netcfg.LookupTXT(context.Background(), "_atproto.bsky.app")
	if err != nil {
		t.Fatalf("lookupTXT: %v", err)
	}
	if got != "_atproto.bsky.app" {
		t.Fatalf("query name = %q, want %q", got, "_atproto.bsky.app")
	}
	if len(records) != 1 || records[0] != "did=did:plc:alice123" {
		t.Fatalf("records = %q", records)
	}

	netcfg.SetTXT(func(context.Context, string) ([]string, error) {
		return nil, errors.New("no record")
	})
	if _, err := netcfg.LookupTXT(context.Background(), "_atproto.bsky.app"); err == nil {
		t.Fatal("lookupTXT swallowed the resolver's error")
	}
}
