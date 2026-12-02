#!/usr/bin/env bash
set -euo pipefail

tag="$1"
sha="$2"
if [[ ! "$tag" =~ ^(gelato|gelato-messages|gelato-docs)@((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*))$ ]]; then
  echo "Expected a stable Gelato release-unit tag, got $tag" >&2
  exit 1
fi
unit="${BASH_REMATCH[1]}"
version="${BASH_REMATCH[2]}"

if [[ "$(git rev-parse HEAD)" != "$sha" ]] ||
   [[ "$(git rev-parse "refs/tags/$tag^{commit}")" != "$sha" ]] ||
   ! git merge-base --is-ancestor "$sha" refs/remotes/origin/main; then
  echo "$tag must point at the checked-out event commit on main ($sha)" >&2
  exit 1
fi

record="$(intentional verify "$tag" --json)"
echo "$record" >&2
jq -e --arg sha "$sha" '.verified and (.baseline == false) and (.target == $sha)' <<< "$record" > /dev/null
printf 'unit=%s\nversion=%s\n' "$unit" "$version"
