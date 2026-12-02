; SID Remote 설치 파일 (Inno Setup 6)
; 사용자 권한으로 설치 → 자동 업데이트 시 관리자 권한 불필요
#define AppVer GetEnv("APP_VERSION")
#if AppVer == ""
  #define AppVer "0.0.0"
#endif

[Setup]
AppId={{8E3C2F5A-6B1D-4C8E-9A2F-5D7B3E1C9F04}
AppName=SID Remote
AppVersion={#AppVer}
AppVerName=SID Remote {#AppVer}
AppPublisher=SID
DefaultDirName={localappdata}\Programs\SIDRemote
DisableDirPage=yes
DisableProgramGroupPage=yes
DisableReadyPage=yes
PrivilegesRequired=lowest
OutputDir=..\dist
OutputBaseFilename=SIDRemote-Setup
SetupIconFile=..\agent\assets\icon.ico
UninstallDisplayIcon={app}\SIDRemote.exe
UninstallDisplayName=SID Remote
WizardStyle=modern
WizardSmallImageFile=wizard-small.bmp
Compression=lzma2/max
SolidCompression=yes
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
CloseApplications=no

[Languages]
#if FileExists(CompilerPath + "Languages\Korean.isl")
Name: "ko"; MessagesFile: "compiler:Languages\Korean.isl"
#else
Name: "en"; MessagesFile: "compiler:Default.isl"
#endif

[Tasks]
Name: "desktopicon"; Description: "바탕 화면에 바로 가기 만들기"; Flags: unchecked

[Files]
Source: "..\dist\SIDRemote.exe"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{userprograms}\SID Remote"; Filename: "{app}\SIDRemote.exe"
Name: "{userdesktop}\SID Remote"; Filename: "{app}\SIDRemote.exe"; Tasks: desktopicon

[Registry]
; Windows 시작 시 자동 실행 (트레이로 조용히)
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "SIDRemote"; ValueData: """{app}\SIDRemote.exe"" --tray"; Flags: uninsdeletevalue

[Run]
Filename: "{app}\SIDRemote.exe"; Description: "SID Remote 실행 (접속 비밀번호 설정)"; Flags: nowait postinstall

[UninstallRun]
Filename: "{sys}\taskkill.exe"; Parameters: "/F /IM SIDRemote.exe"; Flags: runhidden; RunOnceId: "KillSIDRemote"

[UninstallDelete]
Type: files; Name: "{app}\SIDRemote.exe.old"
Type: files; Name: "{app}\SIDRemote.exe.new"

[Code]
// 설치/업그레이드 전에 실행 중인 프로그램 종료
function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  R: Integer;
begin
  Exec(ExpandConstant('{sys}\taskkill.exe'), '/F /IM SIDRemote.exe', '', SW_HIDE, ewWaitUntilTerminated, R);
  Sleep(700);
  Result := '';
end;
