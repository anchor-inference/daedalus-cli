# Installs dae for the current user: the client daedalus-cli.exe, its engine dae-engine.exe beside it,
# and dae.exe, a hard link to the client.
#
#   install.ps1                       the newest release
#   install.ps1 -Tag v0.1.0          that release
#   install.ps1 -FromSource           build the checkout this script is in
#   install.ps1 -Files <folder>       programs already built or downloaded
#   install.ps1 -NoModifyPath         leave PATH alone
#   install.ps1 -Uninstall            take the programs and the change of PATH away again
#
# Under `irm | iex` there are no arguments; $env:DAE_TAG = 'v0.1.0' picks a release there, and
# $env:DAE_NO_MODIFY_PATH = 1 and $env:DAE_UNINSTALL = 1 are the two others.
#
# They go into %LOCALAPPDATA%\Programs\daedalus-cli, which is put on the user's PATH. A release is
# installed only if SHA256SUMS.sig is the project's signature over its tag and SHA256SUMS, and the
# archive matches SHA256SUMS; Windows PowerShell 5.1 is all it needs for that. The programs carry no Authenticode signature, so SmartScreen may warn.
#
# $env:DAE_RELEASES names another place to take releases from; it says so when it is set.

# Nothing here calls `exit` under `irm | iex`, which would close the user's window together with the
# message explaining why: every failure is thrown, caught once at the bottom, printed, and left in
# $LASTEXITCODE; only a run as a script file ends with `exit`.

$ErrorActionPreference = 'Stop'

# The project's release key, the same line as in install.sh and internal/update/release.go.
$ReleaseKeys = @('RWTfU1OT+iSFoaxGzNfGzkwHdVs2o8WmnCzBUo/LBUw2L4ssGN4xYx/2')

function Fail([string]$message) {
    throw [System.InvalidOperationException]::new($message)
}

# Add-Points adds two points of the curve, each as X, Y, Z, T with x = X/Z, y = Y/Z, x*y = T/Z. The
# numbers may be negative: only at the end is the one below the prime wanted.
function Add-Points($q, $r, $p, $d) {
    $a = ($q[1] - $q[0]) * ($r[1] - $r[0]) % $p
    $b = ($q[1] + $q[0]) * ($r[1] + $r[0]) % $p
    $c = 2 * $d * $q[3] * $r[3] % $p
    $e = 2 * $q[2] * $r[2] % $p
    $f = $b - $a
    $g = $e - $c
    $h = $e + $c
    $i = $b + $a
    return @(($f * $g % $p), ($h * $i % $p), ($g * $h % $p), ($f * $i % $p))
}

# Test-Ed25519 is the check of a signature (RFC 8032, section 5.1.7) in plain arithmetic: no PowerShell
# and no Windows has a command for it. install.sh does the same in awk. Nothing here is secret, so it
# need not run in constant time.
function Test-Ed25519([byte[]]$key, [byte[]]$message, [byte[]]$signature) {
    if ($key.Length -ne 32 -or $signature.Length -ne 64) { return $false }
    Add-Type -AssemblyName System.Numerics
    $one = [bigint]::One
    $p = [bigint]::Pow(2, 255) - 19
    $order = [bigint]::Pow(2, 252) + [bigint]::Parse('27742317777372353535851937790883648493')
    $d = [bigint]::Parse('37095705934669439343138083508754565189542113879843219016388785533085940283555')
    # The bytes are least first, as BigInteger has them; one more, or a high last bit would be a sign.
    $keyNumber = [bigint]::new([byte[]]($key + [byte]0))
    $r = [bigint]::new([byte[]]($signature[0..31] + [byte]0))
    $s = [bigint]::new([byte[]]($signature[32..63] + [byte]0))
    if ($s -ge $order) { return $false }

    # The key as a point, and that point negated.
    $high = [bigint]::Pow(2, 255)
    $odd = $keyNumber -ge $high
    $y = $keyNumber % $high
    if ($y -ge $p) { return $false }
    $u = ($y * $y - 1 + $p) % $p
    $v = ($d * $y % $p * $y + 1) % $p
    $v3 = $v * $v % $p * $v % $p
    $x = $u * $v3 % $p * [bigint]::ModPow($u * $v3 % $p * $v3 % $p * $v % $p, ($p - 5) / 8, $p) % $p
    if ($v * $x % $p * $x % $p -ne $u) { $x = $x * [bigint]::ModPow(2, ($p - 1) / 4, $p) % $p }
    if ($v * $x % $p * $x % $p -ne $u) { return $false }
    if ($x.IsEven -ne $odd) { $x = $p - $x }
    $minusKey = @($x, $y, $one, ($x * $y % $p))

    $x = [bigint]::Parse('15112221349535400772501151409588531511454012693041857206046113283949847762202')
    $y = [bigint]::Parse('46316835694926478169428394003475163141307993866256225615783033603165251855960')
    $base = @($x, $y, $one, ($x * $y % $p))
    $both = Add-Points $base $minusKey $p $d

    $hash = [Security.Cryptography.SHA512]::Create().ComputeHash([byte[]]($signature[0..31] + $key + $message))
    $times = ([bigint]::new([byte[]]($hash + [byte]0)) % $order).ToByteArray() + [byte[]]::new(32)
    # S times the base point less the hash times the key has to be R, written as R is.
    $sum = @([bigint]::Zero, $one, $one, [bigint]::Zero)
    for ($i = 252; $i -ge 0; $i--) {
        $sum = Add-Points $sum $sum $p $d
        $byte = $i -shr 3
        $bit = 1 -shl ($i -band 7)
        $ofBase = $signature[32 + $byte] -band $bit
        $ofKey = $times[$byte] -band $bit
        if ($ofBase -and $ofKey) { $sum = Add-Points $sum $both $p $d }
        elseif ($ofBase) { $sum = Add-Points $sum $base $p $d }
        elseif ($ofKey) { $sum = Add-Points $sum $minusKey $p $d }
    }
    $inverse = [bigint]::ModPow($sum[2], $p - 2, $p)
    $x = ($sum[0] * $inverse % $p + $p) % $p
    $y = ($sum[1] * $inverse % $p + $p) % $p
    if (-not $x.IsEven) { $y += $high }
    return $y -eq $r
}

# Test-ReleaseSignature checks SHA256SUMS.sig over "daedalus-release <tag>\n" + SHA256SUMS with one
# of $ReleaseKeys. Any doubt is a refusal.
function Test-ReleaseSignature([string]$tag, [string]$sums, [string]$sig) {
    $header = [Text.Encoding]::ASCII.GetBytes("daedalus-release $tag`n")
    $message = [byte[]]($header + [IO.File]::ReadAllBytes($sums))
    # The first line that is not the comment, and only that one: minisign follows it with a trusted
    # comment and a second signature, which are not this signature.
    $line = Get-Content $sig | Where-Object { $_ -and -not $_.StartsWith('untrusted comment:') } | Select-Object -First 1
    try { $raw = [Convert]::FromBase64String($line.Trim()) } catch { $raw = [byte[]]@() }
    foreach ($key in $ReleaseKeys) {
        $pub = [Convert]::FromBase64String($key)
        # "Ed" and the key's id come first in both.
        if ($raw.Length -ne 74 -or $pub.Length -ne 42 -or $pub[0] -ne 0x45 -or $pub[1] -ne 0x64) { continue }
        if ([BitConverter]::ToString($raw, 0, 10) -ne [BitConverter]::ToString($pub, 0, 10)) { continue }
        if ((Test-Ed25519 $pub[10..41] $message $raw[10..73]) -eq $true) {
            Write-Host "The signature is the project's, for $tag."
            return
        }
    }
    Fail "SHA256SUMS.sig is not the project's signature for $tag. Nothing was installed."
}

# Get-Folder is where the programs go.
function Get-Folder {
    return Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) (Join-Path 'Programs' 'daedalus-cli')
}

# Update-Path puts the folder on the PATH of the user and of this session, or takes it off, and
# returns whether the user's changed. It works on what the registry has, not on what
# [Environment]::GetEnvironmentVariable reads from it: that has every %VARIABLE% replaced by what it is
# today, and would be written back like that.
function Update-Path([string]$folder, [bool]$wanted) {
    # The tests run the rest in PowerShell for Linux.
    if ([Environment]::OSVersion.Platform -ne 'Win32NT') { return $false }
    $isFolder = { [Environment]::ExpandEnvironmentVariables($_).Trim('"', ' ').TrimEnd('\') -eq $folder }
    $session = @($env:Path -split ';')
    $here = [bool]($session | Where-Object $isFolder)
    if ($wanted -and -not $here) { $env:Path = $env:Path.TrimEnd(';') + ';' + $folder }
    if (-not $wanted -and $here) { $env:Path = ($session | Where-Object { -not (& $isFolder) }) -join ';' }

    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    try {
        $value = [string]$key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        $kind = [Microsoft.Win32.RegistryValueKind]::ExpandString
        if ($key.GetValueNames() -contains 'Path') { $kind = $key.GetValueKind('Path') }
        $parts = @($value -split ';')
        if ([bool]($parts | Where-Object $isFolder) -eq $wanted) { return $false }
        if (-not $wanted) {
            $value = ($parts | Where-Object { -not (& $isFolder) }) -join ';'
        } elseif ($value -and -not $value.EndsWith(';')) {
            $value = "$value;$folder"
        } else {
            $value += $folder
        }
        if ($value) { $key.SetValue('Path', $value, $kind) } else { $key.DeleteValue('Path', $false) }
    } finally {
        $key.Dispose()
    }
    # Explorer, which starts the terminals, reads the registry again only when it is told of a change
    # (WM_SETTINGCHANGE). .NET tells it after any change of a user's variable; this one does not exist.
    [Environment]::SetEnvironmentVariable('DAE_INSTALLER', [NullString]::Value, 'User')
    return $true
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
function Install-Programs([string]$from, [bool]$modifyPath) {
    foreach ($name in 'dae-engine.exe', 'daedalus-cli.exe') {
        if (-not (Test-Path (Join-Path $from $name) -PathType Leaf)) { Fail "There is no $name in $from. Nothing was installed." }
    }
    $version = Read-Version (Join-Path $from 'daedalus-cli.exe') 'dae '
    $engine = Read-Version (Join-Path $from 'dae-engine.exe') 'dae-engine '
    if ($version -ne $engine) { Fail "The two programs are of different versions ($version, $engine). Nothing was installed." }

    $dest = Get-Folder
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

    Write-Host "Installed dae ${version}: dae.exe, daedalus-cli.exe and dae-engine.exe in $dest"
    if (-not $modifyPath) {
        Write-Host "PATH was left alone. If dae is not found, add this folder to it, or start $(Join-Path $dest 'dae.exe')"
        return 0
    }
    if (Update-Path $dest $true) {
        Write-Host 'The folder was put on your PATH, for every terminal opened from now on and for this window.'
        Write-Host 'A program that is open already, such as an editor with a terminal in it, has to be started again.'
    }
    if ($env:GITHUB_PATH -and -not (@(Get-Content $env:GITHUB_PATH -ErrorAction SilentlyContinue) -contains $dest)) {
        # Not Add-Content: Windows PowerShell 5.1 writes another encoding.
        [IO.File]::AppendAllText($env:GITHUB_PATH, "$dest`n")
    }
    $first = Get-Command dae -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($first -and (Split-Path -Parent $first.Source) -ne $dest) {
        Write-Host "Another dae comes first on your PATH: $($first.Source). Remove it, or start this one as $(Join-Path $dest 'dae.exe')"
    }
    Write-Host 'To start it, in any folder: dae'
    return 0
}

function Uninstall-Programs {
    $dest = Get-Folder
    # Windows does not delete a program that runs. Asked before anything is deleted.
    $running = @(Get-Process -Name 'dae', 'daedalus-cli', 'dae-engine' -ErrorAction SilentlyContinue | Where-Object { $_.Path -and (Split-Path -Parent $_.Path) -eq $dest })
    if ($running) { Fail 'dae is running. Close it and run this again. Nothing was removed.' }
    $removed = $false
    foreach ($name in 'dae.exe', 'daedalus-cli.exe', 'dae-engine.exe') {
        $path = Join-Path $dest $name
        Remove-Item -Force "$path.replaced-*" -ErrorAction SilentlyContinue
        if (Test-Path $path) {
            try { Remove-Item -Force $path } catch { Fail "$path could not be deleted: $($_.Exception.Message)" }
            $removed = $true
        }
    }
    if ((Test-Path $dest) -and -not (Get-ChildItem -Force $dest)) { Remove-Item -Force $dest }
    if ($removed) { Write-Host "Removed dae from $dest" } else { Write-Host "There is no dae in $dest" }
    if (Update-Path $dest $false) { Write-Host 'The folder was taken off your PATH.' }

    $config = Join-Path ([Environment]::GetFolderPath('ApplicationData', 'DoNotVerify')) 'daedalus-cli'
    $data = Join-Path ([Environment]::GetFolderPath('LocalApplicationData', 'DoNotVerify')) 'daedalus-cli'
    if ($env:DAEDALUS_CLI_CONFIG_DIR) { $config = $env:DAEDALUS_CLI_CONFIG_DIR; $data = Join-Path $config 'data' }
    if ($env:DAEDALUS_CLI_DATA_DIR) { $data = $env:DAEDALUS_CLI_DATA_DIR }
    Write-Host 'Your settings and conversations were kept, if there are any. Delete these folders to lose them too:'
    Write-Host "  $config"
    Write-Host "  $data"
    Write-Host 'Keys you gave dae are in the first of them.'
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
    $usage = 'usage: install.ps1 [-NoModifyPath] [-Tag vX.Y.Z | -FromSource | -Files <folder>]; install.ps1 -Uninstall'
    $tag = $env:DAE_TAG
    $files = $null
    $fromSource = $false
    $uninstall = $env:DAE_UNINSTALL -and $env:DAE_UNINSTALL -ne '0'
    $modifyPath = -not $env:DAE_NO_MODIFY_PATH -or $env:DAE_NO_MODIFY_PATH -eq '0'
    for ($i = 0; $i -lt $arguments.Count; $i++) {
        switch ($arguments[$i]) {
            '-Tag' { $i++; if ($i -ge $arguments.Count) { Fail $usage }; $tag = $arguments[$i] }
            '-Files' { $i++; if ($i -ge $arguments.Count) { Fail $usage }; $files = $arguments[$i] }
            '-FromSource' { $fromSource = $true }
            '-Uninstall' { $uninstall = $true }
            '-NoModifyPath' { $modifyPath = $false }
            default { Fail $usage }
        }
    }
    if ($uninstall) {
        # In the window it was set in, it would turn the next installation into an uninstallation.
        Remove-Item Env:DAE_UNINSTALL -ErrorAction SilentlyContinue
        return (Uninstall-Programs)
    }
    if ($files) { return (Install-Programs (Resolve-Path $files).Path $modifyPath) }

    $work = Join-Path ([IO.Path]::GetTempPath()) ('dae-install-' + [guid]::NewGuid())
    $new = Join-Path $work 'new'
    New-Item -ItemType Directory -Path $new | Out-Null
    try {
        if ($fromSource) {
            # Out-Host: what a tool prints would otherwise be part of this function's result.
            Build-Programs $new | Out-Host
            return (Install-Programs $new $modifyPath)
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

        # The machine's own architecture, as the registry has it. An x64 PowerShell under emulation on an
        # ARM machine, which a terminal of Git for Windows starts, is told AMD64 by its environment and by
        # .NET's OSArchitecture too.
        $arch = [Environment]::GetEnvironmentVariable('PROCESSOR_ARCHITECTURE', 'Machine')
        if (-not $arch) { $arch = "$([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture)" }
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
        if ($tag -notmatch '^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$') { Fail "$tag is not a tag such as v0.1.0." }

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
        Test-ReleaseSignature $tag $sums $sig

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
        return (Install-Programs $new $modifyPath)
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
