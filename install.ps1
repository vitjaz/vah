# vah installer for Windows PowerShell
# Usage:
#   irm https://raw.githubusercontent.com/vitjaz/vah/master/install.ps1 | iex
# Optional parameters when running as a script:
#   .\install.ps1 -Version v0.1.0 -InstallDir C:\tools\vah -NoPath
param(
    [string]$Version = "latest",
    [string]$InstallDir = "$env:LOCALAPPDATA\vah\bin",
    [switch]$NoPath
)

$ErrorActionPreference = "Stop"
$repo = "vitjaz/vah"
$asset = "vah-windows-amd64.exe"

if ($Version -eq "latest") {
    $url = "https://github.com/$repo/releases/latest/download/$asset"
} else {
    $url = "https://github.com/$repo/releases/download/$Version/$asset"
}

Write-Host "Downloading $url ..."
$tmp = Join-Path $env:TEMP ("vah-" + [guid]::NewGuid().ToString("N") + ".exe")
Invoke-WebRequest -Uri $url -OutFile $tmp -UseBasicParsing

New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
$exe = Join-Path $InstallDir "vah.exe"
if (Test-Path $exe) {
    try {
        Remove-Item -Force $exe -ErrorAction Stop
    }
    catch {
        # A running vah.exe cannot be deleted, but it can be renamed on Windows.
        $bak = Join-Path $InstallDir "vah.exe.old"
        try {
            if (Test-Path $bak) { Remove-Item -Force $bak -ErrorAction SilentlyContinue }
            Rename-Item -Path $exe -NewName "vah.exe.old" -ErrorAction Stop
        }
        catch {
            Write-Error "Cannot replace $exe. Close every running vah window and run the installer again."
            exit 1
        }
    }
}
Move-Item -Force $tmp $exe

if (-not $NoPath) {
    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    if ($null -eq $userPath) { $userPath = "" }
    $parts = $userPath -split ';' | Where-Object { $_ -ne "" }
    if ($parts -notcontains $InstallDir) {
        $newPath = (($parts + $InstallDir) -join ';')
        [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
        Write-Host "Added $InstallDir to your user PATH (open a new terminal to use it)."
    }
}

Write-Host "Installed: $exe"
& $exe version
Write-Host ""
Write-Host "Next: run 'vah init' in a new terminal to configure the model endpoint and API key,"
Write-Host "then 'vah doctor' and 'vah' (TUI)."
