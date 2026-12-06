package atbackend

import (
	"context"
	"net/http"

	"waffle-app/internal/config"
	"waffle-app/internal/storage"
)

// NewAuthWiring builds the AT Protocol session dependencies. Later slices fill
// this in; for now it returns nil wiring so the server can boot and report 501.
func NewAuthWiring(db *storage.DB, cfg config.Config, httpClient *http.Client, resolve func(context.Context, string) (string, error), sp SpacesAPI) (AccountSource, PasswordLogin, CredentialSource, error) {
	return nil, nil, nil, nil
}

// requireViewer resolves the signed-in viewer for a request.
func requireViewer(w http.ResponseWriter, r *http.Request) (Viewer, bool) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
	return Viewer{}, false
}

// Login signs in with a PDS handle or DID and a password.
func (s *Server) Login(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// Me reports the signed-in viewer.
func (s *Server) Me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// Logout clears the viewer's session.
func (s *Server) Logout(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}
