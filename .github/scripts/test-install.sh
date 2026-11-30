#!/bin/sh
# test-install.sh
#
# Runs install.sh against a release built here (go build, then the archive and
# checksums.txt a release has), served from this machine over https with a
# throwaway certificate, and checks each case's exit code and message: curl
# and wget, redirects, the signature rules, a tampered archive. On Linux with
# Docker it also runs BusyBox wget, which doesn't check certificates. Needs go,
# python3 and openssl; the certificate is trusted only through CURL_CA_BUNDLE
# and a wgetrc, never system-wide.
set -eu

repo=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
pids=""
cleanup() {
    for pid in $pids; do kill "$pid" 2>/dev/null || true; done
    rm -rf "$work"
}
trap cleanup EXIT INT TERM

version=v0.0.1-test
case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=macOS ;;
    *) echo "test-install.sh runs on Linux and macOS" >&2 && exit 1 ;;
esac
case "$(uname -m)" in
    x86_64 | amd64) arch=x86_64 ;;
    *) arch=arm64 ;;
esac
[ "$os" = macOS ] && arch=universal
archive="chainstack_${version#v}_${os}_${arch}.tar.gz"

# The release as a mirror serves it: <base>/<version>/<file>.
files="$work/srv/$version"
mkdir -p "$files" "$work/build"
(cd "$repo" && CGO_ENABLED=0 go build -o "$work/build/chainstack" ./cmd/chainstack)
tar -czf "$files/$archive" -C "$work/build" chainstack
if command -v sha256sum >/dev/null 2>&1; then
    sum=$(sha256sum "$files/$archive" | awk '{print $1}')
else
    sum=$(shasum -a 256 "$files/$archive" | awk '{print $1}')
fi
printf '%s  %s\n' "$sum" "$archive" >"$files/checksums.txt"

openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost \
    -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" \
    -keyout "$work/key.pem" -out "$work/cert.pem" 2>/dev/null
printf 'ca_certificate = %s\n' "$work/cert.pem" >"$work/wgetrc"

free_port() { python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }
https_port=$(free_port)
http_port=$(free_port)
server="$repo/.github/scripts/install-fixture-server.py"
python3 "$server" "$work/srv" "$https_port" "$work/cert.pem" "$work/key.pem" 2>"$work/https.log" &
pids="$pids $!"
python3 "$server" "$work/srv" "$http_port" 2>"$work/http.log" &
pids="$pids $!"
https="https://localhost:$https_port"
http="http://localhost:$http_port"
for _ in 1 2 3 4 5 6 7 8 9 10; do
    curl -fsS --cacert "$work/cert.pem" -o /dev/null "$https/$version/checksums.txt" 2>/dev/null &&
        curl -fsS -o /dev/null "$http/$version/checksums.txt" 2>/dev/null && break
    sleep 1
done

# Tools: a base with everything in /usr/bin and /bin but curl, wget, gh and
# cosign, which each case adds back as it needs them.
mkdir -p "$work/base" "$work/curl" "$work/wget" "$work/cosign" "$work/gh-in" "$work/gh-old" "$work/gh-out"
for dir in /usr/bin /bin; do
    for tool in "$dir"/*; do
        name=${tool##*/}
        case "$name" in curl | wget | gh | cosign) continue ;; esac
        [ -e "$work/base/$name" ] || ln -s "$tool" "$work/base/$name"
    done
done
ln -s "$(command -v curl)" "$work/curl/curl"
real_wget=$(command -v wget || true)
[ -z "$real_wget" ] || ln -s "$real_wget" "$work/wget/wget"
# cosign that never verifies; gh logged in whose attestation check fails; the
# same gh, too old for the pinning flags; gh logged out.
printf '#!/bin/sh\nexit 1\n' >"$work/cosign/cosign"
# shellcheck disable=SC2016 # the shims' own $1, $2 and $*
printf '#!/bin/sh\ncase "$1 $2" in "auth token") echo token; exit 0 ;; esac\ncase "$*" in *--help*) echo "%s"; exit 0 ;; esac\nexit 1\n' \
    "--deny-self-hosted-runners --source-ref" >"$work/gh-in/gh"
# shellcheck disable=SC2016
printf '#!/bin/sh\ncase "$1 $2" in "auth token") echo token; exit 0 ;; esac\ncase "$*" in *--help*) echo "--repo"; exit 0 ;; esac\nexit 1\n' >"$work/gh-old/gh"
printf '#!/bin/sh\nexit 1\n' >"$work/gh-out/gh"
chmod +x "$work/cosign/cosign" "$work/gh-in/gh" "$work/gh-old/gh" "$work/gh-out/gh"

n=0
fails=0
check() { # check LABEL WANT_EXIT TEXT CODE OUTFILE
    result=ok
    [ "$4" = "$2" ] || result="FAIL: exit $4, want $2"
    grep -qF -- "$3" "$5" || result="FAIL: no \"$3\" in the output"
    printf '%-3s %-66s %s\n' "$n" "$1" "$result"
    if [ "$result" != ok ]; then
        fails=$((fails + 1))
        sed 's/^/      | /' "$5"
    fi
}
run() { # run LABEL WANT_EXIT TEXT TOOLS [ENV...]
    label=$1 want=$2 text=$3 tools=$4
    shift 4
    n=$((n + 1))
    dir="$work/case$n"
    mkdir -p "$dir/home"
    code=0
    env -i HOME="$dir/home" CHAINSTACK_INSTALL_DIR="$dir/bin" PATH="$tools:$work/base" \
        CURL_CA_BUNDLE="$work/cert.pem" WGETRC="$work/wgetrc" \
        CHAINSTACK_DOWNLOAD_URL="$https" CHAINSTACK_VERSION="$version" "$@" \
        sh "$repo/install.sh" >"$dir/out" 2>&1 </dev/null || code=$?
    check "$label" "$want" "$text" "$code" "$dir/out"
}

for tool in curl wget; do
    if [ "$tool" = wget ] && [ -z "$real_wget" ]; then
        echo "    (no wget here: skipping the wget cases)"
        continue
    fi
    tools="$work/$tool"
    refused="couldn't download"
    [ "$tool" = curl ] || refused="redirected away from https"
    run "$tool: no signature tools: checksum only, with a warning" 0 "only the checksum is" "$tools"
    "$work/case$n/bin/chainstack" version >/dev/null 2>&1 || {
        echo "    FAIL: the installed chainstack doesn't run"
        fails=$((fails + 1))
    }
    run "$tool: a relative redirect" 0 "Checksum OK" "$tools" CHAINSTACK_DOWNLOAD_URL="$https/rel"
    run "$tool: a redirect to https" 0 "Checksum OK" "$tools" CHAINSTACK_DOWNLOAD_URL="$https/to/https/$https_port"
    run "$tool: a redirect to http: refused" 1 "$refused" "$tools" CHAINSTACK_DOWNLOAD_URL="$https/to/http/$http_port"
    run "$tool: a redirect to ftp: refused" 1 "$refused" "$tools" CHAINSTACK_DOWNLOAD_URL="$https/to/ftp/21"
    run "$tool: a version that doesn't exist" 1 "couldn't download" "$tools" CHAINSTACK_VERSION=v9.9.9
done

# Only the signature bundle redirects to http: refused, and said so, rather
# than read as a release with no signature.
printf 'http://localhost:%s/%s/checksums.txt.sigstore.json\n' "$http_port" "$version" >"$files/checksums.txt.sigstore.json.location"
run "curl: only the signature bundle redirects to http: refused" 1 "not because it's missing" "$work/curl"
if [ -n "$real_wget" ]; then
    run "wget: only the signature bundle redirects to http: refused" 1 "redirected away from https" "$work/wget"
fi
rm "$files/checksums.txt.sigstore.json.location"

c="$work/curl"
run "an http:// mirror and no signature tools: refused" 1 "is plain http" "$c" CHAINSTACK_DOWNLOAD_URL="$http"
run "an HTTP:// mirror counts as plain http" 1 "is plain http" "$c" CHAINSTACK_DOWNLOAD_URL="HTTP://${http#http://}"
run "curl: an ftp:// mirror: refused before downloading" 1 "must start with https:// or http://" "$c" CHAINSTACK_DOWNLOAD_URL="ftp://localhost:21/x"
if [ -n "$real_wget" ]; then
    run "wget: an ftp:// mirror: refused before downloading" 1 "must start with https:// or http://" "$work/wget" CHAINSTACK_DOWNLOAD_URL="FTP://localhost:21/x"
fi
run "CHAINSTACK_REQUIRE_SIGNATURE=yes and no way to check: refused" 1 "CHAINSTACK_REQUIRE_SIGNATURE is set" "$c" CHAINSTACK_REQUIRE_SIGNATURE=yes
run "CHAINSTACK_REQUIRE_SIGNATURE=maybe: refused" 1 "set it to 1 or 0" "$c" CHAINSTACK_REQUIRE_SIGNATURE=maybe
run "CHAINSTACK_REQUIRE_SIGNATURE=0: checksum only" 0 "only the checksum is" "$c" CHAINSTACK_REQUIRE_SIGNATURE=0
run "cosign, but the release has no signature bundle: refused" 1 "which every release has" "$c:$work/cosign"
run "gh logged in, the attestation doesn't verify: refused" 1 "has no build attestation" "$c:$work/gh-in"
run "gh logged in, too old for the pinning flags: refused, saying why" 1 "this gh can't check the build attestation" "$c:$work/gh-old"
run "gh not logged in: checksum only" 0 "only the checksum is" "$c:$work/gh-out"
run "the version without its v" 0 "Checksum OK" "$c" CHAINSTACK_VERSION="${version#v}"
run "not a version" 1 "not a version" "$c" CHAINSTACK_VERSION='latest; echo pwned'
run "a version with a trailing newline" 1 "not a version" "$c" CHAINSTACK_VERSION="$version
"
run "a file:// mirror: refused before downloading" 1 "must start with https:// or http://" "$c" CHAINSTACK_DOWNLOAD_URL="file://$work/srv"

cp "$files/$archive" "$work/archive.orig"
printf 'tampered' >>"$files/$archive"
run "a tampered archive: refused" 1 "checksum mismatch" "$c"
mv "$work/archive.orig" "$files/$archive"
cp "$files/checksums.txt" "$work/checksums.orig"
grep -F "  $archive" "$work/checksums.orig" >>"$files/checksums.txt"
run "checksums.txt lists the archive twice: refused" 1 "more than once" "$c"
mv "$work/checksums.orig" "$files/checksums.txt"

n=$((n + 1))
code=0
sh "$repo/install.sh" --help >"$work/help" 2>&1 || code=$?
check "--help" 0 "CHAINSTACK_VERSION" "$code" "$work/help"

# BusyBox's own wget doesn't check certificates; the installer must notice.
# The image is pinned by digest.
busybox="busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
if [ "$os" = linux ] && command -v docker >/dev/null 2>&1; then
    n=$((n + 1))
    code=0
    docker run --rm --network host -v "$repo/install.sh:/install.sh:ro" \
        -e CHAINSTACK_DOWNLOAD_URL="$https" -e CHAINSTACK_VERSION="$version" -e CHAINSTACK_INSTALL_DIR=/tmp/bin \
        "$busybox" sh /install.sh >"$work/busybox" 2>&1 || code=$?
    check "BusyBox wget, which doesn't check certificates: refused" 1 "doesn't check TLS certificates" "$code" "$work/busybox"
else
    echo "    (no Docker on Linux here: skipping BusyBox)"
fi

echo "$n cases, $fails failed"
[ "$fails" = 0 ]
