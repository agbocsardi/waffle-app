package clientcfg

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
)

const (
	jwksPath = "/oauth/jwks.json"
	// clientAssertionType is the RFC 7523 assertion type used by
	// private_key_jwt client authentication.
	clientAssertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	// clientAssertionTTL bounds how long an assertion is valid; it is minted
	// per request, so it only has to outlive one round trip.
	clientAssertionTTL = 60 * time.Second

	clientAssertionAlg = "ES256"
)

const randomBytes = 32

var b64 = base64.RawURLEncoding

// randomToken returns randomBytes of entropy base64url-encoded.
func randomToken() (string, error) {
	buf := make([]byte, randomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("oauth: generate random value: %w", err)
	}
	return b64.EncodeToString(buf), nil
}

type jwkSetDocument struct {
	Keys []publicJWKDocument `json:"keys"`
}

// publicJWKDocument is one public key. The private scalar "d" is absent by
// construction.
type publicJWKDocument struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
}

type clientAssertionHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
	Kid string `json:"kid"`
}

type clientAssertionClaims struct {
	Iss string `json:"iss"`
	Sub string `json:"sub"`
	Aud string `json:"aud"`
	JTI string `json:"jti"`
	Iat int64  `json:"iat"`
	Exp int64  `json:"exp"`
}

// Confidential reports whether this client authenticates with a private key. A
// key only takes effect for a deployed HTTPS client; endpoints rejects a key on
// a loopback client.
func (c ClientConfig) Confidential() bool {
	return c.ClientKey != nil
}

// KeyID is the RFC 7638 JWK thumbprint of the client key, used as the "kid" of
// the published JWK and of every client assertion. It is empty without a key.
func (c ClientConfig) KeyID() string {
	if !c.Confidential() || dpop.ValidateKey(c.ClientKey) != nil {
		return ""
	}
	jwk := dpop.PublicJWK(c.ClientKey)
	// RFC 7638 requires the required members in lexicographic order and no
	// whitespace.
	canonical := `{"crv":"` + jwk.Crv + `","kty":"` + jwk.Kty + `","x":"` + jwk.X + `","y":"` + jwk.Y + `"}`
	digest := sha256.Sum256([]byte(canonical))
	return b64.EncodeToString(digest[:])
}

// JWKS renders the public key set published at jwksPath.
func (c ClientConfig) JWKS() ([]byte, error) {
	if !c.Confidential() {
		return nil, fmt.Errorf("oauth: a JWKS requires a client key: %w", ErrInvalidInput)
	}
	if err := dpop.ValidateKey(c.ClientKey); err != nil {
		return nil, fmt.Errorf("oauth: invalid client key (%v): %w", err, ErrInvalidInput)
	}
	jwk := dpop.PublicJWK(c.ClientKey)
	return json.Marshal(jwkSetDocument{Keys: []publicJWKDocument{{
		Kty: jwk.Kty,
		Crv: jwk.Crv,
		X:   jwk.X,
		Y:   jwk.Y,
		Kid: c.KeyID(),
		Use: "sig",
		Alg: clientAssertionAlg,
	}}})
}

// clientAssertion mints a private_key_jwt assertion signed by the client key.
func (c ClientConfig) clientAssertion(clientID, audience string, now time.Time) (string, error) {
	if !c.Confidential() {
		return "", fmt.Errorf("oauth: a client assertion requires a client key: %w", ErrInvalidInput)
	}
	if err := dpop.ValidateKey(c.ClientKey); err != nil {
		return "", fmt.Errorf("oauth: invalid client key (%v): %w", err, ErrInvalidInput)
	}
	if strings.TrimSpace(clientID) == "" {
		return "", fmt.Errorf("oauth: client assertion needs a client_id: %w", ErrInvalidInput)
	}
	if strings.TrimSpace(audience) == "" {
		return "", fmt.Errorf("oauth: client assertion needs an audience: %w", ErrInvalidInput)
	}

	jti, err := randomToken()
	if err != nil {
		return "", err
	}

	header, err := assertionSegment(clientAssertionHeader{Alg: clientAssertionAlg, Typ: "JWT", Kid: c.KeyID()})
	if err != nil {
		return "", err
	}
	claims, err := assertionSegment(clientAssertionClaims{
		Iss: clientID,
		Sub: clientID,
		Aud: audience,
		JTI: jti,
		Iat: now.Unix(),
		Exp: now.Add(clientAssertionTTL).Unix(),
	})
	if err != nil {
		return "", err
	}

	signingInput := header + "." + claims
	signature, err := dpop.SignES256(c.ClientKey, signingInput)
	if err != nil {
		return "", fmt.Errorf("oauth: sign client assertion: %w", err)
	}
	return signingInput + "." + b64.EncodeToString(signature), nil
}

// addClientAuth adds client authentication to a token-endpoint form. A public
// client sends nothing extra: its client_id alone identifies it. audience is
// the issuer the request is addressed to.
func (c ClientConfig) addClientAuth(form url.Values, audience string) error {
	return c.addClientAuthAt(form, audience, time.Now())
}

// addClientAuthAt is addClientAuth at an explicit clock instant.
func (c ClientConfig) addClientAuthAt(form url.Values, audience string, now time.Time) error {
	if !c.Confidential() {
		return nil
	}
	assertion, err := c.clientAssertion(form.Get("client_id"), audience, now)
	if err != nil {
		return err
	}
	form.Set("client_assertion_type", clientAssertionType)
	form.Set("client_assertion", assertion)
	return nil
}

// assertionSegment base64url-encodes a JSON segment of the assertion JWT.
func assertionSegment(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("oauth: encode client assertion segment: %w", err)
	}
	return b64.EncodeToString(encoded), nil
}
