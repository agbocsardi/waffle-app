// Package browser binds the public web OAuth flow and private space transfers
// to one tab. The worker serializes all operations, including token rotation.
package browser

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
	"github.com/agbocsardi/waffle-app/core/atproto/httpsig"
	"github.com/agbocsardi/waffle-app/core/atproto/identity"
	"github.com/agbocsardi/waffle-app/core/atproto/oauth"
	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

type Client struct {
	auth               oauth.Client
	pds                spaces.Client
	clientID, redirect string
	tokens             oauth.TokenSet
	acct               spaces.Account
	reader             spaces.Credential
}

type Pending struct {
	State   string
	Expires time.Time
	Login   oauth.StoredState
	Key     []byte
}

// Go's fetch transport follows redirects internally unless explicitly disabled.
// A zero-value Transport selects fetch on js/wasm (no custom TCP dialer).
type fetch struct{ transport http.Transport }

func (f *fetch) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.User != nil {
		return nil, oauth.ErrInvalidInput
	}
	req = req.Clone(req.Context())
	req.Header.Set("js.fetch:redirect", "error")
	req.Header.Set("js.fetch:credentials", "omit")
	return f.transport.RoundTrip(req)
}

func New(origin string) (*Client, error) {
	return NewWithScope(origin, "")
}

// NewWithScope configures a browser OAuth client with an explicit scope string
// (empty selects oauth.ScopeDefault).
func NewWithScope(origin, scope string) (*Client, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || origin != u.Scheme+"://"+u.Host {
		return nil, oauth.ErrInvalidInput
	}
	config := oauth.ClientConfig{PublicURL: origin, Scope: scope}
	if u.Scheme == "http" && u.Hostname() == "127.0.0.1" {
		config = oauth.ClientConfig{LoopbackAddr: u.Host, Scope: scope}
	} else if u.Scheme != "https" || u.Port() != "" {
		return nil, oauth.ErrInvalidInput
	}
	doc, err := config.MetadataDocument()
	if err != nil {
		return nil, err
	}
	var meta struct {
		ID        string   `json:"client_id"`
		Redirects []string `json:"redirect_uris"`
	}
	if err := json.Unmarshal(doc, &meta); err != nil {
		return nil, err
	}
	h := &http.Client{Transport: &fetch{}, Timeout: 60 * time.Second}
	resolver, err := identity.NewResolver(h, "https://plc.directory")
	if err != nil {
		return nil, err
	}
	// Browsers cannot issue raw DNS requests. Use the existing HTTPS
	// handle path or an explicit provider URL for DNS-only accounts.
	auth := oauth.Client{HTTP: h, ResolveDID: resolver.PDSEndpoint, Config: config, LookupTXT: func(context.Context, string) ([]string, error) { return nil, nil }}
	return &Client{auth: auth, pds: spaces.Client{HTTP: h, Resolve: resolver.PDSEndpoint}, clientID: meta.ID, redirect: meta.Redirects[0]}, nil
}

func (c *Client) Metadata() ([]byte, error) { return c.auth.Config.MetadataDocument() }

type Login struct {
	URL     string
	Pending Pending
}

func (c *Client) Start(ctx context.Context, input string) (Login, error) {
	a, err := c.auth.Start(ctx, input)
	if err != nil {
		return Login{}, err
	}
	key, err := dpop.MarshalKey(a.DPoPKey)
	if err != nil {
		return Login{}, err
	}
	return Login{URL: a.AuthorizeURL, Pending: Pending{State: a.State, Key: key, Expires: time.Now().Add(10 * time.Minute), Login: oauth.StoredState{
		ClientID: a.ClientID, Issuer: a.Issuer, ExpectedDID: a.ExpectedDID, PDSURL: a.PDSURL, RedirectURI: a.RedirectURI, PKCEVerifier: a.PKCEVerifier, DPoPNonce: a.DPoPNonce,
	}}}, nil
}

func (c *Client) Complete(ctx context.Context, p Pending, raw string) (string, error) {
	if p.Login.ClientID != c.clientID || p.Login.RedirectURI != c.redirect || !time.Now().Before(p.Expires) {
		return "", oauth.ErrInvalidInput
	}
	cb, err := oauth.ParseCallback(raw, c.redirect)
	if err != nil {
		return "", err
	}
	if subtle.ConstantTimeCompare([]byte(cb.State), []byte(p.State)) != 1 {
		return "", oauth.ErrMixUp
	}
	p.Login.DPoPKey, err = dpop.ParseKey(p.Key)
	if err != nil {
		return "", err
	}
	tok, err := c.auth.Exchange(ctx, cb, p.Login)
	if err != nil {
		return "", err
	}
	c.reader = spaces.Credential{}
	return tok.DID, c.setSession(tok)
}

func (c *Client) setSession(tok oauth.TokenSet) error {
	prover, err := dpop.NewProver(tok.DPoPKey)
	if err != nil {
		return err
	}
	prover.SetNonce(tok.Issuer, tok.DPoPNonce)
	c.tokens = tok
	c.acct = spaces.Account{DID: tok.DID, PDS: tok.PDSURL, AccessJWT: tok.AccessToken, DPoP: prover}
	return nil
}

func (c *Client) Authorize(ctx context.Context, did string) error {
	t := c.tokens
	if did == "" || t.DID != did {
		return oauth.ErrReauthRequired
	}
	if t.ExpiresAt.IsZero() || time.Now().Add(20*time.Second).Before(t.ExpiresAt) {
		return nil
	}
	next, err := c.auth.Refresh(ctx, t.DID, t.Issuer, c.clientID, t.RefreshToken, t.DPoPKey, c.acct.DPoP.Nonce(t.Issuer))
	if err != nil {
		return err
	}
	return c.setSession(next)
}

// Logout revokes the active session's refresh token at the authorization server
// (best-effort) and wipes the in-memory tokens and DPoP key.
func (c *Client) Logout(ctx context.Context) error {
	t := c.tokens
	var nonce string
	if c.acct.DPoP != nil {
		nonce = c.acct.DPoP.Nonce(t.Issuer)
	}
	c.tokens = oauth.TokenSet{}
	c.acct = spaces.Account{}
	c.reader = spaces.Credential{}
	if t.DID == "" || t.Issuer == "" || t.RefreshToken == "" || t.DPoPKey == nil {
		return nil
	}
	return c.auth.Revoke(ctx, t.DID, t.Issuer, c.clientID, t.RefreshToken, t.DPoPKey, nonce)
}

func (c *Client) CreateSpace(ctx context.Context) (string, error) {
	return c.pds.CreateSpace(ctx, c.acct, waffle.SpaceType)
}

func (c *Client) Upload(ctx context.Context, r waffle.VideoRecord, i int, sealed []byte) error {
	ref, err := r.PartRef(i)
	if err != nil {
		return err
	}
	if err = waffle.VerifyBlob(ref, sealed); err != nil {
		return err
	}
	got, err := c.pds.UploadBlob(ctx, c.acct, ref.MimeType, bytes.NewReader(sealed), ref.Size)
	if err != nil {
		return err
	}
	return checkReceipt(ref, got)
}

func checkReceipt(want, got spaces.BlobRef) error {
	if want != got {
		return errors.New("PDS returned a different blob")
	}
	return nil
}

func (c *Client) Publish(ctx context.Context, space, rkey string, r waffle.VideoRecord) error {
	if _, err := r.PartRef(-1); err != nil {
		return err
	}
	if rkey == "" {
		return oauth.ErrInvalidInput
	}
	_, err := c.pds.CreateRecord(ctx, c.acct, space, waffle.CollectionVideo, rkey, r)
	// A lost response can leave the record already attached on retry.
	if err != nil && c.Read(ctx, space, rkey, r) == nil {
		return nil
	}
	return err
}

// Read pins the remote record to the saved draft, including timing and order.
// A different record cannot direct subsequent reads at arbitrary blobs.
func (c *Client) Read(ctx context.Context, space, rkey string, expected waffle.VideoRecord) error {
	key, err := dpop.GenerateKey()
	if err != nil {
		return err
	}
	signer, err := httpsig.NewSigner(key)
	if err != nil {
		return err
	}
	cred, err := c.pds.GetSpaceCredential(ctx, c.acct, space, signer)
	if err != nil {
		return err
	}
	var got waffle.VideoRecord
	if _, err = c.pds.GetRecord(ctx, cred, c.acct.DID, waffle.CollectionVideo, rkey, &got); err != nil {
		return err
	}
	if _, err = got.PartRef(-1); err != nil {
		return err
	}
	if !reflect.DeepEqual(got, expected) {
		return errors.New("PDS record differs from this recording")
	}
	c.reader = cred
	return nil
}

func (c *Client) Download(ctx context.Context, r waffle.VideoRecord, key []byte, i int, offline bool) ([]byte, error) {
	ref, err := r.PartRef(i)
	if err != nil {
		return nil, err
	}
	body, _, err := c.pds.GetBlob(ctx, c.reader, c.acct.DID, ref.Ref.Link)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	sealed, err := io.ReadAll(io.LimitReader(body, ref.Size+1))
	if err != nil {
		return nil, err
	}
	return verifiedDownload(r, key, i, sealed, offline)
}

// Even the offline path must authenticate before replacing cached ciphertext.
func verifiedDownload(r waffle.VideoRecord, key []byte, i int, sealed []byte, offline bool) ([]byte, error) {
	plain, err := r.OpenPart(key, i, sealed)
	if err != nil {
		return nil, err
	}
	if offline {
		return sealed, nil
	}
	return plain, nil
}
