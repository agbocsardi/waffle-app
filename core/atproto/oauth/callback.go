package oauth

import (
	"fmt"
	"net/url"
	"strings"
)

// ParseCallback reads code, state and iss from the callback URL. Both redirect
// forms parse: an https URL, and the opaque "app.waffle.ios:/oauth/callback"
// custom scheme.
func ParseCallback(raw, redirectURI string) (CallbackInput, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return CallbackInput{}, fmt.Errorf("oauth: parse callback URL: %v: %w", err, ErrInvalidInput)
	}
	// Only the registered redirect may complete a login. The state check is the
	// real defence; this rejects a callback delivered to the wrong handler early.
	if callbackTarget(parsed) != redirectURI {
		return CallbackInput{}, fmt.Errorf("oauth: callback URL is not the registered redirect %q: %w", redirectURI, ErrInvalidInput)
	}
	query := parsed.Query()
	for _, name := range []string{"code", "state", "iss", "error"} {
		if len(query[name]) > 1 {
			return CallbackInput{}, fmt.Errorf("oauth: callback URL repeats %q: %w", name, ErrInvalidInput)
		}
	}
	if errorName := query.Get("error"); errorName != "" {
		return CallbackInput{}, fmt.Errorf("oauth: authorization server returned %s: %w", errorName, ErrInvalidInput)
	}
	cb := CallbackInput{
		Code:  query.Get("code"),
		State: query.Get("state"),
		Iss:   query.Get("iss"),
	}
	if strings.TrimSpace(cb.Code) == "" || strings.TrimSpace(cb.State) == "" {
		return CallbackInput{}, fmt.Errorf("oauth: callback URL carries no code or state: %w", ErrInvalidInput)
	}
	return cb, nil
}

// callbackTarget is the callback URL without its query and fragment, in the
// same form as the registered redirect: "scheme:/path" for a custom scheme,
// "https://host/path" for an app link.
func callbackTarget(u *url.URL) string {
	target := *u
	target.RawQuery, target.ForceQuery = "", false
	target.Fragment, target.RawFragment = "", ""
	return target.String()
}
