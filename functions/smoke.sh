#!/usr/bin/env bash
set -euo pipefail

checks="$(realpath "$(dirname "$0")/smoke.cjs")"
work="$(mktemp -d)"
cleanup() {
  if [[ -n "${host:-}" ]]; then kill "$host" 2>/dev/null || true; fi
  if [[ -n "${storage:-}" ]]; then kill "$storage" 2>/dev/null || true; fi
  rm -rf -- "$work"
}
trap cleanup EXIT
unzip -q "$1" -d "$work/site"
cd "$work/site"
test -x app
test -f host.json
# Flex loads ./app; Core Tools looks for the same executable at bin/app.
mkdir bin
ln -s ../app bin/app

touch "$work/storage.log" "$work/host.log"
azurite --silent --skipApiVersionCheck --location "$work/storage" >"$work/storage.log" 2>&1 &
storage=$!
for ((i=0; i<30; i++)); do
  if grep -q 'Table service.*successfully listen' "$work/storage.log"; then break; fi
  kill -0 "$storage" || { cat "$work/storage.log"; exit 1; }
  sleep 1
done
grep -q 'Table service.*successfully listen' "$work/storage.log" || { cat "$work/storage.log"; exit 1; }

# Do not inherit a developer's Azure settings, Spotify credentials or queue.
env -i PATH="$PATH" HOME="$HOME" \
  FUNCTIONS_WORKER_RUNTIME=native AzureWebJobsStorage=UseDevelopmentStorage=true \
  AZURE_CLIENT_ID=00000000-0000-0000-0000-000000000001 \
  SHARE_BLOB_ENDPOINT=https://state.invalid/ DISCOVERY_QUEUE_ENDPOINT=https://queue.invalid/ \
  REDIRECT_URI=https://mixtape.example/api/callback SPOTIFY_ID=fixture SPOTIFY_SECRET=fixture \
  SESSION_ENCRYPTION_KEY="$(openssl rand -base64 32)" \
  func start --go --no-build --port 7071 --timeout 120 >"$work/host.log" 2>&1 &
host=$!
for ((i=0; i<125; i++)); do
  if ! kill -0 "$host" 2>/dev/null; then break; fi
  if grep -q 'webApi:' "$work/host.log" && curl -fsS -o /dev/null http://127.0.0.1:7071/api/config; then
    grep -q 'discoveryWorker: queueTrigger' "$work/host.log"
    grep -q 'cleanupState: timerTrigger' "$work/host.log"
    node "$checks"
    exit 0
  fi
  sleep 1
done
tail -40 "$work/host.log"
exit 1
