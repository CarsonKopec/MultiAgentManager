; The crew installer for Windows (NSIS). It installs the crew app and the crew
; program for the current user, without administrator rights, in
; %LOCALAPPDATA%\Programs\crew, with a Start menu shortcut and an entry in
; Installed apps; it can also put crew on PATH, add a desktop shortcut and
; start crew at sign-in. Running it again updates crew in place and keeps
; those choices. Settings, saved keys and runs are never touched.
;
; desktop/package.sh builds it:
;   makensis -DVERSION=1.2.3 -DFILE_VERSION=1.2.3.0 -DAPP_EXE=...\crew-desktop.exe
;            -DCREW_EXE=...\crew.exe -DOUT_FILE=...\crew-setup-1.2.3-windows-amd64.exe
;            -DREPO=owner/name crew.nsi

Unicode true
ManifestDPIAware true
RequestExecutionLevel user
SetCompressor /SOLID lzma

!ifndef VERSION
  !error "define VERSION"
!endif
!ifndef FILE_VERSION
  !define FILE_VERSION "${VERSION}.0"
!endif
!ifndef APP_EXE
  !error "define APP_EXE, the crew-desktop.exe to install"
!endif
!ifndef CREW_EXE
  !error "define CREW_EXE, the crew.exe to install"
!endif
!ifndef OUT_FILE
  !define OUT_FILE "crew-setup-${VERSION}-windows-amd64.exe"
!endif
!ifndef REPO
  !define REPO "CarsonKopec/MultiAgentManager"
!endif

!define APP "crew-desktop.exe"
!define UNINST_KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\crew"
; The app's one-window lock and message window (main.go's UniqueId, as Wails
; names them): how the installer tells crew is open, and asks it to quit.
!define APP_ID "wails-app-c7e0b3a2-crew-desktop"
!define WEBVIEW2_ID "{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}"

Name "crew"
OutFile "${OUT_FILE}"
InstallDir "$LOCALAPPDATA\Programs\crew"
InstallDirRegKey HKCU "${UNINST_KEY}" "InstallLocation"
BrandingText "crew ${VERSION}"
ShowInstDetails show
ShowUninstDetails show

VIProductVersion "${FILE_VERSION}"
VIFileVersion "${FILE_VERSION}"
VIAddVersionKey "ProductName" "crew"
VIAddVersionKey "ProductVersion" "${VERSION}"
VIAddVersionKey "FileVersion" "${VERSION}"
VIAddVersionKey "FileDescription" "crew ${VERSION} setup"
VIAddVersionKey "CompanyName" "crew"
VIAddVersionKey "LegalCopyright" "crew"

!include "MUI2.nsh"
!include "LogicLib.nsh"
!include "Sections.nsh"
!include "WinVer.nsh"
!include "FileFunc.nsh"
!include "WinMessages.nsh"

!define MUI_ICON "..\..\build\windows\icon.ico"
!define MUI_UNICON "..\..\build\windows\icon.ico"
!define MUI_ABORTWARNING
!define MUI_COMPONENTSPAGE_SMALLDESC
!define MUI_WELCOMEPAGE_TITLE "Install crew ${VERSION}"
!define MUI_WELCOMEPAGE_TEXT "crew supervises teams of AI agents working on your repositories.$\r$\n$\r$\nThis installs the crew app and the crew program for you alone; it needs no administrator rights. If crew is open, setup closes it first. Your settings, saved keys and runs are kept.$\r$\n$\r$\nClick Next to continue."
!define MUI_FINISHPAGE_RUN "$INSTDIR\${APP}"
!define MUI_FINISHPAGE_RUN_TEXT "Open crew"
!define MUI_UNCONFIRMPAGE_TEXT_TOP "crew will be removed from this folder. Your settings, saved keys and runs stay, so installing crew again picks up where you left off."

!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_COMPONENTS
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

; ---- closing a running crew ------------------------------------------------------

; CloseCrew asks an open crew app to quit, as a second start with --quit would
; (a WM_COPYDATA message to its message window), and waits for it. Setup can
; then replace its files; runs keep going, as runners are separate programs.
!macro CLOSE_CREW un
Function ${un}CloseCrew
  StrCpy $R9 0
  retry:
  System::Call 'kernel32::OpenMutexW(i 0x00100000, i 0, w "${APP_ID}sim") p .r0'
  ${If} $0 P= 0
    Return
  ${EndIf}
  System::Call 'kernel32::CloseHandle(p r0)'
  ${If} $R9 == 0
    IfSilent ask_done
    MessageBox MB_OKCANCEL|MB_ICONINFORMATION "crew is open. Setup will close it and continue.$\r$\n$\r$\nRuns keep going while it is closed." /SD IDOK IDOK ask_done
    Abort
    ask_done:
  ${EndIf}
  ; Ask it to quit, and again every 2.5 seconds: a crew that is still
  ; starting may not answer the first time.
  IntOp $1 $R9 % 5
  ${If} $1 == 0
    System::Call 'user32::FindWindowW(w "${APP_ID}-sic", w "${APP_ID}-siw") p .r1'
    ${If} $1 P<> 0
      ; COPYDATASTRUCT { ULONG_PTR dwData = 1542; DWORD cbData; PVOID lpData }
      StrCpy $2 '{"Args":["--quit"],"WorkingDirectory":""}'
      StrLen $3 $2
      IntOp $3 $3 + 1
      ; r2 copies $2 in, so its quotes need no escaping.
      System::Call '*(&w$3 r2) p .r4'
      IntOp $3 $3 * 2
      System::Call '*(p 1542, i r3, p r4) p .r5'
      System::Call 'user32::SendMessageTimeoutW(p r1, i ${WM_COPYDATA}, p 0, p r5, i 0, i 5000, *p .r6)'
      System::Free $5
      System::Free $4
    ${EndIf}
  ${EndIf}
  ; Wait up to 15 seconds for it to go.
  IntOp $R9 $R9 + 1
  ${If} $R9 <= 30
    Sleep 500
    Goto retry
  ${EndIf}
  MessageBox MB_RETRYCANCEL|MB_ICONEXCLAMATION "crew is still open. Close it, then click Retry." /SD IDCANCEL IDRETRY again
  Abort
  again:
  StrCpy $R9 1
  Goto retry
FunctionEnd
!macroend
!insertmacro CLOSE_CREW ""
!insertmacro CLOSE_CREW "un."

; ---- replacing files -------------------------------------------------------------

; A program that is running (crew.exe, while a run goes on) can be renamed but
; not replaced, so the old file moves aside and is removed later, by the next
; setup or when the app starts (update.go's removeOld).
!macro MOVE_ASIDE FILE
  ${If} ${FileExists} "$INSTDIR\${FILE}"
    System::Call 'kernel32::GetTickCount() i .r0'
    Rename "$INSTDIR\${FILE}" "$INSTDIR\${FILE}.$0.old"
  ${EndIf}
!macroend

; ---- PATH ------------------------------------------------------------------------

; EDIT_PATH adds the install folder to the user's PATH, or takes it out. PATH
; may be longer than NSIS strings, so PowerShell edits it, keeping %VARIABLES%
; unexpanded; the folder reaches it through the environment, never quoted
; into the command.
!macro EDIT_PATH ACTION
  System::Call 'kernel32::SetEnvironmentVariableW(w "CREW_INSTALL_DIR", w "$INSTDIR") i'
  nsExec::ExecToLog `"$SYSDIR\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "$$d = $$env:CREW_INSTALL_DIR.TrimEnd('\'); $$k = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment'); $$p = [string]$$k.GetValue('Path', '', 'DoNotExpandEnvironmentNames'); $$parts = @($$p -split ';' | Where-Object { $$_ -ne '' -and $$_.TrimEnd('\') -ne $$d }); if ('${ACTION}' -eq 'add') { $$parts += $$d }; $$new = $$parts -join ';'; if ($$new -cne $$p) { $$k.SetValue('Path', $$new, 'ExpandString'); 'PATH updated' }; $$k.Close()"`
  Pop $0
  SendMessage ${HWND_BROADCAST} ${WM_SETTINGCHANGE} 0 "STR:Environment" /TIMEOUT=3000
!macroend

; ---- install ---------------------------------------------------------------------

Section "crew" SecApp
  SectionIn RO
  Call CloseCrew
  SetOutPath "$INSTDIR"
  Delete "$INSTDIR\*.old"
  !insertmacro MOVE_ASIDE "${APP}"
  !insertmacro MOVE_ASIDE "crew.exe"
  File "/oname=${APP}" "${APP_EXE}"
  File "/oname=crew.exe" "${CREW_EXE}"
  WriteUninstaller "$INSTDIR\uninstall.exe"
  CreateShortcut "$SMPROGRAMS\crew.lnk" "$INSTDIR\${APP}" "" "$INSTDIR\${APP}" 0 SW_SHOWNORMAL "" "Supervise teams of AI agents working on your repositories"

  WriteRegStr HKCU "${UNINST_KEY}" "DisplayName" "crew"
  WriteRegStr HKCU "${UNINST_KEY}" "DisplayVersion" "${VERSION}"
  WriteRegStr HKCU "${UNINST_KEY}" "Publisher" "crew"
  WriteRegStr HKCU "${UNINST_KEY}" "DisplayIcon" "$INSTDIR\${APP}"
  WriteRegStr HKCU "${UNINST_KEY}" "InstallLocation" "$INSTDIR"
  WriteRegStr HKCU "${UNINST_KEY}" "UninstallString" '"$INSTDIR\uninstall.exe"'
  WriteRegStr HKCU "${UNINST_KEY}" "QuietUninstallString" '"$INSTDIR\uninstall.exe" /S'
  WriteRegStr HKCU "${UNINST_KEY}" "URLInfoAbout" "https://github.com/${REPO}"
  WriteRegStr HKCU "${UNINST_KEY}" "URLUpdateInfo" "https://github.com/${REPO}/releases"
  WriteRegDWORD HKCU "${UNINST_KEY}" "NoModify" 1
  WriteRegDWORD HKCU "${UNINST_KEY}" "NoRepair" 1
  ${GetSize} "$INSTDIR" "/S=0K" $0 $1 $2
  IntFmt $0 "0x%08X" $0
  WriteRegDWORD HKCU "${UNINST_KEY}" "EstimatedSize" $0

  Call CheckWebView2
SectionEnd

Section "Add crew to PATH" SecPath
  !insertmacro EDIT_PATH add
  WriteRegDWORD HKCU "${UNINST_KEY}" "AddedToPath" 1
SectionEnd

Section /o "Desktop shortcut" SecDesktop
  CreateShortcut "$DESKTOP\crew.lnk" "$INSTDIR\${APP}"
  WriteRegDWORD HKCU "${UNINST_KEY}" "DesktopShortcut" 1
SectionEnd

Section /o "Start crew when you sign in" SecStartup
  CreateShortcut "$SMSTARTUP\crew.lnk" "$INSTDIR\${APP}"
  WriteRegDWORD HKCU "${UNINST_KEY}" "StartAtSignIn" 1
SectionEnd

; Takes back what an earlier setup did and this one was asked not to: only
; what setup itself made, never a shortcut or PATH entry made by hand.
Section "-Unselected"
  ${IfNot} ${SectionIsSelected} ${SecPath}
    ReadRegDWORD $0 HKCU "${UNINST_KEY}" "AddedToPath"
    ${If} $0 == 1
      !insertmacro EDIT_PATH remove
    ${EndIf}
    WriteRegDWORD HKCU "${UNINST_KEY}" "AddedToPath" 0
  ${EndIf}
  ${IfNot} ${SectionIsSelected} ${SecDesktop}
    ReadRegDWORD $0 HKCU "${UNINST_KEY}" "DesktopShortcut"
    ${If} $0 == 1
      Delete "$DESKTOP\crew.lnk"
    ${EndIf}
    WriteRegDWORD HKCU "${UNINST_KEY}" "DesktopShortcut" 0
  ${EndIf}
  ${IfNot} ${SectionIsSelected} ${SecStartup}
    ReadRegDWORD $0 HKCU "${UNINST_KEY}" "StartAtSignIn"
    ${If} $0 == 1
      Delete "$SMSTARTUP\crew.lnk"
    ${EndIf}
    WriteRegDWORD HKCU "${UNINST_KEY}" "StartAtSignIn" 0
  ${EndIf}
SectionEnd

!insertmacro MUI_FUNCTION_DESCRIPTION_BEGIN
  !insertmacro MUI_DESCRIPTION_TEXT ${SecApp} "The crew app and the crew program it drives."
  !insertmacro MUI_DESCRIPTION_TEXT ${SecPath} "Run crew from a terminal: adds the install folder to your PATH."
  !insertmacro MUI_DESCRIPTION_TEXT ${SecDesktop} "A crew shortcut on your desktop."
  !insertmacro MUI_DESCRIPTION_TEXT ${SecStartup} "Open crew when you sign in to Windows, so it keeps this computer linked to your server."
!insertmacro MUI_FUNCTION_DESCRIPTION_END

; The app shows its pages in Microsoft Edge WebView2, which Windows 11 has
; and Windows 10 gets with Microsoft Edge.
Function CheckWebView2
  SetRegView 64
  ReadRegStr $0 HKLM "SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\${WEBVIEW2_ID}" "pv"
  SetRegView 32
  ${If} $0 == ""
  ${OrIf} $0 == "0.0.0.0"
    ReadRegStr $0 HKCU "Software\Microsoft\EdgeUpdate\Clients\${WEBVIEW2_ID}" "pv"
  ${EndIf}
  ${If} $0 == ""
  ${OrIf} $0 == "0.0.0.0"
    MessageBox MB_YESNO|MB_ICONEXCLAMATION "crew needs the Microsoft Edge WebView2 Runtime, which is not installed. Open its download page?" /SD IDNO IDNO done
    ExecShell "open" "https://developer.microsoft.com/microsoft-edge/webview2/"
    done:
  ${EndIf}
FunctionEnd

Function .onInit
  ${IfNot} ${AtLeastWin10}
    MessageBox MB_OK|MB_ICONSTOP "crew needs Windows 10 or later." /SD IDOK
    Abort
  ${EndIf}
  ; An earlier setup's choices stay chosen.
  ClearErrors
  ReadRegDWORD $0 HKCU "${UNINST_KEY}" "AddedToPath"
  ${IfNot} ${Errors}
  ${AndIf} $0 == 0
    !insertmacro UnselectSection ${SecPath}
  ${EndIf}
  ReadRegDWORD $0 HKCU "${UNINST_KEY}" "DesktopShortcut"
  ${If} $0 == 1
    !insertmacro SelectSection ${SecDesktop}
  ${EndIf}
  ReadRegDWORD $0 HKCU "${UNINST_KEY}" "StartAtSignIn"
  ${If} $0 == 1
    !insertmacro SelectSection ${SecStartup}
  ${EndIf}
FunctionEnd

; ---- uninstall -------------------------------------------------------------------

Section "Uninstall"
  Call un.CloseCrew
  ReadRegDWORD $0 HKCU "${UNINST_KEY}" "AddedToPath"
  ${If} $0 == 1
    !insertmacro EDIT_PATH remove
  ${EndIf}
  Delete "$SMPROGRAMS\crew.lnk"
  ReadRegDWORD $0 HKCU "${UNINST_KEY}" "DesktopShortcut"
  ${If} $0 == 1
    Delete "$DESKTOP\crew.lnk"
  ${EndIf}
  ReadRegDWORD $0 HKCU "${UNINST_KEY}" "StartAtSignIn"
  ${If} $0 == 1
    Delete "$SMSTARTUP\crew.lnk"
  ${EndIf}
  Delete "$INSTDIR\${APP}"
  ; A run still going keeps crew.exe busy: it goes at the next restart.
  Delete /REBOOTOK "$INSTDIR\crew.exe"
  Delete /REBOOTOK "$INSTDIR\*.old"
  Delete "$INSTDIR\uninstall.exe"
  RMDir /REBOOTOK "$INSTDIR"
  ; The app's WebView2 cache. Settings (%APPDATA%\crew) and keys stay.
  RMDir /r "$APPDATA\${APP}"
  DeleteRegKey HKCU "${UNINST_KEY}"
SectionEnd
