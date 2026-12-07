package mobile

import (
	"context"
	"errors"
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
			if configuredTXT() == nil {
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
			if configuredTXT() == nil {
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
		if configuredTXT() != nil {
			t.Fatalf("SetDNSServers(%q) did not clear the resolver", empty)
		}
	}
}

func TestLookupTXTUsesTheConfiguredResolver(t *testing.T) {
	t.Cleanup(func() { clearDNSServers(t) })

	var got string
	setTXT(func(_ context.Context, name string) ([]string, error) {
		got = name
		return []string{"did=did:plc:alice123"}, nil
	})
	records, err := lookupTXT(context.Background(), "_atproto.bsky.app")
	if err != nil {
		t.Fatalf("lookupTXT: %v", err)
	}
	if got != "_atproto.bsky.app" {
		t.Fatalf("query name = %q, want %q", got, "_atproto.bsky.app")
	}
	if len(records) != 1 || records[0] != "did=did:plc:alice123" {
		t.Fatalf("records = %q", records)
	}

	setTXT(func(context.Context, string) ([]string, error) {
		return nil, errors.New("no record")
	})
	if _, err := lookupTXT(context.Background(), "_atproto.bsky.app"); err == nil {
		t.Fatal("lookupTXT swallowed the resolver's error")
	}
}

func TestNewOAuthClientResolvesTXTThroughTheDeviceResolver(t *testing.T) {
	t.Cleanup(func() { clearDNSServers(t) })

	client, err := NewOAuthClient(testNativeClient, testRedirectURI)
	if err != nil {
		t.Fatalf("NewOAuthClient: %v", err)
	}
	if client.oauth.LookupTXT == nil {
		t.Fatal("the OAuth client does not resolve TXT through the app's DNS servers")
	}

	var called bool
	setTXT(func(context.Context, string) ([]string, error) {
		called = true
		return nil, errors.New("no record")
	})
	if _, err := client.oauth.LookupTXT(context.Background(), "_atproto.bsky.app"); err == nil {
		t.Fatal("the client did not report the resolver's error")
	}
	if !called {
		t.Fatal("the client ignored the configured resolver")
	}
}
