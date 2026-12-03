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
stage="$(mktemp -d "$bundle_parent/stage.XXXXXX")"
trap 'rm -rf "$stage"' EXIT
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
  cargo build --manifest-path desktop/Cargo.toml --release --locked --target-dir "$bundle_parent/target" --target aarch64-apple-darwin
  cp "$bundle_parent/target/aarch64-apple-darwin/release/engine-companion" "$executables/"
  GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$executables/engine-cli" ./cmd/engine-cli
  [[ "$(xcrun lipo -archs "$executables/engine-companion")" == arm64 ]]
  [[ "$(xcrun lipo -archs "$executables/engine-cli")" == arm64 ]]
else
  cargo build --manifest-path desktop/Cargo.toml --release --locked --target-dir "$bundle_parent/target"
  cp "$bundle_parent/target/release/engine-companion" "$executables/"
  go build -ldflags "-s -w" -o "$executables/engine-cli" ./cmd/engine-cli
fi
version="$("$executables/engine-companion" --version)"
cp LICENSE "$resources/EngineCLI-LICENSE.txt"
cp desktop/assets/OFL.txt "$resources/JetBrainsMono-LICENSE.txt"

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
  codesign --force --options runtime --timestamp --sign "$ENGINE_COMPANION_SIGNING_IDENTITY" "$executables/engine-cli"
  codesign --force --options runtime --timestamp --sign "$ENGINE_COMPANION_SIGNING_IDENTITY" "$bundle"
else
  codesign --force --sign - "$executables/engine-cli"
  codesign --force --sign - "$bundle"
fi
codesign --verify --deep --strict "$bundle"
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
