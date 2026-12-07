package media

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func argValue(args []string, flag string) string {
	idx := slices.Index(args, flag)
	if idx < 0 || idx+1 >= len(args) {
		return ""
	}
	return args[idx+1]
}

func TestTranscodeArgsOrientationAndEven(t *testing.T) {
	args := TranscodeArgs("in.mov", "out.mp4")

	vf := argValue(args, "-vf")
	if vf == "" {
		t.Fatalf("expected a -vf scale filter, got %v", args)
	}
	for _, want := range []string{"if(gte(iw,ih)", "min(1280,iw)", "min(720,iw)", "force_original_aspect_ratio=decrease", "force_divisible_by=2"} {
		if !strings.Contains(vf, want) {
			t.Fatalf("scale filter %q missing %q", vf, want)
		}
	}
	if got := args[len(args)-1]; got != "out.mp4" {
		t.Fatalf("expected output path last, got %q", got)
	}
	if input := argValue(args, "-i"); input != "in.mov" {
		t.Fatalf("expected the input after -i, got %q", input)
	}
}

func TestTranscodeArgsHighProfileFaststartMetadata(t *testing.T) {
	args := TranscodeArgs("input.mov", "output.mp4")

	pairs := [][2]string{
		{"-map", "0:v:0"},
		{"-map_metadata", "-1"},
		{"-map_chapters", "-1"},
		{"-fpsmax", "30"},
		{"-c:v", "libx264"},
		{"-preset", "veryfast"},
		{"-crf", "24"},
		{"-maxrate", "2500k"},
		{"-bufsize", "5000k"},
		{"-profile:v", "high"},
		{"-level:v", "4.0"},
		{"-pix_fmt", "yuv420p"},
		{"-g", "60"},
		{"-c:a", "aac"},
		{"-b:a", "96k"},
		{"-ac", "2"},
		{"-movflags", "+faststart"},
		{"-y", ""},
	}
	for _, pair := range pairs {
		got := argValue(args, pair[0])
		if pair[1] == "" {
			if !slices.Contains(args, pair[0]) {
				t.Fatalf("missing flag %q in %v", pair[0], args)
			}
			continue
		}
		if got != pair[1] {
			t.Fatalf("%s = %q, want %q (args=%v)", pair[0], got, pair[1], args)
		}
	}

	if !slices.Contains(args, "0:a:0?") {
		t.Fatalf("expected optional audio map, args=%v", args)
	}
}

func TestProbeArgsIncludesRotationAndStreamFields(t *testing.T) {
	args := ProbeArgs("/tmp/clip.mov")
	entries := argValue(args, "-show_entries")
	for _, want := range []string{"format=duration,bit_rate", "avg_frame_rate", "stream_tags=rotate", "stream_side_data=rotation", "color_transfer", "color_primaries", "channels"} {
		if !strings.Contains(entries, want) {
			t.Fatalf("-show_entries %q missing %q", entries, want)
		}
	}
	if got := args[len(args)-1]; got != "/tmp/clip.mov" {
		t.Fatalf("expected path last, got %q", got)
	}
}

func TestParseProbeReadsIPhoneHEVCAndRotation(t *testing.T) {
	out := []byte(`{
		"streams": [
			{
				"codec_type": "video",
				"codec_name": "hevc",
				"profile": "Main",
				"level": 120,
				"pix_fmt": "yuv420p10le",
				"width": 1920,
				"height": 1080,
				"avg_frame_rate": "30000/1001",
				"color_transfer": "bt709",
				"color_primaries": "bt709",
				"side_data_list": [{"side_data_type": "Display Matrix", "rotation": -90}]
			},
			{
				"codec_type": "audio",
				"codec_name": "aac",
				"profile": "LC",
				"channels": 2
			}
		],
		"format": {"duration": "12.512", "bit_rate": "8000000", "format_name": "mov,mp4,m4a,3gp,3g2,mj2"}
	}`)

	p, err := ParseProbe(out)
	if err != nil {
		t.Fatalf("ParseProbe: %v", err)
	}
	if p.VideoStreams != 1 || p.AudioStreams != 1 {
		t.Fatalf("stream counts = %d/%d, want 1/1", p.VideoStreams, p.AudioStreams)
	}
	if p.VideoCodec != "hevc" || p.Profile != "Main" {
		t.Fatalf("video codec/profile = %q/%q", p.VideoCodec, p.Profile)
	}
	if p.Level != 120 {
		t.Fatalf("level = %d, want 120", p.Level)
	}
	if p.PixFmt != "yuv420p10le" {
		t.Fatalf("pix fmt = %q", p.PixFmt)
	}
	if p.Width != 1920 || p.Height != 1080 {
		t.Fatalf("dimensions = %dx%d", p.Width, p.Height)
	}
	if math.Abs(p.FPS-29.97) > 0.01 {
		t.Fatalf("fps = %v, want ~29.97", p.FPS)
	}
	if p.Rotation == 0 || p.Rotation%360 == 0 {
		t.Fatalf("rotation = %d, want a rotated stream", p.Rotation)
	}
	if p.AudioCodec != "aac" || p.AudioProfile != "LC" || p.AudioChannels != 2 {
		t.Fatalf("audio = %q/%q/%d", p.AudioCodec, p.AudioProfile, p.AudioChannels)
	}
	if p.BitRate != 8_000_000 {
		t.Fatalf("bitrate = %d", p.BitRate)
	}
	if p.DurationMs != 12512 {
		t.Fatalf("duration ms = %d", p.DurationMs)
	}
	if p.FormatName != "mov,mp4,m4a,3gp,3g2,mj2" {
		t.Fatalf("format name = %q", p.FormatName)
	}
}

func TestParseProbeReadsRotateTag(t *testing.T) {
	out := []byte(`{"streams":[{"codec_type":"video","codec_name":"h264","profile":"High","level":40,"pix_fmt":"yuv420p","width":1280,"height":720,"avg_frame_rate":"30/1","tags":{"rotate":"90"}}]}`)

	p, err := ParseProbe(out)
	if err != nil {
		t.Fatalf("ParseProbe: %v", err)
	}
	if p.Rotation != 90 {
		t.Fatalf("rotation = %d, want 90", p.Rotation)
	}
}

func TestCanRemux(t *testing.T) {
	compliant := func() Probe {
		return Probe{
			VideoStreams:   1,
			AudioStreams:   1,
			VideoCodec:     "h264",
			Profile:        "High",
			Level:          40,
			PixFmt:         "yuv420p",
			ColorTransfer:  "bt709",
			ColorPrimaries: "bt709",
			AudioCodec:     "aac",
			AudioProfile:   "LC",
			AudioChannels:  2,
			Width:          1280,
			Height:         720,
			FPS:            30,
			BitRate:        3_500_000,
			DurationMs:     20_000,
		}
	}

	cases := []struct {
		name   string
		mutate func(*Probe)
		want   bool
	}{
		{"compliant", func(*Probe) {}, true},
		{"main profile", func(p *Probe) { p.Profile = "Main" }, true},
		{"no audio", func(p *Probe) { p.AudioStreams = 0 }, true},
		{"hevc", func(p *Probe) { p.VideoCodec = "hevc" }, false},
		{"1080p", func(p *Probe) { p.Width, p.Height = 1920, 1080 }, false},
		{"60fps", func(p *Probe) { p.FPS = 60 }, false},
		{"10-bit", func(p *Probe) { p.PixFmt = "yuv420p10le" }, false},
		{"hdr smpte2084", func(p *Probe) { p.ColorTransfer = "smpte2084" }, false},
		{"hdr arib", func(p *Probe) { p.ColorTransfer = "arib-std-b67" }, false},
		{"bt2020 primaries", func(p *Probe) { p.ColorPrimaries = "bt2020" }, false},
		{"rotated 90", func(p *Probe) { p.Rotation = 90 }, false},
		{"rotated -90", func(p *Probe) { p.Rotation = -90 }, false},
		{"level 41", func(p *Probe) { p.Level = 41 }, false},
		{"level 0", func(p *Probe) { p.Level = 0 }, false},
		{"8 mbit", func(p *Probe) { p.BitRate = 8_000_000 }, false},
		{"unknown bitrate", func(p *Probe) { p.BitRate = 0 }, false},
		{"opus audio", func(p *Probe) { p.AudioCodec = "opus" }, false},
		{"aac he", func(p *Probe) { p.AudioProfile = "HE-AAC" }, false},
		{"aac without profile", func(p *Probe) { p.AudioProfile = "" }, false},
		{"6 channel aac", func(p *Probe) { p.AudioChannels = 6 }, false},
		{"two video streams", func(p *Probe) { p.VideoStreams = 2 }, false},
		{"two audio streams", func(p *Probe) { p.AudioStreams = 2 }, false},
		{"portrait 720x1280", func(p *Probe) { p.Width, p.Height = 720, 1280 }, true},
		{"portrait too tall", func(p *Probe) { p.Width, p.Height = 720, 1440 }, false},
		{"zero fps", func(p *Probe) { p.FPS = 0 }, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := compliant()
			tc.mutate(&p)
			if got := CanRemux(p); got != tc.want {
				t.Fatalf("CanRemux(%+v) = %v, want %v", p, got, tc.want)
			}
		})
	}
}

func TestArgBuildersRestrictInputProtocols(t *testing.T) {
	cases := map[string]struct {
		args  []string
		input string
	}{
		"probe":     {ProbeArgs("/tmp/clip.mov"), "/tmp/clip.mov"},
		"transcode": {TranscodeArgs("in.mov", "out.mp4"), "in.mov"},
		"remux":     {RemuxArgs("in.mov", "out.mp4"), "in.mov"},
		"poster":    {PosterArgs("00:00:01", "in.mov", "poster.jpg"), "in.mov"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			idx := slices.Index(tc.args, "-protocol_whitelist")
			if idx < 0 || idx+1 >= len(tc.args) || tc.args[idx+1] != "file,pipe" {
				t.Fatalf("missing local protocol whitelist in %v", tc.args)
			}
			input := slices.Index(tc.args, tc.input)
			if input < 0 {
				t.Fatalf("input %q missing from %v", tc.input, tc.args)
			}
			if idx > input {
				t.Fatalf("whitelist must precede the input: %v", tc.args)
			}
		})
	}
}

func TestParseProbeReadsFormatName(t *testing.T) {
	out := []byte(`{"streams":[{"codec_type":"video","codec_name":"h264"}],"format":{"duration":"1.0","bit_rate":"1000","format_name":"mov,mp4,m4a,3gp,3g2,mj2"}}`)

	p, err := ParseProbe(out)
	if err != nil {
		t.Fatalf("ParseProbe: %v", err)
	}
	if p.FormatName != "mov,mp4,m4a,3gp,3g2,mj2" {
		t.Fatalf("format name = %q", p.FormatName)
	}
}

func TestFormatAllowed(t *testing.T) {
	for _, format := range []string{"mov,mp4,m4a,3gp,3g2,mj2", "matroska,webm", "avi", " mov , mp4 "} {
		if !formatAllowed(format) {
			t.Errorf("formatAllowed(%q) = false, want true", format)
		}
	}
	for _, format := range []string{"", "hls", "concat", "mov,hls", "image2", "mp3"} {
		if formatAllowed(format) {
			t.Errorf("formatAllowed(%q) = true, want false", format)
		}
	}
}

func TestTranscodeRejectsUnsafeContainers(t *testing.T) {
	previousProbe := ProbeFn
	previousRun := ffmpegRun
	t.Cleanup(func() {
		ProbeFn = previousProbe
		ffmpegRun = previousRun
	})

	runs := 0
	ffmpegRun = func(context.Context, []string) error {
		runs++
		return nil
	}

	for _, format := range []string{"hls", "concat", "image2", ""} {
		ProbeFn = func(context.Context, string) (Probe, error) {
			return Probe{VideoStreams: 1, VideoCodec: "h264", FormatName: format}, nil
		}
		if _, err := Transcode(context.Background(), "in.m3u8", "out.mp4"); err == nil {
			t.Fatalf("format %q: expected Transcode to reject the input", format)
		}
	}
	if runs != 0 {
		t.Fatalf("ffmpeg ran %d times on rejected containers", runs)
	}
}

func TestTranscodeFallsBackWhenRemuxFails(t *testing.T) {
	previousProbe := ProbeFn
	previousRun := ffmpegRun
	t.Cleanup(func() {
		ProbeFn = previousProbe
		ffmpegRun = previousRun
	})

	ProbeFn = func(context.Context, string) (Probe, error) {
		return Probe{
			VideoStreams: 1,
			AudioStreams: 0,
			VideoCodec:   "h264",
			Profile:      "High",
			Level:        40,
			PixFmt:       "yuv420p",
			Width:        1280,
			Height:       720,
			FPS:          30,
			BitRate:      2_000_000,
			FormatName:   "mov,mp4,m4a,3gp,3g2,mj2",
		}, nil
	}

	var calls [][]string
	ffmpegRun = func(ctx context.Context, args []string) error {
		calls = append(calls, args)
		if slices.Contains(args, "copy") {
			return errors.New("remux exploded")
		}
		return nil
	}

	remuxed, err := Transcode(context.Background(), "in.mov", "out.mp4")
	if err != nil {
		t.Fatalf("Transcode: %v", err)
	}
	if remuxed {
		t.Fatal("expected a fallback transcode, not a remux")
	}
	if len(calls) != 2 {
		t.Fatalf("expected remux then transcode, got %d calls: %v", len(calls), calls)
	}
	if !slices.Contains(calls[0], "copy") {
		t.Fatalf("first call was not a remux: %v", calls[0])
	}
	if slices.Contains(calls[1], "copy") {
		t.Fatalf("second call should be a transcode: %v", calls[1])
	}
	if !slices.Contains(calls[1], "libx264") {
		t.Fatalf("fallback did not use the encoder: %v", calls[1])
	}
}

func TestTranscodePropagatesProbeFailure(t *testing.T) {
	previousProbe := ProbeFn
	t.Cleanup(func() { ProbeFn = previousProbe })

	ProbeFn = func(context.Context, string) (Probe, error) {
		return Probe{}, errors.New("probe exploded")
	}
	if _, err := Transcode(context.Background(), "in.mov", "out.mp4"); err == nil {
		t.Fatal("expected probe failure to abort the transcode")
	}
}

func TestPosterRetriesAtZeroForShortClips(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}

	dir := t.TempDir()
	clip := filepath.Join(dir, "short.mp4")
	gen := exec.Command(ffmpeg,
		"-f", "lavfi",
		"-i", "color=c=black:s=128x96:d=0.4",
		"-c:v", "libx264",
		"-pix_fmt", "yuv420p",
		"-y", clip,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate clip: %v: %s", err, out)
	}

	poster := filepath.Join(dir, "poster.jpg")
	if err := Poster(context.Background(), clip, poster); err != nil {
		t.Fatalf("Poster: %v", err)
	}
	info, err := os.Stat(poster)
	if err != nil {
		t.Fatalf("stat poster: %v", err)
	}
	if info.Size() == 0 {
		t.Fatal("expected a nonempty poster")
	}
}

func TestPosterRemovesPartialOnFailure(t *testing.T) {
	previousRun := ffmpegRun
	t.Cleanup(func() { ffmpegRun = previousRun })

	dir := t.TempDir()
	poster := filepath.Join(dir, "poster.jpg")

	calls := 0
	ffmpegRun = func(ctx context.Context, args []string) error {
		calls++
		// Simulate a partial file left behind by a failing run.
		_ = os.WriteFile(poster, []byte("partial"), 0o644)
		return errors.New("ffmpeg exploded")
	}

	if err := Poster(context.Background(), "missing.mp4", poster); err == nil {
		t.Fatal("expected Poster to fail")
	}
	if calls != 2 {
		t.Fatalf("expected two seek attempts, got %d", calls)
	}
	if _, err := os.Stat(poster); !os.IsNotExist(err) {
		t.Fatalf("expected partial poster removed, stat err = %v", err)
	}
}
