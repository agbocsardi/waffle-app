// Command encdemo seals an HLS output into the encrypted demo fixture.
//
// It is the second half of scripts/make-encrypted-demo: ffmpeg joins the clips
// in fixtures/videos/demo into one portrait clip and muxes it as fragmented-MP4
// HLS (init.mp4, seg<N>.m4s, index.m3u8) plus a poster.jpg. This command reads
// that playlist, seals the init, every segment and the poster with core/media
// under the public demo key, writes each sealed blob to <out>/blobs/<cid> under
// its raw CID, and writes <out>/record.json: an app.waffle.temp.video record
// with encryptedMedia, validated before it is written.
//
// Usage: encdemo -in <hls dir> -out <fixture dir> -width <w> -height <h>
//
// The output is fixture material for the simulator and emulator, never real
// data: the key is committed and public.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/blob"
	"github.com/agbocsardi/waffle-app/core/media"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "encdemo: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	in := flag.String("in", "", "directory holding index.m3u8, the init, the segments and poster.jpg")
	out := flag.String("out", "", "fixture directory to write blobs/ and record.json into")
	width := flag.Int64("width", 0, "video width for the record's aspect ratio")
	height := flag.Int64("height", 0, "video height for the record's aspect ratio")
	createdAt := flag.String("createdAt", "2026-12-10T20:00:00.000Z", "the record's createdAt")
	flag.Parse()
	if *in == "" || *out == "" {
		flag.Usage()
		return errors.New("both -in and -out are required")
	}
	if *width <= 0 || *height <= 0 {
		return errors.New("-width and -height must be positive")
	}

	playlist, err := parsePlaylist(filepath.Join(*in, "index.m3u8"))
	if err != nil {
		return err
	}
	key := media.DemoKey()
	count := uint32(len(playlist.segments))

	blobsDir := filepath.Join(*out, "blobs")
	// Drop blobs a previous run wrote: a fixture directory holds exactly the
	// blobs its record names.
	if err := os.RemoveAll(blobsDir); err != nil {
		return fmt.Errorf("clear blobs: %w", err)
	}
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		return fmt.Errorf("create blobs: %w", err)
	}

	record := waffle.VideoRecord{
		Type:      waffle.CollectionVideo,
		CreatedAt: *createdAt,
		Media: waffle.Media{
			Kind:   waffle.MediaKindEncrypted,
			Scheme: media.Scheme,
			// The placeholder key fields stand in for spec/group-keys.md. The
			// demo key is public, so its name says where it came from.
			KeyRef: "demo",
		},
	}

	initPlain, err := os.ReadFile(filepath.Join(*in, playlist.init))
	if err != nil {
		return fmt.Errorf("read init: %w", err)
	}
	record.Media.Init, err = sealBlob(blobsDir, key, media.KindInit, 0, count, initPlain)
	if err != nil {
		return err
	}

	var totalMs int64
	for i, segment := range playlist.segments {
		plain, err := os.ReadFile(filepath.Join(*in, segment.name))
		if err != nil {
			return fmt.Errorf("read segment %d: %w", i, err)
		}
		ref, err := sealBlob(blobsDir, key, media.KindSegment, uint32(i), count, plain)
		if err != nil {
			return fmt.Errorf("seal segment %d: %w", i, err)
		}
		record.Media.Segments = append(record.Media.Segments, waffle.Segment{
			Blob:       ref,
			DurationMs: segment.durationMs,
		})
		totalMs += segment.durationMs
	}

	// The poster is optional in the record; the fixture has one so the apps can
	// show a still before playback starts.
	posterPlain, err := os.ReadFile(filepath.Join(*in, "poster.jpg"))
	switch {
	case err == nil:
		poster, err := sealBlob(blobsDir, key, media.KindPoster, 0, count, posterPlain)
		if err != nil {
			return fmt.Errorf("seal poster: %w", err)
		}
		record.Media.Poster = &poster
	case errors.Is(err, os.ErrNotExist):
		// No poster in the input: the record simply has none.
	default:
		return fmt.Errorf("read poster: %w", err)
	}

	record.DurationMs = totalMs
	record.AspectRatio = &waffle.AspectRatio{Width: *width, Height: *height}
	// The record is what readers trust, so it must pass the same checks a
	// reader applies before it is written.
	if err := record.Validate(); err != nil {
		return fmt.Errorf("generated record is invalid: %w", err)
	}
	if !record.Media.Playable() {
		return errors.New("generated record is not playable")
	}

	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal record: %w", err)
	}
	raw = append(raw, '\n')
	recordPath := filepath.Join(*out, "record.json")
	if err := os.WriteFile(recordPath, raw, 0o644); err != nil {
		return fmt.Errorf("write record: %w", err)
	}

	// Read the record back the way a reader will, so a fixture that would fail
	// to open never lands in the tree.
	if err := checkRecord(recordPath, count); err != nil {
		return err
	}
	fmt.Printf("encdemo: %d segments, %d ms, %d blobs in %s\n",
		count, totalMs, int(count)+1+boolInt(record.Media.Poster != nil), blobsDir)
	return nil
}

// sealBlob seals plaintext as its place in the record and stores it under its
// raw CID, returning the record reference.
func sealBlob(blobDir string, key []byte, kind media.Kind, index, count uint32, plaintext []byte) (spaces.BlobRef, error) {
	sealed, err := media.Seal(key, kind, index, count, plaintext)
	if err != nil {
		return spaces.BlobRef{}, err
	}
	cid, err := blob.CIDForRaw(bytes.NewReader(sealed))
	if err != nil {
		return spaces.BlobRef{}, fmt.Errorf("hash sealed blob: %w", err)
	}
	if err := os.WriteFile(filepath.Join(blobDir, cid), sealed, 0o644); err != nil {
		return spaces.BlobRef{}, fmt.Errorf("write sealed blob: %w", err)
	}
	var ref spaces.BlobRef
	ref.Type = "blob"
	ref.Ref.Link = cid
	ref.MimeType = "application/octet-stream"
	ref.Size = int64(len(sealed))
	return ref, nil
}

// checkRecord reads the written record back, validates it and decrypts every
// blob it names from the fixture directory.
func checkRecord(recordPath string, count uint32) error {
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		return fmt.Errorf("read back record: %w", err)
	}
	var record waffle.VideoRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return fmt.Errorf("decode written record: %w", err)
	}
	if err := record.Validate(); err != nil {
		return fmt.Errorf("written record: %w", err)
	}
	if n := uint32(len(record.Media.Segments)); n != count {
		return fmt.Errorf("written record has %d segments, want %d", n, count)
	}
	blobDir := filepath.Join(filepath.Dir(recordPath), "blobs")
	open := func(kind media.Kind, index uint32, ref spaces.BlobRef) error {
		sealed, err := os.ReadFile(filepath.Join(blobDir, ref.Ref.Link))
		if err != nil {
			return err
		}
		_, err = media.Open(media.DemoKey(), kind, index, count, sealed)
		return err
	}
	if err := open(media.KindInit, 0, record.Media.Init); err != nil {
		return fmt.Errorf("written init: %w", err)
	}
	if record.Media.Poster != nil {
		if err := open(media.KindPoster, 0, *record.Media.Poster); err != nil {
			return fmt.Errorf("written poster: %w", err)
		}
	}
	for i, segment := range record.Media.Segments {
		if err := open(media.KindSegment, uint32(i), segment.Blob); err != nil {
			return fmt.Errorf("written segment %d: %w", i, err)
		}
	}
	return nil
}

// playlist is the part of an HLS media playlist the record needs.
type playlist struct {
	init     string
	segments []playlistSegment
}

// playlistSegment is one segment file and its EXTINF duration.
type playlistSegment struct {
	name       string
	durationMs int64
}

// parsePlaylist reads the init URI and the segment list with its EXTINF
// durations. Segment start times are never stored, so only the durations cross
// into the record.
func parsePlaylist(path string) (playlist, error) {
	file, err := os.Open(path)
	if err != nil {
		return playlist{}, fmt.Errorf("read playlist: %w", err)
	}
	defer file.Close()

	var out playlist
	var pendingMs int64
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			uri, err := mapURI(line)
			if err != nil {
				return playlist{}, err
			}
			out.init = uri
		case strings.HasPrefix(line, "#EXTINF:"):
			value := strings.TrimPrefix(line, "#EXTINF:")
			if comma := strings.IndexByte(value, ','); comma >= 0 {
				value = value[:comma]
			}
			seconds, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return playlist{}, fmt.Errorf("playlist EXTINF %q: %w", value, err)
			}
			pendingMs = int64(math.Round(seconds * 1000))
		case strings.HasPrefix(line, "#"):
			continue
		default:
			if pendingMs <= 0 {
				return playlist{}, fmt.Errorf("playlist segment %q has no EXTINF duration", line)
			}
			out.segments = append(out.segments, playlistSegment{name: line, durationMs: pendingMs})
			pendingMs = 0
		}
	}
	if err := scanner.Err(); err != nil {
		return playlist{}, fmt.Errorf("read playlist: %w", err)
	}
	if out.init == "" {
		return playlist{}, errors.New("playlist has no EXT-X-MAP init")
	}
	if len(out.segments) == 0 {
		return playlist{}, errors.New("playlist has no segments")
	}
	return out, nil
}

// mapURI extracts the URI attribute from an EXT-X-MAP line.
func mapURI(line string) (string, error) {
	const prefix = `URI="`
	start := strings.Index(line, prefix)
	if start < 0 {
		return "", fmt.Errorf("playlist EXT-X-MAP has no URI: %s", line)
	}
	rest := line[start+len(prefix):]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return "", fmt.Errorf("playlist EXT-X-MAP URI is unterminated: %s", line)
	}
	return rest[:end], nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
