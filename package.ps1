param([string]$Compiler = "$env:ProgramFiles\Inno Setup 7\ISCC.exe")
$ErrorActionPreference = 'Stop'
Push-Location $PSScriptRoot
try {
    $hash = '36ce01f9eedbbe6842b7fb4bedc79d7d4f71983e8aceb6877b46a07b331c7e19'
    $stage = New-Item -ItemType Directory -Force .tools\notices
    function Get-PinnedFile($url, $path, $digest) {
        if (!(Test-Path -LiteralPath $path)) {
            Invoke-WebRequest -UseBasicParsing $url -OutFile $path
        }
        if ((Get-FileHash -LiteralPath $path).Hash -ne $digest) {
            throw "SHA-256 mismatch for $path"
        }
    }
    Get-PinnedFile 'https://github.com/winfsp/winfsp/releases/download/v2.2/winfsp-2.2.26323.msi' '.tools\winfsp.msi' $hash
    $signature = Get-AuthenticodeSignature .tools\winfsp.msi
    if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.Subject -notlike 'CN=NAVIMATICS LLC,*') {
        throw 'Invalid WinFsp signature or unexpected publisher'
    }
    Get-PinnedFile 'https://raw.githubusercontent.com/winfsp/winfsp/v2.2/License.txt' "$stage\WinFsp.txt" '68ae2fa9d8e6110ebdc9a236beecf118e279f8a26530daf09c9e682c231f7879'
    .\build.ps1 -Gui -Test
    $go = '.tools\go\bin\go.exe'
    if (!(Test-Path $go)) { $go = 'go.exe' }
    $root = & $go env GOROOT
    Copy-Item -Force "$root\LICENSE" "$stage\Go.txt"
    Copy-Item -Force (Join-Path (Split-Path $Compiler) 'license.txt') "$stage\InnoSetup.txt"
    foreach ($module in 'filippo.io/age','filippo.io/hpke','golang.org/x/crypto','golang.org/x/sys') {
        $dir = & $go list -m -f '{{.Dir}}' $module
        if ($LASTEXITCODE -ne 0) { throw "Missing $module" }
        Copy-Item -Force "$dir\LICENSE" "$stage\$($module.Replace('/','-')).txt"
    }
    & $Compiler /Q "/DMsiHash=$hash" pqfs.iss
    if ($LASTEXITCODE -ne 0) { throw 'Installer compilation failed' }
    Get-FileHash dist\pqfs-setup-x64.exe
} finally {
    Pop-Location
}
