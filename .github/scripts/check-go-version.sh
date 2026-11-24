#!/bin/sh
# check-go-version.sh DIR
#
# Fails unless every chainstack binary under DIR was built with the Go version
# go.mod names. Releases need Go 1.26.10 or later, which drops certificate
# chains through distrusted intermediates; go.mod sets the floor.
set -eu

want="go$(sed -n 's/^go //p' go.mod)"
found=0
for bin in $(find "$1" -type f \( -name chainstack -o -name chainstack.exe \)); do
  found=$((found + 1))
  got=$(go version "$bin" | awk '{print $2}')
  if [ "$got" != "$want" ]; then
    echo "$bin: built with $got, want $want" >&2
    exit 1
  fi
  echo "$bin: $got"
done
if [ "$found" -ne 6 ]; then
  echo "found $found binaries, want 6" >&2
  exit 1
fi
