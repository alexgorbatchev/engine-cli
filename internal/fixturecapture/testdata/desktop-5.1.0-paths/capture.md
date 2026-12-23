---
created_on: 2026-12-23 13:00
last_modified: 2026-12-23 13:00
status: current
---

# Desktop 5.1.0 stored paths and padded numbers

This data is for maintainers working on stored audio paths or Smartlist number rules. UI automation built two new libraries in Engine DJ Desktop 5.1.0 on December 23, 2026, in a disposable macOS 26.6.2 virtual machine, from three generated 60-second MP3 files.

## Evidence

`cases.json` uses the `desktop-5.1.0` schema and adds `libraries`, the exact `Track.path` strings of each library. Everything was read from copies taken after Desktop quit, with empty journals. Memberships were read from Desktop's track list. Tracks 1 and 2 are in the main library and track 3 in the second volume's library; Desktop lists all three in one collection.

## Findings

- A file inside the library folder is stored as `Music/in-library.mp3`, and one in a sibling folder as `../Beside/beside-library.mp3`. Separators are `/`.
- A file on another writable volume is not stored as an absolute path. Desktop creates an `Engine Library` folder on that volume and stores the track there as `../other-volume.mp3`.
- A file on a read-only volume is not added. Desktop shows no message, adds no row to either library and creates no library on that volume. The same menu command, in the same session, added a second file from the writable volume.
- Desktop saves the digits typed for BPM and Year without removing leading zeros, in single values and in ranges, and compares them as integers: `0120` and `0100 AND 0130` match 120 BPM.

## Interpretation limits

- No import tried here wrote an absolute path. This does not show that Desktop never writes one: network shares, other versions and Windows were not tried. Tests of absolute paths therefore use synthetic rows.
- The Year field accepts four characters, so `0199` is year 199 and matches no track.
- Audio, the libraries and screenshots are excluded. The hashes in `sources` identify the two captured databases.
