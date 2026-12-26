package account

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/netcfg"
)

const socialTimeout = 15 * time.Second

// SocialClient queries public ATProto AppView endpoints (Bluesky's public
// AppView) for handle autocomplete, optional profile display metadata, and
// opt-in follow-graph discovery.
type SocialClient struct {
	client *social.Client
}

// NewSocialClient returns a SocialClient backed by the core's SSRF-guarded
// HTTPS-only transport.
func NewSocialClient() (*SocialClient, error) {
	opts, _ := netcfg.Config()
	hc, err := transport.NewClient(opts)
	if err != nil {
		return nil, fmt.Errorf("mobile: build social transport: %w", err)
	}
	return &SocialClient{
		client: &social.Client{
			HTTP:    hc,
			BaseURL: social.PublicAppView,
		},
	}, nil
}

// SearchHandlesJSON returns a JSON array of Actor suggestions for handle
// typeahead.
func (c *SocialClient) SearchHandlesJSON(query string, limit int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), socialTimeout)
	defer cancel()
	actors, err := c.client.SearchActorsTypeahead(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	if actors == nil {
		actors = []social.Actor{}
	}
	return json.Marshal(actors)
}

// FetchProfileJSON returns an actor's public profile metadata as JSON.
func (c *SocialClient) FetchProfileJSON(actor string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), socialTimeout)
	defer cancel()
	prof, err := c.client.GetProfile(ctx, actor)
	if err != nil {
		return nil, err
	}
	return json.Marshal(prof)
}

// FetchFollowsJSON returns one page of an actor's Bluesky follows as JSON for
// opt-in friend discovery.
func (c *SocialClient) FetchFollowsJSON(actor, cursor string, limit int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), socialTimeout)
	defer cancel()
	page, err := c.client.GetFollows(ctx, actor, cursor, limit)
	if err != nil {
		return nil, err
	}
	if page.Follows == nil {
		page.Follows = []social.Actor{}
	}
	return json.Marshal(page)
}
