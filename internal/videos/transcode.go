package videos

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"waffle-app/internal/media"
	"waffle-app/internal/storage"
)

const (
	maxRetries       = 3
	transcodeTimeout = 20 * time.Minute
	posterTimeout    = 2 * time.Minute
)

// retryDelay is the pause between transcode attempts. It is a variable so
// tests can run the retry path without waiting.
var retryDelay = 2 * time.Second

func transcode(db *storage.DB, videoID, inputPath, outputPath string) {
	slog.Info("starting transcoding", "video_id", videoID, "input", inputPath, "output", outputPath)

	posterPath := posterPathFor(outputPath)

	var lastErr error
	for attempt := 1; attempt <= maxRetries; attempt++ {
		slog.Info("transcoding attempt", "video_id", videoID, "attempt", attempt, "max", maxRetries)

		ctx, cancel := context.WithTimeout(context.Background(), transcodeTimeout)
		remuxed, err := media.Transcode(ctx, inputPath, outputPath)
		cancel()
		if err == nil {
			slog.Info("transcoding succeeded", "video_id", videoID, "attempt", attempt, "remuxed", remuxed)

			// A missing poster only costs the feed its thumbnail.
			generatePoster(videoID, outputPath)

			size := outputSize(videoID, outputPath)
			if err := db.MarkVideoReady(videoID, size); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					slog.Info("video deleted during transcoding; removing output files", "video_id", videoID)
					removeIfExists(videoID, "output file", outputPath)
					removeIfExists(videoID, "poster file", posterPathFor(outputPath))
					removeIfExists(videoID, "original file", inputPath)
					return
				}
				slog.Error("failed to update video status to ready; retaining original for recovery", "error", err, "video_id", videoID)
				return
			}

			slog.Info("deleting original file", "path", inputPath)
			if err := os.Remove(inputPath); err != nil {
				slog.Error("failed to delete original file", "error", err, "path", inputPath)
			} else {
				slog.Info("original file deleted", "path", inputPath)
			}
			return
		}

		lastErr = err
		slog.Warn("transcoding attempt failed",
			"video_id", videoID,
			"attempt", attempt,
			"error", err,
		)

		if attempt < maxRetries {
			slog.Info("waiting before retry", "delay", retryDelay, "video_id", videoID)
			time.Sleep(retryDelay)
		}
	}

	slog.Error("transcoding failed after all retries, cleaning up",
		"video_id", videoID,
		"input", inputPath,
		"error", lastErr,
	)
	removeIfExists(videoID, "original file", inputPath)
	removeIfExists(videoID, "partial output", outputPath)
	removeIfExists(videoID, "partial poster", posterPath)

	if err := db.MarkVideoFailed(videoID); err != nil {
		slog.Error("failed to update video status to error", "error", err, "video_id", videoID)
	}
}

// outputSize reports the finished file's size, or 0 when it cannot be read.
func outputSize(videoID, outputPath string) int64 {
	info, err := os.Stat(outputPath)
	if err != nil {
		slog.Error("failed to stat transcoded file", "error", err, "video_id", videoID, "path", outputPath)
		return 0
	}
	return info.Size()
}

// removeIfExists deletes path, ignoring a missing file but logging other errors.
func removeIfExists(videoID, label, path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		slog.Error("failed to remove "+label, "error", err, "video_id", videoID, "path", path)
	}
}

// generatePoster grabs a single frame from the transcoded video as a JPEG.
// It is best-effort: failures are logged but never block a video from going ready.
func generatePoster(videoID, videoPath string) {
	posterPath := posterPathFor(videoPath)

	ctx, cancel := context.WithTimeout(context.Background(), posterTimeout)
	defer cancel()

	if err := media.Poster(ctx, videoPath, posterPath); err != nil {
		slog.Warn("failed to extract poster frame", "video_id", videoID, "error", err)
		return
	}
	slog.Info("poster frame extracted", "video_id", videoID, "path", posterPath)
}

// posterPathFor turns a video file path like .../abc.mp4 into .../abc.jpg.
func posterPathFor(videoPath string) string {
	return strings.TrimSuffix(videoPath, filepath.Ext(videoPath)) + ".jpg"
}
