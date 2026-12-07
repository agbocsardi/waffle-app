// Package dpop implements RFC 9449 DPoP proofs ("demonstrating proof of
// possession") for atproto XRPC calls. Proofs are ES256 JWTs signed by a P-256
// key whose public coordinates travel in the JWT header, and each origin's
// DPoP-Nonce is remembered so a proof can be retried after a nonce challenge.
//
// Only the standard library is used, so verifiers can be exercised with
// crypto/ecdsa alone.
package dpop

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	proofType   = "dpop+jwt"
	algorithm   = "ES256"
	nonceHeader = "DPoP-Nonce"
	nonceError  = "use_dpop_nonce"

	jtiBytes = 16
)

var b64 = base64.RawURLEncoding

// ErrNonceRequired reports that a DPoP nonce was demanded and could not be
// satisfied within the allowed retry. It is deliberately distinct from an
// authentication failure so callers do not discard a valid access token.
var ErrNonceRequired = errors.New("dpop: server required a DPoP nonce")

// nonceChallenge matches error=use_dpop_nonce inside a WWW-Authenticate value,
// with or without quotes.
var nonceChallenge = regexp.MustCompile(`(?i)\berror\s*=\s*"?use_dpop_nonce"?`)

// Prover mints DPoP proofs for a single P-256 key and caches the nonce most
// recently handed out by each origin. It is safe for concurrent use.
type Prover struct {
	key *ecdsa.PrivateKey
	jwk JWK

	mu     sync.Mutex
	nonces map[string]string
}

// JWK is the public JSON Web Key published in the proof header. It never
// carries the private scalar "d".
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type proofHeader struct {
	Typ string `json:"typ"`
	Alg string `json:"alg"`
	JWK JWK    `json:"jwk"`
}

type proofPayload struct {
	JTI   string `json:"jti"`
	HTM   string `json:"htm"`
	HTU   string `json:"htu"`
	IAT   int64  `json:"iat"`
	Nonce string `json:"nonce,omitempty"`
	ATH   string `json:"ath,omitempty"`
}

// GenerateKey returns a fresh P-256 private key.
func GenerateKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

// MarshalKey encodes key as PKCS#8 DER.
func MarshalKey(key *ecdsa.PrivateKey) ([]byte, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("dpop: marshal private key: %w", err)
	}
	return der, nil
}

// ParseKey decodes a PKCS#8 DER P-256 private key. Non-P-256 keys are
// rejected.
func ParseKey(der []byte) (*ecdsa.PrivateKey, error) {
	if len(der) == 0 {
		return nil, errors.New("dpop: empty private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("dpop: parse private key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("dpop: private key is not an ECDSA key")
	}
	if err := validateKey(key); err != nil {
		return nil, err
	}
	return key, nil
}

// NewProver returns a prover for key. Only complete, matching P-256 keys are
// accepted.
func NewProver(key *ecdsa.PrivateKey) (*Prover, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	return &Prover{
		key:    key,
		jwk:    PublicJWK(key),
		nonces: make(map[string]string),
	}, nil
}

// Proof returns a DPoP proof JWT for one request. nonce is attached when the
// server has demanded one, and accessToken (when set) is bound to the proof
// through the "ath" claim.
func (p *Prover) Proof(method, rawURL, nonce, accessToken string) (string, error) {
	if p == nil || p.key == nil {
		return "", errors.New("dpop: nil prover")
	}
	if strings.TrimSpace(method) == "" {
		return "", errors.New("dpop: http method is required")
	}
	htu, err := canonicalHTU(rawURL)
	if err != nil {
		return "", err
	}

	jti := make([]byte, jtiBytes)
	if _, err := rand.Read(jti); err != nil {
		return "", fmt.Errorf("dpop: generate proof id: %w", err)
	}

	payload := proofPayload{
		JTI:   b64.EncodeToString(jti),
		HTM:   strings.ToUpper(method),
		HTU:   htu,
		IAT:   time.Now().Unix(),
		Nonce: nonce,
	}
	if accessToken != "" {
		digest := sha256.Sum256([]byte(accessToken))
		payload.ATH = b64.EncodeToString(digest[:])
	}

	encodedHeader, err := marshalSegment(proofHeader{Typ: proofType, Alg: algorithm, JWK: p.jwk})
	if err != nil {
		return "", err
	}
	encodedPayload, err := marshalSegment(payload)
	if err != nil {
		return "", err
	}

	signature, err := SignES256(p.key, encodedHeader+"."+encodedPayload)
	if err != nil {
		return "", err
	}
	return encodedHeader + "." + encodedPayload + "." + b64.EncodeToString(signature), nil
}

// Nonce returns the last nonce recorded for origin, or the empty string.
func (p *Prover) Nonce(origin string) string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.nonces[originKey(origin)]
}

// SetNonce records nonce as the current nonce for origin. Empty values are
// ignored.
func (p *Prover) SetNonce(origin, nonce string) {
	if p == nil || strings.TrimSpace(origin) == "" || nonce == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.nonces == nil {
		p.nonces = make(map[string]string)
	}
	p.nonces[originKey(origin)] = nonce
}

// ExtractNonce returns the nonce carried by a DPoP-Nonce response header.
// Repeated headers are rejected as ambiguous instead of being guessed at.
func ExtractNonce(h http.Header) (string, bool, error) {
	if h == nil {
		return "", false, nil
	}
	values := h.Values(nonceHeader)
	switch {
	case len(values) == 0:
		return "", false, nil
	case len(values) > 1:
		return "", false, fmt.Errorf("dpop: %d %s headers are ambiguous", len(values), nonceHeader)
	}
	value := values[0]
	if hasControlChars(value) {
		return "", false, fmt.Errorf("dpop: %s header contains invalid control characters", nonceHeader)
	}
	value = strings.Trim(value, " \t")
	if value == "" {
		return "", false, fmt.Errorf("dpop: %s header is empty", nonceHeader)
	}
	return value, true, nil
}

// IsNonceError reports whether a 400/401 response is a DPoP nonce challenge,
// signalled either by the XRPC error name or by a WWW-Authenticate challenge.
func IsNonceError(status int, wwwAuth, errName string) bool {
	if status != http.StatusBadRequest && status != http.StatusUnauthorized {
		return false
	}
	if errName == nonceError {
		return true
	}
	return nonceChallenge.MatchString(wwwAuth)
}

// validateKey accepts only complete, self-consistent P-256 keys.
func validateKey(key *ecdsa.PrivateKey) error {
	if key == nil {
		return errors.New("dpop: nil private key")
	}
	if key.Curve != elliptic.P256() {
		return errors.New("dpop: private key must use P-256")
	}
	if key.D == nil || key.X == nil || key.Y == nil || key.D.Sign() <= 0 {
		return errors.New("dpop: incomplete private key")
	}
	privECDH, err := key.ECDH()
	if err != nil {
		return errors.New("dpop: invalid P-256 private key")
	}
	pubECDH, err := key.PublicKey.ECDH()
	if err != nil {
		return errors.New("dpop: invalid P-256 public key")
	}
	if !privECDH.PublicKey().Equal(pubECDH) {
		return errors.New("dpop: public key does not match private key")
	}
	return nil
}

// ValidateKey accepts only complete, self-consistent P-256 private keys.
func ValidateKey(key *ecdsa.PrivateKey) error {
	return validateKey(key)
}

// PublicJWK renders the public coordinates as fixed-width base64url fields.
// Invalid or non-P-256 keys return the zero JWK rather than panicking.
func PublicJWK(key *ecdsa.PrivateKey) JWK {
	if validateKey(key) != nil {
		return JWK{}
	}
	x := make([]byte, 32)
	y := make([]byte, 32)
	key.X.FillBytes(x)
	key.Y.FillBytes(y)
	return JWK{
		Kty: "EC",
		Crv: "P-256",
		X:   b64.EncodeToString(x),
		Y:   b64.EncodeToString(y),
	}
}

// canonicalHTU reduces rawURL to scheme://host[:port]/path, the form RFC 9449
// requires (no query, no fragment).
func canonicalHTU(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("dpop: parse request URL: %w", err)
	}
	if !u.IsAbs() || u.Host == "" {
		return "", fmt.Errorf("dpop: request URL %q is not absolute", rawURL)
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return u.Scheme + "://" + u.Host + path, nil
}

// marshalSegment base64url-encodes a JSON segment of the JWT.
func marshalSegment(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("dpop: encode proof segment: %w", err)
	}
	return b64.EncodeToString(encoded), nil
}

// SignES256 produces the 64-byte low-S R||S ES256 signature of signingInput.
// It is exported so other atproto packages can sign JWTs with the same
// canonical encoding the proofs use.
func SignES256(key *ecdsa.PrivateKey, signingInput string) ([]byte, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return nil, fmt.Errorf("dpop: sign message: %w", err)
	}

	// Normalize to low-S so the proof is canonical for verifiers that enforce
	// it (as atproto deployments do).
	n := elliptic.P256().Params().N
	halfN := new(big.Int).Rsh(n, 1)
	if s.Cmp(halfN) > 0 {
		s = new(big.Int).Sub(n, s)
	}

	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	s.FillBytes(raw[32:])
	return raw, nil
}

// originKey normalizes an origin for nonce bookkeeping.
func originKey(origin string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(origin), "/"))
}

// hasControlChars reports whether s contains ASCII control characters other
// than HTAB.
func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return true
		}
	}
	return false
}
