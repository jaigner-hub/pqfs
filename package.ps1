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
    # Include the embedded SQLite distribution and its platform notices.
    $modules = foreach ($program in 'pqfs.exe','pqfs-gui.exe') {
        $metadata = & $go version -m $program
        if ($LASTEXITCODE -ne 0) { throw "Cannot read dependencies for $program" }
        foreach ($line in $metadata) {
            if ($line -match '^\s*dep\s+(\S+)\s+') { $Matches[1] }
        }
    }
    foreach ($module in ($modules | Sort-Object -Unique)) {
        $dir = & $go list -m -f '{{.Dir}}' $module
        if ($LASTEXITCODE -ne 0) { throw "Missing $module" }
        $licenses = Get-ChildItem -LiteralPath $dir -File -Filter 'LICENSE*'
        if (!$licenses) { throw "Missing license for $module" }
        foreach ($license in $licenses) {
            $name = $module.Replace('/','-')
            if ($license.Name -ne 'LICENSE') { $name += '-' + $license.Name }
            Copy-Item -Force -LiteralPath $license.FullName -Destination "$stage\$name.txt"
        }
    }
    & $Compiler /Q "/DMsiHash=$hash" pqfs.iss
    if ($LASTEXITCODE -ne 0) { throw 'Installer compilation failed' }
    Get-FileHash dist\pqfs-setup-x64.exe
} finally {
    Pop-Location
}
