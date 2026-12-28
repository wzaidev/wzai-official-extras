# Build the optional gooq external adapter plugin for Windows.
# Requires Go 1.26+ with CGO_ENABLED=1 and a C compiler (mingw-w64 gcc).
$ErrorActionPreference = "Stop"

$root = Resolve-Path (Join-Path $PSScriptRoot "..\..")
$outDir = Join-Path $root "dist\gooq\windows-amd64"
New-Item -ItemType Directory -Force -Path $outDir | Out-Null
$outFile = Join-Path $outDir "gooq.dll"

$env:CGO_ENABLED = "1"
Push-Location $PSScriptRoot
try {
    go build -buildmode=c-shared -o $outFile .
    Write-Host "built $outFile"
} finally {
    Pop-Location
}
