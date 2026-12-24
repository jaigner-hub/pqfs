[CmdletBinding()]
param(
    [switch]$Test,
    [switch]$Gui
)

$ErrorActionPreference = 'Stop'
$go = Join-Path $PSScriptRoot '.tools\go\bin\go.exe'
if (-not (Test-Path -LiteralPath $go -PathType Leaf)) {
    $go = (Get-Command go.exe -CommandType Application -ErrorAction Stop).Source
}

$oldOS = $env:GOOS
$oldArch = $env:GOARCH
$oldCGO = $env:CGO_ENABLED
Push-Location -LiteralPath $PSScriptRoot
try {
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'

    & $go build -trimpath -o pqfs.exe .
    if ($LASTEXITCODE -ne 0) { throw 'pqfs build failed' }
    Write-Host "Built $PSScriptRoot\pqfs.exe (windows/amd64, CGO disabled)"

    if ($Gui) {
        & $go tool rsrc -arch amd64 -manifest internal/guiassets/pqfs.manifest -ico internal/guiassets/pqfs.ico -o internal/guiassets/rsrc_windows_amd64.syso
        if ($LASTEXITCODE -ne 0) { throw 'GUI resource generation failed' }
        & $go build -trimpath -tags pqfsgui -ldflags '-H=windowsgui' -o pqfs-gui.exe .
        if ($LASTEXITCODE -ne 0) { throw 'GUI build failed' }
        Write-Host "Built $PSScriptRoot\pqfs-gui.exe"
    }

    if ($Test) {
        & $go test ./...
        if ($LASTEXITCODE -ne 0) { throw 'Go tests failed' }
        & $go vet ./...
        if ($LASTEXITCODE -ne 0) { throw 'Go vet failed' }
        if ($Gui) {
            & $go test -tags pqfsgui ./...
            if ($LASTEXITCODE -ne 0) { throw 'GUI tests failed' }
            & $go vet -tags pqfsgui ./...
            if ($LASTEXITCODE -ne 0) { throw 'GUI vet failed' }
        }
    }
}
finally {
    $env:GOOS = $oldOS
    $env:GOARCH = $oldArch
    $env:CGO_ENABLED = $oldCGO
    Pop-Location
}
