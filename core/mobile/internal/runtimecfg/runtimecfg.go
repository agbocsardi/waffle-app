// Package runtimecfg holds the process-wide transport and clock seams shared
// by the mobile binding and the core packages behind it. Production leaves the
// builders at the SSRF-guarded transport and Now unset (system clock); tests
// replace them to point at local fixtures or a fixed clock.
package runtimecfg

import (
	"net/http"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
)

// SyncClientBuilder builds the HTTP client used by signed-in sync and OAuth
// clients. It defaults to the core's guarded transport.
var SyncClientBuilder = func(opts transport.Options) (*http.Client, error) {
	return transport.NewClient(opts)
}

// UploadClientBuilder builds the HTTP client used by upload managers.
var UploadClientBuilder = func(opts transport.Options) (*http.Client, error) {
	return transport.NewClient(opts)
}

// Now optionally overrides the clock used by session coordinators. Nil means
// time.Now.
var Now func() time.Time
