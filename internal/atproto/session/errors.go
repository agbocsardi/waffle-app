// Package session holds the errors shared by the AT Protocol session layer.
package session

import "errors"

var (
	// ErrReauthRequired means the stored credentials can no longer act for the
	// account and the user must sign in again.
	ErrReauthRequired = errors.New("session: atproto re-login required")
	// ErrInvalidCredentials means a password sign-in was rejected.
	ErrInvalidCredentials = errors.New("session: invalid credentials")
)
