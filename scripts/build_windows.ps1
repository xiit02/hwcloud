param(
    [switch]$UseCnMirror
)

$ErrorActionPreference = "Stop"

$Root = Split-Path -Parent $PSScriptRoot
Push-Location $Root
try {
    New-Item -ItemType Directory -Force -Path "dist\data" | Out-Null
    $env:CGO_ENABLED = "0"
    $env:GOOS = "windows"
    $env:GOARCH = "amd64"

    if ($UseCnMirror) {
        $env:GOPROXY = "https://goproxy.cn,direct"
        $env:PLAYWRIGHT_GO_NPM_REGISTRY = "https://registry.npmmirror.com"
        $env:NODE_MIRROR = "https://npmmirror.com/mirrors/node"
        Write-Host "Using CN mirrors for Go / Playwright driver..."
    }

    Write-Host "Running unit tests..."
    go test -count=1 ./cmd/... ./internal/...
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "Building dist\cloudgrow.exe..."
    go build -trimpath "-ldflags=-s -w -H=windowsgui" -o "dist\cloudgrow.exe" ./cmd/cloudgrow
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "Installing matching playwright-driver..."
    go run ./cmd/cloudgrow install-driver "dist\third_party\playwright-driver"
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    if (-not (Test-Path "dist\third_party\playwright-driver\node.exe")) {
        throw "playwright-driver download failed: node.exe not found"
    }

    Copy-Item "README.md", "LICENSE" "dist\" -Force
    if (Test-Path "data\issue_feature.example.md") {
        Copy-Item "data\issue_feature.example.md" "dist\data\" -Force
    }

    Write-Host "Build completed: dist\cloudgrow.exe"
} finally {
    Pop-Location
}
