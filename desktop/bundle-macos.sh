#!/usr/bin/env bash
set -euo pipefail

if [[ "$(uname -s)" != Darwin ]]; then
  echo "Build the Engine Companion app bundle on macOS with the Xcode Metal toolchain installed." >&2
  exit 1
fi
xcrun --find metal >/dev/null

release=false
case "${1:-}" in
  "") ;;
  --release) release=true ;;
  *) echo "Usage: bash desktop/bundle-macos.sh [--release]" >&2; exit 2 ;;
esac

cd "$(dirname "${BASH_SOURCE[0]}")/.."
bundle_parent="$PWD/.dist/companion-macos"
mkdir -p "$bundle_parent"
decoder="$(bash desktop/ffmpeg-macos.sh "$bundle_parent/ffmpeg")"
stage="$(mktemp -d "$bundle_parent/stage.XXXXXX")"
target=""
trap 'rm -rf "$stage" ${target:+"$target"}' EXIT
bundle="$stage/Engine Companion.app"
executables="$bundle/Contents/MacOS"
resources="$bundle/Contents/Resources"
mkdir -p "$executables" "$resources"

if "$release"; then
  if [[ "$(uname -m)" != arm64 ]]; then
    echo "Build the release on an Apple Silicon Mac." >&2
    exit 1
  fi
  : "${ENGINE_COMPANION_SIGNING_IDENTITY:?Set the Developer ID Application signing identity}"
  # Rust records source paths and Metal records its build folder. Keep this account's folders out of both.
  target="$(mktemp -d /tmp/engine-companion.XXXXXX)"
  CARGO_ENCODED_RUSTFLAGS="--remap-path-prefix=$HOME=/build" \
    cargo build --manifest-path desktop/Cargo.toml --release --locked --target-dir "$target" --target aarch64-apple-darwin
  cp "$target/aarch64-apple-darwin/release/engine-companion" "$executables/"
  GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$executables/engine-cli" ./cmd/engine-cli
  [[ "$(xcrun lipo -archs "$executables/engine-companion")" == arm64 ]]
  [[ "$(xcrun lipo -archs "$executables/engine-cli")" == arm64 ]]
else
  cargo build --manifest-path desktop/Cargo.toml --release --locked --target-dir "$bundle_parent/target"
  cp "$bundle_parent/target/release/engine-companion" "$executables/"
  go build -ldflags "-s -w" -o "$executables/engine-cli" ./cmd/engine-cli
fi
cp "$decoder" "$executables/ffmpeg"
[[ "$(xcrun lipo -archs "$executables/ffmpeg")" == "$(xcrun lipo -archs "$executables/engine-companion")" ]]
if otool -L "$executables/ffmpeg" | tail -n +2 | grep -Ev '^[[:space:]]+(/usr/lib|/System/Library)/'; then
  echo "The bundled FFmpeg needs a library that other Macs may not have." >&2
  exit 1
fi
if "$release" && grep -alF "$HOME/" "$executables"/*; then
  echo "The programs above contain paths from this Mac." >&2
  exit 1
fi
version="$("$executables/engine-companion" --version)"
cp LICENSE "$resources/EngineCLI-LICENSE.txt"
cp desktop/assets/OFL.txt "$resources/JetBrainsMono-LICENSE.txt"
cp "$(dirname "$decoder")"/FFmpeg-*.txt "$resources/"

iconset="$stage/EngineCompanion.iconset"
mkdir "$iconset"
for size in 16 32 128 256 512; do
  for scale in 1 2; do
    pixels=$((size * scale))
    suffix=""
    if [[ "$scale" == 2 ]]; then suffix="@2x"; fi
    sips --resampleHeightWidth "$pixels" "$pixels" desktop/assets/EngineCompanion.png \
      --out "$iconset/icon_${size}x${size}${suffix}.png" >/dev/null
  done
done
iconutil -c icns "$iconset" -o "$resources/EngineCompanion.icns"

plist="$bundle/Contents/Info.plist"
plutil -create xml1 "$plist"
plutil -insert CFBundleIdentifier -string com.alexgorbatchev.engine-companion "$plist"
plutil -insert CFBundleName -string "Engine Companion" "$plist"
plutil -insert CFBundleDisplayName -string "Engine Companion" "$plist"
plutil -insert CFBundleExecutable -string engine-companion "$plist"
plutil -insert CFBundleIconFile -string EngineCompanion.icns "$plist"
plutil -insert CFBundlePackageType -string APPL "$plist"
plutil -insert CFBundleShortVersionString -string "$version" "$plist"
plutil -insert CFBundleVersion -string "$version" "$plist"

if "$release"; then
  for program in ffmpeg engine-cli; do
    codesign --force --options runtime --timestamp --sign "$ENGINE_COMPANION_SIGNING_IDENTITY" "$executables/$program"
  done
  codesign --force --options runtime --timestamp --sign "$ENGINE_COMPANION_SIGNING_IDENTITY" "$bundle"
else
  codesign --force --sign - "$executables/ffmpeg"
  codesign --force --sign - "$executables/engine-cli"
  codesign --force --sign - "$bundle"
fi
codesign --verify --deep --strict "$bundle"
# The signed decoder must work with the empty environment and piped file Engine CLI gives it.
decoded="$(env -i "$executables/ffmpeg" -v error -nostdin -protocol_whitelist fd -i fd: -map 0:a:0 \
  -af aresample=48000:out_sample_fmt=flt:out_chlayout=stereo -c:a pcm_f32le -f framecrc pipe:1 \
  < /System/Library/Sounds/Ping.aiff)"
grep -q '^0, ' <<< "$decoded"
if "$release"; then
  release_dir="$bundle_parent/release-$version"
  mkdir "$release_dir"
  mv "$bundle" "$release_dir/"
  echo "$release_dir/Engine Companion.app"
  exit 0
fi
output="$bundle_parent/Engine Companion.app"
if [[ -e "$output" ]]; then
  previous="$(mktemp -d "$bundle_parent/previous.XXXXXX")"
  mv "$output" "$previous/"
  if ! mv "$bundle" "$output"; then
    mv "$previous/Engine Companion.app" "$output"
    rmdir "$previous"
    exit 1
  fi
  rm -rf "$previous"
else
  mv "$bundle" "$output"
fi
echo "$output"
