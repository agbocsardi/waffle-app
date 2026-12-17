package browser

import (
	"context"
	"net/http"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/social"
)

func newSocialClient() *social.Client {
	return &social.Client{
		HTTP:    &http.Client{Transport: &fetch{}, Timeout: 15 * time.Second},
		BaseURL: social.PublicAppView,
	}
}

// SearchHandles queries the public ATProto AppView for handle typeahead
// suggestions (works before sign-in).
func SearchHandles(ctx context.Context, query string, limit int) ([]social.Actor, error) {
	return newSocialClient().SearchActorsTypeahead(ctx, query, limit)
}

// FetchProfile retrieves public profile metadata for an actor handle or DID.
func FetchProfile(ctx context.Context, actor string) (social.Profile, error) {
	return newSocialClient().GetProfile(ctx, actor)
}

// FetchFollows retrieves one page of an actor's public follow graph for opt-in
// friend discovery.
func FetchFollows(ctx context.Context, actor, cursor string, limit int) (social.FollowsPage, error) {
	return newSocialClient().GetFollows(ctx, actor, cursor, limit)
}
