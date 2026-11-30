#!/bin/sh
# Install chainstack, the Chainstack Platform CLI, on Linux or macOS.
#
#   curl -fsSL https://raw.githubusercontent.com/chainstack/cli/refs/heads/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/chainstack/cli/refs/heads/main/install.sh | sh -s -- v1.0.0
#
# It downloads the release archive for this OS and CPU from GitHub Releases,
# checks it against the release's checksums.txt, and installs the binary.
#
# The checksum is always checked. The script also checks that checksums.txt
# was signed by this repository's release workflow: with cosign when it's
# installed, otherwise with the GitHub CLI's build attestation check when gh is
# installed and logged in. If neither is available it says so and goes on,
# unless CHAINSTACK_REQUIRE_SIGNATURE is set or the mirror is plain http.
#
# Environment:
#   CHAINSTACK_VERSION            the version to install, as in v1.0.0 (default: the latest)
#   CHAINSTACK_INSTALL_DIR        where to put the binary (default: ~/.local/bin)
#   CHAINSTACK_REQUIRE_SIGNATURE  1 (or true, yes) to fail unless the signature is checked
#                                 (default: 0)
#   CHAINSTACK_DOWNLOAD_URL       the release files' base URL, for a mirror; an http:// one
#                                 needs the signature checked
#                                 (default: https://github.com/chainstack/cli/releases/download)

set -eu

REPO="chainstack/cli"
WORKFLOW="https://github.com/${REPO}/.github/workflows/release.yml"
ISSUER="https://token.actions.githubusercontent.com"
DOWNLOAD_URL="${CHAINSTACK_DOWNLOAD_URL:-https://github.com/${REPO}/releases/download}"
INSTALL_DIR="${CHAINSTACK_INSTALL_DIR:-${HOME}/.local/bin}"

say() { printf '%s\n' "$*" >&2; }
fail() {
    say "error: $*"
    exit 1
}

# Anything but a clear yes or no is refused, so a typo can't turn the check off.
case "$(printf '%s' "${CHAINSTACK_REQUIRE_SIGNATURE:-0}" | tr '[:upper:]' '[:lower:]')" in
    1 | true | yes | on) REQUIRE_SIGNATURE=1 ;;
    0 | false | no | off | "") REQUIRE_SIGNATURE=0 ;;
    *) fail "CHAINSTACK_REQUIRE_SIGNATURE is '${CHAINSTACK_REQUIRE_SIGNATURE}'; set it to 1 or 0" ;;
esac

detect_os() {
    case "$(uname -s)" in
        Linux) echo linux ;;
        Darwin) echo macOS ;;
        MINGW* | MSYS* | CYGWIN*) fail "on Windows, use install.ps1 in PowerShell" ;;
        *) fail "unsupported OS: $(uname -s); download a release from https://github.com/${REPO}/releases" ;;
    esac
}

detect_arch() {
    case "$(uname -m)" in
        x86_64 | amd64) echo x86_64 ;;
        aarch64 | arm64) echo arm64 ;;
        *) fail "unsupported CPU: $(uname -m); chainstack is built for x86_64 and arm64" ;;
    esac
}

have() { command -v "$1" >/dev/null 2>&1; }

# Downloads are HTTPS only, unless CHAINSTACK_DOWNLOAD_URL names an http:// mirror.
# A checksum fetched over plain http proves nothing, so such a mirror needs the
# signature checked. Any other scheme, in any case, is refused before anything
# is downloaded: wget fetches the first URL as it's given.
scheme=$(printf '%s' "$DOWNLOAD_URL" | sed -n 's|^\([A-Za-z][A-Za-z0-9+.-]*\)://.*|\1|p' | tr '[:upper:]' '[:lower:]')
case "$scheme" in
    https) PROTO="=https" PLAIN_HTTP=0 ;;
    http) PROTO="=http,https" PLAIN_HTTP=1 ;;
    *) fail "CHAINSTACK_DOWNLOAD_URL must start with https:// or http://" ;;
esac

# download URL FILE [optional]: with "optional", a missing file isn't an error
# worth printing; a refused download still is.
download() {
    if have curl; then
        if [ "${3:-}" != optional ]; then
            curl -fsSL --proto "$PROTO" --proto-redir "$PROTO" -o "$2" "$1"
            return
        fi
        # curl exits 22 for an HTTP error such as 404: the file isn't there.
        # Anything else, such as a redirect away from https, is refused.
        rc=0
        curl -fsL --proto "$PROTO" --proto-redir "$PROTO" -o "$2" "$1" 2>/dev/null || rc=$?
        case "$rc" in
            0) return 0 ;;
            22) return 1 ;;
            *) fail "couldn't download $1 (curl exit $rc), and not because it's missing; don't use this download" ;;
        esac
    fi
    have wget || fail "curl or wget is needed"
    # wget can't be told to refuse a redirect away from https, and BusyBox's
    # built-in TLS doesn't check certificates. Both show in what wget prints
    # with -S: each response's headers, and BusyBox's note that it skipped
    # the check.
    rc=0
    wget -q -S -O "$2" "$1" 2>"$2.log" || rc=$?
    if grep -qi 'certificate validation not implemented' "$2.log"; then
        rm -f "$2" "$2.log"
        fail "this wget doesn't check TLS certificates (BusyBox without openssl); install curl and run this again"
    fi
    if [ "$PROTO" = "=https" ] &&
        grep -i '^[[:space:]]*location:' "$2.log" | grep -qivE '^[[:space:]]*location:[[:space:]]*(https://|/)'; then
        rm -f "$2" "$2.log"
        fail "$1 redirected away from https; don't use this download"
    fi
    rm -f "$2.log"
    return "$rc"
}

# latest_version prints the latest release's tag. It runs in a subshell, as
# $(latest_version), so setting PROTO here doesn't leak.
latest_version() {
    PROTO="=https"
    if have curl; then
        url=$(curl -fsSLI --proto =https --proto-redir =https -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest") ||
            fail "couldn't look up the latest release; pass a version, as in: sh -s -- v1.0.0"
        echo "${url##*/}"
    else
        download "https://api.github.com/repos/${REPO}/releases/latest" "$tmp/latest.json" ||
            fail "couldn't look up the latest release; pass a version, as in: sh -s -- v1.0.0"
        sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' "$tmp/latest.json" | head -n 1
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

gh_too_old() {
    fail "this gh can't check the build attestation (no --source-ref or --deny-self-hosted-runners); update gh (https://cli.github.com) or install cosign, and run this again"
}

# verify_signature checks that checksums.txt was signed by the release
# workflow for this tag. It returns 1 when no tool could check it.
verify_signature() {
    if [ "$have_bundle" = 1 ] && have cosign; then
        say "Checking the signature with cosign"
        cosign verify-blob "$tmp/checksums.txt" \
            --bundle "$tmp/checksums.txt.sigstore.json" \
            --certificate-identity "${WORKFLOW}@refs/tags/${version}" \
            --certificate-oidc-issuer "$ISSUER" \
            --certificate-github-workflow-repository "$REPO" \
            --certificate-github-workflow-trigger push >/dev/null 2>&1 ||
            fail "checksums.txt isn't signed by ${REPO}'s release workflow for ${version}; don't use this download"
        return 0
    fi
    # gh auth token reads the login without the network, so a blocked
    # api.github.com can't quietly skip the check: verifying then fails instead.
    if have gh && gh auth token --hostname github.com >/dev/null 2>&1; then
        # An older gh lacks the flags that pin the source ref and the runner,
        # and would otherwise fail below with a misleading message.
        help=$(gh attestation verify --help 2>&1) || true
        case "$help" in *--source-ref*) ;; *) gh_too_old ;; esac
        case "$help" in *--deny-self-hosted-runners*) ;; *) gh_too_old ;; esac
        say "Checking the build attestation with gh"
        gh attestation verify "$tmp/$archive" --repo "$REPO" \
            --cert-identity "${WORKFLOW}@refs/tags/${version}" \
            --source-ref "refs/tags/${version}" --deny-self-hosted-runners >/dev/null 2>&1 ||
            fail "$archive has no build attestation from ${REPO}'s release workflow for ${version}; don't use this download"
        return 0
    fi
    return 1
}

main() {
    os=$(detect_os)
    arch=$(detect_arch)
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT INT TERM
    version="${1:-${CHAINSTACK_VERSION:-}}"
    if [ -z "$version" ]; then
        version=$(latest_version) || exit 1
    fi
    case "$version" in
        v[0-9]*.[0-9]*.[0-9]*) ;;
        [0-9]*.[0-9]*.[0-9]*) version="v$version" ;;
        *) fail "not a version: '$version'; pass one such as v1.0.0" ;;
    esac
    # Only these characters, checked with a sentinel so a trailing newline,
    # which $(...) would drop, counts too.
    if [ "$(printf '%s/' "$version" | tr -d '0-9A-Za-z.+-')" != / ]; then
        fail "not a version: '$version'"
    fi

    # One universal binary serves both kinds of Mac.
    [ "$os" = macOS ] && arch=universal
    archive="chainstack_${version#v}_${os}_${arch}.tar.gz"
    base="${DOWNLOAD_URL}/${version}"

    say "Downloading chainstack ${version} for ${os}/${arch}"
    download "${base}/${archive}" "$tmp/$archive" || fail "couldn't download ${base}/${archive}"
    download "${base}/checksums.txt" "$tmp/checksums.txt" || fail "couldn't download ${base}/checksums.txt"

    have_bundle=0
    if download "${base}/checksums.txt.sigstore.json" "$tmp/checksums.txt.sigstore.json" optional; then
        have_bundle=1
    fi
    if verify_signature; then
        :
    elif [ "$PLAIN_HTTP" = 1 ]; then
        fail "${DOWNLOAD_URL} is plain http, so the signature must be checked, and it couldn't be: install cosign (https://docs.sigstore.dev), or gh and run 'gh auth login'"
    elif [ "$REQUIRE_SIGNATURE" = 1 ]; then
        fail "CHAINSTACK_REQUIRE_SIGNATURE is set, but the signature couldn't be checked: install cosign (https://docs.sigstore.dev), or gh and run 'gh auth login'"
    elif [ "$have_bundle" = 0 ] && have cosign; then
        # Every release is signed, so a missing signature is a download to distrust.
        fail "cosign is installed, but ${base} has no checksums.txt.sigstore.json, which every release has; don't use this download"
    else
        say "warning: the signature wasn't checked (no cosign, and no gh logged in); only the checksum is"
    fi

    expected=$(awk -v name="$archive" '$2 == name || $2 == "*" name {n++; sum = $1}
        END {if (n == 1) print sum; else if (n > 1) print "more than one"}' "$tmp/checksums.txt")
    [ -n "$expected" ] || fail "checksums.txt has no entry for $archive"
    [ "$expected" != "more than one" ] || fail "checksums.txt lists $archive more than once; don't use this download"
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
        sed -n '2,23p' "$0" 2>/dev/null | sed 's/^# \{0,1\}//' || true
        exit 0
        ;;
esac

main "$@"
