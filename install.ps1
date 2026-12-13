# Install delegate from the latest GitHub release and connect it to Claude Desktop (Windows).
#
#   irm https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.ps1 | iex
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.ps1))) -DryRun
#
# Parameters: -DryRun, -Yes, -Version vX.Y.Z, -NoCodeMode, -Uninstall (same as install.sh).
# The binary goes to %LOCALAPPDATA%\Programs\claude-delegate\delegate.exe.
# Every config file is backed up to %USERPROFILE%\.claude\backups\ before it changes.
# Windows support is experimental: Claude Code's Code Mode and Herdr Core on Windows are untested here.
param(
  [switch]$DryRun,
  [switch]$Yes,
  [string]$Version = "",
  [switch]$NoCodeMode,
  [switch]$Uninstall
)
$ErrorActionPreference = "Stop"
$Repo = "Da1mon/claude-delegate"
$InstallDir = if ($env:DELEGATE_INSTALL_DIR) { $env:DELEGATE_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA "Programs\claude-delegate" }
$Dest = Join-Path $InstallDir "delegate.exe"

if ($Uninstall) {
  if (-not (Test-Path $Dest)) { throw "$Dest not found" }
  $flags = @("uninstall")
  if ($Yes) { $flags += "--yes" }
  if ($DryRun) { $flags += "--dry-run" }
  & $Dest @flags
  if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
  if (-not $DryRun) { Remove-Item $Dest; Write-Host "deleted: $Dest" }
  exit 0
}

$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
  "ARM64" { "arm64" }
  "AMD64" { "amd64" }
  default { throw "unsupported CPU $env:PROCESSOR_ARCHITECTURE" }
}
$Asset = "delegate_windows_$arch.zip"
Write-Host "Platform: windows/$arch"

$Tmp = Join-Path ([IO.Path]::GetTempPath()) ("delegate-" + [guid]::NewGuid())
New-Item -ItemType Directory $Tmp | Out-Null
try {
  $downloaded = $false
  if ((Get-Command gh -ErrorAction SilentlyContinue)) {
    gh auth status *> $null
    if ($LASTEXITCODE -eq 0) {
      $ghArgs = @("release", "download")
      if ($Version) { $ghArgs += $Version }
      $ghArgs += @("-R", $Repo, "-p", $Asset, "-p", "checksums.txt", "-D", $Tmp)
      gh @ghArgs 2>$null
      $downloaded = ($LASTEXITCODE -eq 0)
    }
  }
  if (-not $downloaded) {
    $base = if ($Version) { "https://github.com/$Repo/releases/download/$Version" } else { "https://github.com/$Repo/releases/latest/download" }
    Write-Host "Downloading $Asset from $base"
    try {
      Invoke-WebRequest -UseBasicParsing "$base/$Asset" -OutFile (Join-Path $Tmp $Asset)
      Invoke-WebRequest -UseBasicParsing "$base/checksums.txt" -OutFile (Join-Path $Tmp "checksums.txt")
    } catch {
      throw "download failed. If the repository is private, install and log in to the GitHub CLI (gh auth login) and run again."
    }
  }

  $line = Get-Content (Join-Path $Tmp "checksums.txt") | Where-Object { ($_ -split '\s+')[1] -eq $Asset }
  if (-not $line) { throw "$Asset is not listed in checksums.txt" }
  $want = ($line -split '\s+')[0].ToLower()
  $got = (Get-FileHash -Algorithm SHA256 (Join-Path $Tmp $Asset)).Hash.ToLower()
  if ($want -ne $got) { throw "checksum mismatch for $Asset (want $want, got $got)" }
  Write-Host "Checksum OK ($got)"

  Expand-Archive (Join-Path $Tmp $Asset) -DestinationPath (Join-Path $Tmp "x")
  $New = Join-Path $Tmp "x\delegate.exe"
  Write-Host ("Version: " + (& $New version))

  $setupFlags = @()
  if ($NoCodeMode) { $setupFlags += "--no-code-mode" }

  if ($DryRun) {
    Write-Host "`nDry run: would install the binary to $Dest"
    & $New setup --dry-run --binary $Dest @setupFlags
    & $New doctor
    exit 0
  }

  New-Item -ItemType Directory -Force $InstallDir | Out-Null
  Copy-Item $New $Dest -Force
  Write-Host "Installed: $Dest`n"
  if ($Yes) { $setupFlags += "--yes" }
  & $Dest setup @setupFlags
  $code = $LASTEXITCODE
  & $Dest doctor
  exit $code
} finally {
  Remove-Item -Recurse -Force $Tmp -ErrorAction SilentlyContinue
}
