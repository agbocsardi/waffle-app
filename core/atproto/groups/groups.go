// Package groups implements a stdlib-only wire client for an atgrp group host.
//
// Every mutating call is a two-step exchange. A user's PDS issues a short-lived
// service-auth token addressed to the group host, and the group host trades
// that token (plus a DPoP proof from an ephemeral key) for a group-scoped
// access token and the DPoP prover that token is bound to. Group-owned Spaces
// are then written through the group identity, not the user's PDS.
package groups

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
)

const (
	nsidDescribeServer = "com.atproto.server.describeServer"
	nsidServiceAuth    = "com.atproto.server.getServiceAuth"
	nsidGroupAuth      = "org.atgrp.internal.getGroupAuth"
	nsidGetGroup       = "org.atgrp.internal.getGroup"
	nsidCreateGroup    = "org.atgrp.internal.createGroup"
	nsidRequestJoin    = "org.atgrp.requestJoin"
	nsidLeaveGroup     = "org.atgrp.leaveGroup"
	nsidCreateSpace    = "com.atproto.space.createSpace"
	nsidDeleteSpace    = "com.atproto.space.deleteSpace"
	nsidPutRecord      = "com.atproto.space.putRecord"
	nsidDeleteRecord   = "com.atproto.space.deleteRecord"

	spaceURIPrefix       = "at:space/"
	membersSpaceType     = "org.atgrp.members"
	membershipCollection = "org.atgrp.membership"
	membershipType       = "org.atgrp.membership"
	policyType           = "org.atgrp.policy"
	spaceKeySelf         = "self"
	roleMember           = "member"
	joinPolicyApproval   = "approval"
	revokePath           = "/oauth/revoke"
	contentTypeJSON      = "application/json"
	contentTypeForm      = "application/x-www-form-urlencoded"

	serviceAuthLifetime = 60 * time.Second
	revokeTimeout       = 5 * time.Second
	maxResponseBytes    = 8 << 20
	maxErrorBody        = 64 << 10
)

// XRPCCaller is the subset of *spaces.Client this package uses to make
// account-authenticated calls to a user's PDS or a group host.
type XRPCCaller interface {
	XRPC(ctx context.Context, acct spaces.Account, method, nsid string, query url.Values, body, out any) error
}

// Client talks to one atgrp group host on behalf of signed-in ATProto accounts.
// HTTP and Spaces are required; there is no implicit fallback to
// http.DefaultClient.
type Client struct {
	HTTP   *http.Client
	Spaces XRPCCaller
	Host   string
	now    func() time.Time

	mu        sync.Mutex
	desc      Description
	lastTIDUs int64
	clockID   uint16
	clockInit bool
}

// currentTime returns the client's clock, defaulting to time.Now.
func (c *Client) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

// Description holds the group host's DID and group handle domains.
type Description struct {
	DID     string
	Domains []string
}

// Group describes a newly created group and its built-in spaces.
type Group struct {
	DID          string
	MembersSpace string
	MetaSpace    string
}

// GroupInfo summarizes a group as returned by org.atgrp.internal.getGroup.
type GroupInfo struct {
	DID         string   `json:"did"`
	Handle      string   `json:"handle"`
	DisplayName string   `json:"displayName"`
	MemberCount int      `json:"memberCount"`
	ViewerRoles []string `json:"viewerRoles"`
	Spaces      []string `json:"spaces"`
}

// DescribeHost returns the group host's DID and handle domains, caching a
// validated answer. Failures are never cached.
func (c *Client) DescribeHost(ctx context.Context) (Description, error) {
	if _, err := c.endpoint(); err != nil {
		return Description{}, err
	}
	c.mu.Lock()
	cached := c.desc
	c.mu.Unlock()
	if cached.DID != "" {
		cached.Domains = slices.Clone(cached.Domains)
		return cached, nil
	}
	desc, err := c.fetchDescription(ctx)
	if err != nil {
		return Description{}, err
	}
	// A host without a group handle domain cannot create groups. Only a
	// complete, validated description is cached.
	if len(desc.Domains) == 0 || len(desc.Domains[0]) < 2 || !strings.HasPrefix(desc.Domains[0], ".") {
		return Description{}, errors.New("groups: group host reported no usable user domains")
	}
	c.mu.Lock()
	c.desc = desc
	c.mu.Unlock()
	desc.Domains = slices.Clone(desc.Domains)
	return desc, nil
}

// fetchDescription reads and validates the host's describeServer answer,
// requiring only a valid host DID. Group-host operations that address a space
// or group by DID (GetGroup, AdmitMember, ...) work against plain PDSes too and
// must not require group handle domains.
func (c *Client) fetchDescription(ctx context.Context) (Description, error) {
	origin, err := c.endpoint()
	if err != nil {
		return Description{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/xrpc/"+nsidDescribeServer, nil)
	if err != nil {
		return Description{}, fmt.Errorf("groups: build describeServer request: %w", err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Description{}, ctxErr
		}
		return Description{}, fmt.Errorf("groups: describe host %s: %w", origin, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		err := spaces.ErrorFromResponse(resp)
		resp.Body.Close()
		return Description{}, err
	}
	var out struct {
		DID                  string   `json:"did"`
		AvailableUserDomains []string `json:"availableUserDomains"`
	}
	if err := decodeResponse(resp, &out); err != nil {
		return Description{}, err
	}
	if err := validateDID("group host DID", out.DID); err != nil {
		return Description{}, err
	}
	return Description{DID: out.DID, Domains: slices.Clone(out.AvailableUserDomains)}, nil
}

// CreateGroup creates an approval-join group on the host and returns its DID
// and built-in spaces.
func (c *Client) CreateGroup(ctx context.Context, user spaces.Account, handle, displayName string) (Group, error) {
	if strings.TrimSpace(handle) == "" {
		return Group{}, errors.New("groups: a group handle is required")
	}
	acct, err := c.serviceAccount(ctx, user, nsidCreateGroup)
	if err != nil {
		return Group{}, err
	}
	body := struct {
		Handle      string `json:"handle"`
		DisplayName string `json:"displayName"`
		JoinPolicy  string `json:"joinPolicy"`
	}{Handle: handle, DisplayName: displayName, JoinPolicy: joinPolicyApproval}
	var out struct {
		DID     string `json:"did"`
		Members string `json:"members"`
		Meta    string `json:"meta"`
	}
	if err := c.Spaces.XRPC(ctx, acct, http.MethodPost, nsidCreateGroup, nil, body, &out); err != nil {
		return Group{}, err
	}
	if err := validateDID("created group DID", out.DID); err != nil {
		return Group{}, err
	}
	return Group{DID: out.DID, MembersSpace: out.Members, MetaSpace: out.Meta}, nil
}

// CreateSpace creates a group-owned space of spaceType with a fresh TID space
// key and returns its URI. The returned URI is verified against the URI the
// group auth was bound to.
func (c *Client) CreateSpace(ctx context.Context, user spaces.Account, groupDID, spaceType string) (string, error) {
	if _, err := c.endpoint(); err != nil {
		return "", err
	}
	if err := validateDID("group DID", groupDID); err != nil {
		return "", err
	}
	if err := validateSegment("space type", spaceType); err != nil {
		return "", err
	}
	skey, err := c.nextTID()
	if err != nil {
		return "", err
	}
	expected := spaceURI(groupDID, spaceType, skey)
	acct, revoke, err := c.groupAuth(ctx, user, groupDID, expected)
	if err != nil {
		return "", err
	}
	defer revoke()

	grant := struct {
		Role  string `json:"role"`
		Read  bool   `json:"read"`
		Write bool   `json:"write"`
	}{Role: roleMember, Read: true, Write: true}
	body := struct {
		SpaceType string `json:"spaceType"`
		SKey      string `json:"skey"`
		Policy    struct {
			Type       string `json:"$type"`
			Grants     []any  `json:"grants"`
			PublicRead bool   `json:"publicRead"`
		} `json:"policy"`
	}{SpaceType: spaceType, SKey: skey}
	body.Policy.Type = policyType
	body.Policy.Grants = []any{grant}
	body.Policy.PublicRead = false

	var out struct {
		Space string `json:"space"`
	}
	if err := c.Spaces.XRPC(ctx, acct, http.MethodPost, nsidCreateSpace, nil, body, &out); err != nil {
		return "", err
	}
	got, ok := canonicalGroupSpaceURI(out.Space)
	if !ok || got != expected {
		return "", fmt.Errorf("groups: createSpace returned space %q, want %q", out.Space, expected)
	}
	return expected, nil
}

// DeleteSpace deletes a group-owned space.
func (c *Client) DeleteSpace(ctx context.Context, user spaces.Account, groupDID, space string) error {
	if err := validateDID("group DID", groupDID); err != nil {
		return err
	}
	acct, revoke, err := c.groupAuth(ctx, user, groupDID, space)
	if err != nil {
		return err
	}
	defer revoke()

	body := struct {
		Space string `json:"space"`
	}{Space: space}
	return c.Spaces.XRPC(ctx, acct, http.MethodPost, nsidDeleteSpace, nil, body, nil)
}

// RequestJoin asks to join a group. The group's join policy decides whether the
// request is queued for an admin or granted outright.
func (c *Client) RequestJoin(ctx context.Context, user spaces.Account, groupDID string) error {
	if err := validateDID("group DID", groupDID); err != nil {
		return err
	}
	acct, err := c.serviceAccount(ctx, user, nsidRequestJoin)
	if err != nil {
		return err
	}
	body := struct {
		Group string `json:"group"`
	}{Group: groupDID}
	return c.Spaces.XRPC(ctx, acct, http.MethodPost, nsidRequestJoin, nil, body, nil)
}

// AdmitMember writes a membership record for memberDID into the group's members
// space.
func (c *Client) AdmitMember(ctx context.Context, user spaces.Account, groupDID, memberDID string) error {
	if err := validateDID("group DID", groupDID); err != nil {
		return err
	}
	if err := validateDID("member DID", memberDID); err != nil {
		return err
	}
	membersSpace := spaceURI(groupDID, membersSpaceType, spaceKeySelf)
	acct, revoke, err := c.groupAuth(ctx, user, groupDID, membersSpace)
	if err != nil {
		return err
	}
	defer revoke()

	record := struct {
		Type      string   `json:"$type"`
		Roles     []string `json:"roles"`
		CreatedAt string   `json:"createdAt"`
	}{
		Type:      membershipType,
		Roles:     []string{roleMember},
		CreatedAt: c.currentTime().Format(time.RFC3339),
	}
	body := struct {
		Repo       string `json:"repo"`
		Space      string `json:"space"`
		Collection string `json:"collection"`
		RKey       string `json:"rkey"`
		Record     any    `json:"record"`
	}{Repo: groupDID, Space: membersSpace, Collection: membershipCollection, RKey: memberDID, Record: record}
	return c.Spaces.XRPC(ctx, acct, http.MethodPost, nsidPutRecord, nil, body, nil)
}

// EjectMember removes a member's membership record from the group's members
// space.
func (c *Client) EjectMember(ctx context.Context, user spaces.Account, groupDID, memberDID string) error {
	if err := validateDID("group DID", groupDID); err != nil {
		return err
	}
	if err := validateDID("member DID", memberDID); err != nil {
		return err
	}
	membersSpace := spaceURI(groupDID, membersSpaceType, spaceKeySelf)
	acct, revoke, err := c.groupAuth(ctx, user, groupDID, membersSpace)
	if err != nil {
		return err
	}
	defer revoke()

	body := struct {
		Repo       string `json:"repo"`
		Space      string `json:"space"`
		Collection string `json:"collection"`
		RKey       string `json:"rkey"`
	}{Repo: groupDID, Space: membersSpace, Collection: membershipCollection, RKey: memberDID}
	return c.Spaces.XRPC(ctx, acct, http.MethodPost, nsidDeleteRecord, nil, body, nil)
}

// LeaveGroup removes the signed-in user from a group.
func (c *Client) LeaveGroup(ctx context.Context, user spaces.Account, groupDID string) error {
	if err := validateDID("group DID", groupDID); err != nil {
		return err
	}
	acct, err := c.serviceAccount(ctx, user, nsidLeaveGroup)
	if err != nil {
		return err
	}
	body := struct {
		Group string `json:"group"`
	}{Group: groupDID}
	return c.Spaces.XRPC(ctx, acct, http.MethodPost, nsidLeaveGroup, nil, body, nil)
}

// GetGroup reads a group's summary as seen by user.
func (c *Client) GetGroup(ctx context.Context, user spaces.Account, groupDID string) (GroupInfo, error) {
	if err := validateDID("group DID", groupDID); err != nil {
		return GroupInfo{}, err
	}
	acct, err := c.serviceAccount(ctx, user, nsidGetGroup)
	if err != nil {
		return GroupInfo{}, err
	}
	var out GroupInfo
	if err := c.Spaces.XRPC(ctx, acct, http.MethodGet, nsidGetGroup, url.Values{"group": {groupDID}}, nil, &out); err != nil {
		return GroupInfo{}, err
	}
	return out, nil
}

// endpoint validates the client and returns the group host as a bare origin.
func (c *Client) endpoint() (string, error) {
	if c == nil {
		return "", errors.New("groups: nil client")
	}
	if c.HTTP == nil {
		return "", errors.New("groups: an http client is required")
	}
	if c.Spaces == nil {
		return "", errors.New("groups: an xrpc client is required")
	}
	return hostOrigin(c.Host)
}

// serviceAuth asks user's PDS for a short-lived token addressed to this group
// host for one lexicon method.
func (c *Client) serviceAuth(ctx context.Context, user spaces.Account, lxm string) (string, error) {
	c.mu.Lock()
	desc := c.desc
	c.mu.Unlock()
	if desc.DID == "" {
		// A plain PDS is not a group host and may omit group handle domains;
		// its DID is still the right service-auth audience for probing group
		// endpoints (which answer not-found for non-groups).
		var err error
		desc, err = c.fetchDescription(ctx)
		if err != nil {
			return "", err
		}
	}
	query := url.Values{
		"aud": {desc.DID},
		"lxm": {lxm},
		"exp": {strconv.FormatInt(c.currentTime().Add(serviceAuthLifetime).Unix(), 10)},
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := c.Spaces.XRPC(ctx, user, http.MethodGet, nsidServiceAuth, query, nil, &out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", errors.New("groups: service auth token is empty")
	}
	return out.Token, nil
}

// serviceAccount exchanges a service-auth token for an account whose bearer
// token is addressed to this group host.
func (c *Client) serviceAccount(ctx context.Context, user spaces.Account, lxm string) (spaces.Account, error) {
	origin, err := c.endpoint()
	if err != nil {
		return spaces.Account{}, err
	}
	if err := validateDID("user DID", user.DID); err != nil {
		return spaces.Account{}, err
	}
	token, err := c.serviceAuth(ctx, user, lxm)
	if err != nil {
		return spaces.Account{}, err
	}
	return spaces.Account{DID: user.DID, PDS: origin, AccessJWT: token}, nil
}

// groupAuth trades a service-auth token for a group-scoped access token bound to
// a fresh ephemeral DPoP key. The returned prover is the same instance that
// answered the nonce challenge, so the group XRPC calls that follow reuse the
// nonce the host handed out here. Callers must always revoke the token.
func (c *Client) groupAuth(ctx context.Context, user spaces.Account, groupDID, space string) (spaces.Account, func(), error) {
	origin, err := c.endpoint()
	if err != nil {
		return spaces.Account{}, nil, err
	}
	if err := validateDID("group DID", groupDID); err != nil {
		return spaces.Account{}, nil, err
	}
	if err := validateDID("user DID", user.DID); err != nil {
		return spaces.Account{}, nil, err
	}
	// atgrp rejects a missing or empty space with 400, so refuse it earlier.
	if strings.TrimSpace(space) == "" {
		return spaces.Account{}, nil, errors.New("groups: a space URI is required")
	}

	svcJWT, err := c.serviceAuth(ctx, user, nsidGroupAuth)
	if err != nil {
		return spaces.Account{}, nil, err
	}
	key, err := dpop.GenerateKey()
	if err != nil {
		return spaces.Account{}, nil, fmt.Errorf("groups: generate group key: %w", err)
	}
	prover, err := dpop.NewProver(key)
	if err != nil {
		return spaces.Account{}, nil, fmt.Errorf("groups: build group prover: %w", err)
	}

	payload, err := json.Marshal(struct {
		Group string `json:"group"`
		Space string `json:"space"`
	}{Group: groupDID, Space: space})
	if err != nil {
		return spaces.Account{}, nil, fmt.Errorf("groups: encode group auth body: %w", err)
	}
	endpoint := origin + "/xrpc/" + nsidGroupAuth

	var out struct {
		AccessJWT string `json:"accessJwt"`
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return spaces.Account{}, nil, fmt.Errorf("groups: build group auth request: %w", err)
		}
		req.Header.Set("Content-Type", contentTypeJSON)
		req.Header.Set("Authorization", "Bearer "+svcJWT)
		// The service-auth token is not the token this proof is bound to, so
		// the proof carries no "ath" claim.
		proof, err := prover.Proof(http.MethodPost, endpoint, prover.Nonce(origin), "")
		if err != nil {
			return spaces.Account{}, nil, fmt.Errorf("groups: build group auth proof: %w", err)
		}
		req.Header.Set("DPoP", proof)

		resp, err := c.HTTP.Do(req)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return spaces.Account{}, nil, ctxErr
			}
			return spaces.Account{}, nil, fmt.Errorf("groups: %s %s: %w", req.Method, req.URL.Redacted(), err)
		}

		nonce, hasNonce, nonceErr := dpop.ExtractNonce(resp.Header)
		if nonceErr != nil {
			resp.Body.Close()
			return spaces.Account{}, nil, fmt.Errorf("groups: get group auth: %w", nonceErr)
		}
		if hasNonce {
			prover.SetNonce(origin, nonce)
		}

		if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
			err := decodeResponse(resp, &out)
			if err != nil {
				return spaces.Account{}, nil, err
			}
			break
		}

		status := resp.StatusCode
		wwwAuth := strings.Join(resp.Header.Values("WWW-Authenticate"), ", ")
		xerr := spaces.ErrorFromResponse(resp)
		resp.Body.Close()

		// A nonce challenge is answerable exactly once, and only when the
		// challenge actually carried a nonce to answer with.
		var named *spaces.XRPCError
		if hasNonce && attempt == 0 && errors.As(xerr, &named) && dpop.IsNonceError(status, wwwAuth, named.Name) {
			continue
		}
		return spaces.Account{}, nil, xerr
	}
	if out.AccessJWT == "" {
		return spaces.Account{}, nil, errors.New("groups: group auth token is empty")
	}

	acct := spaces.Account{DID: groupDID, PDS: origin, AccessJWT: out.AccessJWT, DPoP: prover}
	return acct, func() { c.revoke(ctx, origin, out.AccessJWT) }, nil
}

// revoke retires a group access token. It outlives the caller's
// context and ignores failures: the token simply expires on its own.
func (c *Client) revoke(ctx context.Context, origin, token string) {
	if token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()

	form := url.Values{"token": {token}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+revokePath, strings.NewReader(form))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", contentTypeForm)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
}

// decodeResponse consumes a successful response into out.
func decodeResponse(resp *http.Response, out any) error {
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out); err != nil {
		return fmt.Errorf("groups: decode response: %w", err)
	}
	return nil
}

// hostOrigin validates raw as a bare https origin and returns it without a
// trailing slash.
func hostOrigin(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("groups: a group host is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("groups: parse host: %w", err)
	}
	switch {
	case u.Scheme != "https":
		return "", errors.New("groups: group host must use https")
	case u.Hostname() == "":
		return "", errors.New("groups: group host must include a hostname")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return "", errors.New("groups: group host must be a bare origin")
	case u.Path != "" && u.Path != "/":
		return "", errors.New("groups: group host must not include a path")
	}
	return "https://" + u.Host, nil
}

// spaceURI builds at:space/<owner>/<type>/<key>.
func spaceURI(ownerDID, spaceType, key string) string {
	return spaceURIPrefix + ownerDID + "/" + spaceType + "/" + key
}

// canonicalGroupSpaceURI accepts both at:space/<owner>/<type>/<key> and
// at://<owner>/space/<type>/<key> spellings and returns the canonical form.
func canonicalGroupSpaceURI(raw string) (string, bool) {
	if strings.HasPrefix(raw, spaceURIPrefix) {
		parts := strings.Split(strings.TrimPrefix(raw, spaceURIPrefix), "/")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return "", false
		}
		return spaceURI(parts[0], parts[1], parts[2]), true
	}
	if strings.HasPrefix(raw, "at://") {
		parts := strings.Split(strings.TrimPrefix(raw, "at://"), "/")
		if len(parts) != 4 || parts[0] == "" || parts[1] != "space" || parts[2] == "" || parts[3] == "" {
			return "", false
		}
		return spaceURI(parts[0], parts[2], parts[3]), true
	}
	return "", false
}

const (
	tidAlphabet = "234567abcdefghijklmnopqrstuvwxyz"
	tidLength   = 13
)

// nextTID returns a strictly monotonic 13-character AT Protocol TID (53-bit
// microsecond timestamp + 10-bit random clock ID, base32-sortable).
func (c *Client) nextTID() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.clockInit {
		var buf [2]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("groups: generate TID clock id: %w", err)
		}
		c.clockID = binary.BigEndian.Uint16(buf[:]) & 0x3ff
		c.clockInit = true
	}
	us := c.currentTime().UnixMicro()
	if us <= c.lastTIDUs {
		us = c.lastTIDUs + 1
	}
	c.lastTIDUs = us

	val := (uint64(us) << 10) | uint64(c.clockID)
	val &^= 1 << 63 // top bit must be 0 per AT Protocol TID spec
	var out [tidLength]byte
	for i := tidLength - 1; i >= 0; i-- {
		out[i] = tidAlphabet[val&0x1f]
		val >>= 5
	}
	return string(out[:]), nil
}

// isValidTID reports whether s conforms to the AT Protocol TID syntax.
func isValidTID(s string) bool {
	if len(s) != tidLength {
		return false
	}
	if !strings.ContainsRune("234567abcdefghij", rune(s[0])) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !strings.ContainsRune(tidAlphabet, rune(s[i])) {
			return false
		}
	}
	return true
}

// validateDID rejects anything that must not be interpolated into a DID slot.
func validateDID(label, did string) error {
	if !strings.HasPrefix(did, "did:") || len(did) <= len("did:") {
		return fmt.Errorf("groups: invalid %s %q", label, did)
	}
	for _, r := range did {
		if unicode.IsSpace(r) || r == '/' {
			return fmt.Errorf("groups: invalid %s %q", label, did)
		}
	}
	return nil
}

// validateSegment rejects empty, whitespace, or slash-containing URI segments.
func validateSegment(label, val string) error {
	if val == "" {
		return fmt.Errorf("groups: a %s is required", label)
	}
	for _, r := range val {
		if unicode.IsSpace(r) || r == '/' {
			return fmt.Errorf("groups: invalid %s %q", label, val)
		}
	}
	return nil
}
