// Package social queries unauthenticated public ATProto AppView endpoints
// (Bluesky's public AppView by default) for handle typeahead, optional profile
// metadata, and opt-in follow-graph discovery.
package social

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	// PublicAppView is Bluesky's public, unauthenticated AppView origin.
	PublicAppView = "https://public.api.bsky.app"

	maxResponseBytes = 1 << 20 // 1 MiB
)

// ErrInvalidInput reports malformed arguments or an invalid AppView base URL.
var ErrInvalidInput = errors.New("social: invalid input")

// Client queries public AppView XRPC endpoints. Zero values use PublicAppView
// and http.DefaultClient.
type Client struct {
	HTTP    *http.Client
	BaseURL string
}

// Actor is a minimal ATProto actor summary returned by typeahead or follow lists.
type Actor struct {
	DID         string `json:"did"`
	Handle      string `json:"handle"`
	DisplayName string `json:"displayName,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
}

// Profile is an actor's public Bluesky profile metadata.
type Profile struct {
	DID         string `json:"did"`
	Handle      string `json:"handle"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
}

// FollowsPage is one page of an account's follow graph.
type FollowsPage struct {
	Follows []Actor `json:"follows"`
	Cursor  string  `json:"cursor,omitempty"`
}

// SearchActorsTypeahead calls app.bsky.actor.searchActorsTypeahead for handle
// autocomplete. Blank queries return nil without making a network request.
func (c *Client) SearchActorsTypeahead(ctx context.Context, query string, limit int) ([]Actor, error) {
	q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(query), "@"))
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 8
	}
	if limit > 10 {
		limit = 10
	}
	params := url.Values{
		"q":     {q},
		"limit": {strconv.Itoa(limit)},
	}
	var resp struct {
		Actors []Actor `json:"actors"`
	}
	if err := c.getJSON(ctx, "/xrpc/app.bsky.actor.searchActorsTypeahead", params, &resp); err != nil {
		return nil, err
	}
	return sanitizeActors(resp.Actors), nil
}

// GetProfile calls app.bsky.actor.getProfile for an actor handle or DID.
func (c *Client) GetProfile(ctx context.Context, actor string) (Profile, error) {
	actor = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(actor), "@"))
	if actor == "" {
		return Profile{}, fmt.Errorf("social: actor is required: %w", ErrInvalidInput)
	}
	params := url.Values{"actor": {actor}}
	var prof Profile
	if err := c.getJSON(ctx, "/xrpc/app.bsky.actor.getProfile", params, &prof); err != nil {
		return Profile{}, err
	}
	if !validDID(prof.DID) {
		return Profile{}, errors.New("social: profile response missing valid DID")
	}
	prof.Handle = strings.TrimSpace(prof.Handle)
	prof.Avatar = sanitizeHTTPSURL(prof.Avatar)
	return prof, nil
}

// GetFollows calls app.bsky.graph.getFollows for opt-in friend discovery.
func (c *Client) GetFollows(ctx context.Context, actor, cursor string, limit int) (FollowsPage, error) {
	actor = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(actor), "@"))
	if actor == "" {
		return FollowsPage{}, fmt.Errorf("social: actor is required: %w", ErrInvalidInput)
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	params := url.Values{
		"actor": {actor},
		"limit": {strconv.Itoa(limit)},
	}
	if cur := strings.TrimSpace(cursor); cur != "" {
		params.Set("cursor", cur)
	}
	var page FollowsPage
	if err := c.getJSON(ctx, "/xrpc/app.bsky.graph.getFollows", params, &page); err != nil {
		return FollowsPage{}, err
	}
	page.Follows = sanitizeActors(page.Follows)
	return page, nil
}

func (c *Client) baseURL() (string, error) {
	raw := strings.TrimSpace(c.BaseURL)
	if raw == "" {
		return PublicAppView, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("social: base URL %q must be an https origin: %w", raw, ErrInvalidInput)
	}
	return strings.TrimRight(raw, "/"), nil
}

func (c *Client) getJSON(ctx context.Context, path string, params url.Values, out any) error {
	base, err := c.baseURL()
	if err != nil {
		return err
	}
	endpoint := base + path
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("social: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("social: request %s: %w", path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("social: read response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return fmt.Errorf("social: response exceeded %d bytes", maxResponseBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("social: %s returned status %d", path, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("social: decode response: %w", err)
	}
	return nil
}

func sanitizeActors(in []Actor) []Actor {
	out := make([]Actor, 0, len(in))
	for _, a := range in {
		if !validDID(a.DID) {
			continue
		}
		a.Handle = strings.TrimSpace(a.Handle)
		a.Avatar = sanitizeHTTPSURL(a.Avatar)
		out = append(out, a)
	}
	return out
}

func validDID(raw string) bool {
	if !strings.HasPrefix(raw, "did:") || len(raw) < 7 || strings.TrimSpace(raw) != raw {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] == 0x7f {
			return false
		}
	}
	return true
}

func sanitizeHTTPSURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return raw
}
