// Package groups implements a stdlib-only wire client for an atgrp group host.
package groups

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"

	"waffle-app/internal/atproto/spaces"
)

var errNotImplemented = errors.New("groups: not implemented")

// XRPCCaller is the subset of *spaces.Client this package uses to make
// account-authenticated calls to a user's PDS or a group host.
type XRPCCaller interface {
	XRPC(ctx context.Context, acct spaces.Account, method, nsid string, query url.Values, body, out any) error
}

// Client talks to one atgrp group host on behalf of signed-in ATProto accounts.
type Client struct {
	HTTP   *http.Client
	Spaces XRPCCaller
	Host   string

	mu   sync.Mutex
	desc Description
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

// Member is one member listed on a group.
type Member struct {
	DID   string
	Roles []string
}

// GroupInfo summarizes a group as returned by org.atgrp.internal.getGroup.
type GroupInfo struct {
	DID         string
	Handle      string
	DisplayName string
	MemberCount int
	ViewerRoles []string
	Spaces      []string
}

func (c *Client) DescribeHost(ctx context.Context) (Description, error) {
	return Description{}, errNotImplemented
}

func (c *Client) CreateGroup(ctx context.Context, user spaces.Account, handle, displayName string) (Group, error) {
	return Group{}, errNotImplemented
}

func (c *Client) CreateSpace(ctx context.Context, user spaces.Account, groupDID, spaceType string) (string, error) {
	return "", errNotImplemented
}

func (c *Client) DeleteSpace(ctx context.Context, user spaces.Account, groupDID, space string) error {
	return errNotImplemented
}

func (c *Client) RequestJoin(ctx context.Context, user spaces.Account, groupDID string) error {
	return errNotImplemented
}

func (c *Client) AdmitMember(ctx context.Context, user spaces.Account, groupDID, memberDID string) error {
	return errNotImplemented
}

func (c *Client) EjectMember(ctx context.Context, user spaces.Account, groupDID, memberDID string) error {
	return errNotImplemented
}

func (c *Client) LeaveGroup(ctx context.Context, user spaces.Account, groupDID string) error {
	return errNotImplemented
}

func (c *Client) GetGroup(ctx context.Context, user spaces.Account, groupDID string) (GroupInfo, error) {
	return GroupInfo{}, errNotImplemented
}
