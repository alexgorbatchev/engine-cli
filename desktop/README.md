# Engine Companion

Engine Companion runs Engine CLI on your computer and lets browsers you approve use a selected local Engine library through the hosted web app. You choose whether each browser can only browse and play, or can also rate tracks and fetch mixes.

## Download

### macOS (Apple Silicon)

When **Download companion** is available in the hosted web app's Settings, download the disk image. Open it, drag **Engine Companion** into **Applications**, and open it from Finder. The app includes everything it needs to browse and play your library. Enter the web app address, choose your Engine library folder, and save the connection settings.

### Linux (x86_64)

[Download Engine Companion 1.0.0 for Linux x86_64](https://github.com/alexgorbatchev/engine-cli/releases/download/companion-v1.0.0/engine-companion-linux-x86_64.tar.gz). Extract both executables into a directory you can write to. This Linux release takes the hosted app address and library folder as launch arguments, and needs `ffmpeg` installed to play tracks.

## Connect

**Test connection** checks whether the web app address responds. You can run it before choosing a library folder. To give Chrome access to your library, use **Pair a browser**.

![Engine Companion showing a successful web app address check](../glossary/site/screens/web-app-address-checked.webp)

On macOS, choose what the next browser can do under **Browsers**, then select **Pair a browser**. New browsers can only browse and play unless you choose **Play, rate and fetch mixes**. A browser with that access can download the tracks of a mix on this computer and add them to the library. The download tools must already be set up in Engine on this computer. Select **Open web app**, then **Connect** in the browser tab. If the browser asks to access other apps and services on this device, choose **Allow**. If Chrome isn't your default browser, select **Copy link** and paste the link into Chrome. Each code works for one browser and expires after five minutes.

Use Chrome, the only supported browser. Safari blocks web pages from connecting to apps on the same device, so it can't pair with Engine Companion.

**Browsers** lists every browser with access, what it can do, and how long its access lasts. **Remove access** ends access for one browser immediately. **Disconnect** ends access for every browser and lets you change the web app address or library folder. The app names a browser from what it reports, so some browsers built on Chromium appear as Chrome.

If your library is on a removable drive, connect the drive before you pair a browser. Removing the app leaves your library untouched.

**Check for updates** installs available updates and restarts the app. An open, approved browser tab can keep its existing pairing through the restart.

## Use from your other devices

This is still in development and isn't in the released app yet.

It needs a hosted web app that has accounts. Save the connection settings, then select **Turn on remote access**. Open the web app, sign in and enter the code. Back in the companion, check that the account shown is yours, choose whether your devices can also rate tracks, and approve. Nothing is shared before you approve.

**Turn off remote access** ends it for every other device. Removing the laptop in the web app's Settings does the same. Neither changes your library or pairing on this computer. See the [remote access contract](../docs/companion-remote-access.md).

The app embeds [JetBrains Mono](https://github.com/google/fonts/tree/2e05c1cf00a6e4f40a4b931600a90881c26e15cd/ofl/jetbrainsmono) under the [SIL Open Font License](assets/OFL.txt). The macOS app includes [FFmpeg](https://ffmpeg.org) as a separate program that decodes audio for playback, under the GNU Lesser General Public License 2.1 or later. The license, source and build details are in the app's `Contents/Resources` folder, and each macOS release includes the FFmpeg source.

[Maintainer release procedure](../docs/internal/references/companion-macos-release.md)

## Interface glossary

The [interface glossary](../glossary/site/entries.js) names the parts and states of the window, each with a permanent code and a picture, so that a request like “Make B02 shorter” is complete. Run `devhost start glossary` from the repository root and open the address it prints. After changing a listed part, run `just glossary <code>...` to photograph it again. This needs Node 22 or newer, FFmpeg with `ffprobe`, and what the scenes below need.

## Capture UI evidence

From the repository root, list the development-only scenes and capture them without a display:

```sh
just companion-screenshots -- list
just companion-screenshots -- capture .tmp/companion-after --manifest
agent-snip image diff .tmp/companion-before/settings.png .tmp/companion-after/settings.png
```

Use the same scene, size and theme on both revisions. Open both PNGs when reviewing the change. The scenes render the real settings view, approved browsers and pairing dialogs with local fixtures. They use an isolated settings directory and skip service startup and update checks. Remote access scenes need `--features remote-access` before the first `--`. Linux headless capture needs a Vulkan driver and the Fontconfig and xkbcommon libraries, but not their development packages. For native window chrome or the folder picker, run the app on the target desktop and capture the relevant window with `agent-snip screen capture --window <id>` using an ID from `agent-snip window list`.

Run the rendered pairing-code contrast check with `cargo test --locked --manifest-path desktop/Cargo.toml --example screenshots -- --verify-contrast`.
