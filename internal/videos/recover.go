package videos

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"waffle-app/internal/storage"
)

// originalPrefix marks an upload that has not been transcoded yet.
const originalPrefix = "original_"

// Recover resumes pending transcodes after a restart. Any pending video whose
// original upload is gone can never finish, so it is failed instead. Originals
// that no pending row needs any more are deleted to reclaim disk.
func Recover(db *storage.DB, q *Queue, videosDir string) error {
	pending, err := db.ListPendingVideos()
	if err != nil {
		return err
	}

	originals := make(map[string]string)
	err = walkOriginals(videosDir, func(id, path string) {
		// Keep the first match; duplicate extensions are an upload bug, not ours.
		if _, ok := originals[id]; !ok {
			originals[id] = path
		}
	})
	if err != nil {
		return err
	}

	keep := make(map[string]struct{}, len(pending))
	for _, video := range pending {
		keep[video.ID] = struct{}{}

		inputPath, ok := originals[video.ID]
		if !ok {
			slog.Warn("startup recovery: pending video lost its original upload", "video_id", video.ID)
			if err := db.MarkVideoFailed(video.ID); err != nil {
				slog.Error("startup recovery: mark video failed", "error", err, "video_id", video.ID)
			}
			continue
		}

		if q == nil {
			slog.Warn("startup recovery: no transcode queue, leaving video pending", "video_id", video.ID)
			continue
		}

		outputPath := video.Filename
		if outputPath == "" {
			outputPath = filepath.Join(filepath.Dir(inputPath), video.ID+".mp4")
		}
		job := TranscodeJob{VideoID: video.ID, InputPath: inputPath, OutputPath: outputPath}
		if err := q.Submit(job); err != nil {
			if errors.Is(err, ErrQueueFull) {
				// The worker pool will drain; the row stays pending for the next restart.
				slog.Warn("startup recovery: transcode queue full, leaving video pending", "video_id", video.ID)
				continue
			}
			slog.Error("startup recovery: resubmit transcode", "error", err, "video_id", video.ID)
		}
	}

	for id, path := range originals {
		if _, ok := keep[id]; ok {
			continue
		}
		video, err := db.GetVideoByID(id)
		if err != nil {
			slog.Error("startup recovery: look up video for orphan original", "error", err, "video_id", id)
			continue
		}
		if video != nil && video.Status == "pending" {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			slog.Error("startup recovery: remove stray original", "error", err, "video_id", id, "path", path)
			continue
		}
		slog.Info("startup recovery: removed stray original", "video_id", id, "path", path)
	}
	sweepStagingParts(videosDir)
	return nil
}

// sweepStagingParts removes any crashed top-level upload-*.part staging files.
func sweepStagingParts(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "upload-") || !strings.HasSuffix(name, ".part") {
			continue
		}
		path := filepath.Join(dir, name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			slog.Warn("startup recovery: remove staging part", "path", path, "error", err)
			continue
		}
		slog.Info("startup recovery: removed stray staging part", "path", path)
	}
}

// walkOriginals calls fn for every original_<id>.<ext> file under dir.
func walkOriginals(dir string, fn func(id, path string)) error {
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			if path == dir {
				return err
			}
			slog.Warn("startup recovery: skip unreadable path", "path", path, "error", err)
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		name := entry.Name()
		if !strings.HasPrefix(name, originalPrefix) {
			return nil
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, originalPrefix), filepath.Ext(name))
		if id == "" {
			return nil
		}
		fn(id, path)
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
