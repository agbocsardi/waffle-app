package spaces

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// maxErrorBody bounds how much of an XRPC error response we will read.
const maxErrorBody = 64 << 10

var (
	// ErrUnauthorized means the request was not authenticated.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrForbidden means the caller is authenticated but not allowed.
	ErrForbidden = errors.New("forbidden")
	// ErrNotFound means the space, record or blob does not exist.
	ErrNotFound = errors.New("not found")
	// ErrUnavailable means the PDS or space service is temporarily unavailable.
	ErrUnavailable = errors.New("service unavailable")
)

var forbiddenNames = map[string]struct{}{
	"UserNotAuthorized": {},
	"AppNotAuthorized":  {},
	"NotAuthorized":     {},
}

var notFoundNames = map[string]struct{}{
	"BlobNotFound":   {},
	"GroupNotFound":  {},
	"RecordNotFound": {},
	"RepoNotFound":   {},
	"SpaceNotFound":  {},
	"SpaceDeleted":   {},
}

// XRPCError is an error response returned by an XRPC endpoint.
type XRPCError struct {
	Status int
	Name   string
}

func (e *XRPCError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Name == "" {
		return fmt.Sprintf("spaces: xrpc request failed with status %d", e.Status)
	}
	return fmt.Sprintf("spaces: xrpc request failed with status %d (%s)", e.Status, e.Name)
}

// Is maps upstream XRPC failures onto the package sentinel errors.
func (e *XRPCError) Is(target error) bool {
	if e == nil {
		return false
	}
	_, forbidden := forbiddenNames[e.Name]
	_, notFound := notFoundNames[e.Name]
	switch target {
	case ErrUnauthorized:
		return e.Status == http.StatusUnauthorized
	case ErrForbidden:
		return e.Status == http.StatusForbidden || forbidden
	case ErrNotFound:
		return e.Status == http.StatusNotFound || notFound
	case ErrUnavailable:
		return e.Status == http.StatusBadGateway || e.Status == http.StatusServiceUnavailable || e.Status == http.StatusGatewayTimeout
	}
	return false
}

// readXRPCError converts a non-2xx response into an *XRPCError. The body is
// bounded and only the machine-readable error name is kept, never raw text.
func readXRPCError(resp *http.Response) error {
	xerr := &XRPCError{Status: resp.StatusCode}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if err != nil || len(body) == 0 {
		return xerr
	}
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return xerr
	}
	if len(payload.Error) > 64 {
		return xerr
	}
	xerr.Name = payload.Error
	return xerr
}
