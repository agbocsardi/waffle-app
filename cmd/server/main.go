package main

import (
	"log/slog"
	"net/http"
	"os"
	"time"
	"waffle-app/internal/auth"
	"waffle-app/internal/config"
	"waffle-app/internal/conversations"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

func main() {
	// Structured JSON logging
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))
	slog.SetDefault(logger)

	cfg := config.Load()
	cookieConfig := auth.CookieConfig{Secure: cfg.SecureCookies, MaxAge: cfg.SessionMaxAge}

	slog.Info("starting waffle server", "addr", cfg.Addr)

	// Create videos directory
	if err := os.MkdirAll(cfg.VideosDir, 0755); err != nil {
		slog.Error("failed to create videos directory", "error", err)
		os.Exit(1)
	}

	// Initialize database
	db, err := storage.New(cfg.DBPath)
	if err != nil {
		slog.Error("failed to initialize database", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	// Initialize session store
	sessions, err := auth.NewStore(db.DB)
	if err != nil {
		slog.Error("failed to initialize session store", "error", err)
		os.Exit(1)
	}

	// Initialize transcoding queue
	transcodeQueue := videos.NewQueue(cfg.TranscodeWorkers, cfg.TranscodeQueue, db)
	transcodeQueue.Start()

	// Initialize upload limits
	rateLimiter := videos.NewRateLimiter(cfg.UploadRateLimit, time.Duration(cfg.UploadRateWindow)*time.Second)
	quota := videos.NewQuota(db, cfg.UploadQuotaBytes)

	// Initialize handlers
	convHandler := conversations.NewHandler(db, sessions)
	convHandler.CookieConfig = cookieConfig
	videoHandler := videos.NewHandler(db, sessions, transcodeQueue, rateLimiter, quota, cfg.VideosDir)

	// Routes
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/conversations/join", convHandler.Join)
	mux.HandleFunc("GET /api/me", convHandler.Me)
	mux.HandleFunc("POST /api/logout", convHandler.Logout)
	mux.HandleFunc("POST /api/conversations", convHandler.Create)
	mux.HandleFunc("GET /api/conversations", convHandler.List)
	mux.HandleFunc("GET /api/conversations/{id}/members", convHandler.Members)
	mux.HandleFunc("POST /api/conversations/{id}/seen", convHandler.Seen)
	mux.HandleFunc("POST /api/conversations/{id}/rotate-invite", convHandler.RotateInvite)
	mux.HandleFunc("POST /api/conversations/{id}/rename", convHandler.Rename)
	mux.HandleFunc("DELETE /api/conversations/{id}/members/{username}", convHandler.RemoveMember)
	mux.HandleFunc("POST /api/upload", videoHandler.Upload)
	mux.HandleFunc("GET /api/videos", videoHandler.List)
	mux.HandleFunc("DELETE /api/videos/{id}", videoHandler.Delete)
	mux.HandleFunc("GET /api/videos/{id}/stream", videoHandler.Stream)
	mux.HandleFunc("GET /api/videos/{id}/poster", videoHandler.Poster)

	// Serve static files
	mux.Handle("/", http.FileServer(http.Dir("web")))

	slog.Info("server listening", "addr", cfg.Addr)
	if err := http.ListenAndServe(cfg.Addr, mux); err != nil {
		slog.Error("server error", "error", err)
		os.Exit(1)
	}
}
