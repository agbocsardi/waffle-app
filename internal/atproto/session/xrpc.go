package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	nsidCreateSession  = "com.atproto.server.createSession"
	nsidRefreshSession = "com.atproto.server.refreshSession"

	// maxXRPCResponse bounds how much of a session endpoint response we read.
	maxXRPCResponse = 64 << 10

	// refreshSkew is how long before expiry an access token counts as stale.
	// Refreshing early avoids a request racing the expiry.
	refreshSkew = 5 * time.Minute

	errNameExpiredToken = "ExpiredToken"
	errNameInvalidToken = "InvalidToken"

	authorizationBearer = "Bearer "
	jsonContentType     = "application/json"
)

// Tokens is one AT Protocol session as returned by a PDS.
type Tokens struct {
	DID        string
	Handle     string
	PDS        string
	AccessJWT  string
	RefreshJWT string
}

// CreateSession signs in to pdsURL with a handle or DID and a password.
//
// A 401 from the PDS is reported as ErrInvalidCredentials. Every other failure
// (transport, status, malformed response) is reported as a plain error; the
// password is never included in an error message.
func CreateSession(ctx context.Context, hc *http.Client, pdsURL, identifier, password string) (Tokens, error) {
	origin, err := canonicalHTTPSOrigin(pdsURL)
	if err != nil {
		return Tokens{}, err
	}
	if strings.TrimSpace(identifier) == "" {
		return Tokens{}, errors.New("session: identifier is required")
	}
	if password == "" {
		return Tokens{}, errors.New("session: password is required")
	}

	payload := struct {
		Identifier string `json:"identifier"`
		Password   string `json:"password"`
	}{Identifier: identifier, Password: password}

	status, name, body, err := postJSON(ctx, hc, origin, nsidCreateSession, payload, "")
	if err != nil {
		return Tokens{}, err
	}
	switch {
	case status == http.StatusUnauthorized:
		return Tokens{}, fmt.Errorf("session: createSession rejected the password: %w", ErrInvalidCredentials)
	case status < 200 || status > 299:
		return Tokens{}, fmt.Errorf("session: createSession failed with status %d (%s)", status, name)
	}
	return decodeTokens(body, origin)
}

// RefreshSession rotates the tokens for an existing session. A definitive
// rejection (401, or a 400 naming ExpiredToken/InvalidToken) is reported as
// ErrReauthRequired so the caller can invalidate the stored session.
func RefreshSession(ctx context.Context, hc *http.Client, pdsURL, refreshJWT string) (Tokens, error) {
	origin, err := canonicalHTTPSOrigin(pdsURL)
	if err != nil {
		return Tokens{}, err
	}
	if refreshJWT == "" {
		return Tokens{}, fmt.Errorf("session: refreshSession needs a refresh token: %w", ErrReauthRequired)
	}

	status, name, body, err := postJSON(ctx, hc, origin, nsidRefreshSession, nil, refreshJWT)
	if err != nil {
		return Tokens{}, err
	}
	switch {
	case status == http.StatusUnauthorized:
		return Tokens{}, fmt.Errorf("session: refreshSession rejected the token: %w", ErrReauthRequired)
	case status == http.StatusBadRequest && (name == errNameExpiredToken || name == errNameInvalidToken):
		return Tokens{}, fmt.Errorf("session: refreshSession rejected the token (%s): %w", name, ErrReauthRequired)
	case status < 200 || status > 299:
		return Tokens{}, fmt.Errorf("session: refreshSession failed with status %d (%s)", status, name)
	}
	return decodeTokens(body, origin)
}

// jwtExpiry reads the exp claim of a JWT without verifying it. It is only ever
// used to schedule a refresh earlier than the PDS would force one.
func jwtExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 || parts[1] == "" {
		return time.Time{}, false
	}
	payload, err := decodeJWTPart(parts[1])
	if err != nil || len(payload) > maxXRPCResponse {
		return time.Time{}, false
	}
	var claims struct {
		Exp *float64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp == nil {
		return time.Time{}, false
	}
	return time.Unix(int64(*claims.Exp), 0), true
}

// decodeJWTPart accepts base64url with or without padding.
func decodeJWTPart(part string) ([]byte, error) {
	if decoded, err := base64.RawURLEncoding.DecodeString(part); err == nil {
		return decoded, nil
	}
	return base64.URLEncoding.DecodeString(part)
}

// canonicalHTTPSOrigin validates raw as a bare https origin and returns it
// lowercased without a trailing slash.
func canonicalHTTPSOrigin(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("session: pds url is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("session: pds url is not a valid URL")
	}
	switch {
	case !strings.EqualFold(u.Scheme, "https"):
		return "", errors.New("session: pds url must use https")
	case u.Opaque != "" || u.Host == "":
		return "", errors.New("session: pds url must include a host")
	case u.User != nil:
		return "", errors.New("session: pds url must not carry credentials")
	case u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/"):
		return "", errors.New("session: pds url must be a bare origin")
	}
	return "https://" + strings.ToLower(u.Host), nil
}

// decodeTokens turns a createSession/refreshSession body into Tokens. The PDS is
// the origin the request went to: a PDS cannot relocate a session elsewhere.
func decodeTokens(body []byte, origin string) (Tokens, error) {
	var out struct {
		DID        string `json:"did"`
		Handle     string `json:"handle"`
		AccessJWT  string `json:"accessJwt"`
		RefreshJWT string `json:"refreshJwt"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return Tokens{}, errors.New("session: pds returned a malformed session response")
	}
	if out.DID == "" || out.AccessJWT == "" || out.RefreshJWT == "" {
		return Tokens{}, errors.New("session: pds returned an incomplete session response")
	}
	return Tokens{
		DID:        out.DID,
		Handle:     out.Handle,
		PDS:        origin,
		AccessJWT:  out.AccessJWT,
		RefreshJWT: out.RefreshJWT,
	}, nil
}

// postJSON sends one XRPC call and returns the status, the machine-readable
// error name (if any) and a bounded response body. A non-nil error is a
// transport failure only; non-2xx statuses are returned to the caller.
func postJSON(ctx context.Context, hc *http.Client, origin, nsid string, body any, bearer string) (int, string, []byte, error) {
	if hc == nil {
		return 0, "", nil, errors.New("session: http client is required")
	}

	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, "", nil, fmt.Errorf("session: encode %s request: %w", nsid, err)
		}
		payload = bytes.NewReader(encoded)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/xrpc/"+nsid, payload)
	if err != nil {
		return 0, "", nil, fmt.Errorf("session: build %s request: %w", nsid, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", jsonContentType)
		req.Header.Set("Accept", jsonContentType)
	}
	if bearer != "" {
		req.Header.Set("Authorization", authorizationBearer+bearer)
	}

	resp, err := hc.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, "", nil, ctxErr
		}
		return 0, "", nil, fmt.Errorf("session: %s: %w", nsid, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// Error bodies are read only for their bounded name; raw text is dropped.
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxXRPCResponse))
		return resp.StatusCode, xrpcErrorName(raw), nil, nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxXRPCResponse+1))
	if err != nil {
		return 0, "", nil, fmt.Errorf("session: read %s response: %w", nsid, err)
	}
	if len(raw) > maxXRPCResponse {
		return 0, "", nil, fmt.Errorf("session: %s response is too large", nsid)
	}
	return resp.StatusCode, "", raw, nil
}

// xrpcErrorName extracts the machine-readable error name from an XRPC error
// body, ignoring anything unexpected.
func xrpcErrorName(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil || len(payload.Error) > 64 {
		return ""
	}
	return payload.Error
}
