# Install chainstack, the Chainstack Platform CLI, on Windows.
#
#   irm https://raw.githubusercontent.com/chainstack/cli/main/install.ps1 | iex
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/chainstack/cli/main/install.ps1))) -Version v0.1.0
#
# It downloads the release archive for this CPU from GitHub Releases, checks it
# against the release's checksums.txt, and installs chainstack.exe.
#
# The checksum is always checked. The script also checks that checksums.txt
# was signed by this repository's release workflow: with cosign when it's
# installed, otherwise with the GitHub CLI's build attestation check when gh is
# installed and logged in. If neither is available it says so and goes on,
# unless CHAINSTACK_REQUIRE_SIGNATURE=1.
#
# Environment:
#   CHAINSTACK_VERSION            the version to install, as in v0.1.0 (default: the latest)
#   CHAINSTACK_INSTALL_DIR        where to put chainstack.exe (default: %LOCALAPPDATA%\Programs\chainstack)
#   CHAINSTACK_REQUIRE_SIGNATURE  1 to fail unless the signature is checked (default: 0)
#   CHAINSTACK_DOWNLOAD_URL       the release files' base URL, for a mirror
#                                 (default: https://github.com/chainstack/cli/releases/download)

param(
    [string]$Version = $env:CHAINSTACK_VERSION
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$Repo = 'chainstack/cli'
$Workflow = "https://github.com/$Repo/.github/workflows/release.yml"
$Issuer = 'https://token.actions.githubusercontent.com'
$DownloadUrl = if ($env:CHAINSTACK_DOWNLOAD_URL) { $env:CHAINSTACK_DOWNLOAD_URL } else { "https://github.com/$Repo/releases/download" }
$InstallDir = if ($env:CHAINSTACK_INSTALL_DIR) { $env:CHAINSTACK_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\chainstack' }
$RequireSignature = $env:CHAINSTACK_REQUIRE_SIGNATURE -eq '1'

function Fail([string]$Message) {
    throw "chainstack install: $Message"
}

# Invoke-Native runs a native command quietly and reports whether it succeeded.
# Windows PowerShell 5.1 turns a native command's stderr into an error record,
# which with ErrorActionPreference = 'Stop' ends the script — cosign prints
# "Verified OK" to stderr — so the preference is relaxed for the call.
function Invoke-Native {
    param([Parameter(Mandatory = $true)][string]$Command, [string[]]$Arguments)
    $saved = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        & $Command @Arguments *> $null
        return ($LASTEXITCODE -eq 0)
    } catch {
        return $false
    } finally {
        $ErrorActionPreference = $saved
    }
}

function Have([string]$Name) {
    return [bool](Get-Command $Name -ErrorAction SilentlyContinue)
}

$cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
switch ($cpu) {
    'AMD64' { $arch = 'amd64' }
    'ARM64' { $arch = 'arm64' }
    default { Fail "unsupported CPU: $cpu; chainstack is built for amd64 and arm64" }
}

if (-not $Version) {
    try {
        $Version = (Invoke-RestMethod -UseBasicParsing "https://api.github.com/repos/$Repo/releases/latest").tag_name
    } catch {
        Fail "couldn't look up the latest release; pass a version with -Version v0.1.0"
    }
}
if ($Version -match '^\d') { $Version = "v$Version" }
if ($Version -notmatch '^v\d+\.\d+\.\d+([-+][0-9A-Za-z.+-]+)?$') {
    Fail "not a version: '$Version'; pass one such as v0.1.0"
}

$archive = "chainstack_$($Version.Substring(1))_windows_$arch.zip"
$base = "$DownloadUrl/$Version"
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("chainstack-" + [Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null

try {
    Write-Host "Downloading chainstack $Version for windows/$arch"
    Invoke-WebRequest -UseBasicParsing "$base/$archive" -OutFile (Join-Path $tmp $archive)
    Invoke-WebRequest -UseBasicParsing "$base/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt')

    $haveBundle = $true
    try {
        Invoke-WebRequest -UseBasicParsing "$base/checksums.txt.sigstore.json" -OutFile (Join-Path $tmp 'checksums.txt.sigstore.json')
    } catch {
        $haveBundle = $false
    }
    $ghReady = (Have 'gh') -and (Invoke-Native 'gh' @('auth', 'status'))

    $signed = $false
    if ($haveBundle -and (Have 'cosign')) {
        Write-Host 'Checking the signature with cosign'
        $verified = Invoke-Native 'cosign' @('verify-blob', (Join-Path $tmp 'checksums.txt'),
            '--bundle', (Join-Path $tmp 'checksums.txt.sigstore.json'),
            '--certificate-identity', "$Workflow@refs/tags/$Version",
            '--certificate-oidc-issuer', $Issuer)
        if (-not $verified) { Fail "checksums.txt isn't signed by $Repo's release workflow for $Version; don't use this download" }
        $signed = $true
    } elseif ($ghReady) {
        Write-Host 'Checking the build attestation with gh'
        $attested = Invoke-Native 'gh' @('attestation', 'verify', (Join-Path $tmp $archive),
            '--repo', $Repo, '--cert-identity', "$Workflow@refs/tags/$Version")
        if (-not $attested) { Fail "$archive has no build attestation from $Repo's release workflow for $Version; don't use this download" }
        $signed = $true
    }
    if (-not $signed) {
        if (-not $haveBundle -and (Have 'cosign')) {
            # Every release is signed, so a missing signature is a download to distrust.
            Fail "cosign is installed, but $base has no checksums.txt.sigstore.json, which every release has; don't use this download"
        }
        if ($RequireSignature) {
            Fail "CHAINSTACK_REQUIRE_SIGNATURE=1, but the signature couldn't be checked: install cosign (https://docs.sigstore.dev), or gh and run 'gh auth login'"
        }
        Write-Warning "The signature wasn't checked (no cosign, and no gh logged in); only the checksum is."
    }

    $expected = $null
    foreach ($line in Get-Content (Join-Path $tmp 'checksums.txt')) {
        $fields = $line -split '\s+'
        if ($fields.Count -ge 2 -and $fields[1].TrimStart('*') -eq $archive) { $expected = $fields[0].ToLower() }
    }
    if (-not $expected) { Fail "checksums.txt has no entry for $archive" }
    $actual = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $archive)).Hash.ToLower()
    if ($expected -ne $actual) { Fail "checksum mismatch for ${archive}: expected $expected, got $actual; don't use this download" }
    Write-Host 'Checksum OK'

    Expand-Archive -Path (Join-Path $tmp $archive) -DestinationPath (Join-Path $tmp 'x') -Force
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    Copy-Item (Join-Path $tmp 'x\chainstack.exe') (Join-Path $InstallDir 'chainstack.exe') -Force
    Write-Host "Installed $(Join-Path $InstallDir 'chainstack.exe')"

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not (($userPath -split ';') -contains $InstallDir)) {
        [Environment]::SetEnvironmentVariable('Path', (@($userPath, $InstallDir) | Where-Object { $_ }) -join ';', 'User')
        $env:Path = "$env:Path;$InstallDir"
        Write-Host "Added $InstallDir to your user PATH; open a new terminal to use it."
    }
    & (Join-Path $InstallDir 'chainstack.exe') version -o table
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
