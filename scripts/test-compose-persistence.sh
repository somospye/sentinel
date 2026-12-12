#!/usr/bin/env bash
set -euo pipefail

# Keep the production service's data path and volumes, but never load its .env or start the bot.
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
cd "$work"
cp "$root/docker-compose.yml" .
touch .env
mkdir -p data assets/scam models runtime
project="sentinel-storage-${RANDOM}-$$"
cat > probe.yml <<EOF
services:
  app:
    container_name: ${project}-app
    image: debian:bookworm-slim
    command: ["sleep", "infinity"]
    user: "$(id -u):$(id -g)"
    network_mode: none
EOF
compose=(docker compose -p "$project" -f docker-compose.yml -f probe.yml)
cleanup() {
  "${compose[@]}" down && rm -rf "$work"
}
trap cleanup EXIT

"${compose[@]}" up --no-build -d app
before=$("${compose[@]}" ps -q app)
config='{"100":{"log_channel_id":"200","review_images":true}}'
case_json='{"300":{"id":"300","guild_id":"100","user_id":"400","reason":"scam","status":"pending"}}'
"${compose[@]}" exec -T app sh -ec '
  test "$SENTINEL_DATA_DIR" = /app/data
  cd "$SENTINEL_DATA_DIR"
  mkdir cases
  printf "%s\n" "$1" > config.json
  printf "%s\n" "$2" > cases/100.json
' sh "$config" "$case_json"

# A retained anonymous volume would also survive recreation; check the actual host bind.
[[ $(cat data/config.json) == "$config" && $(cat data/cases/100.json) == "$case_json" ]]
"${compose[@]}" up --no-build --force-recreate -d app
after=$("${compose[@]}" ps -q app)
[[ -n "$before" && -n "$after" && "$before" != "$after" ]]
"${compose[@]}" exec -T app sh -ec '
  cd "$SENTINEL_DATA_DIR"
  test "$(cat config.json)" = "$1"
  test "$(cat cases/100.json)" = "$2"
' sh "$config" "$case_json"
printf 'Config and pending case survived Compose recreation: %.12s -> %.12s\n' "$before" "$after"
