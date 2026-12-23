#!/usr/bin/env bash
# Builds the audio decoder that Engine Companion bundles. Prints the program's path.
#
# The configuration stays within FFmpeg's LGPL parts: never add --enable-gpl,
# --enable-version3 or --enable-nonfree. It reads the audio files Engine CLI
# imports and writes only the sample formats that internal/pcm requests.
set -euo pipefail

version=9.1
sha256=1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433
url="https://ffmpeg.org/releases/ffmpeg-$version.tar.xz"
flags=(
  --disable-everything
  --disable-autodetect
  --disable-doc
  --disable-debug
  --disable-network
  --disable-ffplay
  --disable-ffprobe
  --enable-protocol=fd,pipe
  --enable-demuxer=aac,aiff,caf,flac,mov,mp3,ogg,w64,wav
  --enable-decoder=aac,alac,flac,mp2,mp3float,opus,vorbis
  --enable-decoder=pcm_alaw,pcm_mulaw,pcm_u8,pcm_s8,pcm_s16le,pcm_s16be,pcm_s24le,pcm_s24be
  --enable-decoder=pcm_s32le,pcm_s32be,pcm_f32le,pcm_f32be,pcm_f64le,pcm_f64be
  --enable-decoder=adpcm_ima_wav,adpcm_ms
  --enable-parser=aac,flac,mpegaudio,opus,vorbis
  --enable-filter=aformat,anull,aresample,atrim
  --enable-encoder=pcm_f32le
  --enable-muxer=framecrc,pcm_f32le
)

if [[ $# != 1 ]]; then
  echo "Usage: bash desktop/ffmpeg-macos.sh <output-directory>" >&2
  exit 2
fi
mkdir -p "$1"
output="$(cd "$1" && pwd)"
archive="$output/ffmpeg-$version.tar.xz"
verify() { [[ "$(shasum -a 256 "$archive" | cut -d ' ' -f1)" == "$sha256" ]]; }
if [[ ! -f "$archive" ]] || ! verify; then
  curl --fail --silent --show-error --location --output "$archive" "$url"
  verify || { echo "The FFmpeg source does not match its pinned checksum." >&2; exit 1; }
fi

# A program built from these exact inputs is reused.
inputs="$(printf '%s\n' "$sha256" "${flags[@]}" | shasum -a 256 | cut -d ' ' -f1)"
result="$output/$inputs"
if [[ ! -x "$result/ffmpeg" ]]; then
  work="$(mktemp -d "$output/build.XXXXXX")"
  trap 'rm -rf "$work"' EXIT
  tar -xJf "$archive" -C "$work"
  cd "$work/ffmpeg-$version"
  if [[ "$(uname -s)" == Darwin ]]; then export MACOSX_DEPLOYMENT_TARGET=13.0; fi
  {
    ./configure "${flags[@]}"
    make -j"$(getconf _NPROCESSORS_ONLN)" ffmpeg
  } >&2
  mkdir "$work/result"
  cp ffmpeg "$work/result/ffmpeg"
  cp COPYING.LGPLv2.1 "$work/result/FFmpeg-LICENSE.txt"
  cat > "$work/result/FFmpeg-NOTICE.txt" <<NOTICE
Engine Companion includes FFmpeg $version as the separate program "ffmpeg". It
decodes your audio files for playback in the browser.

FFmpeg is licensed under the GNU Lesser General Public License, version 2.1 or
later. FFmpeg-LICENSE.txt contains the license.

This program was built from the unmodified FFmpeg source:
  $url
  SHA-256 $sha256
The same source archive accompanies each Engine Companion release for macOS:
  https://github.com/alexgorbatchev/engine-cli/releases

It was configured with:
$(printf '  %s\n' "${flags[@]}")

FFmpeg is a trademark of Fabrice Bellard, originator of the FFmpeg project.
NOTICE
  mv "$work/result" "$result"
fi
echo "$result/ffmpeg"
