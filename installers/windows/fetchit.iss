#ifndef Arch
  #define Arch "amd64"
#endif
#ifndef Version
  #define Version "1.3.0"
#endif

#if Arch == "arm64"
  #define InnoArch "arm64"
#else
  #define InnoArch "x64compatible"
#endif

[Setup]
AppId={{7B6E8C14-4C93-4F29-8B72-7C8E2E2B1F11}
AppName=fetchit
AppVersion={#Version}
AppPublisher=rayonimaa
AppPublisherURL=https://github.com/rayonimaa/fetchit
DefaultDirName={autopf}\fetchit
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
ArchitecturesAllowed={#InnoArch}
ArchitecturesInstallIn64BitMode={#InnoArch}
ChangesEnvironment=yes
Compression=lzma2
SolidCompression=yes
OutputDir=..\..\dist\installers
OutputBaseFilename=fetchit-windows-{#Arch}-setup
UninstallDisplayIcon={app}\fetchit.exe

[Files]
Source: "..\..\dist\fetchit-windows-{#Arch}.exe"; DestDir: "{app}"; DestName: "fetchit.exe"; Flags: ignoreversion

[Code]
const
  EnvKey = 'Environment';

function NormalizePathEntry(const S: string): string;
begin
  Result := Lowercase(Trim(RemoveBackslashUnlessRoot(S)));
end;

procedure AddToUserPath(const Dir: string);
var
  Paths, Target, Part, Remaining: string;
  P: Integer;
begin
  if not RegQueryStringValue(HKCU, EnvKey, 'Path', Paths) then
    Paths := '';
  Target := NormalizePathEntry(Dir);
  Remaining := Paths;
  while Remaining <> '' do begin
    P := Pos(';', Remaining);
    if P > 0 then begin
      Part := Copy(Remaining, 1, P - 1);
      Delete(Remaining, 1, P);
    end else begin
      Part := Remaining;
      Remaining := '';
    end;
    if NormalizePathEntry(Part) = Target then
      Exit;
  end;
  if (Paths <> '') and (Paths[Length(Paths)] <> ';') then
    Paths := Paths + ';';
  RegWriteExpandStringValue(HKCU, EnvKey, 'Path', Paths + Dir);
end;

procedure RemoveFromUserPath(const Dir: string);
var
  Paths, Target, Part, Remaining, OutPath: string;
  P: Integer;
begin
  if not RegQueryStringValue(HKCU, EnvKey, 'Path', Paths) then
    Exit;
  Target := NormalizePathEntry(Dir);
  OutPath := '';
  Remaining := Paths;
  while Remaining <> '' do begin
    P := Pos(';', Remaining);
    if P > 0 then begin
      Part := Copy(Remaining, 1, P - 1);
      Delete(Remaining, 1, P);
    end else begin
      Part := Remaining;
      Remaining := '';
    end;
    if (Trim(Part) <> '') and (NormalizePathEntry(Part) <> Target) then begin
      if OutPath <> '' then
        OutPath := OutPath + ';';
      OutPath := OutPath + Part;
    end;
  end;
  RegWriteExpandStringValue(HKCU, EnvKey, 'Path', OutPath);
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
    AddToUserPath(ExpandConstant('{app}'));
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usPostUninstall then
    RemoveFromUserPath(ExpandConstant('{app}'));
end;
