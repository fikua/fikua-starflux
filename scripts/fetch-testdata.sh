#!/usr/bin/env bash
# Downloads the HAT-P-32 b series of the EXOTIC sample data. It declares no
# licence, so it is never committed to this repository.
set -euo pipefail

commit=e48fda38ff0d245d961369528f1ab71cd643de22
want=142
root="$(cd "$(dirname "$0")/.." && pwd)"
dest="$root/testdata/external/hatp32"

count() { find -L "$dest" -name '*.FITS' 2>/dev/null | wc -l | tr -d ' '; }

if [[ "$(count)" == "$want" ]]; then
  echo "HAT-P-32 b: already in $dest"
  exit 0
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
git -C "$tmp" init -q
git -C "$tmp" fetch -q --depth 1 https://github.com/rzellem/EXOTIC_sampledata.git "$commit"
git -C "$tmp" checkout -q FETCH_HEAD -- HatP32Dec202017
mkdir -p "$dest"
cp "$tmp"/HatP32Dec202017/*.FITS "$dest"/

if [[ "$(count)" != "$want" ]]; then
  echo "HAT-P-32 b: $(count) images in $dest, want $want" >&2
  exit 1
fi
echo "HAT-P-32 b: $want images in $dest"
