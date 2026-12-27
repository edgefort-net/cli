# Installs ef, the command line for Edgefort, into %USERPROFILE%\.edgefort\bin and adds that folder to your PATH
# (in GitHub Actions, to GITHUB_PATH).
#   irm https://edgefort.net/install.ps1 | iex
# $env:EDGEFORT_INSTALL sets another folder; $env:EDGEFORT_NO_PATH = "1" leaves PATH alone.
& {  # a block of its own, so the preferences below do not stay in the caller's session
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
$base = 'https://edgefort.net/cli'
$dir = if ($env:EDGEFORT_INSTALL) { $env:EDGEFORT_INSTALL } else { Join-Path $HOME '.edgefort\bin' }
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'ARM64') { 'arm64' } else { 'amd64' }
$name = "edgefort-windows-$arch.exe"
Write-Host "Downloading ef for Windows ($arch)..."
$tmp = Join-Path ([IO.Path]::GetTempPath()) ('edgefort-' + [Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  $exe = Join-Path $tmp 'ef.exe'
  Invoke-WebRequest -UseBasicParsing -Uri "$base/$name" -OutFile $exe
  $sums = (Invoke-WebRequest -UseBasicParsing -Uri "$base/SHA256SUMS").Content
  if ($sums -is [byte[]]) { $sums = [Text.Encoding]::UTF8.GetString($sums) }
  $want = $null
  foreach ($line in ($sums -split "`n")) {
    if ($line -match ('^([0-9a-f]{64})\s+' + [regex]::Escape($name) + '\s*$')) { $want = $Matches[1] }
  }
  $got = (Get-FileHash -Algorithm SHA256 -LiteralPath $exe).Hash.ToLowerInvariant()
  if (-not $want -or $want -ne $got) { throw 'ef: the download does not match its checksum, nothing was installed' }
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  Move-Item -Force -LiteralPath $exe -Destination (Join-Path $dir 'ef.exe')
  # its name before 0.3.0, for older pipelines
  Copy-Item -Force -LiteralPath (Join-Path $dir 'ef.exe') -Destination (Join-Path $dir 'edgefort.exe')
} finally {
  Remove-Item -Recurse -Force -LiteralPath $tmp -ErrorAction SilentlyContinue
}
$added = $false
if ($env:EDGEFORT_NO_PATH -ne '1') {
  if ($env:GITHUB_PATH) {
    Add-Content -LiteralPath $env:GITHUB_PATH -Value $dir
  } else {
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if (-not (($userPath -split ';') -contains $dir)) {
      $newPath = if ($userPath) { $userPath.TrimEnd(';') + ';' + $dir } else { $dir }
      [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
      $added = $true
    }
  }
  if (-not (($env:Path -split ';') -contains $dir)) { $env:Path = $env:Path.TrimEnd(';') + ';' + $dir }
}
$v = & (Join-Path $dir 'ef.exe') version
Write-Host "$v installed: $(Join-Path $dir 'ef.exe')"
if ($added) { Write-Host "$dir is now on your PATH; other open terminals see it after a restart." }
if (-not $env:CI) { Write-Host 'Sign in with: ef login' }
}
