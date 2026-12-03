#!/usr/bin/env bash
set -euo pipefail

if [[ "$(uname -s)" != Darwin || $# -ne 1 ]]; then
  echo "On macOS, pass the release directory printed by the bundle build." >&2
  exit 2
fi
cd "$1"
app="Engine Companion.app"
profile="${ENGINE_COMPANION_NOTARY_PROFILE:-AppleNotarization}"
archive="engine-companion-macos-universal.zip"
codesign --verify --deep --strict --verbose=2 "$app"
identity="$(codesign --display --verbose=4 "$app" 2>&1)"
if [[ "$identity" != *'Authority=Developer ID Application:'* ]]; then
  echo "Sign the app with Developer ID Application before notarizing." >&2
  exit 2
fi
cdhash="$(sed -n 's/^CDHash=//p' <<< "$identity")"
[[ -n "$cdhash" ]]

if [[ ! -f submission.json ]]; then
  xcrun notarytool history --keychain-profile "$profile" --output-format json >/dev/null
  ditto -c -k --sequesterRsrc --keepParent "$app" submission.zip
  printf '%s\n' "$cdhash" > submission.cdhash
  xcrun notarytool submit submission.zip --keychain-profile "$profile" --output-format json > submission.tmp
  mv submission.tmp submission.json
fi
if [[ "$(cat submission.cdhash)" != "$cdhash" ]]; then
  echo "The staged app differs from the submitted app. Start from a new release directory." >&2
  exit 2
fi
submission_id="$(plutil -extract id raw -o - submission.json)"
if ! xcrun notarytool wait "$submission_id" --timeout 60s --keychain-profile "$profile" --output-format json > result.json; then
  xcrun notarytool log "$submission_id" --keychain-profile "$profile" notary-log.json || true
  echo "Notarization did not finish successfully. Check the result or rerun to resume this submission." >&2
  exit 1
fi
xcrun notarytool log "$submission_id" --keychain-profile "$profile" notary-log.json
[[ "$(plutil -extract status raw -o - result.json)" == Accepted ]]
xcrun stapler staple "$app"

verify() {
  xcrun stapler validate "$1"
  codesign --verify --deep --strict --verbose=2 "$1"
  local assessment
  assessment="$(spctl --assess --type execute --verbose=4 "$1" 2>&1)"
  echo "$assessment"
  [[ "$assessment" == *'source=Notarized Developer ID'* ]]
}

verify "$app"
stage="$(mktemp -d "$PWD/verify.XXXXXX")"
trap 'rm -rf "$stage"' EXIT
ditto -c -k --sequesterRsrc --keepParent "$app" "$stage/$archive"
ditto -x -k "$stage/$archive" "$stage/extracted"
verify "$stage/extracted/$app"
mv "$stage/$archive" "$archive"
shasum -a 256 "$archive" > "$archive.sha256"
echo "$PWD/$archive"
