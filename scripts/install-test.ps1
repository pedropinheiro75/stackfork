# Run in a separate PowerShell process. Never change the user PATH or contact a server.
$ErrorActionPreference = 'Stop'
$installer = Join-Path (Split-Path $PSScriptRoot) 'install.ps1'
$scratch = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid().ToString())
[IO.Directory]::CreateDirectory($scratch) | Out-Null
$env:STACKFORK_NO_PATH = '1'
$env:STACKFORK_INSTALL_DIR = Join-Path $scratch 'dest'
$env:STACKFORK_VERSION = 'v1.2.3'
$env:PROCESSOR_ARCHITECTURE = 'AMD64'
$env:PROCESSOR_ARCHITEW6432 = ''
$env:STACKFORK_SHA256 = ''
$archiveName = 'stackfork_1.2.3_windows_amd64.zip'
$fixture = Join-Path $scratch 'fixture.zip'
$record = Join-Path $scratch 'sums'
$binary = Join-Path $env:STACKFORK_INSTALL_DIR 'stackfork.exe'
function Invoke-WebRequest {
    param([switch]$UseBasicParsing, $Uri, $OutFile)
    if ($Uri.EndsWith('/checksums.txt')) { [IO.File]::Copy($record, $OutFile) }
    elseif ($Uri.EndsWith("/$archiveName")) { [IO.File]::Copy($fixture, $OutFile) }
    else { throw 'Unexpected download' }
}
function Check-Binary {
    if ([IO.File]::ReadAllText($binary) -ne 'fixture') { throw 'Wrong binary' }
}
function Expect-Error($case, $expected) {
    try { & $installer } catch {
        if (-not $_.Exception.Message.Contains($expected)) { throw }
        Check-Binary
        return
    }
    throw "Unexpected success for $case"
}
function Write-Archive($names) {
    [IO.File]::Delete($fixture)
    $zip = [IO.Compression.ZipFile]::Open($fixture, 'Create')
    try {
        foreach ($name in $names) {
            $writer = [IO.StreamWriter]::new($zip.CreateEntry($name).Open())
            try { $writer.Write('fixture') } finally { $writer.Dispose() }
        }
    } finally { $zip.Dispose() }
    $digest = (Get-FileHash -Algorithm SHA256 -LiteralPath $fixture).Hash
    [IO.File]::WriteAllText($record, "$digest  $archiveName`n")
}
try {
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    Write-Archive @('stackfork.exe', 'unused')
    $env:STACKFORK_SHA256 = (Get-FileHash -Algorithm SHA256 -LiteralPath $fixture).Hash
    & $installer
    Check-Binary
    [IO.File]::WriteAllText($binary, 'older')
    & $installer
    Check-Binary
    Push-Location -LiteralPath $scratch
    try {
        $env:STACKFORK_INSTALL_DIR = 'relative-bin'
        & $installer
        $relative = Join-Path $scratch 'relative-bin/stackfork.exe'
        if ([IO.File]::ReadAllText($relative) -ne 'fixture') { throw 'Wrong relative path' }
    } finally {
        Pop-Location
        $env:STACKFORK_INSTALL_DIR = Join-Path $scratch 'dest'
    }
    $env:STACKFORK_SHA256 = 'wrong'
    Expect-Error 'pin' 'does not match STACKFORK_SHA256'
    $env:STACKFORK_SHA256 = ''
    $env:STACKFORK_VERSION = '../other'
    Expect-Error 'tag' 'expected a stable version'
    $env:STACKFORK_VERSION = 'v1.2.3'
    [IO.File]::AppendAllText($record, [IO.File]::ReadAllText($record))
    Expect-Error 'duplicate checksum' 'expected one SHA-256 record'
    Write-Archive @('stackfork.exe', 'stackfork.exe')
    Expect-Error 'duplicate entry' 'expected one nonempty'
    Write-Archive @('elsewhere/stackfork.exe')
    Expect-Error 'missing entry' 'expected one nonempty'
    Write-Host 'PowerShell installer checks passed.'
} finally {
    Remove-Item -LiteralPath $scratch -Force -Recurse
}
