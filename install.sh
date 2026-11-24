#!/bin/sh
# Install chainstack, the Chainstack Platform CLI, on Linux or macOS.
#
#   curl -fsSL https://raw.githubusercontent.com/chainstack/cli/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/chainstack/cli/main/install.sh | sh -s -- v0.1.0
#
# It downloads the release archive for this OS and CPU from GitHub Releases,
# checks it against the release's checksums.txt, and installs the binary.
#
# The checksum is always checked. The script also checks that checksums.txt
# was signed by this repository's release workflow: with cosign when it's
# installed, otherwise with the GitHub CLI's build attestation check when gh is
# installed and logged in. If neither is available it says so and goes on,
# unless CHAINSTACK_REQUIRE_SIGNATURE=1.
#
# Environment:
#   CHAINSTACK_VERSION            the version to install, as in v0.1.0 (default: the latest)
#   CHAINSTACK_INSTALL_DIR        where to put the binary (default: ~/.local/bin)
#   CHAINSTACK_REQUIRE_SIGNATURE  1 to fail unless the signature is checked (default: 0)
#   CHAINSTACK_DOWNLOAD_URL       the release files' base URL, for a mirror
#                                 (default: https://github.com/chainstack/cli/releases/download)

set -eu

REPO="chainstack/cli"
WORKFLOW="https://github.com/${REPO}/.github/workflows/release.yml"
ISSUER="https://token.actions.githubusercontent.com"
DOWNLOAD_URL="${CHAINSTACK_DOWNLOAD_URL:-https://github.com/${REPO}/releases/download}"
INSTALL_DIR="${CHAINSTACK_INSTALL_DIR:-${HOME}/.local/bin}"
REQUIRE_SIGNATURE="${CHAINSTACK_REQUIRE_SIGNATURE:-0}"

say() { printf '%s\n' "$*" >&2; }
fail() {
    say "error: $*"
    exit 1
}

detect_os() {
    case "$(uname -s)" in
        Linux) echo linux ;;
        Darwin) echo darwin ;;
        MINGW* | MSYS* | CYGWIN*) fail "on Windows, use install.ps1 in PowerShell" ;;
        *) fail "unsupported OS: $(uname -s); download a release from https://github.com/${REPO}/releases" ;;
    esac
}

detect_arch() {
    case "$(uname -m)" in
        x86_64 | amd64) echo amd64 ;;
        aarch64 | arm64) echo arm64 ;;
        *) fail "unsupported CPU: $(uname -m); chainstack is built for amd64 and arm64" ;;
    esac
}

have() { command -v "$1" >/dev/null 2>&1; }

# Downloads are HTTPS only, unless CHAINSTACK_DOWNLOAD_URL names an http:// mirror.
case "$DOWNLOAD_URL" in
    http://*) PROTO="=http,https" ;;
    *) PROTO="=https" ;;
esac

download() {
    if have curl; then
        curl -fsSL --proto "$PROTO" --proto-redir "$PROTO" -o "$2" "$1"
    elif have wget; then
        # wget can't refuse a redirect away from https, so a download that took
        # one is refused once it's done: -S shows each redirect's Location, and
        # any absolute one must be https (relative ones keep the scheme).
        wget -q -S -O "$2" "$1" 2>"$2.headers" || { rm -f "$2.headers"; return 1; }
        if [ "$PROTO" = "=https" ] &&
            grep -i '^[[:space:]]*location:[[:space:]]*[a-z][a-z0-9+.-]*:' "$2.headers" |
            grep -qiv '^[[:space:]]*location:[[:space:]]*https:'; then
            rm -f "$2" "$2.headers"
            fail "$1 redirected away from https; don't use this download"
        fi
        rm -f "$2.headers"
    else
        fail "curl or wget is needed"
    fi
}

# latest_version reads the tag GitHub's latest-release link redirects to.
latest_version() {
    if have curl; then
        url=$(curl -fsSLI --proto =https --proto-redir =https -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest") ||
            fail "couldn't look up the latest release; pass a version, as in: sh -s -- v0.1.0"
        echo "${url##*/}"
    else
        wget -q -O - "https://api.github.com/repos/${REPO}/releases/latest" |
            sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p'
    fi
}

sha256() {
    if have sha256sum; then
        sha256sum "$1" | awk '{print $1}'
    elif have shasum; then
        shasum -a 256 "$1" | awk '{print $1}'
    else
        fail "sha256sum or shasum is needed to check the download"
    fi
}

# verify_signature checks that checksums.txt was signed by the release
# workflow for this tag. It returns 1 when no tool could check it.
verify_signature() {
    if [ "$have_bundle" = 1 ] && have cosign; then
        say "Checking the signature with cosign"
        cosign verify-blob "$tmp/checksums.txt" \
            --bundle "$tmp/checksums.txt.sigstore.json" \
            --certificate-identity "${WORKFLOW}@refs/tags/${version}" \
            --certificate-oidc-issuer "$ISSUER" >/dev/null 2>&1 ||
            fail "checksums.txt isn't signed by ${REPO}'s release workflow for ${version}; don't use this download"
        return 0
    fi
    if have gh && gh auth status >/dev/null 2>&1; then
        say "Checking the build attestation with gh"
        gh attestation verify "$tmp/$archive" --repo "$REPO" --cert-identity "${WORKFLOW}@refs/tags/${version}" >/dev/null 2>&1 ||
            fail "$archive has no build attestation from ${REPO}'s release workflow for ${version}; don't use this download"
        return 0
    fi
    return 1
}

main() {
    os=$(detect_os)
    arch=$(detect_arch)
    version="${1:-${CHAINSTACK_VERSION:-}}"
    if [ -z "$version" ]; then
        version=$(latest_version)
    fi
    case "$version" in
        v[0-9]*.[0-9]*.[0-9]*) ;;
        [0-9]*.[0-9]*.[0-9]*) version="v$version" ;;
        *) fail "not a version: '$version'; pass one such as v0.1.0" ;;
    esac
    if printf '%s' "$version" | grep -q '[^0-9A-Za-z.+-]'; then
        fail "not a version: '$version'"
    fi

    archive="chainstack_${version#v}_${os}_${arch}.tar.gz"
    base="${DOWNLOAD_URL}/${version}"
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT INT TERM

    say "Downloading chainstack ${version} for ${os}/${arch}"
    download "${base}/${archive}" "$tmp/$archive" || fail "couldn't download ${base}/${archive}"
    download "${base}/checksums.txt" "$tmp/checksums.txt" || fail "couldn't download ${base}/checksums.txt"

    have_bundle=0
    if download "${base}/checksums.txt.sigstore.json" "$tmp/checksums.txt.sigstore.json" 2>/dev/null; then
        have_bundle=1
    fi
    if verify_signature; then
        :
    elif [ "$REQUIRE_SIGNATURE" = 1 ]; then
        fail "CHAINSTACK_REQUIRE_SIGNATURE=1, but the signature couldn't be checked: install cosign (https://docs.sigstore.dev), or gh and run 'gh auth login'"
    elif [ "$have_bundle" = 0 ] && have cosign; then
        # Every release is signed, so a missing signature is a download to distrust.
        fail "cosign is installed, but ${base} has no checksums.txt.sigstore.json, which every release has; don't use this download"
    else
        say "warning: the signature wasn't checked (no cosign, and no gh logged in); only the checksum is"
    fi

    expected=$(awk -v name="$archive" '$2 == name || $2 == "*" name {print $1}' "$tmp/checksums.txt")
    [ -n "$expected" ] || fail "checksums.txt has no entry for $archive"
    actual=$(sha256 "$tmp/$archive")
    [ "$expected" = "$actual" ] || fail "checksum mismatch for $archive: expected $expected, got $actual; don't use this download"
    say "Checksum OK"

    tar -xzf "$tmp/$archive" -C "$tmp" chainstack
    mkdir -p "$INSTALL_DIR"
    chmod 0755 "$tmp/chainstack"
    mv "$tmp/chainstack" "$INSTALL_DIR/chainstack"
    say "Installed $INSTALL_DIR/chainstack"

    case ":${PATH}:" in
        *":${INSTALL_DIR}:"*) ;;
        *) say "Add $INSTALL_DIR to your PATH to run chainstack, e.g. in your shell profile: export PATH=\"$INSTALL_DIR:\$PATH\"" ;;
    esac
    "$INSTALL_DIR/chainstack" version -o table >&2 || true
}

case "${1:-}" in
    -h | --help)
        sed -n '2,21p' "$0" 2>/dev/null | sed 's/^# \{0,1\}//' || true
        exit 0
        ;;
esac

main "$@"
