Unicode true
SetCompressor /SOLID lzma
!include "MUI2.nsh"
!include "LogicLib.nsh"

!ifndef NEXTERM_BINARY
  !error "NEXTERM_BINARY is required"
!endif
!ifndef NEXTERM_VERSION
  !error "NEXTERM_VERSION is required"
!endif
!ifndef NEXTERM_NUMERIC_VERSION
  !error "NEXTERM_NUMERIC_VERSION is required"
!endif
!ifndef NEXTERM_OUT
  !error "NEXTERM_OUT is required"
!endif
!ifndef NEXTERM_ICON
  !error "NEXTERM_ICON is required"
!endif
!ifndef NEXTERM_WEBVIEW2
  !error "NEXTERM_WEBVIEW2 is required"
!endif
!ifndef NEXTERM_EXE_NAME
  !error "NEXTERM_EXE_NAME is required"
!endif
!ifndef NEXTERM_HELPER_LINUX_AMD64
  !error "NEXTERM_HELPER_LINUX_AMD64 is required"
!endif
!ifndef NEXTERM_HELPER_LINUX_ARM64
  !error "NEXTERM_HELPER_LINUX_ARM64 is required"
!endif
!ifndef NEXTERM_HELPER_LINUX_ARMV7
  !error "NEXTERM_HELPER_LINUX_ARMV7 is required"
!endif
!ifndef NEXTERM_HELPER_LINUX_RISCV64
  !error "NEXTERM_HELPER_LINUX_RISCV64 is required"
!endif
!ifndef NEXTERM_HELPER_LINUX_LOONG64
  !error "NEXTERM_HELPER_LINUX_LOONG64 is required"
!endif
!ifndef NEXTERM_HELPER_DARWIN_AMD64
  !error "NEXTERM_HELPER_DARWIN_AMD64 is required"
!endif
!ifndef NEXTERM_HELPER_DARWIN_ARM64
  !error "NEXTERM_HELPER_DARWIN_ARM64 is required"
!endif
!ifndef NEXTERM_HELPER_WINDOWS_AMD64
  !error "NEXTERM_HELPER_WINDOWS_AMD64 is required"
!endif
!ifndef NEXTERM_HELPER_WINDOWS_ARM64
  !error "NEXTERM_HELPER_WINDOWS_ARM64 is required"
!endif

Name "NexTerm ${NEXTERM_VERSION}"
OutFile "${NEXTERM_OUT}"
Icon "${NEXTERM_ICON}"
UninstallIcon "${NEXTERM_ICON}"
InstallDir "$LOCALAPPDATA\Programs\NexTerm"
InstallDirRegKey HKCU "Software\NexTerm" "InstallDir"
RequestExecutionLevel user
VIProductVersion "${NEXTERM_NUMERIC_VERSION}"
VIAddVersionKey "ProductName" "NexTerm"
VIAddVersionKey "ProductVersion" "${NEXTERM_VERSION}"
VIAddVersionKey "FileVersion" "${NEXTERM_VERSION}"
VIAddVersionKey "CompanyName" "NexTerm contributors"
VIAddVersionKey "FileDescription" "NexTerm desktop client"

!define MUI_ABORTWARNING
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

;; In-place updates move loaded images into $INSTDIR\.nexterm-update-old-*;
;; they become removable once the previous process exits.
!macro NEXTERM_SWEEP_UPDATE_BACKUPS
  FindFirst $R0 $R1 "$INSTDIR\.nexterm-update-old-*"
  ${DoWhile} $R1 != ""
    RMDir /r "$INSTDIR\$R1"
    FindNext $R0 $R1
  ${Loop}
  FindClose $R0
!macroend

Section "NexTerm" SEC01
  SetShellVarContext current
  SetOutPath "$INSTDIR"
  SetOverwrite on
  File "${NEXTERM_BINARY}"
  File /oname=nexterm-helper-linux-amd64 "${NEXTERM_HELPER_LINUX_AMD64}"
  File /oname=nexterm-helper-linux-arm64 "${NEXTERM_HELPER_LINUX_ARM64}"
  File /oname=nexterm-helper-linux-armv7 "${NEXTERM_HELPER_LINUX_ARMV7}"
  File /oname=nexterm-helper-linux-riscv64 "${NEXTERM_HELPER_LINUX_RISCV64}"
  File /oname=nexterm-helper-linux-loong64 "${NEXTERM_HELPER_LINUX_LOONG64}"
  File /oname=nexterm-helper-darwin-amd64 "${NEXTERM_HELPER_DARWIN_AMD64}"
  File /oname=nexterm-helper-darwin-arm64 "${NEXTERM_HELPER_DARWIN_ARM64}"
  File /oname=nexterm-helper-windows-amd64.exe "${NEXTERM_HELPER_WINDOWS_AMD64}"
  File /oname=nexterm-helper-windows-arm64.exe "${NEXTERM_HELPER_WINDOWS_ARM64}"
  File /oname=MicrosoftEdgeWebview2Setup.exe "${NEXTERM_WEBVIEW2}"
  ; Removes the ai-runtime directory an older install left behind; the privacy
  ; engine is built into the application.
  RMDir /r "$INSTDIR\ai-runtime"
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  WriteRegStr HKCU "Software\NexTerm" "InstallDir" "$INSTDIR"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\NexTerm" "DisplayName" "NexTerm"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\NexTerm" "DisplayVersion" "${NEXTERM_VERSION}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\NexTerm" "DisplayIcon" "$INSTDIR\${NEXTERM_EXE_NAME}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\NexTerm" "UninstallString" '"$INSTDIR\Uninstall.exe"'
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\NexTerm" "NoModify" 1
  WriteRegDWORD HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\NexTerm" "NoRepair" 1
  CreateDirectory "$SMPROGRAMS\NexTerm"
  CreateShortcut "$SMPROGRAMS\NexTerm\NexTerm.lnk" "$INSTDIR\${NEXTERM_EXE_NAME}"
  ; Silent installs are in-app updates; keep a desktop shortcut the user deleted.
  ${IfNot} ${Silent}
    CreateShortcut "$DESKTOP\NexTerm.lnk" "$INSTDIR\${NEXTERM_EXE_NAME}"
  ${EndIf}
  WriteRegStr HKCU "Software\Classes\nexterm" "" "URL:NexTerm protocol"
  WriteRegStr HKCU "Software\Classes\nexterm" "URL Protocol" ""
  WriteRegStr HKCU "Software\Classes\nexterm\DefaultIcon" "" "$INSTDIR\${NEXTERM_EXE_NAME},0"
  WriteRegStr HKCU "Software\Classes\nexterm\shell\open\command" "" '"$INSTDIR\${NEXTERM_EXE_NAME}" "%1"'

  SetRegView 64
  ReadRegStr $0 HKLM "SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}" "pv"
  ReadRegStr $1 HKCU "Software\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}" "pv"
  ${If} $0 == ""
  ${AndIf} $1 == ""
    DetailPrint "Installing the Microsoft Edge WebView2 runtime"
    ExecWait '"$INSTDIR\MicrosoftEdgeWebview2Setup.exe" /silent /install' $2
    ${If} $2 != 0
      Abort "WebView2 runtime installation failed with exit code $2. NexTerm was not installed completely."
    ${EndIf}
  ${EndIf}
  Delete "$INSTDIR\MicrosoftEdgeWebview2Setup.exe"
  ; Sweep update backups only after every file is written and the runtime is installed.
  !insertmacro NEXTERM_SWEEP_UPDATE_BACKUPS
SectionEnd

;; Set by un.onInit when the user asks the uninstaller to delete their NexTerm data. It stays 0 in silent
;; mode (/S): the in-app updater runs only the installer silently, never the uninstaller, and an unattended
;; uninstall must not delete data nobody confirmed.
Var DeleteUserData

Function un.onInit
  StrCpy $DeleteUserData "0"
  ${IfNot} ${Silent}
    MessageBox MB_YESNO|MB_ICONQUESTION|MB_DEFBUTTON2 "Also delete your NexTerm data on this computer?$\r$\n$\r$\nThis removes hosts, credentials and keys, snippets, AI conversations and memory, settings, logs and caches. Data on a sync server is kept.$\r$\n$\r$\nChoose No to keep the data for a later reinstall." /SD IDNO IDNO keep_user_data
    StrCpy $DeleteUserData "1"
    keep_user_data:
  ${EndIf}
FunctionEnd

Section "Uninstall"
  SetShellVarContext current
  Delete "$DESKTOP\NexTerm.lnk"
  Delete "$SMPROGRAMS\NexTerm\NexTerm.lnk"
  RMDir "$SMPROGRAMS\NexTerm"
  Delete "$INSTDIR\${NEXTERM_EXE_NAME}"
  Delete "$INSTDIR\nexterm-helper-linux-amd64"
  Delete "$INSTDIR\nexterm-helper-linux-arm64"
  Delete "$INSTDIR\nexterm-helper-linux-armv7"
  Delete "$INSTDIR\nexterm-helper-linux-riscv64"
  Delete "$INSTDIR\nexterm-helper-linux-loong64"
  Delete "$INSTDIR\nexterm-helper-darwin-amd64"
  Delete "$INSTDIR\nexterm-helper-darwin-arm64"
  Delete "$INSTDIR\nexterm-helper-windows-amd64.exe"
  Delete "$INSTDIR\nexterm-helper-windows-arm64.exe"
  Delete "$INSTDIR\MicrosoftEdgeWebview2Setup.exe"
  Delete "$INSTDIR\Uninstall.exe"
  RMDir /r "$INSTDIR\ai-runtime"
  !insertmacro NEXTERM_SWEEP_UPDATE_BACKUPS
  RMDir "$INSTDIR"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\NexTerm"
  DeleteRegKey HKCU "Software\NexTerm"
  DeleteRegKey HKCU "Software\Classes\nexterm"
  ; The toast activator the notification service registered for clicks.
  ReadRegStr $0 HKCU "Software\Classes\AppUserModelId\NexTerm" "CustomActivator"
  ${If} $0 != ""
    DeleteRegKey HKCU "Software\Classes\CLSID\$0"
  ${EndIf}
  DeleteRegKey HKCU "Software\Classes\AppUserModelId\NexTerm"
  ${If} $DeleteUserData == "1"
    ; The desktop data directory (platform.DesktopPaths: %USERPROFILE%\.config\nexterm), the persistent
    ; terminal component state shared with the device agent (platform.SharedHelperStateDir) and the WebView2
    ; profile Wails keeps in %APPDATA%\<executable name>. %LOCALAPPDATA%\NexTerm is also the device agent's data
    ; directory, so only the shared entry is removed there.
    RMDir /r "$PROFILE\.config\nexterm"
    RMDir "$PROFILE\.config"
    RMDir /r "$LOCALAPPDATA\NexTerm\shared"
    RMDir "$LOCALAPPDATA\NexTerm"
    RMDir /r "$APPDATA\${NEXTERM_EXE_NAME}"
  ${EndIf}
SectionEnd
