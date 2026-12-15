# NexTerm device agent one-line installer (Windows).
# Usage: & ([scriptblock]::Create([Text.Encoding]::UTF8.GetString((iwr -UseBasicParsing 'https://<server>/install-device.ps1').RawContentStream.ToArray()).TrimStart([char]0xFEFF))) -Server <server URL> -Code <enrollment code> -Version <version> [-Insecure] [-DataDir <dir>]
# Supports Windows AMD64/ARM64 and requires PowerShell 5.1+; no administrator rights required: registers a logon scheduled task for the current user (schtasks, hidden background execution).
# Installs only after the binary passes verification against the same release's SHA256SUMS, then enrolls the device and registers the NexTermAgent scheduled task.
#Requires -Version 5.1

[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)]
  [string]$Server,
  [Parameter(Mandatory = $true)]
  [string]$Code,
  [Parameter(Mandatory = $true)]
  [string]$Version,
  [switch]$Insecure,
  [string]$DataDir = (Join-Path $env:LOCALAPPDATA 'NexTerm')
)

$ErrorActionPreference = 'Stop'

# Messages: English is the source; Chinese is shown when the UI culture is zh.
$Zh = (Get-Culture).Name -like 'zh*'
$Messages = @{
  ps_version = @('PowerShell 5.1 or later is required, current version: {0}', '需要 PowerShell 5.1 或更高版本，当前版本：{0}')
  bad_version = @('-Version is invalid: {0}', '-Version 无效：{0}')
  bad_arch = @('unsupported CPU architecture: {0} (only AMD64 and ARM64 are supported)', '不支持的 CPU 架构：{0}（仅支持 AMD64 与 ARM64）')
  dl = @('==> downloading {0}', '==> 下载 {0}')
  dl_fail = @('download failed: {0}', '下载失败：{0}')
  no_entry = @('SHA256SUMS has no valid entry for {0}; installation refused', 'SHA256SUMS 中没有 {0} 的有效条目，已拒绝安装')
  sum_mismatch = @('SHA256 verification failed ({0}): expected {1}, got {2}; installation refused', 'SHA256 校验失败（{0}）：期望 {1}，实际 {2}，已拒绝安装')
  verified = @('==> verified; extracting and installing to {0}', '==> 校验通过，正在解压并安装到 {0}')
  no_binary = @('release package {0} has no nexterm-agent.exe at its root', '发布包 {0} 根目录缺少 nexterm-agent.exe')
  path_added = @('==> added {0} to the user PATH (takes effect in new terminals)', '==> 已将 {0} 加入用户 PATH（新开终端后生效）')
  enrolling = @('==> enrolling the device (the enrollment code is not shown in logs)', '==> 注册设备（接入码不会显示在日志中）')
  enroll_fail = @('device enrollment failed (exit code {0})', '设备注册失败（退出码 {0}）')
  task = @('==> registering the NexTermAgent scheduled task (starts at logon, current user, no administrator rights, no window)', '==> 注册计划任务 NexTermAgent（登录时自动启动，当前用户，无需管理员权限，无窗口）')
  task_fail = @('scheduled task registration failed (exit code {0})', '计划任务注册失败（退出码 {0}）')
  done = @('==> done. Data directory: {0}', '==> 完成。数据目录：{0}')
  status = @('    check status: "{0}" status --data-dir "{1}"', '    查看状态："{0}" status --data-dir "{1}"')
}
function T([string]$Key, [object[]]$Arguments = @()) {
  $text = $Messages[$Key][[int]$Zh]
  return ($text -f $Arguments)
}


function Fail([string]$Message) {
  Write-Error "install-device: $Message"
}

if ($PSVersionTable.PSVersion -lt [version]'5.1') {
  Fail (T 'ps_version' $PSVersionTable.PSVersion)
}

[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

if ($Version -notmatch '^[0-9A-Za-z.-]+$') {
  Fail (T 'bad_version' $Version)
}

$arch = $env:PROCESSOR_ARCHITECTURE
if ($arch -eq 'x86' -and $env:PROCESSOR_ARCHITEW6432) {
  $arch = $env:PROCESSOR_ARCHITEW6432
}
$AssetArch = $null
switch ($arch) {
  'AMD64' { $AssetArch = 'amd64' }
  'ARM64' { $AssetArch = 'arm64' }
  default { Fail (T 'bad_arch' $arch) }
}

$ReleaseBase = 'https://github.com/Hello-CTF/NexTerm/releases/download'
$Asset = "nexterm-agent_windows_${AssetArch}_${Version}.zip"
$AssetUrl = "$ReleaseBase/v$Version/$Asset"
$SumsUrl = "$ReleaseBase/v$Version/SHA256SUMS"

$Work = Join-Path ([IO.Path]::GetTempPath()) ('nexterm-install-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $Work | Out-Null

try {
  Write-Host (T 'dl' $AssetUrl)
  try {
    Invoke-WebRequest -UseBasicParsing -Uri $AssetUrl -OutFile (Join-Path $Work $Asset)
    Invoke-WebRequest -UseBasicParsing -Uri $SumsUrl -OutFile (Join-Path $Work 'SHA256SUMS')
  } catch {
    Fail (T 'dl_fail' $_.Exception.Message)
  }

  $Expected = $null
  foreach ($line in Get-Content (Join-Path $Work 'SHA256SUMS')) {
    $fields = $line.Trim() -split '\s+'
    if ($fields.Count -ge 2 -and $fields[-1].TrimStart('*') -eq $Asset) {
      $Expected = $fields[0]
      break
    }
  }
  if (-not $Expected -or $Expected -notmatch '^[0-9a-fA-F]{64}$') {
    Fail (T 'no_entry' $Asset)
  }
  $Actual = (Get-FileHash -Algorithm SHA256 -Path (Join-Path $Work $Asset)).Hash
  if ($Actual -ne $Expected) {
    Fail (T 'sum_mismatch' $Asset, $Expected, $Actual)
  }

  $InstallDir = Join-Path $env:LOCALAPPDATA 'Programs\NexTerm'
  $Target = Join-Path $InstallDir 'nexterm-agent.exe'
  Write-Host (T 'verified' $Target)
  $ExtractDir = Join-Path $Work 'extract'
  Expand-Archive -Path (Join-Path $Work $Asset) -DestinationPath $ExtractDir
  $Extracted = Join-Path $ExtractDir 'nexterm-agent.exe'
  if (-not (Test-Path $Extracted)) {
    Fail (T 'no_binary' $Asset)
  }
  New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
  if (Test-Path $Target) {
    # v1.x migration: older versions ran as an sc.exe system service; stop and delete it on a best-effort basis (this fails without administrator rights and is ignored);
    # A running image cannot be overwritten but can be renamed; rename before copying so the new binary can be installed with any permission level.
    & sc.exe stop NexTermAgent 2>$null | Out-Null
    & sc.exe delete NexTermAgent 2>$null | Out-Null
    Move-Item -Path $Target -Destination "$Target.old" -Force -ErrorAction SilentlyContinue
  }
  Copy-Item -Path $Extracted -Destination $Target -Force

  $UserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
  if (-not $UserPath -or (($UserPath -split ';') -notcontains $InstallDir)) {
    $NewPath = $InstallDir
    if ($UserPath) {
      $NewPath = $UserPath.TrimEnd(';') + ';' + $InstallDir
    }
    [Environment]::SetEnvironmentVariable('Path', $NewPath, 'User')
    Write-Host (T 'path_added' $InstallDir)
  }

  Write-Host (T 'enrolling')
  $InsecureArgs = @()
  $InsecureText = ''
  if ($Insecure) {
    $InsecureArgs = @('--insecure')
    $InsecureText = ' --insecure'
  }
  Write-Host "    $Target enroll --server $Server --code ******** --data-dir $DataDir$InsecureText"
  & $Target enroll --server $Server --code $Code --data-dir $DataDir @InsecureArgs
  if ($LASTEXITCODE -ne 0) {
    Fail (T 'enroll_fail' $LASTEXITCODE)
  }

  Write-Host (T 'task')
  & $Target install --data-dir $DataDir
  if ($LASTEXITCODE -ne 0) {
    Fail (T 'task_fail' $LASTEXITCODE)
  }

  Write-Host (T 'done' $DataDir)
  Write-Host (T 'status' $Target, $DataDir)
} finally {
  Remove-Item -Recurse -Force $Work -ErrorAction SilentlyContinue
}
