#!/usr/bin/env bash
# Make the libraries Engine Companion links available to the linker on Linux.
#
# Distributions put the unversioned names the linker looks for in -dev packages.
# Where only the runtime library is installed, point that name at it from
# .cache/linkdeps, which `just companion-screenshots` adds to the library search path.
set -euo pipefail

[ "$(uname -s)" = Linux ] || exit 0

root=$(cd "$(dirname "$0")/.." && pwd)
links="$root/.cache/linkdeps"
mkdir -p "$links"
libraries=$(PATH="$PATH:/usr/sbin:/sbin" ldconfig -p)
machine=$(uname -m)
missing=()
for name in xkbcommon xkbcommon-x11; do
  path=$(awk -v name="lib$name.so" -v machine="${machine/_/-}" '
    $1 ~ "^"name"(\\.[0-9]+)?$" && index($0, machine) { print $NF; exit }' <<<"$libraries")
  if [ -z "$path" ]; then
    missing+=("lib$name-dev")
  else
    ln -sf "$path" "$links/lib$name.so"
  fi
done
if [ ${#missing[@]} -gt 0 ]; then
  echo "missing libraries; on Debian or Ubuntu run: sudo apt-get install ${missing[*]}" >&2
  exit 1
fi
