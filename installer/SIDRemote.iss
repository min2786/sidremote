; SID Remote 설치 파일 (Inno Setup 6)
; 관리자 권한으로 설치 → 윈도우 서비스 등록 (잠금 화면·UAC·관리자 권한 창까지 원격 제어)
#define AppVer GetEnv("APP_VERSION")
#if AppVer == ""
  #define AppVer "0.0.0"
#endif
; v1.0.x(사용자별 설치)의 AppId — 이전 설치를 찾아 정리할 때 사용
#define LegacyAppId "{8E3C2F5A-6B1D-4C8E-9A2F-5D7B3E1C9F04}"

[Setup]
AppId={{3B7A9E21-4C5D-4F1A-8B6E-2D9C0F7A5E13}
AppName=SID Remote
AppVersion={#AppVer}
AppVerName=SID Remote {#AppVer}
AppPublisher=SID
DefaultDirName={autopf}\SIDRemote
DisableDirPage=yes
DisableProgramGroupPage=yes
DisableReadyPage=yes
PrivilegesRequired=admin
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
; 하드웨어 영상 압축 도구 (H.264/H.265/AV1, GPU 화면 캡처)
Source: "..\dist\ffmpeg-sid.exe"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{commonprograms}\SID Remote"; Filename: "{app}\SIDRemote.exe"; Parameters: "--settings"
Name: "{commondesktop}\SID Remote"; Filename: "{app}\SIDRemote.exe"; Parameters: "--settings"; Tasks: desktopicon

[Registry]
; 모든 사용자 로그인 시 트레이 아이콘 표시 (원격 제어 자체는 서비스가 담당)
Root: HKLM; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "SIDRemote"; ValueData: """{app}\SIDRemote.exe"" --tray"; Flags: uninsdeletevalue
; 이전(사용자별 설치) 자동 실행 항목 제거
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueName: "SIDRemote"; Flags: deletevalue dontcreatekey

[Run]
; 서비스 등록·시작
Filename: "{app}\SIDRemote.exe"; Parameters: "--install"; Flags: runhidden waituntilterminated; StatusMsg: "원격 지원 서비스를 등록하는 중..."
; 트레이 아이콘 + 설정 화면 (설치한 사용자 권한으로)
Filename: "{app}\SIDRemote.exe"; Parameters: "--settings"; Description: "SID Remote 설정 열기 (접속 비밀번호 확인)"; Flags: nowait postinstall runasoriginaluser

[UninstallRun]
Filename: "{app}\SIDRemote.exe"; Parameters: "--uninstall"; Flags: runhidden waituntilterminated; RunOnceId: "RemoveService"
Filename: "{sys}\taskkill.exe"; Parameters: "/F /IM SIDRemote.exe"; Flags: runhidden; RunOnceId: "KillSIDRemote"

[UninstallDelete]
Type: files; Name: "{app}\SIDRemote.exe.old"
Type: files; Name: "{app}\SIDRemote.exe.new"
Type: files; Name: "{app}\ffmpeg-sid.exe.old"
Type: files; Name: "{app}\ffmpeg-sid.exe.new"

[Code]
procedure RunHidden(const Exe, Params: String);
var
  R: Integer;
begin
  Exec(Exe, Params, '', SW_HIDE, ewWaitUntilTerminated, R);
end;

// 설치 전: 서비스 중지, 실행 중인 프로그램 종료, 이전 사용자별 설치 제거
function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  Uninst: String;
begin
  RunHidden(ExpandConstant('{sys}\sc.exe'), 'stop SIDRemote');
  Sleep(1000);
  RunHidden(ExpandConstant('{sys}\taskkill.exe'), '/F /IM SIDRemote.exe');
  Sleep(700);
  if RegQueryStringValue(HKCU, 'Software\Microsoft\Windows\CurrentVersion\Uninstall\{#LegacyAppId}_is1', 'UninstallString', Uninst) then
  begin
    RunHidden(RemoveQuotes(Uninst), '/VERYSILENT /SUPPRESSMSGBOXES /NORESTART');
    Sleep(500);
  end;
  Result := '';
end;
