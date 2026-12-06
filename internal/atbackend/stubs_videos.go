package atbackend

import "net/http"

// UploadVideo accepts a video upload and queues it for publishing.
func (s *Server) UploadVideo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// ListVideos lists the videos in a conversation.
func (s *Server) ListVideos(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// DeleteVideo deletes a video the viewer authored.
func (s *Server) DeleteVideo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// StreamVideo streams a video through the verified blob cache.
func (s *Server) StreamVideo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// PosterVideo serves a video's poster through the verified blob cache.
func (s *Server) PosterVideo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "not_implemented"})
}

// RunUploadJob publishes one finished upload to its space.
func (s *Server) RunUploadJob(videoID, inputPath, outputPath, posterPath string) error {
	return errNotImplemented
}

// RecoverJobs re-queues upload jobs that were interrupted by a restart.
func (s *Server) RecoverJobs() error {
	return errNotImplemented
}
