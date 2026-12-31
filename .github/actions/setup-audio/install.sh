#!/usr/bin/env bash
# Installs the pinned FFmpeg and FFprobe builds into a directory. Both builds are
# immutable GitHub release assets, verified by checksum before use.
#
# Usage: install.sh <Linux|Windows> <directory>
set -euo pipefail

os=$1
directory=$2

# The cache key in action.yml hashes this file, so a new pin replaces the cache.
linux_release=https://github.com/eugeneware/ffmpeg-static/releases/download/b6.1.1 # FFmpeg 7.0.2
linux_ffmpeg_sha256=bfe8a8fc511530457b528c48d77b5737527b504a3797a9bc4866aeca69c2dffa
linux_ffprobe_sha256=25d9b6ccb05e3d9de9e04e31e2506d8dd7f9f0418981965ac6df12e8d3afd067
windows_release=https://github.com/GyanD/codexffmpeg/releases/download/9.1
windows_archive=ffmpeg-9.1-full_build.7z
windows_sha256=1a86f2c8b51b4990ae9a0b0f8bd4f345f5c79389d293ac3fda128a58ec507b16

download() { # <url> <file> <sha256>
  curl --fail --silent --show-error --location --retry 5 --retry-all-errors --output "$2" "$1"
  echo "$3  $2" | sha256sum --check -
}

mkdir -p "$directory"
scratch=$(mktemp -d "$directory/.download.XXXXXX")
trap 'rm -rf "$scratch"' EXIT

case $os in
  Linux)
    for tool in ffmpeg ffprobe; do
      checksum=linux_${tool}_sha256
      download "$linux_release/$tool-linux-x64.gz" "$scratch/$tool.gz" "${!checksum}"
      gzip --decompress "$scratch/$tool.gz"
      chmod +x "$scratch/$tool"
      mv "$scratch/$tool" "$directory/$tool"
    done
    ;;
  Windows)
    download "$windows_release/$windows_archive" "$scratch/$windows_archive" "$windows_sha256"
    # "e" flattens the archive's versioned directory.
    (cd "$scratch" && 7z e -y "$windows_archive" -r ffmpeg.exe ffprobe.exe >/dev/null)
    mv "$scratch/ffmpeg.exe" "$scratch/ffprobe.exe" "$directory/"
    ;;
  *)
    echo "unsupported operating system: $os" >&2
    exit 1
    ;;
esac
