# Engine Companion

Engine Companion runs Engine CLI on your computer and grants the hosted web UI read-only access to a selected local Engine library.

## Download

[Download Engine Companion 1.0.0 for Linux x86_64](https://github.com/alexgorbatchev/engine-cli/releases/download/companion-v1.0.0/engine-companion-linux-x86_64.tar.gz). The archive includes Engine CLI. The initial release was tested on Ubuntu 24.04 with the X11 and Vulkan runtime libraries. macOS and Windows packages are pending.

Extract the Linux 1.0.0 archive into a directory you can write to and keep both executables there. That release takes the hosted web app address and library folder as arguments.

```sh
./engine-companion https://music.example.com "$HOME/Music/Engine Library"
```

## Test on macOS

On a Mac with the Xcode Metal toolchain, Rust and Go installed, run `bash desktop/bundle-macos.sh` from the repository. Double-click `Engine Companion.app` in `.dist/companion-macos/` to launch it from Finder. The script builds for the Mac it runs on and ad-hoc signs the local bundle.

Enter the hosted web app address and use **Choose library folder…** to select your Engine library. **Save connection settings** keeps both values for the next launch.

## Connect

Select **Allow read-only pairing**, then enter the displayed code in the browser tab the companion opens. On Linux, use **Update and restart** in the companion when an update is available. An open, approved browser tab can keep its existing pairing through the managed restart.

The app embeds [JetBrains Mono](https://github.com/google/fonts/tree/2e05c1cf00a6e4f40a4b931600a90881c26e15cd/ofl/jetbrainsmono) under the [SIL Open Font License](assets/OFL.txt).
