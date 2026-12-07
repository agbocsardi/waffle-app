package atbackend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	// transcodeTimeout bounds one FFmpeg transcode.
	transcodeTimeout = 20 * time.Minute
	// posterTimeout bounds one FFmpeg poster extraction.
	posterTimeout = 2 * time.Minute
	// posterSeek is how far into the clip the poster frame is taken.
	posterSeek = "00:00:01"
	// probeTimeout bounds one FFprobe duration probe.
	probeTimeout = 10 * time.Second
)

// ProbeDurationFn measures the published clip's duration in milliseconds. It is
// a variable so tests can replace the FFprobe-backed default.
var ProbeDurationFn func(path string) int64 = ffprobeDurationMs

// ffprobeDurationMs reads a clip's duration in milliseconds. A failure only
// costs the feed its duration label, so it never fails an upload job.
func ffprobeDurationMs(path string) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ffprobe", atpProbeArgs(path)...)
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			slog.Debug("atproto upload: ffprobe is not installed", "error", err)
		} else {
			slog.Warn("atproto upload: duration probe failed", "error", err)
		}
		return 0
	}
	return parseFFprobeDuration(out)
}

// parseFFprobeDuration parses ffprobe's seconds output into milliseconds,
// rejecting anything that is not a plausible duration.
func parseFFprobeDuration(out []byte) int64 {
	sec, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 {
		return 0
	}
	ms := math.Round(sec * 1000)
	if ms > maxDurationMs {
		return 0
	}
	return int64(ms)
}

// atpProbeArgs builds the single-number duration read invocation.
func atpProbeArgs(path string) []string {
	return []string{
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	}
}

// TranscodeFunc transcodes an uploaded file into outputPath and extracts a
// poster frame into posterPath.
type TranscodeFunc func(inputPath, outputPath, posterPath string) error

// TranscodeFn produces the published video and poster for an upload job. It is a
// variable so tests can replace the FFmpeg-backed default.
var TranscodeFn TranscodeFunc = ffmpegTranscode

// ffmpegTranscode is the default TranscodeFunc: iPhone-friendly H.264/AAC MP4
// with a JPEG poster frame.
func ffmpegTranscode(inputPath, outputPath, posterPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), transcodeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ffmpeg", atpTranscodeArgs(inputPath, outputPath)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, tailLine(output))
	}

	if posterPath == "" {
		return nil
	}

	posterCtx, posterCancel := context.WithTimeout(context.Background(), posterTimeout)
	defer posterCancel()

	poster := exec.CommandContext(posterCtx, "ffmpeg", atpPosterArgs(outputPath, posterPath)...)
	if output, err := poster.CombinedOutput(); err != nil {
		// A missing poster only costs the feed its thumbnail.
		slog.Warn("atproto upload: poster extraction failed", "error", err, "ffmpeg_output", tailLine(output))
		os.Remove(posterPath)
	}
	return nil
}

// atpTranscodeArgs builds the baseline H.264/AAC invocation with faststart.
func atpTranscodeArgs(inputPath, outputPath string) []string {
	return []string{
		"-i", inputPath,
		"-vf", "scale='min(1280,iw)':-2",
		"-c:v", "libx264",
		"-profile:v", "baseline",
		"-level", "3.1",
		"-pix_fmt", "yuv420p",
		"-c:a", "aac",
		"-movflags", "+faststart",
		"-y",
		outputPath,
	}
}

// atpPosterArgs builds the single-frame JPEG extraction invocation.
func atpPosterArgs(videoPath, posterPath string) []string {
	return []string{
		"-ss", posterSeek,
		"-i", videoPath,
		"-frames:v", "1",
		"-vf", "scale='min(640,iw)':-2",
		"-q:v", "3",
		"-y",
		posterPath,
	}
}

// tailLine returns the last non-empty line of command output, bounded for logs.
func tailLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(last) > 500 {
		return last[len(last)-500:]
	}
	return last
}
