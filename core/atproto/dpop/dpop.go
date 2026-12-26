// Package dpop implements RFC 9449 DPoP proofs ("demonstrating proof of
// possession") for atproto XRPC calls. Proofs are ES256 JWTs signed by a P-256
// key whose public coordinates travel in the JWT header, and each origin's
// DPoP-Nonce is remembered so a proof can be retried after a nonce challenge.
//
// A proof is signed through the Signer interface, so the key can live outside
// the process in a Secure Enclave or Android Keystore and never be exported.
// PrivateKeySigner wraps an ordinary *ecdsa.PrivateKey for servers, tools and
// tests.
//
// Only the standard library is used, so verifiers can be exercised with
// crypto/ecdsa alone.
package dpop

import (
	"crypto/ecdh"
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
// satisfied within the allowed retry. It is distinct from an
// authentication failure so callers do not discard a valid access token.
var ErrNonceRequired = errors.New("dpop: server required a DPoP nonce")

// nonceChallenge matches error=use_dpop_nonce inside a WWW-Authenticate value,
// with or without quotes.
var nonceChallenge = regexp.MustCompile(`(?i)\berror\s*=\s*"?use_dpop_nonce"?`)

// Prover mints DPoP proofs for a single P-256 key and caches the nonce most
// recently handed out by each origin. It is safe for concurrent use.
type Prover struct {
	signer Signer
	now    func() time.Time
	// jwk is the signer's public key as published at construction. It is
	// snapshotted so a signer that rotates keys cannot split one session across
	// two public keys.
	jwk JWK

	mu     sync.Mutex
	nonces map[string]string
}

// Signer is a P-256 key that can produce ES256 signatures. Implementations may
// keep the private scalar out of the process: on iOS the key is created in the
// Secure Enclave, on Android in the Keystore, and neither can be exported. A
// signer therefore only publishes its public JWK and signs digests.
type Signer interface {
	// PublicJWK returns the public key published in every proof header.
	PublicJWK() JWK
	// Sign returns the raw 64-byte R||S ECDSA signature of the 32-byte SHA-256
	// digest of the JWT signing input. Platform signers return whatever form
	// their API produces; the prover normalizes to the low-S form atproto
	// requires.
	Sign(digest []byte) ([]byte, error)
}

// PrivateKeySigner adapts a software P-256 key to Signer.
type PrivateKeySigner struct {
	Key *ecdsa.PrivateKey
}

// PublicJWK returns the key's public coordinates, or the zero JWK when Key is
// not a complete P-256 key.
func (s PrivateKeySigner) PublicJWK() JWK {
	return PublicJWK(s.Key)
}

// Sign returns the low-S raw R||S ES256 signature of the SHA-256 digest.
func (s PrivateKeySigner) Sign(digest []byte) ([]byte, error) {
	if err := ValidateKey(s.Key); err != nil {
		return nil, err
	}
	if len(digest) != sha256.Size {
		return nil, fmt.Errorf("dpop: ES256 digest is %d bytes, want %d", len(digest), sha256.Size)
	}
	r, sValue, err := ecdsa.Sign(rand.Reader, s.Key, digest)
	if err != nil {
		return nil, fmt.Errorf("dpop: sign message: %w", err)
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	sValue.FillBytes(raw[32:])
	return normalizeSignature(raw)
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
	if err := ValidateKey(key); err != nil {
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
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	return key, nil
}

// NewProver returns a prover for a software key. Only complete, matching P-256
// keys are accepted.
func NewProver(key *ecdsa.PrivateKey) (*Prover, error) {
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	return NewProverWithSigner(PrivateKeySigner{Key: key})
}

// NewProverWithSigner returns a prover that signs through signer, which is how
// a native app uses a key it cannot export. The signer's public JWK must be a
// complete P-256 key, or the server could never verify a proof.
func NewProverWithSigner(signer Signer) (*Prover, error) {
	if signer == nil {
		return nil, errors.New("dpop: nil signer")
	}
	jwk := signer.PublicJWK()
	if err := validateJWK(jwk); err != nil {
		return nil, err
	}
	return &Prover{
		signer: signer,
		jwk:    jwk,
		nonces: make(map[string]string),
	}, nil
}

// currentTime returns the prover's clock, defaulting to time.Now.
func (p *Prover) currentTime() time.Time {
	if p != nil && p.now != nil {
		return p.now()
	}
	return time.Now()
}

// Proof returns a DPoP proof JWT for one request. nonce is attached when the
// server has demanded one, and accessToken (when set) is bound to the proof
// through the "ath" claim.
func (p *Prover) Proof(method, rawURL, nonce, accessToken string) (string, error) {
	if p == nil || p.signer == nil {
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
		IAT:   p.currentTime().Unix(),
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

	digest := sha256.Sum256([]byte(encodedHeader + "." + encodedPayload))
	signature, err := p.signer.Sign(digest[:])
	if err != nil {
		return "", fmt.Errorf("dpop: sign proof: %w", err)
	}
	signature, err = normalizeSignature(signature)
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

// ValidateKey accepts only complete, self-consistent P-256 private keys.
func ValidateKey(key *ecdsa.PrivateKey) error {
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

// PublicJWK renders the public coordinates as fixed-width base64url fields.
// Invalid or non-P-256 keys return the zero JWK rather than panicking.
func PublicJWK(key *ecdsa.PrivateKey) JWK {
	if ValidateKey(key) != nil {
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
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(signingInput))
	return PrivateKeySigner{Key: key}.Sign(digest[:])
}

// normalizeSignature rewrites a raw R||S ES256 signature into its low-S form,
// which verifiers that enforce signature canonicalization (as atproto
// deployments do) require. Platform signing APIs may return either form.
func normalizeSignature(raw []byte) ([]byte, error) {
	if len(raw) != 64 {
		return nil, fmt.Errorf("dpop: ECDSA signature is %d bytes, want 64", len(raw))
	}
	n := elliptic.P256().Params().N
	r := new(big.Int).SetBytes(raw[:32])
	s := new(big.Int).SetBytes(raw[32:])
	if r.Sign() <= 0 || s.Sign() <= 0 || r.Cmp(n) >= 0 || s.Cmp(n) >= 0 {
		return nil, errors.New("dpop: ECDSA signature is out of range")
	}
	if halfN := new(big.Int).Rsh(n, 1); s.Cmp(halfN) > 0 {
		s = new(big.Int).Sub(n, s)
	}
	normalized := make([]byte, 64)
	r.FillBytes(normalized[:32])
	s.FillBytes(normalized[32:])
	return normalized, nil
}

// validateJWK accepts only a complete P-256 public key on the curve, so a
// signer whose public half cannot be published fails before any request is
// made.
func validateJWK(jwk JWK) error {
	if jwk.Kty != "EC" || jwk.Crv != "P-256" {
		return fmt.Errorf("dpop: signer publishes a %q/%q key, want EC/P-256", jwk.Kty, jwk.Crv)
	}
	x, err := decodeCoordinate(jwk.X)
	if err != nil {
		return err
	}
	y, err := decodeCoordinate(jwk.Y)
	if err != nil {
		return err
	}
	// crypto/ecdh rejects any point that is not on P-256, including the
	// identity, so an unusable public half fails here instead of at the
	// authorization server.
	encoded := make([]byte, 65)
	encoded[0] = 4 // uncompressed point
	x.FillBytes(encoded[1:33])
	y.FillBytes(encoded[33:])
	if _, err := ecdh.P256().NewPublicKey(encoded); err != nil {
		return errors.New("dpop: signer's public key is not a point on P-256")
	}
	return nil
}

// decodeCoordinate decodes one fixed-width base64url P-256 coordinate.
func decodeCoordinate(value string) (*big.Int, error) {
	raw, err := b64.DecodeString(value)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("dpop: JWK coordinate is not a 32-byte base64url value")
	}
	return new(big.Int).SetBytes(raw), nil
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
