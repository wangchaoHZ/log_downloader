# build.ps1
# Build Go program for Linux ARM64 gateway

$ErrorActionPreference = "Stop"

# ==============================
# Basic config
# ==============================

$appName = "log_downloader"
$outDir  = "dist"
$goos    = "linux"
$goarch  = "arm64"

$exeName = $appName
$outFile = Join-Path $outDir $exeName

# ==============================
# Show build info
# ==============================

Write-Host "==========================================" -ForegroundColor Cyan
Write-Host " Go Linux ARM64 Build Script" -ForegroundColor Cyan
Write-Host "==========================================" -ForegroundColor Cyan
Write-Host "App Name : $appName"
Write-Host "GOOS     : $goos"
Write-Host "GOARCH   : $goarch"
Write-Host "Output   : $outFile"
Write-Host "==========================================" -ForegroundColor Cyan

# ==============================
# Check Go
# ==============================

try {
    $goVersion = go version
    Write-Host "[OK] $goVersion" -ForegroundColor Green
}
catch {
    Write-Host "[ERROR] Go is not installed or not in PATH." -ForegroundColor Red
    exit 1
}

# ==============================
# Clean output dir
# ==============================

if (Test-Path $outDir) {
    Write-Host "[INFO] Cleaning old output directory..."
    Remove-Item -Recurse -Force $outDir
}

New-Item -ItemType Directory -Force -Path $outDir | Out-Null

# ==============================
# Download dependencies
# ==============================

Write-Host "[INFO] Running go mod tidy..."
go mod tidy

# ==============================
# Build
# ==============================

Write-Host "[INFO] Building for linux arm64..."

$env:GOOS = $goos
$env:GOARCH = $goarch
$env:CGO_ENABLED = "0"

go build `
    -trimpath `
    -ldflags="-s -w" `
    -o $outFile `
    .

if (-not (Test-Path $outFile)) {
    Write-Host "[ERROR] Build failed. Output file not found." -ForegroundColor Red
    exit 1
}

# ==============================
# Copy optional files
# ==============================

if (Test-Path "config.yaml") {
    Write-Host "[INFO] Copying config.yaml..."
    Copy-Item "config.yaml" (Join-Path $outDir "config.yaml") -Force
}

if (Test-Path "log_downloader.service") {
    Write-Host "[INFO] Copying log_downloader.service..."
    Copy-Item "log_downloader.service" (Join-Path $outDir "log_downloader.service") -Force
}

# ==============================
# Create deploy readme
# ==============================

$readme = @"
Deploy steps on ARM64 Linux gateway:

1. Copy files to gateway:

   scp -r dist/* root@DEVICE_IP:/home/work/log_downloader/

2. SSH into gateway:

   ssh root@DEVICE_IP

3. Add execute permission:

   chmod +x /home/work/log_downloader/$exeName

4. Run manually:

   cd /home/work/log_downloader
   ./<APP_NAME>

5. If using systemd service:

   cp /home/work/log_downloader/log_downloader.service /etc/systemd/system/log_downloader.service
   systemctl daemon-reload
   systemctl enable log_downloader.service
   systemctl restart log_downloader.service
   systemctl status log_downloader.service

6. View logs:

   journalctl -u log_downloader.service -f

7. Access web page:

   http://DEVICE_IP:9009
"@

$readme = $readme.Replace("<APP_NAME>", $exeName)

Set-Content -Path (Join-Path $outDir "README_DEPLOY.txt") -Value $readme -Encoding UTF8

# ==============================
# Done
# ==============================

$fileInfo = Get-Item $outFile
$fileSizeMB = [Math]::Round($fileInfo.Length / 1MB, 2)

Write-Host "==========================================" -ForegroundColor Green
Write-Host "[OK] Build success!" -ForegroundColor Green
Write-Host "Output file : $outFile"
Write-Host "File size   : $fileSizeMB MB"
Write-Host "Target      : linux arm64"
Write-Host "==========================================" -ForegroundColor Green