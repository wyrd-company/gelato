#!/usr/bin/env bash
# Tests the candidate image at IMAGE_REF: its version, its OCI labels, and that
# the server in it starts and becomes ready. GITHUB_SHA names the commit the
# image was built from.
set -euo pipefail

fail() {
  echo "::error::$1" >&2
  exit 1
}

[[ "$IMAGE_REF" == "$IMAGE@$DIGEST" ]] || fail "$IMAGE_REF is not $IMAGE at $DIGEST."
docker pull --quiet "$IMAGE_REF"

actual="$(docker run --rm --network none --entrypoint gelato "$IMAGE_REF" --version)"
[[ "$actual" == "gelato version $VERSION" ]] || fail "Expected gelato version $VERSION, found: $actual"

labels="$(docker image inspect "$IMAGE_REF" --format '{{json .Config.Labels}}')"
jq -e --arg version "$VERSION" --arg revision "$GITHUB_SHA" '
  .["org.opencontainers.image.source"] == "https://github.com/wyrd-company/gelato" and
  .["org.opencontainers.image.version"] == $version and
  .["org.opencontainers.image.revision"] == $revision
' <<< "$labels" > /dev/null || fail "Unexpected OCI labels: $labels"

container="$(docker run --detach "$IMAGE_REF")"
trap 'docker rm --force --volumes "$container" > /dev/null' EXIT
for ((attempt = 0; attempt < 30; attempt++)); do
  if docker exec "$container" wget -q -O /dev/null http://127.0.0.1:23232/readyz 2> /dev/null; then
    echo "$IMAGE_REF is gelato $VERSION and its server is ready."
    exit 0
  fi
  sleep 1
done
docker logs "$container" >&2
fail "The server in $IMAGE_REF did not become ready within 30 seconds."
