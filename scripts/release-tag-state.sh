#!/usr/bin/env bash
set -euo pipefail

tag="$1"
sha="$2"
refs="$(git ls-remote --tags origin "refs/tags/$tag^{}" 'refs/tags/gelato@*')"
if ! awk -v ref="refs/tags/$tag^{}" -v sha="$sha" '$1 == sha && $2 == ref { found = 1 } END { exit !found }' <<< "$refs"; then
  echo "The remote annotated tag $tag must still point at $sha" >&2
  exit 1
fi

# Only a stable server tag can move the image and GitHub Release aliases.
highest="$(awk '
  $2 ~ /^refs\/tags\/gelato@(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\^\{\}$/ {
    sub(/^refs\/tags\/gelato@/, "", $2)
    sub(/\^\{\}$/, "", $2)
    print $2
  }
' <<< "$refs" | sort -V | tail -n 1)"
if [[ "$tag" == "gelato@$highest" ]]; then
  echo true
else
  echo false
fi
