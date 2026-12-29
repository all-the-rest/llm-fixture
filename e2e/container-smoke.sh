#!/usr/bin/env bash
set -euo pipefail

# Published-image mode: when FIXTURE_IMAGE is set it must be pinned by
# digest; pull it and skip the local build. Otherwise build locally.
if [[ -n "${FIXTURE_IMAGE:-}" ]]; then
  if ! [[ "$FIXTURE_IMAGE" =~ @sha256:[0-9a-f]{64}$ ]]; then
    echo "error: FIXTURE_IMAGE must be pinned by digest (@sha256:<64 hex lowercase>): $FIXTURE_IMAGE" >&2
    exit 1
  fi
fi

# The only other external pull is the already selected Go builder from the
# project's Dockerfile (also needed as the smoke-test runner below).
# Capture its actual immutable registry digest and runtime image ID; the
# client uses that exact ID with --pull=never.
builder_tag=golang:1.25.5-alpine
docker pull "$builder_tag"
builder_digest=$(docker image inspect --format '{{index .RepoDigests 0}}' "$builder_tag")
builder_id=$(docker image inspect --format '{{.Id}}' "$builder_tag")
[[ "$builder_digest" =~ @sha256:[0-9a-f]{64}$ && "$builder_id" =~ ^sha256:[0-9a-f]{64}$ ]]
printf 'Go builder resolved to %s (%s)\n' "$builder_digest" "$builder_id"

if [[ -n "${FIXTURE_IMAGE:-}" ]]; then
  docker pull "$FIXTURE_IMAGE"
  fixture_id=$(docker image inspect --format '{{.Id}}' "$FIXTURE_IMAGE")
  printf 'Published fixture resolved to %s (%s)\n' "$FIXTURE_IMAGE" "$fixture_id"
else
  docker build --network=none --pull=false -t fixture-smoke:local .
  fixture_id=$(docker image inspect --format '{{.Id}}' fixture-smoke:local)
fi
[[ "$fixture_id" =~ ^sha256:[0-9a-f]{64}$ ]]
test "$(docker image inspect --format '{{.Config.User}}' "$fixture_id")" = 65532:65532

net=fixture-smoke-lan
cleanup() {
  local status=$?
  if (( status != 0 )); then
    docker logs fixture-all 2>/dev/null || true
    docker logs fixture-disabled 2>/dev/null || true
  fi
  docker rm -f fixture-all fixture-disabled >/dev/null 2>&1 || true
  docker network rm "$net" >/dev/null 2>&1 || true
}
trap cleanup EXIT
docker network create --internal "$net"
test "$(docker network inspect --format '{{.Internal}}' "$net")" = true
common=(--pull=never --read-only --cap-drop=ALL --security-opt=no-new-privileges)
# Test the image's default command and explicit startup flags separately.
docker run -d --name fixture-all --network "$net" "${common[@]}" \
  -v "$PWD/e2e/all.json:/fixture/scenario.json:ro" "$fixture_id"
docker run -d --name fixture-disabled --network "$net" "${common[@]}" \
  -v "$PWD/e2e/disabled.json:/fixture/disabled.json:ro" "$fixture_id" \
  -listen 0.0.0.0:8080 -scenario /fixture/disabled.json

# Missing required scenario must fail before listening. Capture actual exit,
# not a failed Docker invocation.
set +e
startup=$(docker run --rm --network none "${common[@]}" "$fixture_id" -listen 0.0.0.0:8080 2>&1)
code=$?
set -e
test "$code" = 1
grep -F -- '-scenario is required' <<<"$startup"

# Nonroot synthetic caller on the same internal network, no host port or
# Docker socket; no service credentials, outbound proxy, module downloads,
# provider fallback or persistent filesystem.
docker run --rm --network "$net" "${common[@]}" \
  --user 65532:65532 --tmpfs /tmp:exec,mode=1777 \
  -e FIXTURE_CONTAINER_SMOKE=1 -e GOTOOLCHAIN=local -e GOPROXY=off \
  -e GOSUMDB=off -e GO111MODULE=off -e GOCACHE=/tmp/go-cache \
  -e HOME=/tmp -e CGO_ENABLED=0 \
  -v "$PWD/e2e:/smoke:ro" -w /smoke "$builder_id" \
  go test -count=1 -v -timeout=90s smoke_test.go
