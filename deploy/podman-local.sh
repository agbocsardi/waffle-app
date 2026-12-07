#!/usr/bin/env bash
set -euo pipefail

POD_NAME=${POD_NAME:-waffle-local}
APP_IMAGE=${APP_IMAGE:-waffle-app:local}
HOST_PORT=${HOST_PORT:-8081}
DATA_DIR=${DATA_DIR:-$(pwd)/.waffle-data}
# WAFFLE_SECRET_KEY encrypts stored AT Protocol credentials. Set it to reuse a
# dev database across runs; otherwise a fresh one is generated per run.
SECRET_KEY=${WAFFLE_SECRET_KEY:-$(openssl rand -base64 32)}

if ! command -v podman >/dev/null 2>&1; then
  echo "podman is not installed or not on PATH" >&2
  exit 1
fi

mkdir -p "$DATA_DIR/videos"

podman pod rm -f "$POD_NAME" >/dev/null 2>&1 || true
podman build -f deploy/Containerfile -t "$APP_IMAGE" .
podman pod create --name "$POD_NAME" -p "$HOST_PORT:80"

podman run -d \
  --name "$POD_NAME-app" \
  --pod "$POD_NAME" \
  -v "$DATA_DIR:/data:Z" \
  -e WAFFLE_ADDR=127.0.0.1:8080 \
  -e WAFFLE_DB=/data/waffle.db \
  -e WAFFLE_VIDEOS_DIR=/data/videos \
  -e WAFFLE_BLOB_CACHE_DIR=/data/blobcache \
  -e WAFFLE_SECRET_KEY="$SECRET_KEY" \
  -e WAFFLE_SECURE_COOKIES=false \
  "$APP_IMAGE"

podman run -d \
  --name "$POD_NAME-caddy" \
  --pod "$POD_NAME" \
  -v "$(pwd)/deploy/Caddyfile.local:/etc/caddy/Caddyfile:ro,Z" \
  docker.io/library/caddy:2-alpine

echo "Waffle is running at http://127.0.0.1:$HOST_PORT"
echo "LAN testing may work at http://<your-mac-lan-ip>:$HOST_PORT"
echo
podman pod ps --filter "name=$POD_NAME"
