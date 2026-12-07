package videos

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"waffle-app/internal/storage"
)

const (
	maxRetries       = 3
	retryDelay       = 2 * time.Second
	transcodeTimeout = 20 * time.Minute
	// thumbnailSeek is how far into the clip we grab the poster frame from.
	thumbnailSeek = "00:00:01"
)

func transcode(db *storage.DB, videoID, inputPath, outputPath string) {
	slog.Info("starting transcoding", "video_id", videoID, "input", inputPath, "output", outputPath)

	var lastErr error
	for attempt := 1; attempt <= maxRetries; attempt++ {
		slog.Info("transcoding attempt", "video_id", videoID, "attempt", attempt, "max", maxRetries)

		ctx, cancel := context.WithTimeout(context.Background(), transcodeTimeout)
		cmd := exec.CommandContext(ctx, "ffmpeg", buildFFmpegArgs(inputPath, outputPath)...)

		output, err := cmd.CombinedOutput()
		cancel()
		if err == nil {
			slog.Info("transcoding succeeded", "video_id", videoID, "attempt", attempt)

			// Delete original only on success
			slog.Info("deleting original file", "path", inputPath)
			if err := os.Remove(inputPath); err != nil {
				slog.Error("failed to delete original file", "error", err, "path", inputPath)
			} else {
				slog.Info("original file deleted", "path", inputPath)
			}

			// Extract a poster frame. Non-fatal: a missing poster just means
			// the feed shows the video element's default placeholder.
			generatePoster(videoID, outputPath)

			if err := db.UpdateVideoStatus(videoID, "ready"); err != nil {
				slog.Error("failed to update video status to ready", "error", err, "video_id", videoID)
			}
			return
		}

		lastErr = err
		slog.Warn("transcoding attempt failed",
			"video_id", videoID,
			"attempt", attempt,
			"error", err,
			"ffmpeg_output", string(output),
		)

		if attempt < maxRetries {
			slog.Info("waiting before retry", "delay", retryDelay, "video_id", videoID)
			time.Sleep(retryDelay)
		}
	}

	slog.Error("transcoding failed after all retries, original file retained",
		"video_id", videoID,
		"input", inputPath,
		"error", lastErr,
	)
	if err := db.UpdateVideoStatus(videoID, "error"); err != nil {
		slog.Error("failed to update video status to error", "error", err, "video_id", videoID)
	}
}

func buildFFmpegArgs(inputPath, outputPath string) []string {
	return []string{
		"-i", inputPath,
		"-vf", "scale='min(1280,iw)':-2",
		"-c:v", "libx264",
		"-profile:v", "baseline",
		"-level", "3.1",
		"-pix_fmt", "yuv420p",
		"-c:a", "aac",
		"-movflags", "+faststart",
		"-y", // overwrite output if exists
		outputPath,
	}
}

// buildThumbnailArgs builds the FFmpeg invocation for a single poster frame.
func buildThumbnailArgs(seek, inputPath, outputPath string) []string {
	return []string{
		"-ss", seek,
		"-i", inputPath,
		"-frames:v", "1",
		"-vf", "scale='min(640,iw)':-2",
		"-q:v", "3",
		"-y", // overwrite output if exists
		outputPath,
	}
}

// generatePoster grabs a single frame from the transcoded video as a JPEG.
// It is best-effort: failures are logged but never block a video from going ready.
func generatePoster(videoID, videoPath string) {
	posterPath := posterPathFor(videoPath)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ffmpeg", buildThumbnailArgs(thumbnailSeek, videoPath, posterPath)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		slog.Warn("failed to extract poster frame", "video_id", videoID, "error", err, "ffmpeg_output", string(output))
		// Clean up a possible partial/empty file so Poster returns 404 cleanly.
		os.Remove(posterPath)
		return
	}
	slog.Info("poster frame extracted", "video_id", videoID, "path", posterPath)
}

// posterPathFor turns a video file path like .../abc.mp4 into .../abc.jpg.
func posterPathFor(videoPath string) string {
	return strings.TrimSuffix(videoPath, filepath.Ext(videoPath)) + ".jpg"
}
