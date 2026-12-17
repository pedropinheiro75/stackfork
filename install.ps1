# Install the latest stackfork release binary on Windows.
#
#   irm https://raw.githubusercontent.com/pedropinheiro75/stackfork/main/install.ps1 | iex
#
# $env:STACKFORK_SHA256='hex'      require this independently obtained archive digest
# $env:STACKFORK_NO_PATH='1'       leave the user PATH unchanged
# $env:STACKFORK_VERSION='v0.2.0'   install that tag instead of the latest release
# $env:STACKFORK_INSTALL_DIR='dir'  install there (default: %LOCALAPPDATA%\Programs\stackfork)
#
# The script block keeps these settings out of the caller's session under iex.
& {
	Set-StrictMode -Version Latest
	$ErrorActionPreference = 'Stop'
	$ProgressPreference = 'SilentlyContinue' # Invoke-WebRequest is slow with the progress bar on PowerShell 5.1
	$repo = 'pedropinheiro75/stackfork'

	function Say([string]$msg) { Write-Host "stackfork install: $msg" }
	function Die([string]$msg) { throw "stackfork install: error: $msg" }
	function Hint([string]$msg) {
		Die "$msg`nInstall from source instead (Go 1.26.10 or later):`n  go install github.com/$repo/cmd/stackfork@latest"
	}

	# PowerShell 5.1 does not enable TLS 1.2 by default.
	[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

	$cpu = $env:PROCESSOR_ARCHITECTURE
	if ($env:PROCESSOR_ARCHITEW6432) { $cpu = $env:PROCESSOR_ARCHITEW6432 } # 32-bit PowerShell on 64-bit Windows
	switch ($cpu) {
		'AMD64' { $arch = 'amd64' }
		'ARM64' { $arch = 'arm64' }
		default { Die "unsupported architecture: $cpu (amd64 and arm64 only)" }
	}

	$tag = $env:STACKFORK_VERSION
	if (-not $tag) {
		$api = "https://api.github.com/repos/$repo/releases/latest"
		try { $latest = Invoke-RestMethod -UseBasicParsing -Uri $api }
		catch { Hint "no stackfork release found at $api (HTTP 404 means none is published yet)" }
		$tag = $latest | Select-Object -ExpandProperty tag_name -ErrorAction SilentlyContinue
		if (-not $tag) { Hint "could not read the latest release tag from $api" }
	}
	if (-not $tag.StartsWith('v')) { $tag = "v$tag" }

	if ($tag -cnotmatch '\Av(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\z') {
		Die 'expected a stable version such as v1.2.3'
	}

	$archive = "stackfork_$($tag.Substring(1))_windows_$arch.zip"
	$base = "https://github.com/$repo/releases/download/$tag"
	$tmp = Join-Path ([IO.Path]::GetTempPath()) ("stackfork-" + [Guid]::NewGuid())
	New-Item -ItemType Directory -Path $tmp | Out-Null
	try {
		Say "downloading $archive ($tag)"
		$zip = Join-Path $tmp $archive
		try { Invoke-WebRequest -UseBasicParsing -Uri "$base/$archive" -OutFile $zip }
		catch { Hint "could not download $base/$archive (is $tag a published release?)" }
		$sums = Join-Path $tmp 'checksums.txt'
		try { Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt" -OutFile $sums }
		catch { Die "could not download $base/checksums.txt" }

		$want = $null
		foreach ($line in Get-Content -LiteralPath $sums) {
			$f = $line -split '\s+'
			if ($f.Count -ge 2 -and $f[1] -ceq $archive) {
				if ($want -or $f.Count -ne 2 -or $f[0] -notmatch '^[0-9a-f]{64}$') {
					Die "expected one SHA-256 record for $archive"
				}
				$want = $f[0].ToLowerInvariant()
			}
		}
		if (-not $want) { Die "$archive is not listed in checksums.txt" }
		$got = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash.ToLowerInvariant()
		if ($want -ne $got) { Die "checksum mismatch for $archive (want $want, got $got)" }

		if ($env:STACKFORK_SHA256 -and $env:STACKFORK_SHA256 -ne $got) {
			Die 'archive does not match STACKFORK_SHA256'
		}
		$dir = $env:STACKFORK_INSTALL_DIR
		if (-not $dir) { $dir = Join-Path $env:LOCALAPPDATA 'Programs\stackfork' }
		$dir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($dir)
		$dir = [IO.Directory]::CreateDirectory($dir).FullName
		$dest = Join-Path $dir 'stackfork.exe'
		$staged = Join-Path $dir ([IO.Path]::GetRandomFileName())
		Add-Type -AssemblyName System.IO.Compression.FileSystem
		$reader = [IO.Compression.ZipFile]::OpenRead($zip)
		try {
			$entries = @($reader.Entries | Where-Object { $_.FullName -ceq 'stackfork.exe' })
			if ($entries.Count -ne 1 -or $entries[0].Length -eq 0) {
				Die 'expected one nonempty stackfork.exe'
			}
			[IO.Compression.ZipFileExtensions]::ExtractToFile($entries[0], $staged, $false)
			if ([IO.File]::Exists($dest)) {
				if ([IO.File]::GetAttributes($dest) -band [IO.FileAttributes]::ReparsePoint) {
					Die 'refusing to replace a link'
				}
				try { [IO.File]::Replace($staged, $dest, [System.Management.Automation.Language.NullString]::Value) }
				catch { Die "could not replace $dest (is stackfork running? stop it and retry)" }
			} else {
				[IO.File]::Move($staged, $dest)
			}
		} finally {
			$reader.Dispose()
			[IO.File]::Delete($staged)
		}
	}
	finally {
		Remove-Item -Recurse -Force -Path $tmp -ErrorAction SilentlyContinue
	}

	Say "installed $dest ($tag)"

	if ($env:STACKFORK_NO_PATH -eq '1') { return }
	$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
	if (-not $userPath) { $userPath = '' }
	$parts = $userPath -split ';' | ForEach-Object { $_.TrimEnd('\') }
	if ($parts -notcontains $dir.TrimEnd('\')) {
		[Environment]::SetEnvironmentVariable('Path', (($userPath.TrimEnd(';'), $dir) -join ';').TrimStart(';'), 'User')
		$env:Path = "$env:Path;$dir"
		Say "added $dir to your user PATH; open a new terminal to use it there"
	}
}
