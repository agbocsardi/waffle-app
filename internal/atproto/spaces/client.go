// Package spaces is a wire client for the AT Protocol "space" XRPC endpoints:
// space management on the owner's PDS, delegated credentials, and space-scoped
// record and blob reads.
package spaces

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	nsidCreateSpace        = "com.atproto.simplespace.createSpace"
	nsidPutMember          = "com.atproto.simplespace.putMember"
	nsidRemoveMember       = "com.atproto.simplespace.removeMember"
	nsidListMembers        = "com.atproto.simplespace.listMembers"
	nsidDeleteSpace        = "com.atproto.simplespace.deleteSpace"
	nsidUploadBlob         = "com.atproto.repo.uploadBlob"
	nsidCreateRecord       = "com.atproto.space.createRecord"
	nsidGetDelegationToken = "com.atproto.space.getDelegationToken"
	nsidGetSpaceCredential = "com.atproto.space.getSpaceCredential"
	nsidGetRecord          = "com.atproto.space.getRecord"
	nsidListRecords        = "com.atproto.space.listRecords"
	nsidGetBlob            = "com.atproto.space.getBlob"
	spaceURIPrefix         = "at://"
	spaceURISegment        = "space"
	authorizationBearer    = "Bearer "
	authorizationSpace     = "ATPROTO-SPACE "
	spaceAudienceHeader    = "Atproto-Space-Audience"
	jsonContentType        = "application/json"
	memberListPolicyType   = "com.atproto.simplespace.defs#memberListPolicy"
	openAppAccessType      = "com.atproto.simplespace.defs#open"
)

// RequestSigner signs space-scoped HTTP requests.
type RequestSigner interface {
	Sign(*http.Request) error
}

// Client talks to PDS XRPC endpoints. Resolve maps a DID to its PDS origin.
type Client struct {
	HTTP    *http.Client
	Resolve func(ctx context.Context, did string) (string, error)
}

// Credential is a space-scoped access credential minted for one space.
// The zero value is never usable.
type Credential struct {
	space  string
	token  string
	signer RequestSigner
}

func (c Credential) validate() error {
	if c.space == "" || c.token == "" || c.signer == nil {
		return errors.New("spaces: space credential is not usable")
	}
	return nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) resolver() (func(context.Context, string) (string, error), error) {
	if c.Resolve == nil {
		return nil, errors.New("spaces: no DID resolver configured")
	}
	return c.Resolve, nil
}

// CreateSpace creates a member-list space owned by owner and returns its URI.
func (c *Client) CreateSpace(ctx context.Context, owner Account, spaceType string) (string, error) {
	if spaceType == "" {
		return "", errors.New("spaces: space type is required")
	}
	origin, err := accountOrigin(owner)
	if err != nil {
		return "", err
	}
	body := struct {
		SpaceType   string            `json:"spaceType"`
		ReadPolicy  map[string]string `json:"readPolicy"`
		WritePolicy map[string]string `json:"writePolicy"`
		AppAccess   map[string]string `json:"appAccess"`
	}{
		SpaceType:   spaceType,
		ReadPolicy:  map[string]string{"$type": memberListPolicyType},
		WritePolicy: map[string]string{"$type": memberListPolicyType},
		AppAccess:   map[string]string{"$type": openAppAccessType},
	}
	req, err := bearerJSONRequest(ctx, owner.AccessJWT, http.MethodPost, xrpcURL(origin, nsidCreateSpace, nil), body)
	if err != nil {
		return "", err
	}
	var out struct {
		URI string `json:"uri"`
	}
	if err := c.do(req, &out); err != nil {
		return "", err
	}
	if out.URI == "" {
		return "", errors.New("spaces: createSpace response is missing a uri")
	}
	return out.URI, nil
}

// PutMember grants or revokes member access to space.
func (c *Client) PutMember(ctx context.Context, owner Account, space, did string, read, write bool) error {
	if space == "" || did == "" {
		return errors.New("spaces: space and member DID are required")
	}
	origin, err := accountOrigin(owner)
	if err != nil {
		return err
	}
	body := struct {
		Space string `json:"space"`
		DID   string `json:"did"`
		Read  bool   `json:"read"`
		Write bool   `json:"write"`
	}{Space: space, DID: did, Read: read, Write: write}
	req, err := bearerJSONRequest(ctx, owner.AccessJWT, http.MethodPost, xrpcURL(origin, nsidPutMember, nil), body)
	if err != nil {
		return err
	}
	return c.do(req, nil)
}

// RemoveMember revokes a DID's membership of space.
func (c *Client) RemoveMember(ctx context.Context, owner Account, space, did string) error {
	if space == "" || did == "" {
		return errors.New("spaces: space and member DID are required")
	}
	origin, err := accountOrigin(owner)
	if err != nil {
		return err
	}
	body := struct {
		Space string `json:"space"`
		DID   string `json:"did"`
	}{Space: space, DID: did}
	req, err := bearerJSONRequest(ctx, owner.AccessJWT, http.MethodPost, xrpcURL(origin, nsidRemoveMember, nil), body)
	if err != nil {
		return err
	}
	return c.do(req, nil)
}

// ListMembers lists one page of space members, returning the next cursor.
func (c *Client) ListMembers(ctx context.Context, owner Account, space, cursor string) ([]Member, string, error) {
	if space == "" {
		return nil, "", errors.New("spaces: space is required")
	}
	origin, err := accountOrigin(owner)
	if err != nil {
		return nil, "", err
	}
	query := url.Values{"space": {space}}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	req, err := bearerJSONRequest(ctx, owner.AccessJWT, http.MethodGet, xrpcURL(origin, nsidListMembers, query), nil)
	if err != nil {
		return nil, "", err
	}
	var out struct {
		Members []Member `json:"members"`
		Cursor  string   `json:"cursor"`
	}
	if err := c.do(req, &out); err != nil {
		return nil, "", err
	}
	return out.Members, out.Cursor, nil
}

// DeleteSpace deletes a space owned by owner.
func (c *Client) DeleteSpace(ctx context.Context, owner Account, space string) error {
	if space == "" {
		return errors.New("spaces: space is required")
	}
	origin, err := accountOrigin(owner)
	if err != nil {
		return err
	}
	body := struct {
		Space string `json:"space"`
	}{Space: space}
	req, err := bearerJSONRequest(ctx, owner.AccessJWT, http.MethodPost, xrpcURL(origin, nsidDeleteSpace, nil), body)
	if err != nil {
		return err
	}
	return c.do(req, nil)
}

// UploadBlob uploads body to the account's PDS and returns the blob reference.
// A negative size leaves the request length unknown.
func (c *Client) UploadBlob(ctx context.Context, author Account, mime string, body io.Reader, size int64) (BlobRef, error) {
	if body == nil {
		return BlobRef{}, errors.New("spaces: blob body is required")
	}
	if mime == "" {
		return BlobRef{}, errors.New("spaces: blob MIME type is required")
	}
	origin, err := accountOrigin(author)
	if err != nil {
		return BlobRef{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, xrpcURL(origin, nsidUploadBlob, nil), body)
	if err != nil {
		return BlobRef{}, fmt.Errorf("spaces: build upload request: %w", err)
	}
	req.Header.Set("Authorization", authorizationBearer+author.AccessJWT)
	req.Header.Set("Content-Type", mime)
	if size >= 0 {
		req.ContentLength = size
	}
	var out struct {
		Blob BlobRef `json:"blob"`
	}
	if err := c.do(req, &out); err != nil {
		return BlobRef{}, err
	}
	if out.Blob.Ref.Link == "" {
		return BlobRef{}, errors.New("spaces: uploadBlob response is missing a blob reference")
	}
	return out.Blob, nil
}

// CreateRecord writes record into space on behalf of author.
func (c *Client) CreateRecord(ctx context.Context, author Account, space, collection, rkey string, record any) (RecordRef, error) {
	if space == "" || collection == "" {
		return RecordRef{}, errors.New("spaces: space and collection are required")
	}
	if record == nil {
		return RecordRef{}, errors.New("spaces: record is required")
	}
	origin, err := accountOrigin(author)
	if err != nil {
		return RecordRef{}, err
	}
	body := struct {
		Space      string `json:"space"`
		Repo       string `json:"repo"`
		Collection string `json:"collection"`
		RKey       string `json:"rkey,omitempty"`
		Record     any    `json:"record"`
	}{Space: space, Repo: author.DID, Collection: collection, RKey: rkey, Record: record}
	req, err := bearerJSONRequest(ctx, author.AccessJWT, http.MethodPost, xrpcURL(origin, nsidCreateRecord, nil), body)
	if err != nil {
		return RecordRef{}, err
	}
	var out struct {
		URI string `json:"uri"`
		CID string `json:"cid"`
	}
	if err := c.do(req, &out); err != nil {
		return RecordRef{}, err
	}
	if out.URI == "" || out.CID == "" {
		return RecordRef{}, errors.New("spaces: createRecord response is missing a record reference")
	}
	return RecordRef{URI: out.URI, CID: out.CID}, nil
}

// GetSpaceCredential exchanges a delegation token for a space credential. On
// any failure the returned Credential is the zero value and unusable.
func (c *Client) GetSpaceCredential(ctx context.Context, viewer Account, space string, signer RequestSigner) (Credential, error) {
	if signer == nil {
		return Credential{}, errors.New("spaces: request signer is required")
	}
	ownerDID, err := spaceOwnerDID(space)
	if err != nil {
		return Credential{}, err
	}
	origin, err := accountOrigin(viewer)
	if err != nil {
		return Credential{}, err
	}
	resolve, err := c.resolver()
	if err != nil {
		return Credential{}, err
	}

	query := url.Values{"space": {space}}
	req, err := bearerJSONRequest(ctx, viewer.AccessJWT, http.MethodGet, xrpcURL(origin, nsidGetDelegationToken, query), nil)
	if err != nil {
		return Credential{}, err
	}
	var delegation struct {
		Token string `json:"token"`
	}
	if err := c.do(req, &delegation); err != nil {
		return Credential{}, err
	}
	if delegation.Token == "" {
		return Credential{}, errors.New("spaces: delegation token is empty")
	}

	spaceHostRaw, err := resolve(ctx, ownerDID)
	if err != nil {
		return Credential{}, fmt.Errorf("spaces: resolve space host %s: %w", ownerDID, err)
	}
	spaceHost, err := httpsOrigin(spaceHostRaw, "space host PDS")
	if err != nil {
		return Credential{}, err
	}

	body := struct {
		Space string `json:"space"`
	}{Space: space}
	req, err = jsonRequest(ctx, http.MethodPost, xrpcURL(spaceHost, nsidGetSpaceCredential, nil), body)
	if err != nil {
		return Credential{}, err
	}
	req.Header.Set("Authorization", authorizationBearer+delegation.Token)
	if err := signer.Sign(req); err != nil {
		return Credential{}, fmt.Errorf("spaces: sign space credential request: %w", err)
	}
	var out struct {
		Credential string `json:"credential"`
	}
	if err := c.do(req, &out); err != nil {
		return Credential{}, err
	}
	if out.Credential == "" {
		return Credential{}, errors.New("spaces: space credential is empty")
	}
	return Credential{space: space, token: out.Credential, signer: signer}, nil
}

// GetRecord reads one record from a space and decodes its value into out.
func (c *Client) GetRecord(ctx context.Context, cred Credential, repoDID, collection, rkey string, out any) (RecordRef, error) {
	if collection == "" || rkey == "" {
		return RecordRef{}, errors.New("spaces: collection and record key are required")
	}
	req, err := c.spaceRequest(ctx, cred, http.MethodGet, nsidGetRecord, repoDID, url.Values{
		"collection": {collection},
		"rkey":       {rkey},
	})
	if err != nil {
		return RecordRef{}, err
	}
	var resp struct {
		URI   string          `json:"uri"`
		CID   string          `json:"cid"`
		Value json.RawMessage `json:"value"`
	}
	if err := c.do(req, &resp); err != nil {
		return RecordRef{}, err
	}
	if out != nil && len(resp.Value) > 0 && string(resp.Value) != "null" {
		if err := json.Unmarshal(resp.Value, out); err != nil {
			return RecordRef{}, fmt.Errorf("spaces: decode record value: %w", err)
		}
	}
	return RecordRef{URI: resp.URI, CID: resp.CID}, nil
}

// ListRecords lists one page of records in a space, returning the next cursor.
func (c *Client) ListRecords(ctx context.Context, cred Credential, repoDID, collection, cursor string) ([]Record, string, error) {
	query := url.Values{}
	if collection != "" {
		query.Set("collection", collection)
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	req, err := c.spaceRequest(ctx, cred, http.MethodGet, nsidListRecords, repoDID, query)
	if err != nil {
		return nil, "", err
	}
	var resp struct {
		Records []struct {
			URI        string          `json:"uri"`
			CID        string          `json:"cid"`
			Collection string          `json:"collection"`
			RKey       string          `json:"rkey"`
			Value      json.RawMessage `json:"value"`
		} `json:"records"`
		Cursor string `json:"cursor"`
	}
	if err := c.do(req, &resp); err != nil {
		return nil, "", err
	}
	records := make([]Record, 0, len(resp.Records))
	for _, item := range resp.Records {
		record := Record{
			Collection: item.Collection,
			RKey:       item.RKey,
			CID:        item.CID,
			Value:      item.Value,
		}
		if record.Collection == "" || record.RKey == "" {
			collection, rkey := recordPathFromURI(item.URI)
			if record.Collection == "" {
				record.Collection = collection
			}
			if record.RKey == "" {
				record.RKey = rkey
			}
		}
		records = append(records, record)
	}
	return records, resp.Cursor, nil
}

// GetBlob opens a space blob. It never sends a Range header and always asks
// for the whole blob.
func (c *Client) GetBlob(ctx context.Context, cred Credential, repoDID, cid string) (io.ReadCloser, int64, error) {
	if cid == "" {
		return nil, 0, errors.New("spaces: blob CID is required")
	}
	req, err := c.spaceRequest(ctx, cred, http.MethodGet, nsidGetBlob, repoDID, url.Values{"cid": {cid}})
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, 0, ctxErr
		}
		return nil, 0, fmt.Errorf("spaces: get blob: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		err := readXRPCError(resp)
		resp.Body.Close()
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

func (c *Client) spaceRequest(ctx context.Context, cred Credential, method, nsid, repoDID string, query url.Values) (*http.Request, error) {
	if err := cred.validate(); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(repoDID, "did:") {
		return nil, fmt.Errorf("spaces: invalid repo DID %q", repoDID)
	}
	resolve, err := c.resolver()
	if err != nil {
		return nil, err
	}
	rawOrigin, err := resolve(ctx, repoDID)
	if err != nil {
		return nil, fmt.Errorf("spaces: resolve repo PDS %s: %w", repoDID, err)
	}
	origin, err := httpsOrigin(rawOrigin, "repo PDS")
	if err != nil {
		return nil, err
	}
	full := url.Values{"space": {cred.space}, "repo": {repoDID}}
	for key, values := range query {
		full[key] = values
	}
	req, err := http.NewRequestWithContext(ctx, method, xrpcURL(origin, nsid, full), nil)
	if err != nil {
		return nil, fmt.Errorf("spaces: build space request: %w", err)
	}
	req.Header.Set("Authorization", authorizationSpace+cred.token)
	req.Header.Set(spaceAudienceHeader, repoDID)
	if err := cred.signer.Sign(req); err != nil {
		return nil, fmt.Errorf("spaces: sign space request: %w", err)
	}
	return req, nil
}

func (c *Client) do(req *http.Request, out any) error {
	resp, err := c.httpClient().Do(req)
	if err != nil {
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("spaces: %s %s: %w", req.Method, req.URL.Redacted(), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readXRPCError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
		return nil
	}
	const maxJSONResponseBytes = 8 << 20
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes)).Decode(out); err != nil {
		return fmt.Errorf("spaces: decode %s response: %w", req.URL.Path, err)
	}
	return nil
}

func bearerJSONRequest(ctx context.Context, token, method, endpoint string, body any) (*http.Request, error) {
	req, err := jsonRequest(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", authorizationBearer+token)
	return req, nil
}

func jsonRequest(ctx context.Context, method, endpoint string, body any) (*http.Request, error) {
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("spaces: encode request body: %w", err)
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, payload)
	if err != nil {
		return nil, fmt.Errorf("spaces: build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", jsonContentType)
	}
	return req, nil
}

func xrpcURL(origin, nsid string, query url.Values) string {
	endpoint := origin + "/xrpc/" + nsid
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	return endpoint
}

func accountOrigin(account Account) (string, error) {
	if !strings.HasPrefix(account.DID, "did:") {
		return "", fmt.Errorf("spaces: invalid account DID %q", account.DID)
	}
	if account.AccessJWT == "" {
		return "", errors.New("spaces: account access token is required")
	}
	return httpsOrigin(account.PDS, "PDS endpoint")
}

// httpsOrigin validates raw as a bare https origin and returns it without a
// trailing slash.
func httpsOrigin(raw, label string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("spaces: %s is required", label)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("spaces: parse %s: %w", label, err)
	}
	switch {
	case u.Scheme != "https":
		return "", fmt.Errorf("spaces: %s must use https", label)
	case u.Host == "":
		return "", fmt.Errorf("spaces: %s must include a host", label)
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return "", fmt.Errorf("spaces: %s must be a bare origin", label)
	case u.Path != "" && u.Path != "/":
		return "", fmt.Errorf("spaces: %s must not include a path", label)
	}
	return "https://" + u.Host, nil
}

// spaceOwnerDID extracts the owner DID from at://<did>/space/<type>/<key>.
func spaceOwnerDID(space string) (string, error) {
	if !strings.HasPrefix(space, spaceURIPrefix) {
		return "", fmt.Errorf("spaces: invalid space URI %q", space)
	}
	parts := strings.Split(strings.TrimPrefix(space, spaceURIPrefix), "/")
	if len(parts) < 4 || parts[1] != spaceURISegment || parts[2] == "" || parts[3] == "" {
		return "", fmt.Errorf("spaces: invalid space URI %q", space)
	}
	if !strings.HasPrefix(parts[0], "did:") {
		return "", fmt.Errorf("spaces: invalid space owner DID %q", parts[0])
	}
	return parts[0], nil
}

// recordPathFromURI recovers collection and record key from a record URI.
func recordPathFromURI(uri string) (string, string) {
	if !strings.HasPrefix(uri, spaceURIPrefix) {
		return "", ""
	}
	parts := strings.Split(strings.TrimPrefix(uri, spaceURIPrefix), "/")
	if len(parts) < 3 {
		return "", ""
	}
	if parts[1] == spaceURISegment {
		if len(parts) < 5 {
			return "", ""
		}
		return parts[len(parts)-2], parts[len(parts)-1]
	}
	return parts[1], parts[2]
}
