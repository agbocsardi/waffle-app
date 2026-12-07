package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"waffle-app/internal/atbackend"
	"waffle-app/internal/atproto/groups"
	"waffle-app/internal/atproto/identity"
	"waffle-app/internal/atproto/oauth"
	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/atproto/transport"
	"waffle-app/internal/auth"
	"waffle-app/internal/blobcache"
	"waffle-app/internal/clientip"
	"waffle-app/internal/config"
	"waffle-app/internal/conversations"
	"waffle-app/internal/health"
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
	if err := cfg.Validate(); err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}

	slog.Info("starting waffle server", "addr", cfg.Addr, "backend", cfg.Backend)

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

	mux := http.NewServeMux()

	// Background work is cancelled before the database closes, and waited on so
	// no goroutine can use the handle after Close.
	background, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()
	var wg sync.WaitGroup

	var stopQueue func()
	switch cfg.Backend {
	case config.BackendATProto:
		var err error
		stopQueue, err = registerATProto(background, &wg, mux, cfg, db)
		if err != nil {
			slog.Error("failed to configure atproto backend", "error", err)
			os.Exit(1)
		}
	default:
		var err error
		stopQueue, err = registerSQLite(mux, cfg, db)
		if err != nil {
			slog.Error("failed to configure sqlite backend", "error", err)
			os.Exit(1)
		}
	}

	mux.HandleFunc("GET /api/health", health.Handler(cfg.Backend, db.DB, healthDirs(cfg)...))

	// Serve static files
	mux.Handle("/", http.FileServer(http.Dir("web")))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{Addr: cfg.Addr, Handler: mux}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	slog.Info("server listening", "addr", cfg.Addr)

	serveFailed := false
	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "error", err)
			serveFailed = true
		}
	case <-ctx.Done():
		slog.Info("shutdown requested")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Warn("http shutdown", "error", err)
	}
	if stopQueue != nil {
		stopQueue()
	}
	stopBackground()
	wg.Wait()
	// Close explicitly so a failing bind can still exit non-zero after the
	// deferred cleanup would otherwise be skipped by os.Exit.
	if err := db.Close(); err != nil {
		slog.Warn("close database", "error", err)
	}
	slog.Info("server stopped")

	if serveFailed {
		os.Exit(1)
	}
}

// healthDirs lists the directories the health probe checks for writability.
func healthDirs(cfg config.Config) []health.Dir {
	dirs := []health.Dir{{Name: "videos_dir", Path: cfg.VideosDir}}
	if cfg.Backend == config.BackendATProto {
		dirs = append(dirs, health.Dir{Name: "blob_cache_dir", Path: cfg.BlobCacheDir})
	}
	return dirs
}

// registerSQLite wires the original invite-code backend.
func registerSQLite(mux *http.ServeMux, cfg config.Config, db *storage.DB) (func(), error) {
	// Initialize session store
	sessions, err := auth.NewStore(db.DB)
	if err != nil {
		return nil, fmt.Errorf("initialize session store: %w", err)
	}

	// Initialize transcoding queue
	transcodeQueue := videos.NewQueue(cfg.TranscodeWorkers, cfg.TranscodeQueue, db)
	transcodeQueue.Start()

	// Resume uploads that were interrupted by the last shutdown.
	if err := videos.Recover(db, transcodeQueue, cfg.VideosDir); err != nil {
		slog.Error("startup recovery failed", "error", err)
	}

	// Initialize upload limits
	cookieConfig := auth.CookieConfig{Secure: cfg.SecureCookies, MaxAge: cfg.SessionMaxAge}
	rateLimiter := videos.NewRateLimiter(cfg.UploadRateLimit, time.Duration(cfg.UploadRateWindow)*time.Second)
	quota := videos.NewQuota(db, cfg.UploadQuotaBytes)

	// Initialize handlers
	convHandler := conversations.NewHandler(db, sessions)
	convHandler.CookieConfig = cookieConfig
	videoHandler := videos.NewHandler(db, sessions, transcodeQueue, rateLimiter, quota, cfg.VideosDir)

	// Routes
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"backend": "sqlite"})
	})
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
	return transcodeQueue.Stop, nil
}

// registerATProto wires the AT Protocol backend, recovers any pending upload
// jobs, starts the upload queue, and schedules expired session purging.
func registerATProto(ctx context.Context, wg *sync.WaitGroup, mux *http.ServeMux, cfg config.Config, db *storage.DB) (func(), error) {
	httpClient, err := transport.NewClient(transport.Options{ProxyURL: cfg.SnowglobeProxy, CAFile: cfg.SnowglobeCA})
	if err != nil {
		return nil, fmt.Errorf("build atproto transport: %w", err)
	}
	resolver, err := identity.NewResolver(httpClient, cfg.PLCURL)
	if err != nil {
		return nil, fmt.Errorf("build atproto identity resolver: %w", err)
	}
	spacesClient := &spaces.Client{HTTP: httpClient, Resolve: resolver.PDSEndpoint}
	blobs, err := blobcache.New(cfg.BlobCacheDir, cfg.BlobCacheMaxBytes, cfg.BlobMaxBytes)
	if err != nil {
		return nil, fmt.Errorf("open atproto blob cache: %w", err)
	}
	wiring, err := atbackend.BuildAuthWiring(db, cfg, httpClient, resolver.PDSEndpoint, spacesClient)
	if err != nil {
		return nil, fmt.Errorf("build atproto auth wiring: %w", err)
	}

	// OAuth needs a client_id the authorization server can fetch back. A
	// deployment publishes it from its public origin; a loopback development
	// server uses the port-based loopback client_id instead, which has no
	// metadata document.
	oauthConfig := oauth.ClientConfig{
		PublicURL:    cfg.PublicURL,
		LoopbackAddr: cfg.Addr,
		Scope:        cfg.ATProtoOAuthScope,
		ClientKey:    cfg.OAuthClientKey,
	}
	oauthClient := &oauth.Client{HTTP: httpClient, ResolveDID: resolver.PDSEndpoint, Config: oauthConfig}
	oauthClientID, err := atbackend.OAuthClientID(oauthConfig)
	if err != nil {
		slog.Warn("atproto: oauth login disabled, no client id can be published", "error", err)
	} else {
		wiring.Accounts.SetOAuth(oauthClient, oauthClientID)
	}

	tmpDir := filepath.Join(cfg.VideosDir, "atproto-uploads")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("create atproto upload dir: %w", err)
	}

	rateLimiter := videos.NewRateLimiter(cfg.UploadRateLimit, time.Duration(cfg.UploadRateWindow)*time.Second)
	loginLimiter := videos.NewRateLimiter(20, time.Minute)
	inviteLimiter := videos.NewRateLimiter(20, time.Minute)
	queue := videos.NewQueue(cfg.TranscodeWorkers, cfg.TranscodeQueue, db)

	srv := &atbackend.Server{
		DB:            db,
		Cookie:        auth.CookieConfig{Secure: cfg.SecureCookies, MaxAge: cfg.SessionMaxAge},
		Accounts:      wiring.Accounts,
		LoginSvc:      wiring.Login,
		Creds:         wiring.Creds,
		Spaces:        spacesClient,
		Blobs:         blobs,
		Queue:         queue,
		RateLimiter:   rateLimiter,
		LoginLimiter:  loginLimiter,
		InviteLimiter: inviteLimiter,
		TmpDir:        tmpDir,
		BlobMaxBytes:  cfg.BlobMaxBytes,
		DefaultPDS:    cfg.DefaultPDS,
		DevLogin:      cfg.ATProtoDevLogin,
		OAuth:         oauthClient,
		OAuthStore:    wiring.Accounts,
		Sealer:        wiring.Sealer,
		OAuthConfig:   oauthConfig,
		OAuthLogin:    oauthClientID != "",
		AllowedHost:   oauthAllowedHost(cfg),

		TrustedProxies: clientip.New(cfg.TrustedProxies),
	}
	// Leave Groups as an untyped nil interface when no group host is configured,
	// so the server keeps creating personal Spaces.
	if cfg.ATProtoGroupHost != "" {
		srv.Groups = &groups.Client{HTTP: httpClient, Spaces: spacesClient, Host: cfg.ATProtoGroupHost}
	}
	queue.RunJob = func(job videos.TranscodeJob) {
		if err := srv.RunUploadJob(job.VideoID, job.InputPath, job.OutputPath, ""); err != nil {
			slog.Error("atproto upload job failed", "job_id", job.VideoID, "error", err)
		}
	}
	if err := srv.RecoverJobs(); err != nil {
		return nil, fmt.Errorf("recover atproto upload jobs: %w", err)
	}
	queue.Start()

	atbackend.Register(mux, srv)
	purgeExpiredSessions(ctx, wg, db)

	if cfg.ATProtoDevLogin {
		slog.Warn("DEV PASSWORD LOGIN ENABLED")
	}
	return queue.Stop, nil
}

// purgeExpiredSessions deletes expired browser sessions once at startup and
// then hourly until ctx is cancelled.
func purgeExpiredSessions(ctx context.Context, wg *sync.WaitGroup, db *storage.DB) {
	purge := func() {
		deleted, err := db.PurgeExpiredATPSessions(ctx, time.Now())
		if err != nil {
			slog.Warn("atproto: purge expired sessions", "error", err)
			return
		}
		if deleted > 0 {
			slog.Info("atproto: purged expired sessions", "count", deleted)
		}
	}
	purge()

	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				purge()
			}
		}
	}()
}

// oauthAllowedHost is the Host header the OAuth routes must be addressed to. A
// deployment publishes one name; a loopback development server takes any host,
// because its redirect URI is already pinned to the loopback origin.
func oauthAllowedHost(cfg config.Config) string {
	if cfg.PublicURL == "" {
		return ""
	}
	parsed, err := url.Parse(cfg.PublicURL)
	if err != nil {
		return ""
	}
	return parsed.Host
}
