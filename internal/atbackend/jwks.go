package atbackend

import (
	"log/slog"
	"net/http"
	"strings"
)

// OAuthJWKS serves the public JWK set for a confidential OAuth client.
//
// Only a deployed confidential client publishes keys: a public client has no
// key, and a loopback client_id is a bare localhost URL that no authorization
// server can dereference, so both answer 404 like the client metadata document.
func (s *Server) OAuthJWKS(w http.ResponseWriter, r *http.Request) {
	if !s.OAuthConfig.Confidential() || strings.TrimSpace(s.OAuthConfig.PublicURL) == "" {
		http.NotFound(w, r)
		return
	}
	doc, err := s.OAuthConfig.JWKS()
	if err != nil {
		slog.Error("atproto: render oauth jwks", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	// Authorization servers cache the set; a rotated key is picked up within
	// five minutes.
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(doc)
}
