#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$Output = "dist/wxagd-linux-amd64",
    [string]$Version = "dev"
)

$ErrorActionPreference = "Stop"

$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$outPath = if ([System.IO.Path]::IsPathRooted($Output)) { $Output } else { Join-Path $repoRoot $Output }
$outDir = Split-Path -Parent $outPath
if (-not (Test-Path $outDir)) {
    New-Item -ItemType Directory -Path $outDir -Force | Out-Null
}

$commit = "none"
try {
    $gitOut = & git -C $repoRoot rev-parse --short HEAD 2>$null
    if ($LASTEXITCODE -eq 0 -and $gitOut) {
        $commit = $gitOut.Trim()
    }
} catch {
}

$buildTime = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
$ldflags = "-s -w -X main.version=$Version -X main.commit=$commit -X main.buildTime=$buildTime"

$prevGOOS = $env:GOOS
$prevGOARCH = $env:GOARCH
$prevCGO = $env:CGO_ENABLED

try {
    $env:GOOS = "linux"
    $env:GOARCH = "amd64"
    $env:CGO_ENABLED = "0"

    Push-Location $repoRoot
    try {
        & go build -trimpath -ldflags $ldflags -o $outPath ./cmd/wxagd
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed with exit code $LASTEXITCODE"
        }
    } finally {
        Pop-Location
    }
} finally {
    $env:GOOS = $prevGOOS
    $env:GOARCH = $prevGOARCH
    $env:CGO_ENABLED = $prevCGO
}

$item = Get-Item $outPath
$hash = (Get-FileHash -Path $outPath -Algorithm SHA256).Hash.ToLowerInvariant()
Write-Host ("Built {0} ({1:N2} MiB, sha256={2})" -f $outPath, ($item.Length / 1MB), $hash)
