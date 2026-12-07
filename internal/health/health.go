// Package health serves a liveness and readiness probe for the running
// backend: the database answers a query and the configured directories are
// writable.
package health

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"
)

// probeTimeout bounds the database probe so a stuck connection cannot hang a
// monitoring request.
const probeTimeout = 2 * time.Second

// Dir is a directory the app writes to, named for the response body. The path
// itself never leaves the process.
type Dir struct {
	Name string
	Path string
}

// Handler returns GET /api/health. It reports 200 when every probe passes and
// 503 otherwise, naming only the failed components.
func Handler(backend string, db *sql.DB, dirs ...Dir) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")

		failed := make([]string, 0, 1+len(dirs))
		if !databaseOK(r.Context(), db) {
			failed = append(failed, "database")
		}
		for _, dir := range dirs {
			if !dirWritable(dir.Path) {
				failed = append(failed, dir.Name)
			}
		}

		if len(failed) > 0 {
			writeJSON(w, http.StatusServiceUnavailable, response{
				Status:  "degraded",
				Backend: backend,
				Failed:  failed,
			})
			return
		}
		writeJSON(w, http.StatusOK, response{Status: "ok", Backend: backend})
	}
}

type response struct {
	Status  string   `json:"status"`
	Backend string   `json:"backend"`
	Failed  []string `json:"failed,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, body response) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func databaseOK(parent context.Context, db *sql.DB) bool {
	if db == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, probeTimeout)
	defer cancel()

	var one int
	return db.QueryRowContext(ctx, "SELECT 1").Scan(&one) == nil
}

// dirWritable proves the directory accepts writes by creating and removing a
// temp file in it. The temp file is cleaned up even when the probe fails.
func dirWritable(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	file, err := os.CreateTemp(path, ".waffle-health-*")
	if err != nil {
		return false
	}
	name := file.Name()
	closeErr := file.Close()
	removeErr := os.Remove(name)
	return closeErr == nil && removeErr == nil
}
