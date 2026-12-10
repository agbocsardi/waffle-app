#!/bin/sh
# Generate the small portrait demo clips the apps play while they run on sample
# data (no core data layer yet). Committed so app builds need no ffmpeg.
set -e
cd "$(dirname "$0")"
mkdir -p demo
i=0
for spec in anna:F6C98A:4A5868:8 leo:BFD8B0:5C6B57:11 mia:F2E2C4:6A5A70:7 mum:9EC3D9:3F5466:9; do
    name=$(echo "$spec" | cut -d: -f1)
    c0=$(echo "$spec" | cut -d: -f2)
    c1=$(echo "$spec" | cut -d: -f3)
    d=$(echo "$spec" | cut -d: -f4)
    ffmpeg -loglevel error \
        -f lavfi -i "gradients=s=360x640:c0=0x${c0}:c1=0x${c1}:x0=0:y0=0:x1=360:y1=640:speed=0.03:duration=${d}:rate=24" \
        -f lavfi -i "sine=frequency=$((180 + i * 40)):duration=${d}" -af volume=0.05 \
        -c:v libx264 -profile:v high -pix_fmt yuv420p -crf 34 -preset slow \
        -c:a aac -b:a 32k -movflags +faststart -y "demo/${name}.mp4"
    i=$((i + 1))
done
