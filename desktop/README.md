# Engine Companion

Engine Companion runs Engine CLI on your computer and grants the hosted web UI read-only access to a selected local Engine library.

## Download

### macOS (Apple Silicon)

When **Download companion** is available in the hosted web app's Settings, download the disk image. Open it, drag **Engine Companion** into **Applications**, and open it from Finder. The app includes Engine CLI. Enter the hosted web app address, choose your Engine library folder, and save the connection settings.

### Linux (x86_64)

[Download Engine Companion 1.0.0 for Linux x86_64](https://github.com/alexgorbatchev/engine-cli/releases/download/companion-v1.0.0/engine-companion-linux-x86_64.tar.gz). Extract both executables into a directory you can write to. This Linux release takes the hosted app address and library folder as launch arguments.

## Connect

On macOS, select **Allow read-only pairing**, then enter the displayed code in the browser tab the companion opens. **Check for updates** installs available updates and restarts the app. An open, approved browser tab can keep its existing pairing through the restart.

The app embeds [JetBrains Mono](https://github.com/google/fonts/tree/2e05c1cf00a6e4f40a4b931600a90881c26e15cd/ofl/jetbrainsmono) under the [SIL Open Font License](assets/OFL.txt).

[Maintainer release procedure](../docs/internal/references/companion-macos-release.md)
