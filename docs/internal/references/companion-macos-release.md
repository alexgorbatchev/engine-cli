---
created_on: 2026-12-03 12:09
last_modified: 2026-12-03 12:09
status: current
---

# Engine Companion macOS releases

Use an Apple Silicon Mac with Xcode and its Metal toolchain, Rust with the `aarch64-apple-darwin` target, and Go. Publishing also requires `jq` and an authenticated GitHub CLI with release access to `alexgorbatchev/engine-cli`. Set `ENGINE_COMPANION_SIGNING_IDENTITY` to the project's Developer ID Application identity. The script uses the `AppleNotarization` Keychain profile unless `ENGINE_COMPANION_NOTARY_PROFILE` specifies another one.

For local development, `bash desktop/bundle-macos.sh` builds an ad-hoc-signed app in `.dist/companion-macos/`.

1. Set the companion version in the Cargo manifest and lockfile before committing release changes. Use a clean checkout of the intended release commit.
2. Run `bash desktop/release-macos.sh --package-only`. The script builds the app and bundled Engine CLI for arm64, signs them, and creates `engine-companion-v<VERSION>-macos-arm64.dmg` with an Applications shortcut. It submits and staples the DMG, then verifies its signature and the mounted app with Gatekeeper. If Apple is still processing, rerun the same command from the same checkout to resume the recorded submission.
3. Open the DMG, drag the app into Applications, and open it from Finder. In a test account, save a hosted address and library folder, pair from the browser, and confirm that the library is readable. For upgrades, verify an update from the preceding signed release with a paired tab open. The app should restart with its settings and the tab should still read the library.
4. Once the release commit is on `origin/main`, run `bash desktop/release-macos.sh /path/to/release-notes.md`. It reuses the verified package, creates a draft tagged `companion-macos-v<VERSION>`, uploads the DMG and its `.sha256` file, and checks the uploaded bytes before making the release public. Rerunning the command resumes a matching draft. Published assets are immutable for this workflow.
5. Review the generated `releases.json` in the release output directory and commit the new macOS entry to `desktop/releases.json`. Preserve any concurrent changes to the Linux entries. The package then becomes eligible for app updates. Rebuild the hosted UI against that manifest to put the same direct download in Settings.

The Mac minimum supported version defaults to the previous Mac minimum, or the first published Mac version. For a breaking change, set `ENGINE_COMPANION_MACOS_MINIMUM` when publishing. The selected minimum must sit between the previous minimum and the release version.
