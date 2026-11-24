#!/bin/sh
# install-tool.sh URL SHA256 BINARY [PATH_IN_ARCHIVE]
#
# Downloads a release tool, checks it against the SHA-256 pinned in the
# workflow, and puts BINARY on the job's PATH. URL is a .tar.gz archive, or the
# binary itself when PATH_IN_ARCHIVE is "-". Run only in GitHub Actions.
set -eu

url=$1
sum=$2
binary=$3
member=${4:-$binary}

bin_dir="${RUNNER_TEMP:?}/tools/bin"
work=$(mktemp -d "${RUNNER_TEMP}/tool.XXXXXX")
mkdir -p "$bin_dir"

curl -fsSL --proto '=https' --tlsv1.2 -o "$work/download" "$url"
echo "$sum  $work/download" | sha256sum -c -

if [ "$member" = "-" ]; then
  mv "$work/download" "$bin_dir/$binary"
else
  tar -xzf "$work/download" -C "$work" "$member"
  mv "$work/$member" "$bin_dir/$binary"
fi
chmod +x "$bin_dir/$binary"
rm -rf "$work"
echo "$bin_dir" >> "${GITHUB_PATH:?}"
