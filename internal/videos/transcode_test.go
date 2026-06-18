package videos

import (
	"slices"
	"testing"
)

func TestBuildThumbnailArgsGrabsSingleFrame(t *testing.T) {
	args := buildThumbnailArgs("1", "vid.mp4", "vid.jpg")

	if args[len(args)-1] != "vid.jpg" {
		t.Fatalf("expected output poster path to be last arg, got %v", args)
	}
	idx := slices.Index(args, "-frames:v")
	if idx < 0 || args[idx+1] != "1" {
		t.Fatalf("expected a single frame (-frames:v 1), got %v", args)
	}
	if !slices.Contains(args, "-ss") {
		t.Fatalf("expected seek flag in thumbnail args, got %v", args)
	}
}

func TestBuildFFmpegArgsUsesSafariCompatibleMP4Settings(t *testing.T) {
	args := buildFFmpegArgs("input.mov", "output.mp4")

	wantFlags := []string{
		"-profile:v",
		"baseline",
		"-level",
		"3.1",
		"-pix_fmt",
		"yuv420p",
		"-movflags",
		"+faststart",
	}
	for _, flag := range wantFlags {
		if !slices.Contains(args, flag) {
			t.Fatalf("expected ffmpeg args to contain %q; args=%v", flag, args)
		}
	}

	if args[len(args)-1] != "output.mp4" {
		t.Fatalf("expected output path to be last arg, got %q", args[len(args)-1])
	}
}
