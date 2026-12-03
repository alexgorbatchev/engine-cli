#!/usr/bin/env bash
set -euo pipefail

if [[ "$(uname -s)" != Darwin ]]; then
  echo "Build the Engine Companion app bundle on macOS with the Xcode Metal toolchain installed." >&2
  exit 1
fi
xcrun --find metal >/dev/null

cd "$(dirname "${BASH_SOURCE[0]}")/.."
bundle_parent="$PWD/.dist/companion-macos"
mkdir -p "$bundle_parent"
stage="$(mktemp -d "$bundle_parent/stage.XXXXXX")"
trap 'rm -rf "$stage"' EXIT
bundle="$stage/Engine Companion.app"
executables="$bundle/Contents/MacOS"
resources="$bundle/Contents/Resources"
mkdir -p "$executables" "$resources"

cargo build --manifest-path desktop/Cargo.toml --release --locked --target-dir "$bundle_parent/target"
cp "$bundle_parent/target/release/engine-companion" "$executables/"
version="$("$executables/engine-companion" --version)"
go build -ldflags "-s -w" -o "$executables/engine-cli" ./cmd/engine-cli
cp LICENSE "$resources/EngineCLI-LICENSE.txt"
cp desktop/assets/OFL.txt "$resources/JetBrainsMono-LICENSE.txt"

plist="$bundle/Contents/Info.plist"
plutil -create xml1 "$plist"
plutil -insert CFBundleIdentifier -string com.alexgorbatchev.engine-companion "$plist"
plutil -insert CFBundleName -string "Engine Companion" "$plist"
plutil -insert CFBundleDisplayName -string "Engine Companion" "$plist"
plutil -insert CFBundleExecutable -string engine-companion "$plist"
plutil -insert CFBundlePackageType -string APPL "$plist"
plutil -insert CFBundleShortVersionString -string "$version" "$plist"
plutil -insert CFBundleVersion -string "$version" "$plist"

codesign --force --sign - "$executables/engine-cli"
codesign --force --sign - "$bundle"
codesign --verify --deep --strict "$bundle"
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
