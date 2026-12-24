[Setup]
#ifdef Smoke
AppId=pqfs.smoke
CreateUninstallRegKey=no
UsePreviousAppDir=no
#else
AppId=pqfs.x64
#endif
AppName=pqfs
AppVersion=0.1.0-alpha.10
VersionInfoVersion=0.1.0.10
UsePreviousTasks=no
DefaultDirName={localappdata}\Programs\pqfs
PrivilegesRequired=lowest
ArchitecturesAllowed=x64os
ArchitecturesInstallIn64BitMode=x64os
OutputDir=dist
OutputBaseFilename=pqfs-setup-x64
SetupIconFile=internal\guiassets\pqfs.ico
UninstallDisplayIcon={app}\pqfs-gui.exe
LicenseFile=LICENSE
CloseApplications=no
RestartApplications=no
ChangesAssociations=yes
AllowNoIcons=yes
DefaultGroupName=pqfs
DisableProgramGroupPage=yes
WizardStyle=modern

[Tasks]
Name: winfsp; Description: "Install or upgrade WinFsp 2.2 for drive mounts (requires administrator approval)"; Check: OfferWinFsp
Name: associate; Description: "Open .pqfs containers with pqfs in Explorer"

[Files]
Source: ".tools\winfsp.msi"; Flags: dontcopy
Source: "pqfs.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "pqfs-gui.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "README.md"; DestDir: "{app}"
Source: "LICENSE*"; DestDir: "{app}"
Source: ".tools\notices\*.txt"; DestDir: "{app}\notices"

#ifndef Smoke
[Icons]
Name: "{group}\pqfs"; Filename: "{app}\pqfs-gui.exe"

[Run]
Filename: "{app}\pqfs-gui.exe"; Parameters: "--register"; Tasks: associate; Flags: waituntilterminated

[UninstallRun]
Filename: "{app}\pqfs-gui.exe"; Parameters: "--unregister"; RunOnceId: "RemoveAssociation"; Flags: waituntilterminated; Tasks: associate

#endif
[Code]
function CompatibleWinFsp: Boolean;
var
  Dir: String;
  MS, LS: Cardinal;
begin
  Result := RegQueryStringValue(HKLM32, 'SOFTWARE\WinFsp', 'InstallDir', Dir)
    and GetVersionNumbers(AddBackslash(Dir) + 'bin\winfsp-x64.dll', MS, LS)
    and ((MS shr 16) = 2) and ((MS and $FFFF) >= 2);
end;

function OfferWinFsp: Boolean;
begin
  Result := not CompatibleWinFsp;
#ifdef Smoke
  if ExpandConstant('{param:SimulateMissing|0}') = '1' then Result := True;
#endif
end;

function ExtractVerifiedMSI: String;
begin
  ExtractTemporaryFile('winfsp.msi');
  Result := ExpandConstant('{tmp}\winfsp.msi');
  if CompareText(GetSHA256OfFile(Result), '{#MsiHash}') <> 0 then
    RaiseException('Bad bundled MSI digest. Obtain a new pqfs installer.');
  Log('Verified bundled MSI');
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  MSI: String;
  ExitCode: Integer;
begin
  Result := '';
#ifdef Smoke
  MSI := ExtractVerifiedMSI;
  if WizardIsTaskSelected('winfsp') then Log('Selected WinFsp');
  if WizardIsTaskSelected('associate') then Log('Selected association');
  if OfferWinFsp then exit;
#endif
  if CompatibleWinFsp then begin
    Log('Reusing compatible WinFsp');
    exit;
  end;
  if not WizardIsTaskSelected('winfsp') then exit;
  MSI := ExtractVerifiedMSI;
  if not Exec(ExpandConstant('{sys}\msiexec.exe'), '/i "' + MSI + '" /norestart',
    '', SW_SHOWNORMAL, ewWaitUntilTerminated, ExitCode) then
    Result := 'Cannot start WinFsp setup. ' + SysErrorMessage(ExitCode)
  else if (ExitCode = 3010) or (ExitCode = 1641) then begin
    NeedsRestart := True;
    Result := 'Restart Windows and run pqfs setup again to finish.';
  end else if ExitCode <> 0 then
    Result := Format('WinFsp setup failed or was cancelled (code %d). Retry or deselect WinFsp.', [ExitCode])
  else if not CompatibleWinFsp then
    Result := 'WinFsp 2.2 for x64 was not detected. Repair WinFsp or deselect it.';
end;
