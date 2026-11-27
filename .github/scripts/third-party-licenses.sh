#!/bin/sh
# third-party-licenses.sh OUT
#
# Writes to OUT the license and notice files of everything compiled into
# chainstack: the Go standard library and each module ./cmd/chainstack depends
# on. GoReleaser runs it before a release, and the file ships beside the
# archives, which hold only the binary. Fails if a module has no license file.
set -eu

out=$1
{
  printf 'Third-party licenses for chainstack\n\n'
  printf 'chainstack is licensed under the Apache License 2.0. It includes the following,\n'
  printf 'each under its own license.\n'
  printf '\n==== Go standard library (%s)\n\n' "$(go env GOVERSION)"
  cat "$(go env GOROOT)/LICENSE"
  go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/chainstack |
    sort -u |
    while read -r path version dir; do
      printf '\n==== %s %s\n' "$path" "$version"
      found=0
      for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
        [ -f "$f" ] || continue
        found=1
        printf '\n-- %s\n\n' "${f##*/}"
        cat "$f"
      done
      if [ "$found" = 0 ]; then
        echo "third-party-licenses.sh: no license file in $path $version" >&2
        exit 1
      fi
    done
} >"$out"
