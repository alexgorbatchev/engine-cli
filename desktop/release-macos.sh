#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 ]]; then
  echo "Usage: bash desktop/release-macos.sh --package-only | <release-notes.md>" >&2
  exit 2
fi
if [[ "$(uname -s)" != Darwin || "$(uname -m)" != arm64 ]]; then
  echo "Release Engine Companion from an Apple Silicon Mac." >&2
  exit 2
fi
: "${ENGINE_COMPANION_SIGNING_IDENTITY:?Set the Developer ID Application signing identity}"
publish=true
if [[ "$1" == --package-only ]]; then
  publish=false
else
  notes="$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"
  [[ -s "$notes" ]] || { echo "Provide a non-empty release notes file." >&2; exit 2; }
fi

cd "$(dirname "${BASH_SOURCE[0]}")/.."
repo=alexgorbatchev/engine-cli
revision="$(git rev-parse HEAD)"
if [[ -n "$(git status --porcelain)" ]]; then
  echo "Release from a clean Git checkout." >&2
  exit 2
fi
version="$(sed -n 's/^version = "\([^"]*\)"$/\1/p' desktop/Cargo.toml)"
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
tag="companion-macos-v$version"
asset="engine-companion-v$version-macos-arm64.dmg"
output="$PWD/.dist/companion-macos"
staged="$output/release-$version"
manifest=desktop/releases.json
# The LGPL source offer for the bundled FFmpeg: the exact archive it was built from.
source_archive="$(sed -n 's/^version=/ffmpeg-/p' desktop/ffmpeg-macos.sh).tar.xz"

if "$publish"; then
  case "$(git remote get-url origin)" in
    "git@github.com:$repo.git"|"https://github.com/$repo.git"|"https://github.com/$repo") ;;
    *) echo "The origin remote must point to github.com/$repo." >&2; exit 2 ;;
  esac
  git fetch origin refs/heads/main:refs/remotes/origin/main
  upstream="$(git rev-parse origin/main)"
  git merge-base --is-ancestor "$revision" "$upstream" || {
    echo "Publish from a commit on origin/main." >&2
    exit 2
  }
  gh auth status --hostname github.com
fi

mkdir -p "$output"
lock="$output/.release-lock-$version"
if ! mkdir "$lock"; then
  echo "Release $version is already running. Remove $lock only after confirming it has stopped." >&2
  exit 1
fi
scratch=""
manifest_snapshot=""
cleanup() {
  rmdir "$lock"
  if [[ -n "$scratch" ]]; then rm -rf "$scratch"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if "$publish"; then
  scratch="$(mktemp -d)"
  manifest_snapshot="$scratch/current-releases.json"
  git show "$upstream:$manifest" > "$manifest_snapshot"
fi
if [[ ! -d "$staged" ]]; then
  bash desktop/bundle-macos.sh --release
  cp "$output/ffmpeg/$source_archive" "$staged/"
  printf '%s\n' "$revision" > "$staged/source-revision"
fi
if [[ ! -f "$staged/source-revision" || "$(cat "$staged/source-revision")" != "$revision" ]]; then
  echo "The staged release does not belong to this commit. Move it aside before rebuilding." >&2
  exit 1
fi
bash desktop/notarize-macos.sh "$staged"
if ! "$publish"; then exit 0; fi

check_remote_tag() {
  local tagged pinned
  tagged="$(git ls-remote --tags origin "refs/tags/$tag" "refs/tags/$tag^{}")"
  if [[ -z "$tagged" && "$1" == optional ]]; then return; fi
  pinned="$(awk -v tag="refs/tags/$tag" '$2 == tag { ref=$1 } $2 == tag "^{}" { peeled=$1 } END { print (peeled ? peeled : ref) }' <<< "$tagged")"
  if [[ "$pinned" != "$revision" ]]; then
    echo "$tag already points to a different commit." >&2
    exit 1
  fi
}

digest="$(cut -d ' ' -f1 "$staged/$asset.sha256")"
jq --arg latest "$version" --arg sha256 "$digest" \
  --arg requested_minimum "${ENGINE_COMPANION_MACOS_MINIMUM:-}" '
  def version:
    if test("^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$")
    then split(".") | map(tonumber) else error("Expected a version in X.Y.Z format") end;
  (.macos_arm64.minimum // $latest) as $previous_minimum |
  (if $requested_minimum == "" then $previous_minimum else $requested_minimum end) as $minimum |
  if ($minimum | version) > ($latest | version)
    or ($minimum | version) < ($previous_minimum | version)
    or (.macos_arm64.latest // $latest | version) > ($latest | version)
  then error("Invalid macOS release range")
  elif (.macos_arm64.latest == $latest and .macos_arm64.sha256 != $sha256)
  then error("This macOS version already has a different package")
  else .macos_arm64 = {$latest, $minimum, $sha256} end
' "$manifest_snapshot" > "$scratch/releases.json"

check_remote_tag optional
if ! gh release view "$tag" --repo "$repo" --json isDraft,targetCommitish > "$scratch/release.json"; then
  gh release create "$tag" --repo "$repo" --target "$revision" --draft --latest=false \
    --title "Engine Companion $version for macOS (Apple Silicon)" --notes-file "$notes"
  gh release view "$tag" --repo "$repo" --json isDraft,targetCommitish > "$scratch/release.json"
fi
jq -e --arg revision "$revision" '.targetCommitish == $revision' "$scratch/release.json" >/dev/null || {
  echo "$tag was created for a different commit." >&2
  exit 1
}
if jq -e '.isDraft' "$scratch/release.json" >/dev/null; then
  gh release view "$tag" --repo "$repo" --json assets > "$scratch/assets.json"
  for file in "$asset" "$asset.sha256" "$source_archive"; do
    if ! jq -e --arg file "$file" 'any(.assets[]; .name == $file)' "$scratch/assets.json" >/dev/null; then
      gh release upload "$tag" "$staged/$file" --repo "$repo"
    fi
  done
fi
for file in "$asset" "$asset.sha256" "$source_archive"; do
  gh release download "$tag" --repo "$repo" --pattern "$file" --dir "$scratch"
  cmp "$staged/$file" "$scratch/$file"
done
if jq -e '.isDraft' "$scratch/release.json" >/dev/null; then
  gh release edit "$tag" --repo "$repo" --draft=false --latest=false
fi
check_remote_tag required
gh release view "$tag" --repo "$repo" --json isDraft,url --jq 'if .isDraft then error("Release is still a draft") else .url end'
cp "$scratch/releases.json" "$staged/releases.json"
echo "Release manifest to commit: $staged/releases.json"
