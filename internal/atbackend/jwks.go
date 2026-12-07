package atbackend

import "net/http"

// OAuthJWKS serves the public JWK set for a confidential OAuth client.
func (s *Server) OAuthJWKS(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}
