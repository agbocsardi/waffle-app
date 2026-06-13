package main

import (
	"fmt"
	"log/slog"
	"os"
	"time"

	"waffle-app/internal/backup"
	"waffle-app/internal/config"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	cfg := config.Load()

	if cfg.BackupDir == "" {
		slog.Error("WAFFLE_BACKUP_DIR is not set")
		os.Exit(1)
	}

	slog.Info("starting backup",
		"db", cfg.DBPath,
		"videos", cfg.VideosDir,
		"backup_dir", cfg.BackupDir,
		"retention", cfg.BackupRetention,
	)

	result, err := backup.Run(backup.Options{
		DBPath:    cfg.DBPath,
		VideosDir: cfg.VideosDir,
		BackupDir: cfg.BackupDir,
		Retention: cfg.BackupRetention,
		Timestamp: time.Now(),
	})
	if err != nil {
		slog.Error("backup failed", "error", err)
		os.Exit(1)
	}

	fmt.Println(result.Dir)
}
