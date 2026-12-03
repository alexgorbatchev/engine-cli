#!/usr/bin/env bash
set -euo pipefail

if [[ "$(uname -s)" != Darwin || "$(uname -m)" != arm64 || $# -ne 1 ]]; then
  echo "On an Apple Silicon Mac, pass the directory containing the signed release app." >&2
  exit 2
fi
: "${ENGINE_COMPANION_SIGNING_IDENTITY:?Set the Developer ID Application signing identity}"
cd "$1"
app="Engine Companion.app"
profile="${ENGINE_COMPANION_NOTARY_PROFILE:-AppleNotarization}"
codesign --verify --deep --strict "$app"
identity="$(codesign --display --verbose=4 "$app" 2>&1)"
if [[ "$identity" != *'Authority=Developer ID Application:'* ]]; then
  echo "Sign the app with Developer ID Application before notarizing." >&2
  exit 2
fi
version="$(plutil -extract CFBundleShortVersionString raw -o - "$app/Contents/Info.plist")"
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
image="engine-companion-v$version-macos-arm64.dmg"

stage="$(mktemp -d "$PWD/image.XXXXXX")"
mounted=false
cleanup() {
  if "$mounted" && ! hdiutil detach "$stage/mounted" >&2; then
    echo "Could not detach $stage/mounted." >&2
    return
  fi
  rm -rf "$stage"
}
trap cleanup EXIT

if [[ ! -f "$image" ]]; then
  mkdir "$stage/source"
  ditto "$app" "$stage/source/$app"
  ln -s /Applications "$stage/source/Applications"
  hdiutil create -ov -format UDZO -fs HFS+ -volname "Engine Companion" -srcfolder "$stage/source" "$stage/$image"
  codesign --timestamp --sign "$ENGINE_COMPANION_SIGNING_IDENTITY" \
    --identifier com.alexgorbatchev.engine-companion.dmg "$stage/$image"
  mv "$stage/$image" "$image"
fi
codesign --verify --strict "$image"

if ! xcrun stapler validate "$image" >/dev/null 2>&1; then
  if [[ ! -f submission.json ]]; then
    xcrun notarytool history --keychain-profile "$profile" --output-format json >/dev/null
    shasum -a 256 "$image" > submission.sha256
    xcrun notarytool submit "$image" --keychain-profile "$profile" --output-format json > submission.tmp
    mv submission.tmp submission.json
  fi
  shasum -a 256 -c submission.sha256
  submission_id="$(plutil -extract id raw -o - submission.json)"
  if ! xcrun notarytool wait "$submission_id" --timeout 60s --keychain-profile "$profile" --output-format json > result.json; then
    xcrun notarytool log "$submission_id" --keychain-profile "$profile" notary-log.json || true
    echo "Notarization did not finish successfully. Check the result or rerun to resume the submission." >&2
    exit 1
  fi
  xcrun notarytool log "$submission_id" --keychain-profile "$profile" notary-log.json
  if [[ "$(plutil -extract status raw -o - result.json)" != Accepted ]]; then
    echo "Apple rejected the disk image. See the notarization log." >&2
    exit 1
  fi
  ditto "$image" "$stage/$image"
  xcrun stapler staple "$stage/$image"
  xcrun stapler validate "$stage/$image"
  mv "$stage/$image" "$image"
fi

xcrun stapler validate "$image"
codesign --verify --strict "$image"
image_identity="$(codesign --display --verbose=4 "$image" 2>&1)"
team="$(sed -n 's/^TeamIdentifier=//p' <<< "$identity")"
if [[ -z "$team" || "$(sed -n 's/^TeamIdentifier=//p' <<< "$image_identity")" != "$team" ]]; then
  echo "The disk image and app must be signed by the same Developer ID team." >&2
  exit 1
fi
spctl --assess --type open --context context:primary-signature --verbose=4 "$image"
hdiutil verify "$image"
mkdir "$stage/mounted"
hdiutil attach -readonly -nobrowse -noautoopen -mountpoint "$stage/mounted" "$image"
mounted=true
mounted_app="$stage/mounted/$app"
codesign --verify --deep --strict "$mounted_app"
mounted_identity="$(codesign --display --verbose=4 "$mounted_app" 2>&1)"
if [[ "$(sed -n 's/^CDHash=//p' <<< "$mounted_identity")" != "$(sed -n 's/^CDHash=//p' <<< "$identity")" ]]; then
  echo "The notarized disk image contains a different app bundle." >&2
  exit 1
fi
spctl --assess --type execute --verbose=4 "$mounted_app"
[[ "$(readlink "$stage/mounted/Applications")" == /Applications ]]
hdiutil detach "$stage/mounted"
mounted=false

shasum -a 256 "$image" > "$stage/$image.sha256"
mv "$stage/$image.sha256" "$image.sha256"
echo "$PWD/$image"
