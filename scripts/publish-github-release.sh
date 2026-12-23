#!/usr/bin/env bash
# Publishes the GitHub Release for a gelato or gelato-messages tag, with the
# notes from that version's changelog section. The release chain stages its
# files on a draft GitHub Release and never publishes it, because neither GHCR
# nor npm is a GitHub Release target. Publishing the draft publishes every file
# on it, so the draft must hold exactly the files the build prepared for it.
# A retry leaves a published Release alone.
#
# Usage: publish-github-release.sh <tag> <built files>, in a checkout of the
# release commit with all tags. The folder holds the files the build prepared
# for staging, as <publish target>/<file>.
set -euo pipefail

tag="${1:?the release tag is required}"
built="${2:?the folder of built files is required}"
unit="${tag%@*}"
version="${tag##*@}"

changelog="$(jq -er --arg unit "$unit" \
  '.release_units[$unit] | select(.release_record == "required").changelog' \
  .intentional/release-model.json)"
notes="$(awk -v heading="## $version" '
  $0 == heading { found = 1; next }
  found && /^## / { exit }
  found { print }
' "$changelog")"
if [[ -z "${notes//[[:space:]]/}" ]]; then
  echo "::error::$changelog has no release notes for $version." >&2
  exit 1
fi

# Only the highest stable server version is the repository's latest Release.
latest=false
if [[ "$unit" == gelato && "$version" != *-* ]] &&
   [[ "$(git tag --list 'gelato@*' | grep -v -- - | sort -V | tail -n 1)" == "$tag" ]]; then
  latest=true
fi

if ! draft="$(gh release view "$tag" --json isDraft --jq .isDraft 2>&1)"; then
  if [[ "$draft" != "release not found" ]]; then
    echo "::error::Could not read the GitHub Release for $tag: $draft" >&2
    exit 1
  fi
  gh release create "$tag" --verify-tag --title "$tag" --latest="$latest" --notes-file - <<< "$notes"
elif [[ "$draft" == true ]]; then
  staged="$(cd "$built" && sha256sum -- */* | jq -Rnc '
    [inputs | capture("^(?<sha256>[0-9a-f]{64})  (?<target>[^/]+)/(?<name>.+)$")]
    | {targets: (group_by(.target) | map({key: .[0].target, value: {files: map({name, sha256})}}) | from_entries)}
  ')"
  STAGED="$staged" bash .github/actions/intentional-release/staged/check-draft.sh "$tag"
  gh release edit "$tag" --verify-tag --draft=false --latest="$latest" --notes-file - <<< "$notes"
else
  echo "The GitHub Release for $tag is already published."
fi
