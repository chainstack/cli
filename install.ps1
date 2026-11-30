# Install chainstack, the Chainstack Platform CLI, on Windows.
#
#   irm https://raw.githubusercontent.com/chainstack/cli/refs/heads/main/install.ps1 | iex
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/chainstack/cli/refs/heads/main/install.ps1))) -Version v1.0.0
#
# It downloads the release archive for this CPU from GitHub Releases, checks it
# against the release's checksums.txt, and installs chainstack.exe.
#
# The checksum is always checked. The script also checks that checksums.txt
# was signed by this repository's release workflow: with cosign when it's
# installed, otherwise with the GitHub CLI's build attestation check when gh is
# installed and logged in. If neither is available it says so and goes on,
# unless CHAINSTACK_REQUIRE_SIGNATURE is set or the mirror is plain http.
#
# Environment:
#   CHAINSTACK_VERSION            the version to install, as in v1.0.0 (default: the latest)
#   CHAINSTACK_INSTALL_DIR        where to put chainstack.exe (default: %LOCALAPPDATA%\Programs\chainstack)
#   CHAINSTACK_REQUIRE_SIGNATURE  1 (or true, yes) to fail unless the signature is checked
#                                 (default: 0)
#   CHAINSTACK_DOWNLOAD_URL       the release files' base URL, for a mirror; an http:// one
#                                 needs the signature checked
#                                 (default: https://github.com/chainstack/cli/releases/download)

param(
    [string]$Version = $env:CHAINSTACK_VERSION
)

# The body runs in its own scope, so `irm | iex` leaves no variables, functions
# or preference changes behind in the caller's session.
& {
    param([string]$Version)
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $Repo = 'chainstack/cli'
    $Workflow = "https://github.com/$Repo/.github/workflows/release.yml"
    $Issuer = 'https://token.actions.githubusercontent.com'
    $DownloadUrl = if ($env:CHAINSTACK_DOWNLOAD_URL) { $env:CHAINSTACK_DOWNLOAD_URL } else { "https://github.com/$Repo/releases/download" }
    $InstallDir = if ($env:CHAINSTACK_INSTALL_DIR) { $env:CHAINSTACK_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\chainstack' }
    $InstallDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($InstallDir)
    # A checksum fetched over plain http proves nothing, so such a mirror needs
    # the signature checked.
    $PlainHttp = $DownloadUrl -like 'http://*'

    function Fail([string]$Message) {
        throw "chainstack install: $Message"
    }
    # Any other scheme, in any case, is refused before anything is downloaded.
    if ($DownloadUrl -notmatch '^https?://') {
        Fail 'CHAINSTACK_DOWNLOAD_URL must start with https:// or http://'
    }

    # Anything but a clear yes or no is refused, so a typo can't turn the check off.
    switch -Regex ("$env:CHAINSTACK_REQUIRE_SIGNATURE".Trim().ToLowerInvariant()) {
        '^(1|true|yes|on)$' { $RequireSignature = $true; break }
        '^(0|false|no|off)?$' { $RequireSignature = $false; break }
        default { Fail "CHAINSTACK_REQUIRE_SIGNATURE is '$env:CHAINSTACK_REQUIRE_SIGNATURE'; set it to 1 or 0" }
    }

    # Invoke-Native runs a native command quietly and reports whether it succeeded.
    # Windows PowerShell 5.1 turns a native command's stderr into an error record,
    # which with ErrorActionPreference = 'Stop' ends the script (cosign prints
    # "Verified OK" to stderr), so the preference is relaxed for the call.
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

    # Get-NativeOutput runs a native command and returns what it printed.
    function Get-NativeOutput {
        param([Parameter(Mandatory = $true)][string]$Command, [string[]]$Arguments)
        $saved = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        try {
            return (& $Command @Arguments 2>&1 | Out-String)
        } catch {
            return ''
        } finally {
            $ErrorActionPreference = $saved
        }
    }

    function Test-Command([string]$Name) {
        return [bool](Get-Command $Name -ErrorAction SilentlyContinue)
    }

    # Save-Url downloads Url to OutFile. It follows redirects itself and checks
    # every hop, since Windows PowerShell 5.1's Invoke-WebRequest follows one from
    # https to http: each must be https, or http too with -AllowHttp. With
    # -Optional, a 404 returns $false instead of failing.
    function Save-Url {
        param([string]$Url, [string]$OutFile, [switch]$Optional, [switch]$AllowHttp)
        $uri = [Uri]$Url
        for ($hop = 0; $hop -le 10; $hop++) {
            if ($uri.Scheme -ne 'https' -and -not ($AllowHttp -and $uri.Scheme -eq 'http')) {
                Fail "$Url led to $($uri.Scheme)://, not https; don't use this download"
            }
            $request = [Net.HttpWebRequest]::Create($uri)
            $request.AllowAutoRedirect = $false
            $request.UserAgent = 'chainstack-install'
            try {
                $response = $request.GetResponse()
            } catch {
                $e = $_.Exception
                while ($e -and -not ($e -is [Net.WebException])) { $e = $e.InnerException }
                if (-not ($e -and $e.Response)) {
                    $reason = if ($e) { $e.Message } else { $_.Exception.Message }
                    Fail "couldn't download ${Url}: $reason"
                }
                $response = $e.Response
            }
            try {
                $status = [int]$response.StatusCode
                if ($status -ge 300 -and $status -lt 400) {
                    $location = $response.Headers['Location']
                    if (-not $location) { Fail "couldn't download ${Url}: a redirect with no Location" }
                    $uri = [Uri]::new($uri, $location)
                    continue
                }
                if ($status -eq 404 -and $Optional) { return $false }
                if ($status -ne 200) { Fail "couldn't download ${Url}: HTTP $status" }
                $body = $response.GetResponseStream()
                $file = [IO.File]::Create($OutFile)
                try { $body.CopyTo($file) } finally { $file.Dispose(); $body.Dispose() }
                return $true
            } finally {
                $response.Dispose()
            }
        }
        Fail "couldn't download ${Url}: too many redirects"
    }

    $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    switch ($cpu) {
        'AMD64' { $arch = 'x86_64' }
        'ARM64' { $arch = 'arm64' }
        default { Fail "unsupported CPU: $cpu; chainstack is built for x86_64 and arm64" }
    }

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ("chainstack-" + [Guid]::NewGuid())
    [IO.Directory]::CreateDirectory($tmp) | Out-Null
    try {
        if (-not $Version) {
            $latest = Join-Path $tmp 'latest.json'
            Save-Url "https://api.github.com/repos/$Repo/releases/latest" $latest | Out-Null
            $Version = (Get-Content -Raw -LiteralPath $latest | ConvertFrom-Json).tag_name
        }
        # \A and \z, not ^ and $: in .NET, $ also matches before a final newline.
        if ($Version -cmatch '\A[0-9]') { $Version = "v$Version" }
        if ($Version -cnotmatch '\Av[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?\z') {
            Fail "not a version: '$Version'; pass one such as v1.0.0"
        }

        $archive = "chainstack_$($Version.Substring(1))_windows_$arch.zip"
        $base = "$DownloadUrl/$Version"
        $archivePath = Join-Path $tmp $archive
        $sumsPath = Join-Path $tmp 'checksums.txt'
        $bundlePath = Join-Path $tmp 'checksums.txt.sigstore.json'

        Write-Host "Downloading chainstack $Version for Windows/$arch"
        Save-Url "$base/$archive" $archivePath -AllowHttp:$PlainHttp | Out-Null
        Save-Url "$base/checksums.txt" $sumsPath -AllowHttp:$PlainHttp | Out-Null
        $haveBundle = Save-Url "$base/checksums.txt.sigstore.json" $bundlePath -Optional -AllowHttp:$PlainHttp
        # gh auth token reads the login without the network, so a blocked
        # api.github.com can't quietly skip the check: verifying then fails instead.
        $ghReady = (Test-Command 'gh') -and (Invoke-Native 'gh' @('auth', 'token', '--hostname', 'github.com'))

        $signed = $false
        if ($haveBundle -and (Test-Command 'cosign')) {
            Write-Host 'Checking the signature with cosign'
            $verified = Invoke-Native 'cosign' @('verify-blob', $sumsPath,
                '--bundle', $bundlePath,
                '--certificate-identity', "$Workflow@refs/tags/$Version",
                '--certificate-oidc-issuer', $Issuer,
                '--certificate-github-workflow-repository', $Repo,
                '--certificate-github-workflow-trigger', 'push')
            if (-not $verified) { Fail "checksums.txt isn't signed by $Repo's release workflow for $Version; don't use this download" }
            $signed = $true
        } elseif ($ghReady) {
            # An older gh lacks the flags that pin the source ref and the
            # runner, and would otherwise fail below with a misleading message.
            $help = Get-NativeOutput 'gh' @('attestation', 'verify', '--help')
            if (-not ($help.Contains('--source-ref') -and $help.Contains('--deny-self-hosted-runners'))) {
                Fail "this gh can't check the build attestation (no --source-ref or --deny-self-hosted-runners); update gh (https://cli.github.com) or install cosign, and run this again"
            }
            Write-Host 'Checking the build attestation with gh'
            $attested = Invoke-Native 'gh' @('attestation', 'verify', $archivePath,
                '--repo', $Repo, '--cert-identity', "$Workflow@refs/tags/$Version",
                '--source-ref', "refs/tags/$Version", '--deny-self-hosted-runners')
            if (-not $attested) { Fail "$archive has no build attestation from $Repo's release workflow for $Version; don't use this download" }
            $signed = $true
        }
        if (-not $signed) {
            if (-not $haveBundle -and (Test-Command 'cosign')) {
                # Every release is signed, so a missing signature is a download to distrust.
                Fail "cosign is installed, but $base has no checksums.txt.sigstore.json, which every release has; don't use this download"
            }
            if ($PlainHttp) {
                Fail "$DownloadUrl is plain http, so the signature must be checked, and it couldn't be: install cosign (https://docs.sigstore.dev), or gh and run 'gh auth login'"
            }
            if ($RequireSignature) {
                Fail "CHAINSTACK_REQUIRE_SIGNATURE is set, but the signature couldn't be checked: install cosign (https://docs.sigstore.dev), or gh and run 'gh auth login'"
            }
            Write-Warning "The signature wasn't checked (no cosign, and no gh logged in); only the checksum is."
        }

        $entries = @(Get-Content -LiteralPath $sumsPath | Where-Object {
                $fields = $_ -split '\s+'
                $fields.Count -ge 2 -and $fields[1].TrimStart('*') -ceq $archive
            })
        if ($entries.Count -eq 0) { Fail "checksums.txt has no entry for $archive" }
        if ($entries.Count -gt 1) { Fail "checksums.txt lists $archive more than once; don't use this download" }
        $expected = ($entries[0] -split '\s+')[0].ToLowerInvariant()
        $actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $archivePath).Hash.ToLowerInvariant()
        if ($expected -ne $actual) { Fail "checksum mismatch for ${archive}: expected $expected, got $actual; don't use this download" }
        Write-Host 'Checksum OK'

        $unpacked = Join-Path $tmp 'x'
        Expand-Archive -LiteralPath $archivePath -DestinationPath $unpacked -Force
        [IO.Directory]::CreateDirectory($InstallDir) | Out-Null
        $exe = Join-Path $InstallDir 'chainstack.exe'
        # The new binary is copied in beside the old one and then swapped in, so
        # a failed copy never leaves a half-written chainstack.exe. A running
        # chainstack.exe can be renamed but not overwritten.
        $new = "$exe.new"
        [IO.File]::Copy((Join-Path $unpacked 'chainstack.exe'), $new, $true)
        if ([IO.File]::Exists($exe)) {
            $old = "$exe.$([Guid]::NewGuid().ToString('N')).old"
            [IO.File]::Move($exe, $old)
            try {
                [IO.File]::Move($new, $exe)
            } catch {
                [IO.File]::Move($old, $exe)
                throw
            }
        } else {
            [IO.File]::Move($new, $exe)
        }
        # -like, not -Filter: Windows' own wildcards match more than they say.
        Get-ChildItem -LiteralPath $InstallDir | Where-Object { $_.Name -like 'chainstack.exe.*.old' } |
            Remove-Item -Force -ErrorAction SilentlyContinue
        Write-Host "Installed $exe"

        # The user's Path is read and written as stored, so entries such as
        # %USERPROFILE%\bin stay unexpanded and the value keeps its type.
        $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
        try {
            $raw = [string]$key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
            $parts = @($raw -split ';' | Where-Object { $_ })
            $expanded = @($parts | ForEach-Object { [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\') })
            if ($expanded -notcontains $InstallDir.TrimEnd('\')) {
                $kind = if ($parts.Count) { $key.GetValueKind('Path') } else { [Microsoft.Win32.RegistryValueKind]::ExpandString }
                $key.SetValue('Path', (@($parts) + $InstallDir) -join ';', $kind)
                # Setting a user variable also tells running programs the
                # environment changed, which a registry write alone doesn't.
                [Environment]::SetEnvironmentVariable('CHAINSTACK_INSTALL_NOTIFY', $null, 'User')
                $env:Path = "$env:Path;$InstallDir"
                Write-Host "Added $InstallDir to your user PATH; open a new terminal to use it."
            }
        } finally {
            $key.Dispose()
        }
        & $exe version -o table
    } finally {
        Remove-Item -Recurse -Force -LiteralPath $tmp -ErrorAction SilentlyContinue
    }
} $Version
