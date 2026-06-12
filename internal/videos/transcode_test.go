package videos

import (
	"slices"
	"testing"
)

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
