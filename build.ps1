[CmdletBinding()]
param(
    [switch]$Test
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

    & $go build -o pqfs.exe .
    if ($LASTEXITCODE -ne 0) { throw 'pqfs build failed' }
    Write-Host "Built $PSScriptRoot\pqfs.exe (windows/amd64, CGO disabled)"

    if ($Test) {
        & $go test ./...
        if ($LASTEXITCODE -ne 0) { throw 'Go tests failed' }
        & $go vet ./...
        if ($LASTEXITCODE -ne 0) { throw 'Go vet failed' }
    }
}
finally {
    $env:GOOS = $oldOS
    $env:GOARCH = $oldArch
    $env:CGO_ENABLED = $oldCGO
    Pop-Location
}
