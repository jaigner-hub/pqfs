param([string]$Compiler = "$env:ProgramFiles\Inno Setup 7\ISCC.exe")
$ErrorActionPreference = 'Stop'
Push-Location $PSScriptRoot
try {
    $test = New-Item -ItemType Directory ".tools\setup-$([guid]::NewGuid())"
    $app = "$test\pqfs test"
    $hash = (Get-FileHash .tools\winfsp.msi).Hash
    & $Compiler /Q /DSmoke "/DMsiHash=$hash" /Fsmoke "/O$test" pqfs.iss
    if ($LASTEXITCODE) { throw 'Test compilation failed' }
    foreach ($pass in 1,2) {
        $log = "$test\setup$pass.log"
        $arguments = '/VERYSILENT /SUPPRESSMSGBOXES /NORESTART /DIR="{0}" /LOG="{1}"' -f $app,$log
        $p = Start-Process "$test\smoke.exe" -ArgumentList $arguments -WindowStyle Hidden -Wait -PassThru
        if ($p.ExitCode -or !(Select-String -Path $log -Pattern 'Verified bundled MSI' -Quiet)) {
            throw "Setup failed. See $log"
        }
        Select-String -Path $log -Pattern 'Verified bundled MSI|Reusing compatible WinFsp'
        foreach ($name in 'pqfs.exe','pqfs-gui.exe','README.md','LICENSE') {
            if ((Get-FileHash "$app\$name").Hash -ne (Get-FileHash $name).Hash) { throw "Mismatch $name" }
        }
        if ($pass -eq 1) {
            Set-Content "$app\keep.pqfs" 'disposable'
            Set-Content "$app\keep.key" 'disposable'
        }
    }
    $p = Start-Process "$app\unins000.exe" -ArgumentList '/VERYSILENT /SUPPRESSMSGBOXES /NORESTART' -WindowStyle Hidden -Wait -PassThru
    if ($p.ExitCode -or (Test-Path "$app\pqfs*.exe") -or
        (Get-Content "$app\keep.pqfs") -ne 'disposable' -or
        (Get-Content "$app\keep.key") -ne 'disposable') { throw 'Uninstall failed' }
    $bad = '0' * 64
    & $Compiler /Q /DSmoke "/DMsiHash=$bad" /Freject "/O$test" pqfs.iss
    if ($LASTEXITCODE) { throw 'Negative test compilation failed' }
    $arguments = '/VERYSILENT /SUPPRESSMSGBOXES /NORESTART /DIR="{0}" /LOG="{1}\reject.log"' -f $app,$test
    $p = Start-Process "$test\reject.exe" -ArgumentList $arguments -WindowStyle Hidden -Wait -PassThru
    if (!$p.ExitCode -or (Test-Path "$app\pqfs.exe") -or
        !(Select-String -Path "$test\reject.log" -Pattern 'Bad bundled MSI' -Quiet)) {
        throw "Digest rejection test failed. See $test"
    }
    Write-Host "Smoke passed. Logs in $test"
} finally {
    Pop-Location
}
