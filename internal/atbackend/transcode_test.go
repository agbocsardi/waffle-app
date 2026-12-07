package atbackend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"waffle-app/internal/media"
)

func TestFFmpegTranscodeUsesSharedMediaPipeline(t *testing.T) {
	previousProbe := media.ProbeFn
	media.ProbeFn = func(context.Context, string) (media.Probe, error) {
		return media.Probe{}, errors.New("ffprobe exploded")
	}
	t.Cleanup(func() { media.ProbeFn = previousProbe })

	dir := t.TempDir()
	input := filepath.Join(dir, "input.tmp")
	if err := os.WriteFile(input, []byte("not a video"), 0o644); err != nil {
		t.Fatalf("write input: %v", err)
	}
	output := filepath.Join(dir, "out.mp4")
	poster := filepath.Join(dir, "out.jpg")

	err := ffmpegTranscode(input, output, poster)
	if err == nil {
		t.Fatal("expected the probe failure to fail the transcode")
	}
	if _, statErr := os.Stat(output); !os.IsNotExist(statErr) {
		t.Fatalf("expected no output on failure, stat err = %v", statErr)
	}
}

func TestTranscodeFnDefaultIsWired(t *testing.T) {
	if TranscodeFn == nil {
		t.Fatal("TranscodeFn must keep its FFmpeg-backed default")
	}
	if ProbeDurationFn == nil {
		t.Fatal("ProbeDurationFn must keep its FFprobe-backed default")
	}
}
