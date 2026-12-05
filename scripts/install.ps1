# gbx installer / updater for Windows (PowerShell 5.1+).
#
#   irm https://acpldev.github.io/install.ps1 | iex
#
# Re-running it upgrades an existing install in place.
#
# Environment:
#   GBX_VERSION      Release to install (e.g. 1.0.0-11). Default: latest.
#   GBX_INSTALL_DIR  Install directory. Default: directory of an existing gbx.exe on
#                    PATH, else %LOCALAPPDATA%\gbx\bin.
#   GBX_REPO         GitHub repo. Default: acpldev/gbx.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

$repo = if ($env:GBX_REPO) { $env:GBX_REPO } else { 'acpldev/gbx' }
$version = $env:GBX_VERSION

$arch = switch ($env:PROCESSOR_ARCHITEW6432, $env:PROCESSOR_ARCHITECTURE | Where-Object { $_ } | Select-Object -First 1) {
  'AMD64' { 'x64' }
  'ARM64' { 'arm64' }
  default { throw "unsupported architecture: $_" }
}
$archive = "gbx-win32-$arch.exe.gz"

if ($version) {
  $tag = 'v' + $version.TrimStart('v')
  $base = "https://github.com/$repo/releases/download/$tag"
} else {
  $tag = 'latest'
  $base = "https://github.com/$repo/releases/latest/download"
}

if ($env:GBX_INSTALL_DIR) {
  $dir = $env:GBX_INSTALL_DIR
} else {
  $existing = Get-Command gbx.exe -ErrorAction SilentlyContinue
  # Never write into an npm-owned node_modules directory.
  $dir = if ($existing -and $existing.Source -notmatch '[\\/]node_modules[\\/]') { Split-Path -Parent $existing.Source } else { Join-Path $env:LOCALAPPDATA 'gbx\bin' }
}
New-Item -ItemType Directory -Force -Path $dir | Out-Null

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("gbx-" + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  Write-Host "Downloading gbx ($tag, windows/$arch)..."
  Invoke-WebRequest -UseBasicParsing -Uri "$base/$archive" -OutFile "$tmp\$archive"
  Invoke-WebRequest -UseBasicParsing -Uri "$base/SHA256SUMS" -OutFile "$tmp\SHA256SUMS"

  $want = $null
  foreach ($line in Get-Content "$tmp\SHA256SUMS") {
    $f = $line -split '\s+'
    if ($f.Count -eq 2 -and $f[1].TrimStart('*') -eq $archive) { $want = $f[0].ToLower() }
  }
  if (-not $want) { throw "SHA256SUMS lists no checksum for $archive" }
  $got = (Get-FileHash -Algorithm SHA256 "$tmp\$archive").Hash.ToLower()
  if ($got -ne $want) { throw "checksum mismatch for $archive (got $got, want $want)" }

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

Write-Host "Installed: $target"
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if (($userPath -split ';') -notcontains $dir -and ($env:Path -split ';') -notcontains $dir) {
  [Environment]::SetEnvironmentVariable('Path', ($userPath.TrimEnd(';') + ";$dir"), 'User')
  $env:Path += ";$dir"
  Write-Host "Added $dir to your user PATH (open a new terminal to pick it up)."
}
Write-Host "Windows builds do not bundle the Grok runtime: install Grok Build, or set GBX_GROK_BIN."
Write-Host "Run 'gbx --help' to get started."
