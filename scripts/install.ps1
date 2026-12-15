# gbx installer / updater for Windows (PowerShell 5.1+).
#
#   irm https://acpldev.github.io/install.ps1 | iex
#
# Re-running it upgrades an existing install in place.
#
# Environment:
#   GBX_VERSION         Release to install (e.g. 1.0.0-17). Default: latest.
#   GBX_INSTALL_DIR     Install directory. Default: %LOCALAPPDATA%\gbx\bin.
#   GBX_NO_MODIFY_PATH  Set to 1 to skip adding the install directory to your user PATH.
#   GBX_REPO            GitHub repo. Default: acpldev/gbx.
#   GBX_DOWNLOAD_BASE   Override release download base URL (for mirrors or testing).
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

function Format-DownloadProgress([long]$Done, [long]$Total) {
  $mb = 1048576.0
  $kb = 1024.0
  if ($Total -gt 0) {
    if ($Done -gt $Total) { $Done = $Total }
    $pct = [int][Math]::Floor(($Done * 100.0) / $Total)
    if ($Total -ge $mb) {
      return ('{0:F1} of {1:F1} MB ({2}%)' -f ($Done / $mb), ($Total / $mb), $pct)
    }
    return ('{0:F0} of {1:F0} KB ({2}%)' -f ($Done / $kb), ($Total / $kb), $pct)
  }
  if ($Done -ge $mb) { return ('{0:F1} MB' -f ($Done / $mb)) }
  return ('{0:F0} KB' -f ($Done / $kb))
}

function Invoke-DownloadWithProgress([string]$Uri, [string]$OutFile, [string]$Label) {
  $req = [Net.HttpWebRequest]::Create($Uri)
  $req.AllowAutoRedirect = $true
  $req.UserAgent = 'gbx-installer'
  $resp = $req.GetResponse()
  try {
    $total = $resp.ContentLength
    $inStream = $resp.GetResponseStream()
    $outStream = [IO.File]::Create($OutFile)
    try {
      $buf = New-Object byte[] 65536
      [long]$done = 0
      $sw = [Diagnostics.Stopwatch]::StartNew()
      $lastDraw = -1000
      $interactive = $false
      try { $interactive = -not [Console]::IsOutputRedirected } catch {}
      while (($read = $inStream.Read($buf, 0, $buf.Length)) -gt 0) {
        $outStream.Write($buf, 0, $read)
        $done += $read
        if ($interactive -and ($sw.ElapsedMilliseconds - $lastDraw) -ge 150) {
          $lastDraw = $sw.ElapsedMilliseconds
          $prog = Format-DownloadProgress $done $total
          Write-Host -NoNewline ("`rDownloading $Label...  $prog   ")
        }
      }
      $finalTotal = if ($total -gt 0) { $total } else { $done }
      $finalProg = Format-DownloadProgress $done $finalTotal
      if ($interactive) {
        Write-Host ("`rDownloading $Label...  $finalProg   ")
      } else {
        Write-Host ("Downloading $Label...  $finalProg")
      }
    } finally {
      $outStream.Dispose()
      $inStream.Dispose()
    }
  } finally {
    $resp.Close()
  }
}

$repo = if ($env:GBX_REPO) { $env:GBX_REPO } else { 'acpldev/gbx' }
$version = $env:GBX_VERSION

$arch = switch ($env:PROCESSOR_ARCHITEW6432, $env:PROCESSOR_ARCHITECTURE | Where-Object { $_ } | Select-Object -First 1) {
  'AMD64' { 'x64' }
  'ARM64' { 'arm64' }
  default { throw "unsupported architecture: $_" }
}
$archive = "gbx-win32-$arch.exe.gz"

if ($env:GBX_DOWNLOAD_BASE) {
  $base = $env:GBX_DOWNLOAD_BASE.TrimEnd('/')
  $tag = if ($version) { $version } else { 'custom' }
} elseif ($version) {
  $tag = 'v' + $version.TrimStart('v')
  $base = "https://github.com/$repo/releases/download/$tag"
} else {
  $tag = 'latest'
  $base = "https://github.com/$repo/releases/latest/download"
}

# Always install to a predictable user-owned directory (%LOCALAPPDATA%\gbx\bin
# unless GBX_INSTALL_DIR is explicitly set) rather than hijacking Go/npm paths.
if ($env:GBX_INSTALL_DIR) {
  $dir = $env:GBX_INSTALL_DIR
} else {
  $dir = Join-Path $env:LOCALAPPDATA 'gbx\bin'
}

New-Item -ItemType Directory -Force -Path $dir | Out-Null
$dir = (Resolve-Path -LiteralPath $dir).Path.TrimEnd('\', '/')

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("gbx-" + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  Write-Host "Installing gbx ($tag, windows/$arch)..."
  Invoke-DownloadWithProgress "$base/$archive" "$tmp\$archive" $archive
  Invoke-WebRequest -UseBasicParsing -Uri "$base/SHA256SUMS" -OutFile "$tmp\SHA256SUMS"

  Write-Host "Verifying SHA-256 checksum..."
  $want = $null
  foreach ($line in Get-Content "$tmp\SHA256SUMS") {
    $f = $line -split '\s+'
    if ($f.Count -eq 2 -and $f[1].TrimStart('*') -eq $archive) { $want = $f[0].ToLower() }
  }
  if (-not $want) { throw "SHA256SUMS lists no checksum for $archive" }
  $got = (Get-FileHash -Algorithm SHA256 "$tmp\$archive").Hash.ToLower()
  if ($got -ne $want) { throw "checksum mismatch for $archive (got $got, want $want)" }

  Write-Host "Installing to $dir..."
  $in = [IO.File]::OpenRead("$tmp\$archive")
  try {
    $gz = New-Object IO.Compression.GZipStream($in, [IO.Compression.CompressionMode]::Decompress)
    $out = [IO.File]::Create("$tmp\gbx.exe")
    try { $gz.CopyTo($out) } finally { $out.Dispose(); $gz.Dispose() }
  } finally { $in.Dispose() }

  $target = Join-Path $dir 'gbx.exe'
  # A running exe cannot be overwritten but can be renamed away.
  if (Test-Path $target) {
    $old = "$target.old"
    Remove-Item -Force -ErrorAction SilentlyContinue $old
    Move-Item -Force $target $old
  }
  Move-Item -Force "$tmp\gbx.exe" $target
  Remove-Item -Force -ErrorAction SilentlyContinue "$target.old"
} finally {
  Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $tmp
}

$installedVersion = $null
try {
  $versionOut = & $target version 2>$null
  if ($LASTEXITCODE -eq 0 -and $versionOut) {
    $installedVersion = ($versionOut | Select-Object -First 1).ToString().Trim()
  }
} catch {}

$normDir = $dir.TrimEnd('\', '/').ToLowerInvariant()
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$userEntries = if ([string]::IsNullOrEmpty($userPath)) { @() } else { $userPath -split ';' | Where-Object { $_ } | ForEach-Object { $_.TrimEnd('\', '/').ToLowerInvariant() } }
$procEntries = if ([string]::IsNullOrEmpty($env:Path)) { @() } else { $env:Path -split ';' | Where-Object { $_ } | ForEach-Object { $_.TrimEnd('\', '/').ToLowerInvariant() } }

if ($procEntries -notcontains $normDir) {
  if ($env:GBX_NO_MODIFY_PATH -eq '1' -or $env:GBX_NO_MODIFY_PATH -eq 'true') {
    Write-Host ""
    Write-Host "$dir is not on your PATH. Add it to your user PATH manually."
  } elseif ($userEntries -contains $normDir) {
    $env:Path = "$dir;$env:Path"
    Write-Host ""
    Write-Host "Note: $dir is already in your user PATH (reopen your terminal if needed)."
  } else {
    $newUserPath = if ([string]::IsNullOrEmpty($userPath)) { $dir } else { "$dir;" + $userPath.TrimStart(';') }
    [Environment]::SetEnvironmentVariable('Path', $newUserPath, 'User')
    $env:Path = "$dir;$env:Path"
    Write-Host ""
    Write-Host "Added $dir to your user PATH (open a new terminal to pick it up)."
  }
}

$normTarget = $target.ToLowerInvariant()
$seen = @{}
foreach ($cmd in @(Get-Command gbx -All -ErrorAction SilentlyContinue)) {
  if (-not $cmd.Source) { continue }
  $src = $cmd.Source
  $key = $src.ToLowerInvariant()
  if ($key -eq $normTarget -or $seen.ContainsKey($key)) { continue }
  $seen[$key] = $true
  $isNpm = ($src -match '[\\/]node_modules[\\/]') -or ($src -match '[\\/]npm[\\/].*gbx(\.cmd|\.ps1)?$')
  if ($isNpm) {
    Write-Host ""
    Write-Host "Found an npm-installed gbx at $src; it was left untouched."
    Write-Host "Remove it so it does not shadow this install:"
    Write-Host "  npm uninstall -g @grokbuildx/gbx"
  } else {
    Write-Host ""
    Write-Host "Found another gbx at $src."
    Write-Host "Remove the old copy so your shell uses $target:"
    Write-Host "  Remove-Item -Force `"$src`""
  }
}

Write-Host ""
Write-Host "----------------------------------------"
if ($installedVersion) {
  Write-Host "Success! $installedVersion is ready to use."
} else {
  Write-Host "Success! gbx is ready to use."
}
Write-Host "Installed: $target"
Write-Host "----------------------------------------"
Write-Host "Windows builds do not bundle the Grok runtime: install Grok Build, or set GBX_GROK_BIN."
Write-Host "Run 'gbx --help' to get started."
