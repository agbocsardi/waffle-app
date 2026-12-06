// Package httpsig implements the fixed-space HTTP message signature used by
// atproto spaces (spaces-alpha wire format). Requests are signed with a P-256
// key identified by its did:key, and the signature is carried in the
// Signature-Input and Signature headers.
package httpsig

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math/big"
	"net/http"
	"strings"
)

const (
	authorizationHeader = "Authorization"
	audienceHeader      = "Atproto-Space-Audience"

	bearerPrefix = "Bearer "
	spacePrefix  = "ATPROTO-SPACE "

	signatureLabel = "atproto-space"
)

// Signer signs fixed-space HTTP requests with a P-256 key.
type Signer struct {
	key   *ecdsa.PrivateKey
	keyID string
}

// NewSigner returns a signer for key. Only valid P-256 keys are supported.
func NewSigner(key *ecdsa.PrivateKey) (*Signer, error) {
	if key == nil {
		return nil, errors.New("httpsig: nil private key")
	}
	if key.Curve != elliptic.P256() {
		return nil, errors.New("httpsig: private key must use P-256")
	}
	if key.D == nil || key.X == nil || key.Y == nil {
		return nil, errors.New("httpsig: incomplete private key")
	}
	privECDH, err := key.ECDH()
	if err != nil {
		return nil, errors.New("httpsig: invalid P-256 private key")
	}
	pubECDH, err := key.PublicKey.ECDH()
	if err != nil {
		return nil, errors.New("httpsig: invalid P-256 public key")
	}
	if !privECDH.PublicKey().Equal(pubECDH) {
		return nil, errors.New("httpsig: public key does not match private key")
	}
	return &Signer{key: key, keyID: didKey(key)}, nil
}

// KeyID returns the did:key identifier of the signer's public key.
func (s *Signer) KeyID() string {
	return s.keyID
}

// Sign adds Signature-Input and Signature headers to req.
//
// Two modes exist, distinguished by the Authorization header:
//
//   - credential exchange: "Bearer <token>" with no audience header.
//   - space read: "ATPROTO-SPACE <token>" with an audience header.
//
// Any other combination is rejected; the caller must build these headers
// itself (this signer never invents or rewrites them).
func (s *Signer) Sign(req *http.Request) error {
	if req == nil {
		return errors.New("httpsig: nil request")
	}

	authValues := req.Header.Values(authorizationHeader)
	if len(authValues) != 1 {
		return errors.New("httpsig: exactly one Authorization header is required")
	}
	if hasControlChars(authValues[0]) {
		return errors.New("httpsig: Authorization header contains invalid control characters")
	}
	auth := strings.Trim(authValues[0], " \t")
	if auth == "" {
		return errors.New("httpsig: Authorization header is empty")
	}

	audienceValues := req.Header.Values(audienceHeader)
	if len(audienceValues) > 1 {
		return errors.New("httpsig: at most one Atproto-Space-Audience header is allowed")
	}

	var (
		input string
		base  strings.Builder
	)

	switch {
	case strings.HasPrefix(auth, bearerPrefix):
		if len(audienceValues) != 0 {
			return errors.New("httpsig: credential exchange must not carry Atproto-Space-Audience")
		}
		token := strings.TrimPrefix(auth, bearerPrefix)
		if token == "" || strings.ContainsAny(token, " \t") {
			return errors.New("httpsig: invalid Bearer token")
		}
		input = `("authorization");keyid="` + s.keyID + `"`
		base.WriteString(`"authorization": ` + auth + "\n")
		base.WriteString(`"@signature-params": ` + input)

	case strings.HasPrefix(auth, spacePrefix):
		if len(audienceValues) == 0 {
			return errors.New("httpsig: space read requires Atproto-Space-Audience")
		}
		token := strings.TrimPrefix(auth, spacePrefix)
		if token == "" || strings.ContainsAny(token, " \t") {
			return errors.New("httpsig: invalid ATPROTO-SPACE token")
		}
		if hasControlChars(audienceValues[0]) {
			return errors.New("httpsig: Atproto-Space-Audience contains invalid control characters")
		}
		audience := strings.Trim(audienceValues[0], " \t")
		if audience == "" {
			return errors.New("httpsig: Atproto-Space-Audience is empty")
		}
		input = `("authorization" "atproto-space-audience")`
		base.WriteString(`"authorization": ` + auth + "\n")
		base.WriteString(`"atproto-space-audience": ` + audience + "\n")
		base.WriteString(`"@signature-params": ` + input)

	default:
		return errors.New("httpsig: unsupported Authorization scheme")
	}

	signature, err := signRaw(s.key, []byte(base.String()))
	if err != nil {
		return err
	}

	req.Header.Set("Signature-Input", signatureLabel+"="+input)
	req.Header.Set("Signature", signatureLabel+"=:"+base64.StdEncoding.EncodeToString(signature)+":")
	return nil
}

// hasControlChars reports whether s contains ASCII control characters other than HTAB.
func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return true
		}
	}
	return false
}

// signRaw produces the 64-byte low-S R||S signature of msg.
func signRaw(key *ecdsa.PrivateKey, msg []byte) ([]byte, error) {
	digest := sha256.Sum256(msg)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return nil, err
	}

	// Normalize to low-S so the signature is canonical for verifiers that
	// enforce it (as atproto deployments do).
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

// didKey derives the did:key identifier for key's compressed public key.
func didKey(key *ecdsa.PrivateKey) string {
	compressed := elliptic.MarshalCompressed(elliptic.P256(), key.X, key.Y)
	// Multicodec varint for p256-pub (0x1200) followed by the SEC1 key.
	buf := make([]byte, 0, 2+len(compressed))
	buf = append(buf, 0x80, 0x24)
	buf = append(buf, compressed...)
	return "did:key:z" + base58btcEncode(buf)
}

const base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// base58btcEncode encodes b as base58btc (the Bitcoin alphabet), preserving
// leading zero bytes as '1' characters.
func base58btcEncode(b []byte) string {
	leadingZeros := 0
	for leadingZeros < len(b) && b[leadingZeros] == 0 {
		leadingZeros++
	}

	num := new(big.Int).SetBytes(b)
	radix := big.NewInt(58)
	mod := new(big.Int)
	encoded := make([]byte, 0, len(b)*138/100+1)
	for num.Sign() > 0 {
		num.DivMod(num, radix, mod)
		encoded = append(encoded, base58Alphabet[mod.Int64()])
	}
	for i := 0; i < leadingZeros; i++ {
		encoded = append(encoded, '1')
	}
	for i, j := 0, len(encoded)-1; i < j; i, j = i+1, j-1 {
		encoded[i], encoded[j] = encoded[j], encoded[i]
	}
	return string(encoded)
}
