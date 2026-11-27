#!/bin/sh
# check-go-version.sh PATH
#
# Fails unless the chainstack binary at PATH, or every one in the directory
# PATH, was built with the Go version go.mod names; a directory must hold all
# seven: six platform builds and the universal macOS binary made from two of
# them. Releases need Go 1.26.10 or later, which drops certificate chains
# through distrusted intermediates; go.mod sets the floor. GoReleaser runs it
# on each binary as it's built, before anything is uploaded.
set -eu

want="go$(sed -n 's/^go //p' go.mod)"
check() {
  got=$(go version "$1" | awk '{print $2}')
  if [ "$got" != "$want" ]; then
    echo "$1: built with $got, want $want" >&2
    exit 1
  fi
  echo "$1: $got"
}

if [ -f "$1" ]; then
  check "$1"
  exit 0
fi
found=0
list=$(mktemp)
trap 'rm -f "$list"' EXIT
find "$1" -type f \( -name chainstack -o -name chainstack.exe \) >"$list"
while IFS= read -r bin; do
  found=$((found + 1))
  check "$bin"
done <"$list"
if [ "$found" -ne 7 ]; then
  echo "found $found binaries, want 7" >&2
  exit 1
fi
