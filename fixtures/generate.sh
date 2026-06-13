#!/bin/sh
# Generate short dummy MP4 videos for local UI testing.
# Requires ffmpeg.

set -e

cd "$(dirname "$0")"

mkdir -p out

for name in alice bob carol; do
    ffmpeg -f lavfi -i "testsrc=duration=3:size=320x240:rate=30" \
        -f lavfi -i "sine=frequency=1000:duration=3" \
        -pix_fmt yuv420p \
        -y "out/${name}.mp4" 2>&1 | tail -n 5
    echo "Generated out/${name}.mp4"
done
