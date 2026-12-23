#!/usr/bin/env bash
# Publishes the GitHub Release for a gelato or gelato-messages tag, with the
# notes from that version's changelog section. The release chain stages its
# files on a draft GitHub Release and never publishes it, because neither GHCR
# nor npm is a GitHub Release target. A retry leaves a published Release alone.
#
# Usage: publish-github-release.sh <tag>, in a checkout of the release commit
# with all tags.
set -euo pipefail

tag="${1:?the release tag is required}"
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
  gh release edit "$tag" --verify-tag --draft=false --latest="$latest" --notes-file - <<< "$notes"
else
  echo "The GitHub Release for $tag is already published."
fi
