// Package media holds the FFmpeg probing, encoding, remuxing and poster logic
// used by the AT Protocol backend. It depends only on the standard library.
package media

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

const (
	// MaxShortSide and MaxLongSide bound the encoded frame so the result stays
	// light enough for mobile playback.
	MaxShortSide = 720
	MaxLongSide  = 1280
	// MaxFPS bounds the encoded frame rate.
	MaxFPS = 30
	// RemuxMaxBitRate is the highest source bitrate we are willing to pass
	// through untouched. Anything higher gets re-encoded.
	RemuxMaxBitRate = 4_000_000
)

// allowedFormats are the self-contained container formats an upload may use.
// Streaming, playlist and concat formats are rejected.
var allowedFormats = map[string]bool{
	"mov": true, "mp4": true, "m4a": true, "3gp": true, "3g2": true, "mj2": true,
	"matroska": true, "webm": true,
	"avi": true,
}

// Probe is the subset of ffprobe output the encoders care about.
type Probe struct {
	VideoStreams   int
	AudioStreams   int
	VideoCodec     string
	Profile        string
	Level          int
	PixFmt         string
	ColorTransfer  string
	ColorPrimaries string
	AudioCodec     string
	AudioProfile   string
	AudioChannels  int
	Width          int
	Height         int
	// Rotation is the display rotation in degrees, or 0 for an upright stream.
	Rotation int
	// FormatName is ffprobe's comma-separated container format names.
	FormatName string
	FPS        float64
	BitRate    int64
	DurationMs int64
}

// ProbeArgs builds the ffprobe invocation that reads the fields in Probe.
func ProbeArgs(path string) []string {
	return []string{
		"-v", "error",
		"-print_format", "json",
		"-show_entries", "format=duration,bit_rate,format_name:stream=codec_type,codec_name,profile,level,pix_fmt,width,height,avg_frame_rate,color_transfer,color_primaries,channels:stream_tags=rotate:stream_side_data=rotation",
		"-protocol_whitelist", "file,pipe",
		path,
	}
}

type probeDocument struct {
	Streams []probeStream `json:"streams"`
	Format  struct {
		Duration   string `json:"duration"`
		BitRate    string `json:"bit_rate"`
		FormatName string `json:"format_name"`
	} `json:"format"`
}

type probeStream struct {
	CodecType      string `json:"codec_type"`
	CodecName      string `json:"codec_name"`
	Profile        string `json:"profile"`
	Level          int    `json:"level"`
	PixFmt         string `json:"pix_fmt"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	AvgFrameRate   string `json:"avg_frame_rate"`
	ColorTransfer  string `json:"color_transfer"`
	ColorPrimaries string `json:"color_primaries"`
	Channels       int    `json:"channels"`
	Tags           *struct {
		Rotate string `json:"rotate"`
	} `json:"tags"`
	SideDataList []struct {
		Rotation json.Number `json:"rotation"`
	} `json:"side_data_list"`
}

func ParseProbe(out []byte) (Probe, error) {
	var doc probeDocument
	if err := json.Unmarshal(out, &doc); err != nil {
		return Probe{}, fmt.Errorf("parse ffprobe output: %w", err)
	}

	var p Probe
	videoFound := false
	for _, stream := range doc.Streams {
		switch stream.CodecType {
		case "video":
			p.VideoStreams++
			if !videoFound {
				videoFound = true
				p.VideoCodec = stream.CodecName
				p.Profile = stream.Profile
				p.Level = stream.Level
				p.PixFmt = stream.PixFmt
				p.Width = stream.Width
				p.Height = stream.Height
				p.ColorTransfer = stream.ColorTransfer
				p.ColorPrimaries = stream.ColorPrimaries
				p.FPS = parseRational(stream.AvgFrameRate)
				p.Rotation = streamRotation(stream)
			}
		case "audio":
			p.AudioStreams++
			if p.AudioStreams == 1 {
				p.AudioCodec = stream.CodecName
				p.AudioProfile = stream.Profile
				p.AudioChannels = stream.Channels
			}
		}
	}

	p.BitRate = parseInt(doc.Format.BitRate)
	p.FormatName = doc.Format.FormatName
	if sec, ok := parseFloat(doc.Format.Duration); ok && sec > 0 {
		p.DurationMs = int64(math.Round(sec * 1000))
	}
	return p, nil
}

// formatAllowed reports whether a probed container format is one this package
// is willing to hand to FFmpeg.
func formatAllowed(formatName string) bool {
	names := strings.Split(formatName, ",")
	for _, name := range names {
		if !allowedFormats[strings.TrimSpace(name)] {
			return false
		}
	}
	return true
}

// streamRotation reports the display rotation of a stream, preferring a
// non-zero display-matrix rotation over the legacy rotate tag.
func streamRotation(stream probeStream) int {
	for _, side := range stream.SideDataList {
		deg, ok := parseFloat(side.Rotation.String())
		if !ok {
			continue
		}
		rotation := int(math.Round(deg))
		if rotation%360 != 0 {
			return rotation
		}
	}
	if stream.Tags != nil {
		if rotation, err := strconv.Atoi(strings.TrimSpace(stream.Tags.Rotate)); err == nil && rotation%360 != 0 {
			return rotation
		}
	}
	return 0
}

// parseRational converts an ffprobe rational such as "30000/1001" to a float.
func parseRational(value string) float64 {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	num, den, ok := strings.Cut(value, "/")
	if !ok {
		f, ok := parseFloat(value)
		if !ok {
			return 0
		}
		return f
	}
	n, okNum := parseFloat(num)
	d, okDen := parseFloat(den)
	if !okNum || !okDen || d == 0 {
		return 0
	}
	return n / d
}

// parseFloat accepts a finite float, rejecting NaN, infinities and junk.
func parseFloat(value string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// parseInt accepts a non-negative integer and returns 0 for anything else.
func parseInt(value string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// CanRemux reports whether a stream can be copied into an MP4 container
// without re-encoding. Any doubt means transcode.
func CanRemux(p Probe) bool {
	if p.VideoStreams != 1 || p.AudioStreams > 1 {
		return false
	}
	if p.VideoCodec != "h264" {
		return false
	}
	switch p.Profile {
	case "Baseline", "Constrained Baseline", "Main", "High":
	default:
		return false
	}
	if p.Level <= 0 || p.Level > 40 {
		return false
	}
	if p.PixFmt != "yuv420p" {
		return false
	}
	// HDR and BT.2020 sources lose their look when copied into an SDR pipeline.
	if p.ColorTransfer == "smpte2084" || p.ColorTransfer == "arib-std-b67" {
		return false
	}
	if p.ColorPrimaries == "bt2020" {
		return false
	}
	// A rotated stream copied as-is stays rotated on playback, so re-encode.
	if p.Rotation != 0 {
		return false
	}
	if p.Width <= 0 || p.Height <= 0 {
		return false
	}
	short, long := p.Width, p.Height
	if short > long {
		short, long = long, short
	}
	if short > MaxShortSide || long > MaxLongSide {
		return false
	}
	if p.FPS <= 0 || p.FPS > 30.5 {
		return false
	}
	if p.BitRate <= 0 || p.BitRate > RemuxMaxBitRate {
		return false
	}
	if p.AudioStreams == 1 {
		if p.AudioCodec != "aac" || p.AudioProfile != "LC" {
			return false
		}
		if p.AudioChannels <= 0 || p.AudioChannels > 2 {
			return false
		}
	}
	return true
}

// inputArgs is the input specification every invocation shares. The protocol
// whitelist must precede the input it constrains.
func inputArgs(in string) []string {
	return []string{"-protocol_whitelist", "file,pipe", "-i", in}
}

// TranscodeArgs builds the H.264/AAC encode used when a remux is unsafe.
func TranscodeArgs(in, out string) []string {
	return append(inputArgs(in),
		"-map", "0:v:0",
		"-map", "0:a:0?",
		"-map_metadata", "-1",
		"-map_chapters", "-1",
		"-vf", "scale='if(gte(iw,ih),min(1280,iw),min(720,iw))':'if(gte(iw,ih),min(720,ih),min(1280,ih))':force_original_aspect_ratio=decrease:force_divisible_by=2",
		"-fpsmax", "30",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", "24",
		"-maxrate", "2500k",
		"-bufsize", "5000k",
		"-profile:v", "high",
		"-level:v", "4.0",
		"-pix_fmt", "yuv420p",
		"-g", "60",
		"-c:a", "aac",
		"-b:a", "96k",
		"-ac", "2",
		"-movflags", "+faststart",
		"-y",
		out,
	)
}

// RemuxArgs builds the stream-copy invocation for compliant sources.
func RemuxArgs(in, out string) []string {
	return append(inputArgs(in),
		"-map", "0:v:0",
		"-map", "0:a:0?",
		"-map_metadata", "-1",
		"-map_chapters", "-1",
		"-c", "copy",
		"-movflags", "+faststart",
		"-y",
		out,
	)
}

// PosterArgs builds the single-frame JPEG extraction invocation.
func PosterArgs(seek, in, out string) []string {
	args := append([]string{"-ss", seek}, inputArgs(in)...)
	return append(args,
		"-frames:v", "1",
		"-vf", "scale='min(640,iw)':-2",
		"-q:v", "5",
		"-y",
		out,
	)
}

// ProbeFn reads stream metadata. It is a variable so tests can replace it.
var ProbeFn = func(ctx context.Context, path string) (Probe, error) {
	cmd := exec.CommandContext(ctx, "ffprobe", ProbeArgs(path)...)
	out, err := cmd.Output()
	if err != nil {
		return Probe{}, fmt.Errorf("ffprobe %s: %w", path, err)
	}
	return ParseProbe(out)
}

// ffmpegRun executes one ffmpeg invocation. It is a variable so tests can
// substitute a fake encoder.
var ffmpegRun = func(ctx context.Context, args []string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, tailLine(out))
	}
	return nil
}

// Transcode turns in into a Safari-compatible MP4 at out. It copies the
// streams when the probe says that is safe and re-encodes otherwise. The
// returned flag reports whether the result was remuxed.
func Transcode(ctx context.Context, in, out string) (remuxed bool, err error) {
	probe, err := ProbeFn(ctx, in)
	if err != nil {
		return false, fmt.Errorf("probe %s: %w", in, err)
	}
	// An upload whose container cannot be identified, or which is a playlist or
	// stream wrapper, never reaches FFmpeg.
	if !formatAllowed(probe.FormatName) {
		return false, fmt.Errorf("input %s has unsupported container format %q", in, probe.FormatName)
	}

	if CanRemux(probe) {
		if err := ffmpegRun(ctx, RemuxArgs(in, out)); err == nil {
			return true, nil
		} else {
			slog.Warn("remux failed, falling back to transcode", "input", in, "error", err)
		}
	}

	if err := ffmpegRun(ctx, TranscodeArgs(in, out)); err != nil {
		return false, err
	}
	return false, nil
}

// Poster extracts a JPEG poster frame. A clip shorter than the default seek
// produces nothing, so the seek is retried at zero. A stale or partial poster
// is removed first so an empty file always means failure.
func Poster(ctx context.Context, video, poster string) error {
	const (
		defaultSeek  = "00:00:01"
		fallbackSeek = "00:00:00"
	)

	if err := os.Remove(poster); err != nil && !os.IsNotExist(err) {
		slog.Warn("remove stale poster", "path", poster, "error", err)
	}

	firstErr := ffmpegRun(ctx, PosterArgs(defaultSeek, video, poster))
	if firstErr == nil {
		if ok := fileHasBytes(poster); ok {
			return nil
		}
		firstErr = fmt.Errorf("poster %s is empty", poster)
	}
	if err := os.Remove(poster); err != nil && !os.IsNotExist(err) {
		slog.Warn("remove partial poster", "path", poster, "error", err)
	}
	slog.Debug("retrying poster at zero", "video", video, "error", firstErr)

	if err := ffmpegRun(ctx, PosterArgs(fallbackSeek, video, poster)); err != nil {
		os.Remove(poster)
		return err
	}
	if !fileHasBytes(poster) {
		os.Remove(poster)
		return fmt.Errorf("poster %s is empty", poster)
	}
	return nil
}

func fileHasBytes(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Size() > 0
}

// tailLine returns the last non-empty output line, bounded for logs.
func tailLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(last) > 500 {
		return last[len(last)-500:]
	}
	return last
}
