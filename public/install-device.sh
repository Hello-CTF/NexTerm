#!/bin/sh
# NexTerm device agent one-line installer (Linux / macOS).
# Usage: curl -fsSL https://<server>/install-device.sh | sh -s -- --server <server URL> --code <enrollment code> --version <version> [--insecure] [--data-dir <dir>]
# Supports Linux/macOS x86_64/aarch64 (arm64) only. The binary is installed only after verification against the same release's SHA256SUMS, then the device is enrolled and a per-user background service is installed (Linux=systemd --user, macOS=launchd); no root required.
set -eu

RELEASE_BASE="https://github.com/Hello-CTF/NexTerm/releases/download"

# Messages: English is the source; Chinese is shown when LC_ALL, LC_MESSAGES or LANG starts with zh.
case "${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}" in zh*) LOCALE_ZH=1 ;; *) LOCALE_ZH=0 ;; esac

msgfmt() {
  if [ "$LOCALE_ZH" = 1 ]; then
    case "$1" in
      need_value) printf '%s' '%s 需要指定一个值' ;;
      unknown_arg) printf '%s' '未知参数 %s' ;;
      miss_server) printf '%s' '缺少 --server（NexTerm 接入地址）' ;;
      miss_code) printf '%s' '缺少 --code（设备接入码）' ;;
      miss_version) printf '%s' '缺少 --version（NexTerm 版本）' ;;
      bad_version) printf '%s' '--version 无效：%s' ;;
      no_root) printf '%s' '不能以 root 运行：设备代理是用户级服务（systemd --user 或 launchd），请使用普通用户执行' ;;
      bad_os) printf '%s' '仅支持 Linux/macOS，当前系统：%s' ;;
      bad_arch) printf '%s' '不支持的 CPU 架构：%s（仅支持 x86_64 与 aarch64/arm64）' ;;
      no_home) printf '%s' '未设置 HOME，无法确定用户级安装目录' ;;
      no_sha) printf '%s' '缺少 sha256sum 或 shasum，无法校验下载内容' ;;
      no_tar) printf '%s' '缺少 tar，无法解压发布包' ;;
      no_fetch) printf '%s' '缺少 curl 或 wget，无法下载发布资产' ;;
      dl_fail) printf '%s' '下载失败：%s' ;;
      dl) printf '%s' '==> 下载 %s' ;;
      no_entry) printf '%s' 'SHA256SUMS 中没有 %s 的条目，已拒绝安装' ;;
      bad_sum) printf '%s' 'SHA256SUMS 中 %s 的校验和不是合法 sha256' ;;
      sum_mismatch) printf '%s' 'SHA256 校验失败（%s）：期望 %s，实际 %s，已拒绝安装' ;;
      verified) printf '%s' '==> 校验通过，正在解压并安装到 %s' ;;
      untar_fail) printf '%s' '解压失败：%s' ;;
      no_binary) printf '%s' '发布包 %s 根目录缺少 nexterm-agent' ;;
      enrolling) printf '%s' '==> 注册设备（接入码不会显示在日志中）' ;;
      svc_launchd) printf '%s' '==> 安装用户级服务（launchd）' ;;
      svc_systemd) printf '%s' '==> 安装用户级服务（systemd --user）' ;;
      done) printf '%s' '==> 完成。数据目录：%s' ;;
      status) printf '%s' '    查看状态：%s status --data-dir "%s"' ;;
      zsh_hint) printf '%s' '    提示：仅在 ~/.zshrc 中定义的 PATH 对设备代理进程不可见，请改为在 ~/.zprofile 中定义；终端标签页仍会读取 ~/.zshrc' ;;
      usage_head) printf '%s' '用法：install-device.sh --server <接入地址> --code <接入码> --version <版本> [--insecure] [--data-dir <目录>]' ;;
      usage_desc) printf '%s' '从 NexTerm GitHub release 下载同版本的 nexterm-agent（Linux 或 macOS），使用同一 release 的 SHA256SUMS 校验后安装到 ~/.local/bin，然后注册设备（enroll）并安装用户级后台服务（Linux 使用 systemd --user，macOS 使用 launchd）。' ;;
      usage_server) printf '%s' '  --server    NexTerm 接入地址（必填），例如 https://nexterm.example.com' ;;
      usage_code) printf '%s' '  --code      设备接入码（必填），由设备管理页面签发的一次性接入码' ;;
      usage_version) printf '%s' '  --version   NexTerm 版本（必填），例如 0.2.2-rc.7（对应 GitHub release 标签 v0.2.2-rc.7）' ;;
      usage_insecure) printf '%s' '  --insecure  接入地址使用自签名证书时跳过 TLS 校验' ;;
      usage_datadir) printf '%s' '  --data-dir  数据目录（默认 ${NEXTERM_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/NexTerm}）' ;;
    esac
  else
    case "$1" in
      need_value) printf '%s' '%s requires a value' ;;
      unknown_arg) printf '%s' 'unknown argument %s' ;;
      miss_server) printf '%s' 'missing --server (NexTerm enrollment URL)' ;;
      miss_code) printf '%s' 'missing --code (device enrollment code)' ;;
      miss_version) printf '%s' 'missing --version (NexTerm version)' ;;
      bad_version) printf '%s' 'invalid --version: %s' ;;
      no_root) printf '%s' 'do not run as root: the device agent is a per-user service (systemd --user or launchd); run as a regular user' ;;
      bad_os) printf '%s' 'only Linux/macOS are supported, current system: %s' ;;
      bad_arch) printf '%s' 'unsupported CPU architecture: %s (only x86_64 and aarch64/arm64 are supported)' ;;
      no_home) printf '%s' 'HOME is not set; cannot determine the per-user install directory' ;;
      no_sha) printf '%s' 'sha256sum or shasum is missing; cannot verify the download' ;;
      no_tar) printf '%s' 'tar is missing; cannot extract the release package' ;;
      no_fetch) printf '%s' 'curl or wget is missing; cannot download release assets' ;;
      dl_fail) printf '%s' 'download failed: %s' ;;
      dl) printf '%s' '==> downloading %s' ;;
      no_entry) printf '%s' 'SHA256SUMS has no entry for %s; installation refused' ;;
      bad_sum) printf '%s' 'the checksum of %s in SHA256SUMS is not a valid sha256' ;;
      sum_mismatch) printf '%s' 'SHA256 verification failed (%s): expected %s, got %s; installation refused' ;;
      verified) printf '%s' '==> verified; extracting and installing to %s' ;;
      untar_fail) printf '%s' 'extraction failed: %s' ;;
      no_binary) printf '%s' 'release package %s has no nexterm-agent at its root' ;;
      enrolling) printf '%s' '==> enrolling the device (the enrollment code is not shown in logs)' ;;
      svc_launchd) printf '%s' '==> installing the per-user service (launchd)' ;;
      svc_systemd) printf '%s' '==> installing the per-user service (systemd --user)' ;;
      done) printf '%s' '==> done. Data directory: %s' ;;
      status) printf '%s' '    check status: %s status --data-dir "%s"' ;;
      zsh_hint) printf '%s' '    note: a PATH defined only in ~/.zshrc is not visible to the device agent process; define it in ~/.zprofile instead (terminal tabs still read ~/.zshrc)' ;;
      usage_head) printf '%s' 'Usage: install-device.sh --server <enroll URL> --code <enrollment code> --version <version> [--insecure] [--data-dir <dir>]' ;;
      usage_desc) printf '%s' 'Downloads the matching nexterm-agent (Linux or macOS) from the NexTerm GitHub release, verifies it against the same release SHA256SUMS, installs it to ~/.local/bin, then enrolls the device and installs a per-user background service (systemd --user on Linux, launchd on macOS).' ;;
      usage_server) printf '%s' '  --server    NexTerm enrollment URL (required), e.g. https://nexterm.example.com' ;;
      usage_code) printf '%s' '  --code      device enrollment code (required), a one-time code issued by the device management page' ;;
      usage_version) printf '%s' '  --version   NexTerm version (required), e.g. 0.2.2-rc.7 (GitHub release tag v0.2.2-rc.7)' ;;
      usage_insecure) printf '%s' '  --insecure  skip TLS verification when the enrollment URL uses a self-signed certificate' ;;
      usage_datadir) printf '%s' '  --data-dir  data directory (default ${NEXTERM_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/NexTerm})' ;;
    esac
  fi
}

# msg KEY ARGS... prints a catalog message, with ARGS substituted for %s.
# shellcheck disable=SC2059
msg() { _f="$(msgfmt "$1")"; shift; printf "$_f" "$@"; }
die() { printf 'install-device: %s\n' "$(msg "$@")" >&2; exit 1; }
usage() {
  for _k in usage_head usage_desc usage_server usage_code usage_version usage_insecure usage_datadir; do
    msgfmt "$_k"; printf '\n'
    case "$_k" in usage_head|usage_desc) printf '\n' ;; esac
  done
}

usage_error() {
  printf 'install-device: %s\n' "$(msg "$@")" >&2
  msgfmt usage_head >&2; printf '\n' >&2
  exit 2
}

SERVER="" CODE="" VERSION="" DATA_DIR_ARG="" INSECURE_ARG=""
while [ $# -gt 0 ]; do
  case "$1" in
    --server) [ $# -ge 2 ] || usage_error need_value --server; SERVER="$2"; shift 2 ;;
    --server=*) SERVER="${1#--server=}"; shift ;;
    --code) [ $# -ge 2 ] || usage_error need_value --code; CODE="$2"; shift 2 ;;
    --code=*) CODE="${1#--code=}"; shift ;;
    --version) [ $# -ge 2 ] || usage_error need_value --version; VERSION="$2"; shift 2 ;;
    --version=*) VERSION="${1#--version=}"; shift ;;
    --data-dir) [ $# -ge 2 ] || usage_error need_value --data-dir; DATA_DIR_ARG="$2"; shift 2 ;;
    --data-dir=*) DATA_DIR_ARG="${1#--data-dir=}"; shift ;;
    --insecure) INSECURE_ARG="--insecure"; shift ;;
    -h|--help) usage; exit 0 ;;
    *) usage_error unknown_arg "$1" ;;
  esac
done

[ -n "$SERVER" ] || usage_error miss_server
[ -n "$CODE" ] || usage_error miss_code
[ -n "$VERSION" ] || usage_error miss_version
case "$VERSION" in
  *[!0-9A-Za-z.-]*) usage_error bad_version "$VERSION" ;;
esac

[ "$(id -u)" -ne 0 ] || die no_root

OS_NAME="$(uname -s)"
case "$OS_NAME" in
  Linux) OS="linux" ;;
  Darwin) OS="darwin" ;;
  *) die bad_os "$OS_NAME" ;;
esac
MACHINE="$(uname -m)"
case "$MACHINE" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) die bad_arch "$MACHINE" ;;
esac

[ -n "${HOME:-}" ] || die no_home
DATA_DIR="${DATA_DIR_ARG:-${NEXTERM_DATA_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/NexTerm}}"
BIN_DIR="$HOME/.local/bin"
BINARY="$BIN_DIR/nexterm-agent"

if command -v sha256sum >/dev/null 2>&1; then
  sha256_of() { sha256sum "$1"; }
elif command -v shasum >/dev/null 2>&1; then
  sha256_of() { shasum -a 256 "$1"; }
else
  die no_sha
fi
command -v tar >/dev/null 2>&1 || die no_tar
if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
  die no_fetch
fi

ASSET_OS="$OS"
[ "$OS" = "darwin" ] && ASSET_OS="macos"
ASSET="nexterm-agent_${ASSET_OS}_${ARCH}_${VERSION}.tar.gz"
ASSET_URL="$RELEASE_BASE/v$VERSION/$ASSET"
SUMS_URL="$RELEASE_BASE/v$VERSION/SHA256SUMS"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

fetch() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL -o "$2" "$1" || die dl_fail "$1"
  else
    wget -q -O "$2" "$1" || die dl_fail "$1"
  fi
}

msg dl "$ASSET_URL"; printf '\n'
fetch "$ASSET_URL" "$WORK/$ASSET"
msg dl "$SUMS_URL"; printf '\n'
fetch "$SUMS_URL" "$WORK/SHA256SUMS"

EXPECTED_SUM="$(awk -v name="$ASSET" '$2 == name { print $1; exit }' "$WORK/SHA256SUMS")"
[ -n "$EXPECTED_SUM" ] || die no_entry "$ASSET"
case "$EXPECTED_SUM" in
  *[!0-9a-f]*) die bad_sum "$ASSET" ;;
esac
[ "${#EXPECTED_SUM}" -eq 64 ] || die bad_sum "$ASSET"
ACTUAL_SUM="$(sha256_of "$WORK/$ASSET")"
ACTUAL_SUM="${ACTUAL_SUM%% *}"
[ "$ACTUAL_SUM" = "$EXPECTED_SUM" ] || die sum_mismatch "$ASSET" "$EXPECTED_SUM" "$ACTUAL_SUM"

msg verified "$BINARY"; printf '\n'
tar -xzf "$WORK/$ASSET" -C "$WORK" || die untar_fail "$ASSET"
[ -f "$WORK/nexterm-agent" ] || die no_binary "$ASSET"
mkdir -p "$BIN_DIR"
install -m 0755 "$WORK/nexterm-agent" "$BINARY"

msg enrolling; printf '\n'
printf '    %s enroll --server %s --code ******** --data-dir %s%s\n' "$BINARY" "$SERVER" "$DATA_DIR" "${INSECURE_ARG:+ --insecure}"
"$BINARY" enroll --server "$SERVER" --code "$CODE" $INSECURE_ARG --data-dir "$DATA_DIR"

if [ "$OS" = "darwin" ]; then
  msg svc_launchd; printf '\n'
else
  msg svc_systemd; printf '\n'
fi
"$BINARY" install --data-dir "$DATA_DIR"

msg done "$DATA_DIR"; printf '\n'
msg status "$BINARY" "$DATA_DIR"; printf '\n'
msg zsh_hint; printf '\n'
