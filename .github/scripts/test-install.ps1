# test-install.ps1 -Shell <powershell|pwsh>
#
# Runs install.ps1 in Windows PowerShell 5.1 (powershell) or PowerShell 7
# (pwsh) against a release built here (go build, then the zip and
# checksums.txt a release has), served from this machine over https with a
# throwaway certificate, and checks each case's exit code and message.
# Windows only, as an administrator: the certificate is trusted in the
# machine's root store for the run and removed after. It also changes the
# user's Path in the registry for the run, and restores it. Needs go and python.
param(
    [Parameter(Mandatory = $true)][ValidateSet('powershell', 'pwsh')][string]$Shell
)
$ErrorActionPreference = 'Stop'

$repo = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..\..')).Path
$installer = Join-Path $repo 'install.ps1'
$server = Join-Path $repo '.github\scripts\install-fixture-server.py'
$shellExe = if ($Shell -eq 'powershell') { Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe' } else { (Get-Command pwsh).Source }
$work = Join-Path ([IO.Path]::GetTempPath()) ("install-test-" + [Guid]::NewGuid().ToString('N'))
[IO.Directory]::CreateDirectory($work) | Out-Null

$version = 'v0.0.1-test'
$archive = 'chainstack_0.0.1-test_windows_x86_64.zip'
$files = Join-Path $work "srv\$version"
[IO.Directory]::CreateDirectory($files) | Out-Null

function Get-FreePort {
    $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $listener.Start()
    try { return $listener.LocalEndpoint.Port } finally { $listener.Stop() }
}

$servers = @()
$store = $null
$cert = $null
$envKey = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
$savedPath = $envKey.GetValue('Path', $null, [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
$savedKind = if ($null -ne $savedPath) { $envKey.GetValueKind('Path') } else { $null }
$n = 0
$fails = 0
try {
    # The release.
    Push-Location -LiteralPath $repo
    $env:CGO_ENABLED = '0'
    go build -o (Join-Path $work 'build\chainstack.exe') ./cmd/chainstack
    if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
    Pop-Location
    Compress-Archive -LiteralPath (Join-Path $work 'build\chainstack.exe') -DestinationPath (Join-Path $files $archive)
    $sum = (Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $files $archive)).Hash.ToLowerInvariant()
    [IO.File]::WriteAllText((Join-Path $files 'checksums.txt'), "$sum  $archive`n")

    # A throwaway certificate for localhost, trusted only for this run.
    $rsa = [Security.Cryptography.RSA]::Create(2048)
    $request = [Security.Cryptography.X509Certificates.CertificateRequest]::new('CN=localhost', $rsa,
        [Security.Cryptography.HashAlgorithmName]::SHA256, [Security.Cryptography.RSASignaturePadding]::Pkcs1)
    $san = [Security.Cryptography.X509Certificates.SubjectAlternativeNameBuilder]::new()
    $san.AddDnsName('localhost')
    $san.AddIpAddress([Net.IPAddress]::Loopback)
    $request.CertificateExtensions.Add($san.Build())
    $request.CertificateExtensions.Add([Security.Cryptography.X509Certificates.X509BasicConstraintsExtension]::new($true, $false, 0, $true))
    $signed = $request.CreateSelfSigned([DateTimeOffset]::Now.AddDays(-1), [DateTimeOffset]::Now.AddDays(1))
    $cert = [Security.Cryptography.X509Certificates.X509Certificate2]::new($signed.RawData)
    [IO.File]::WriteAllText((Join-Path $work 'cert.pem'), $signed.ExportCertificatePem())
    [IO.File]::WriteAllText((Join-Path $work 'key.pem'), $rsa.ExportPkcs8PrivateKeyPem())
    $store = [Security.Cryptography.X509Certificates.X509Store]::new('Root', 'LocalMachine')
    $store.Open('ReadWrite')
    $store.Add($cert)

    $httpsPort = Get-FreePort
    $httpPort = Get-FreePort
    $servers += Start-Process python -PassThru -NoNewWindow -RedirectStandardError (Join-Path $work 'https.log') `
        -ArgumentList @("`"$server`"", "`"$work\srv`"", $httpsPort, "`"$work\cert.pem`"", "`"$work\key.pem`"")
    $servers += Start-Process python -PassThru -NoNewWindow -RedirectStandardError (Join-Path $work 'http.log') `
        -ArgumentList @("`"$server`"", "`"$work\srv`"", $httpPort)
    $https = "https://localhost:$httpsPort"
    $http = "http://localhost:$httpPort"
    foreach ($try in 1..20) {
        try {
            Invoke-WebRequest -UseBasicParsing "$https/$version/checksums.txt" | Out-Null
            Invoke-WebRequest -UseBasicParsing "$http/$version/checksums.txt" | Out-Null
            break
        } catch {
            if ($try -eq 20) { throw "the fixture servers didn't start: $_" }
            Start-Sleep -Milliseconds 500
        }
    }

    # Tools: cosign that never verifies; gh logged in whose attestation check
    # fails; gh logged out. The base Path has neither the real gh nor cosign.
    foreach ($d in 'cosign', 'gh-in', 'gh-old', 'gh-out') { [IO.Directory]::CreateDirectory((Join-Path $work $d)) | Out-Null }
    [IO.File]::WriteAllText((Join-Path $work 'cosign\cosign.cmd'), "@exit /b 1`r`n")
    $ghShim = "@echo off`r`nif `"%~1 %~2`"==`"auth token`" (`r`n  echo token`r`n  exit /b 0`r`n)`r`nif `"%~3`"==`"--help`" (`r`n  echo {0}`r`n  exit /b 0`r`n)`r`nexit /b 1`r`n"
    [IO.File]::WriteAllText((Join-Path $work 'gh-in\gh.cmd'), ($ghShim -f '--deny-self-hosted-runners --source-ref'))
    [IO.File]::WriteAllText((Join-Path $work 'gh-old\gh.cmd'), ($ghShim -f '--repo'))
    [IO.File]::WriteAllText((Join-Path $work 'gh-out\gh.cmd'), "@exit /b 1`r`n")
    $basePath = "$env:SystemRoot\System32;$env:SystemRoot;$env:SystemRoot\System32\WindowsPowerShell\v1.0"

    function Test-Output([string]$Label, [int]$Want, [string]$Text, [int]$Code, [string]$OutFile) {
        $out = Get-Content -Raw -LiteralPath $OutFile
        # PowerShell 7 wraps a long error message, with a "|" margin on each
        # continuation line; the text is matched with those wraps undone.
        $flat = $out -replace '\r?\n[ \t]*(\|[ \t]*)?', ' '
        $result = 'ok'
        if ($Code -ne $Want) { $result = "FAIL: exit $Code, want $Want" }
        elseif (-not $flat.Contains($Text)) { $result = "FAIL: no `"$Text`" in the output" }
        Write-Host ('{0,-3} {1,-66} {2}' -f $script:n, $Label, $result)
        if ($result -ne 'ok') {
            $script:fails++
            ($out -split "`n") | ForEach-Object { Write-Host "      | $_" }
        }
    }

    # Invoke-Case runs the installer in a new shell, with the variables given
    # on top of the defaults, and Path set to Tools and the base.
    function Invoke-Case {
        param([string]$Label, [int]$Want, [string]$Text, [string[]]$Tools = @(), [hashtable]$Vars = @{},
            [string]$InstallDir, [string]$Command)
        $script:n++
        $dir = Join-Path $work "case$($script:n)"
        [IO.Directory]::CreateDirectory($dir) | Out-Null
        if (-not $InstallDir) { $InstallDir = Join-Path $dir 'bin' }
        $set = @{
            CHAINSTACK_DOWNLOAD_URL = $https; CHAINSTACK_VERSION = $version; CHAINSTACK_INSTALL_DIR = $InstallDir
            CHAINSTACK_REQUIRE_SIGNATURE = $null; PSModulePath = $null; Path = ((@($Tools) + $basePath) -join ';')
        }
        foreach ($k in $Vars.Keys) { $set[$k] = $Vars[$k] }
        $saved = @{}
        foreach ($k in $set.Keys) {
            $saved[$k] = [Environment]::GetEnvironmentVariable($k)
            [Environment]::SetEnvironmentVariable($k, $set[$k])
        }
        $outFile = Join-Path $dir 'out.txt'
        try {
            if ($Command) {
                $encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($Command))
                & $shellExe -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand $encoded *> $outFile
            } else {
                & $shellExe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $installer *> $outFile
            }
            $code = $LASTEXITCODE
        } finally {
            foreach ($k in $saved.Keys) { [Environment]::SetEnvironmentVariable($k, $saved[$k]) }
        }
        Test-Output $Label $Want $Text $code $outFile
        return $InstallDir
    }

    # The user's Path holds an unexpanded entry, stored as REG_EXPAND_SZ.
    $envKey.SetValue('Path', '%USERPROFILE%\chainstack-test-expand', [Microsoft.Win32.RegistryValueKind]::ExpandString)

    $bin = Invoke-Case 'no signature tools: checksum only, with a warning' 0 'only the checksum is'
    & (Join-Path $bin 'chainstack.exe') version *> $null
    if ($LASTEXITCODE -ne 0) { Write-Host '    FAIL: the installed chainstack.exe doesn''t run'; $fails++ }
    $raw = $envKey.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
    $n++
    if ($envKey.GetValueKind('Path') -ne 'ExpandString' -or -not $raw.Contains('%USERPROFILE%\chainstack-test-expand') -or -not $raw.Contains($bin)) {
        Write-Host ('{0,-3} {1,-66} FAIL: {2} ({3})' -f $n, 'the user Path keeps its type and unexpanded entries', $raw, $envKey.GetValueKind('Path'))
        $fails++
    } else {
        Write-Host ('{0,-3} {1,-66} ok' -f $n, 'the user Path keeps its type and unexpanded entries')
    }

    Invoke-Case 'installing again over chainstack.exe' 0 'Installed' -InstallDir $bin | Out-Null
    $n++
    $left = @(Get-ChildItem -LiteralPath $bin | Where-Object { $_.Name -ne 'chainstack.exe' })
    if ($left.Count) { Write-Host ('{0,-3} {1,-66} FAIL: {2}' -f $n, 'no files left beside chainstack.exe', ($left.Name -join ', ')); $fails++ }
    else { Write-Host ('{0,-3} {1,-66} ok' -f $n, 'no files left beside chainstack.exe') }

    Invoke-Case 'irm | iex: works, and leaves nothing in the session' 0 'leaves nothing' -Command @"
`$before = `$ErrorActionPreference
Get-Content -Raw -LiteralPath '$installer' | Invoke-Expression
foreach (`$name in 'Repo', 'DownloadUrl', 'InstallDir', 'tmp') { if (Get-Variable `$name -ErrorAction SilentlyContinue) { throw "`$name leaked" } }
if (Get-Command Save-Url -ErrorAction SilentlyContinue) { throw 'Save-Url leaked' }
if (`$ErrorActionPreference -ne `$before) { throw 'ErrorActionPreference changed' }
'leaves nothing'
"@ | Out-Null
    Invoke-Case 'a relative redirect' 0 'Checksum OK' -Vars @{ CHAINSTACK_DOWNLOAD_URL = "$https/rel" } | Out-Null
    Invoke-Case 'a redirect to https' 0 'Checksum OK' -Vars @{ CHAINSTACK_DOWNLOAD_URL = "$https/to/https/$httpsPort" } | Out-Null
    Invoke-Case 'a redirect to http: refused' 1 'led to http://, not https' -Vars @{ CHAINSTACK_DOWNLOAD_URL = "$https/to/http/$httpPort" } | Out-Null
    Invoke-Case 'a redirect to ftp: refused' 1 'led to ftp://, not https' -Vars @{ CHAINSTACK_DOWNLOAD_URL = "$https/to/ftp/21" } | Out-Null
    Invoke-Case 'a version that doesn''t exist' 1 'HTTP 404' -Vars @{ CHAINSTACK_VERSION = 'v9.9.9' } | Out-Null
    # Only the signature bundle redirects to http: refused, not read as unsigned.
    $location = Join-Path $files 'checksums.txt.sigstore.json.location'
    [IO.File]::WriteAllText($location, "$http/$version/checksums.txt.sigstore.json")
    Invoke-Case 'only the signature bundle redirects to http: refused' 1 'led to http://, not https' | Out-Null
    Remove-Item -LiteralPath $location
    Invoke-Case 'an http:// mirror and no signature tools: refused' 1 'is plain http' -Vars @{ CHAINSTACK_DOWNLOAD_URL = $http } | Out-Null
    Invoke-Case 'an ftp:// mirror: refused before downloading' 1 'must start with https:// or http://' -Vars @{ CHAINSTACK_DOWNLOAD_URL = 'FTP://localhost:21/x' } | Out-Null
    Invoke-Case 'CHAINSTACK_REQUIRE_SIGNATURE=yes and no way to check: refused' 1 'CHAINSTACK_REQUIRE_SIGNATURE is set' -Vars @{ CHAINSTACK_REQUIRE_SIGNATURE = 'yes' } | Out-Null
    Invoke-Case 'CHAINSTACK_REQUIRE_SIGNATURE=maybe: refused' 1 'set it to 1 or 0' -Vars @{ CHAINSTACK_REQUIRE_SIGNATURE = 'maybe' } | Out-Null
    Invoke-Case 'cosign, but the release has no signature bundle: refused' 1 'which every release has' -Tools (Join-Path $work 'cosign') | Out-Null
    Invoke-Case 'gh logged in, the attestation doesn''t verify: refused' 1 'has no build attestation' -Tools (Join-Path $work 'gh-in') | Out-Null
    Invoke-Case 'gh logged in, too old for the pinning flags: refused, saying why' 1 'this gh can''t check the build attestation' -Tools (Join-Path $work 'gh-old') | Out-Null
    Invoke-Case 'gh not logged in: checksum only' 0 'only the checksum is' -Tools (Join-Path $work 'gh-out') | Out-Null
    Invoke-Case 'the version without its v' 0 'Checksum OK' -Vars @{ CHAINSTACK_VERSION = '0.0.1-test' } | Out-Null
    Invoke-Case 'not a version' 1 'not a version' -Vars @{ CHAINSTACK_VERSION = 'V0.0.1-test' } | Out-Null
    Invoke-Case 'a version with a trailing newline' 1 'not a version' -Vars @{ CHAINSTACK_VERSION = "$version`n" } | Out-Null

    $zip = Join-Path $files $archive
    Copy-Item -LiteralPath $zip -Destination (Join-Path $work 'zip.orig')
    [IO.File]::AppendAllText($zip, 'tampered')
    Invoke-Case 'a tampered archive: refused' 1 'checksum mismatch' | Out-Null
    Copy-Item -LiteralPath (Join-Path $work 'zip.orig') -Destination $zip -Force
    $sums = Join-Path $files 'checksums.txt'
    [IO.File]::AppendAllText($sums, "$sum  $archive`n")
    Invoke-Case 'checksums.txt lists the archive twice: refused' 1 'more than once' | Out-Null
} finally {
    foreach ($s in $servers) { Stop-Process -Id $s.Id -Force -ErrorAction SilentlyContinue }
    if ($store) {
        if ($cert) { $store.Remove($cert) }
        $store.Close()
    }
    if ($null -ne $savedPath) { $envKey.SetValue('Path', $savedPath, $savedKind) } else { $envKey.DeleteValue('Path', $false) }
    $envKey.Dispose()
    Remove-Item -Recurse -Force -LiteralPath $work -ErrorAction SilentlyContinue
}

Write-Host "$n cases, $fails failed"
# Exit explicitly: Actions' pwsh step otherwise exits with $LASTEXITCODE, the
# last installer run's, and the last case is one that fails on purpose.
if ($fails) { exit 1 } else { exit 0 }
