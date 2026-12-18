# Installs dae for the current user: the client daedalus-cli.exe, its engine dae-engine.exe beside it,
# and dae.exe, a hard link to the client.
#
#   install.ps1                       the newest release
#   install.ps1 -Tag v0.26.0          that release
#   install.ps1 -FromSource           build the checkout this script is in
#   install.ps1 -Files <folder>       programs already built or downloaded
#
# Under `irm | iex` there are no arguments; $env:DAE_TAG picks a release there.
#
# They go into %LOCALAPPDATA%\Programs\daedalus-cli, which is put on the user's PATH. A release is
# installed only if SHA256SUMS.sig is the project's signature over its tag and SHA256SUMS, and the
# archive matches SHA256SUMS. The programs carry no Authenticode signature, so SmartScreen may warn.
#
# $env:DAE_RELEASES names another place to take releases from; it says so when it is set.

# Nothing here calls `exit` under `irm | iex`, which would close the user's window together with the
# message explaining why: every failure is thrown, caught once at the bottom, printed, and left in
# $LASTEXITCODE; only a run as a script file ends with `exit`.

$ErrorActionPreference = 'Stop'

# The project's release key, the same line as in install.sh and internal/update/release.go. Windows
# PowerShell has no Ed25519 of its own; the check uses OpenSSL 3 (on PATH, or the one Git for Windows
# ships) and without it the installer refuses.
$ReleaseKeys = @('RWTfU1OT+iSFoaxGzNfGzkwHdVs2o8WmnCzBUo/LBUw2L4ssGN4xYx/2')

function Fail([string]$message) {
    throw [System.InvalidOperationException]::new($message)
}

# Test-ReleaseSignature checks SHA256SUMS.sig over "daedalus-release <tag>\n" + SHA256SUMS with one
# of $ReleaseKeys, through OpenSSL 3. Any doubt is a refusal.
function Test-ReleaseSignature([string]$tag, [string]$sums, [string]$sig, [string]$work) {
    if (-not (Test-Path $sig)) { Fail "$tag has no SHA256SUMS.sig. Nothing was installed." }
    # The first OpenSSL 3 found: an older one on PATH (1.1.1 is still common) has no -rawin.
    $candidates = @(Get-Command openssl -All -ErrorAction SilentlyContinue | ForEach-Object { $_.Source })
    if ($env:ProgramFiles) { $candidates += Join-Path $env:ProgramFiles 'Git\usr\bin\openssl.exe' }
    $opensslPath = $null
    foreach ($candidate in $candidates) {
        if (-not $candidate -or -not (Test-Path $candidate)) { continue }
        $saved = $ErrorActionPreference
        try {
            $ErrorActionPreference = 'Continue'
            $said = (& $candidate version 2>$null | Out-String)
        } catch {
            $said = ''
        } finally {
            $ErrorActionPreference = $saved
        }
        if ($said -match '^OpenSSL [3-9]\.') { $opensslPath = $candidate; break }
    }
    if (-not $opensslPath) { Fail 'Checking the release''s signature needs OpenSSL 3; Git for Windows brings one (winget install Git.Git). Nothing was installed.' }
    $message = Join-Path $work 'message'
    $header = [Text.Encoding]::ASCII.GetBytes("daedalus-release $tag`n")
    [IO.File]::WriteAllBytes($message, [byte[]]($header + [IO.File]::ReadAllBytes($sums)))
    $line = Get-Content $sig | Where-Object { $_ -and -not $_.StartsWith('untrusted comment:') } | Select-Object -First 1
    try { $raw = [Convert]::FromBase64String($line.Trim()) } catch { Fail 'SHA256SUMS.sig is not a signature. Nothing was installed.' }
    if ($raw.Length -ne 74 -or $raw[0] -ne 0x45 -or $raw[1] -ne 0x64) { Fail 'SHA256SUMS.sig is not an Ed25519 signature. Nothing was installed.' }
    $keyId = [BitConverter]::ToString($raw, 2, 8)
    $signature = Join-Path $work 'sig.bin'
    [IO.File]::WriteAllBytes($signature, [byte[]]$raw[10..73])
    foreach ($key in $ReleaseKeys) {
        $pub = [Convert]::FromBase64String($key)
        if ($pub.Length -ne 42 -or [BitConverter]::ToString($pub, 2, 8) -ne $keyId) { continue }
        $der = Join-Path $work 'key.der'
        [byte[]]$prefix = 0x30, 0x2a, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x03, 0x21, 0x00
        [IO.File]::WriteAllBytes($der, [byte[]]($prefix + $pub[10..41]))
        # Windows PowerShell 5.1 turns a native program's stderr into a terminating error under Stop;
        # OpenSSL's exit code, not its text, decides.
        $savedAction = $ErrorActionPreference
        try {
            $ErrorActionPreference = 'Continue'
            & $opensslPath pkeyutl -verify -pubin -keyform DER -inkey $der -rawin -in $message -sigfile $signature *> $null
            $verifyExit = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $savedAction
        }
        if ($verifyExit -eq 0) {
            Write-Host "The signature is the project's, for $tag."
            return
        }
        break
    }
    Fail "SHA256SUMS.sig is not the project's signature for $tag. Nothing was installed."
}

# Read-Version runs a program of a new installation: what does not start here must not replace what
# does.
function Read-Version([string]$program, [string]$prefix) {
    $said = ''
    try { $said = (& $program --version | Out-String).Trim() } catch { }
    if (-not $said.StartsWith($prefix)) { Fail "$program does not start on this machine. Nothing was installed." }
    return $said.Substring($prefix.Length)
}

# Install-Programs puts the two programs of a folder in place, and the folder they go to on the
# user's PATH.
function Install-Programs([string]$from) {
    foreach ($name in 'dae-engine.exe', 'daedalus-cli.exe') {
        if (-not (Test-Path (Join-Path $from $name) -PathType Leaf)) { Fail "There is no $name in $from. Nothing was installed." }
    }
    $version = Read-Version (Join-Path $from 'daedalus-cli.exe') 'dae '
    $engine = Read-Version (Join-Path $from 'dae-engine.exe') 'dae-engine '
    if ($version -ne $engine) { Fail "The two programs are of different versions ($version, $engine). Nothing was installed." }

    $dest = Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) (Join-Path 'Programs' 'daedalus-cli')
    New-Item -ItemType Directory -Force -Path $dest | Out-Null
    # Windows refuses to delete or overwrite a program that runs and lets it be renamed. So the old
    # ones are moved aside, all or none, and deleted where they can be; `dae update` does the same and
    # deletes the rest later.
    $mark = '.replaced-' + [guid]::NewGuid().ToString('N').Substring(0, 8)
    $names = 'dae-engine.exe', 'daedalus-cli.exe', 'dae.exe'
    $moved = @()
    try {
        foreach ($name in $names) {
            $path = Join-Path $dest $name
            if (Test-Path $path) {
                Move-Item $path "$path$mark"
                $moved += $path
            }
        }
        Copy-Item (Join-Path $from 'dae-engine.exe') (Join-Path $dest 'dae-engine.exe')
        Copy-Item (Join-Path $from 'daedalus-cli.exe') (Join-Path $dest 'daedalus-cli.exe')
        New-Item -ItemType HardLink -Path (Join-Path $dest 'dae.exe') -Target (Join-Path $dest 'daedalus-cli.exe') | Out-Null
    } catch {
        $problem = $_.Exception.Message
        foreach ($path in $moved) {
            Remove-Item -Force $path -ErrorAction SilentlyContinue
            Move-Item "$path$mark" $path -ErrorAction SilentlyContinue
        }
        Fail "The programs could not be put into ${dest}: $problem"
    }
    foreach ($name in $names) {
        Remove-Item -Force (Join-Path $dest "$name.replaced-*") -ErrorAction SilentlyContinue
    }

    $path = [Environment]::GetEnvironmentVariable('Path', 'User')
    Write-Host "Installed dae ${version}: dae.exe, daedalus-cli.exe and dae-engine.exe in $dest"
    if (-not ($path -split ';' | Where-Object { $_ -eq $dest })) {
        [Environment]::SetEnvironmentVariable('Path', ("$path;$dest".TrimStart(';')), 'User')
        Write-Host 'The folder was added to your PATH; open a new terminal to use it.'
    }
    return 0
}

# Build-Programs builds both programs of the checkout this script is in, into a folder.
function Build-Programs([string]$into) {
    if (-not $PSScriptRoot) { Fail '-FromSource builds the checkout this script is in; run scripts\install.ps1 from a clone.' }
    $source = Split-Path -Parent $PSScriptRoot
    $manifest = Join-Path $source 'engine\Cargo.toml'
    if (-not (Test-Path $manifest)) { Fail "$source is not the source folder of dae." }
    $missing = @()
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) { $missing += 'Go, for the client: https://go.dev/dl' }
    if (-not (Get-Command cargo -ErrorAction SilentlyContinue)) { $missing += 'Rust, for the engine: https://rustup.rs' }
    $vswhere = "${env:ProgramFiles(x86)}\Microsoft Visual Studio\Installer\vswhere.exe"
    $tools = if (Test-Path $vswhere) { & $vswhere -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 Microsoft.VisualStudio.Component.VC.Tools.ARM64 -requiresAny -property installationPath }
    if (-not $tools) { $missing += 'the C++ Build Tools of Visual Studio, for the engine: https://visualstudio.microsoft.com/visual-cpp-build-tools' }
    if ($missing) { Fail ("Building from source needs what is not here:`n  " + ($missing -join "`n  ") + "`nOr install a release, without -FromSource.") }
    $version = (Select-String -Path $manifest -Pattern '^version = "(.*)"' | Select-Object -First 1).Matches[0].Groups[1].Value
    $saved = $env:CGO_ENABLED
    try {
        Push-Location (Join-Path $source 'engine')
        try {
            & cargo build --release --locked -p dae-engine
            if ($LASTEXITCODE -ne 0) { Fail 'The engine was not built.' }
        } finally { Pop-Location }
        $target = if ($env:CARGO_TARGET_DIR) { $env:CARGO_TARGET_DIR } else { Join-Path $source 'engine\target' }
        Copy-Item (Join-Path $target 'release\dae-engine.exe') $into
        $env:CGO_ENABLED = '0'
        Push-Location $source
        try {
            & go build -trimpath -ldflags "-s -w -X main.version=$version" -o (Join-Path $into 'daedalus-cli.exe') ./cmd/daedalus-cli
            if ($LASTEXITCODE -ne 0) { Fail 'The client was not built.' }
        } finally { Pop-Location }
    } finally { $env:CGO_ENABLED = $saved }
}

function Install-Dae([string[]]$arguments) {
    Set-StrictMode -Version 3
    $usage = 'usage: install.ps1 [-Tag vX.Y.Z | -FromSource | -Files <folder>]'
    $tag = $env:DAE_TAG
    $files = $null
    $fromSource = $false
    for ($i = 0; $i -lt $arguments.Count; $i++) {
        switch ($arguments[$i]) {
            '-Tag' { $i++; if ($i -ge $arguments.Count) { Fail $usage }; $tag = $arguments[$i] }
            '-Files' { $i++; if ($i -ge $arguments.Count) { Fail $usage }; $files = $arguments[$i] }
            '-FromSource' { $fromSource = $true }
            default { Fail $usage }
        }
    }
    if ($files) { return (Install-Programs (Resolve-Path $files).Path) }

    $work = Join-Path ([IO.Path]::GetTempPath()) ('dae-install-' + [guid]::NewGuid())
    $new = Join-Path $work 'new'
    New-Item -ItemType Directory -Path $new | Out-Null
    try {
        if ($fromSource) {
            # Out-Host: what a tool prints would otherwise be part of this function's result.
            Build-Programs $new | Out-Host
            return (Install-Programs $new)
        }

        $releases = 'https://github.com/anchor-inference/daedalus-cli/releases'
        if ($env:DAE_RELEASES) {
            $releases = $env:DAE_RELEASES.TrimEnd('/')
            Write-Host "Using a release source other than GitHub's: $releases"
        }
        # Windows PowerShell 5.1 may still default to TLS 1.0, which GitHub refuses.
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
        # Its progress bar makes a download many times slower.
        $ProgressPreference = 'SilentlyContinue'

        # The machine's own architecture, not this PowerShell's: an x64 PowerShell under emulation on
        # an ARM machine reports AMD64 in PROCESSOR_ARCHITECTURE.
        $arch = $env:PROCESSOR_ARCHITECTURE
        try { $arch = "$([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture)" } catch { }
        switch -regex ($arch) {
            '^(AMD64|X64)$' { $arch = 'amd64' }
            '^ARM64$' { $arch = 'arm64' }
            default { Fail "There is no build for $arch." }
        }
        $asset = "daedalus-cli-windows-$arch.zip"

        if (-not $tag) {
            # GitHub answers releases/latest with a redirect to the newest release's page, whose last
            # part is the tag. Invoke-WebRequest treats a redirect it may not follow as an error, and
            # differently in each PowerShell.
            $request = [Net.WebRequest]::Create("$releases/latest")
            $request.Method = 'HEAD'
            $request.AllowAutoRedirect = $false
            try { $response = $request.GetResponse() } catch { Fail "Found no release at ${releases}: $($_.Exception.InnerException.Message)" }
            $location = "$($response.Headers['Location'])"
            $response.Close()
            if ($location -notmatch '/tag/([^/]+)$') { Fail "Found no release at $releases." }
            $tag = $Matches[1]
        }
        if ($tag -notmatch '^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$') { Fail "$tag is not a tag such as v0.26.0." }

        Write-Host "Downloading $asset of $tag..."
        $zip = Join-Path $work $asset
        $sums = Join-Path $work 'SHA256SUMS'
        $sig = "$sums.sig"
        foreach ($file in $sums, $sig, $zip) {
            $name = Split-Path -Leaf $file
            try { Invoke-WebRequest -UseBasicParsing -Uri "$releases/download/$tag/$name" -OutFile $file } catch { Fail "$tag has no $name, or it could not be downloaded: $($_.Exception.Message)" }
        }
        $sha = [Security.Cryptography.SHA256]::Create()
        $fingerprint = -join ($sha.ComputeHash([Text.Encoding]::ASCII.GetBytes(($ReleaseKeys -join "`n"))) | ForEach-Object { $_.ToString('x2') })
        Write-Host "Release key fingerprint (SHA-256 of the key line): $fingerprint"
        Test-ReleaseSignature $tag $sums $sig $work

        $line = Get-Content $sums | Where-Object { $_ -match "^([0-9a-fA-F]{64})\s+\*?$([regex]::Escape($asset))$" } | Select-Object -First 1
        if (-not $line) { Fail "SHA256SUMS does not name $asset. Nothing was installed." }
        $expected = ($line -split '\s+')[0].ToLowerInvariant()
        $stream = [IO.File]::OpenRead($zip)
        try {
            $actual = -join ($sha.ComputeHash($stream) | ForEach-Object { $_.ToString('x2') })
        } finally {
            $stream.Dispose()
        }
        if ($actual -ne $expected) { Fail 'The download does not match its checksum. Nothing was installed.' }

        # Only the two programs are taken out, by their exact names: nothing in the archive is unpacked
        # to a path of its own choosing.
        Add-Type -AssemblyName System.IO.Compression.FileSystem
        $archive = [IO.Compression.ZipFile]::OpenRead($zip)
        try {
            foreach ($entry in $archive.Entries) {
                if ('dae-engine.exe', 'daedalus-cli.exe' -ccontains $entry.FullName) {
                    [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, (Join-Path $new $entry.FullName))
                }
            }
        } finally {
            $archive.Dispose()
        }
        return (Install-Programs $new)
    } finally {
        Remove-Item -Recurse -Force -Path $work -ErrorAction SilentlyContinue
    }
}

$code = 1
try {
    # One array, not splatted: every argument reaches the function's own parsing.
    $code = @(Install-Dae ([string[]]@($args)))[-1]
} catch {
    Write-Host $_.Exception.Message -ForegroundColor Red
    $code = 1
}
$global:LASTEXITCODE = $code
if ($PSCommandPath) { exit $code }
