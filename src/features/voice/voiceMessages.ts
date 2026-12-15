import { t } from "../../i18n";
import type { VoiceError } from "./voiceSession";
import type { TerminalVoiceBlock } from "./terminalVoice";

/** User-facing text for a voice error. */
export function voiceErrorMessage(error: VoiceError, mobile: boolean): string {
  switch (error.kind) {
    case "denied":
      return t("麦克风权限被拒绝。请在系统设置或浏览器的网站设置中允许 NexTerm 使用麦克风后重试。");
    case "insecure":
      return t("浏览器只允许 HTTPS 页面使用麦克风，请通过 HTTPS 访问 NexTerm 服务器。");
    case "unsupported":
      return mobile
        ? t("当前环境不支持录音。可以改用系统键盘上的听写（麦克风）按键输入。")
        : t("当前环境不支持录音。");
    case "no-device":
      return t("没有找到可用的麦克风。");
    case "busy":
      return t("麦克风正被其他程序占用，或无法启动。");
    case "not-configured":
      return error.detail
        ? error.detail
        : mobile
          ? t("尚未配置语音识别服务，且当前环境没有浏览器自带的语音识别。请在设置中选择服务，或使用系统键盘上的听写按键。")
          : t("尚未配置语音识别服务，且当前环境没有浏览器自带的语音识别。请在设置中选择语音识别服务。");
    case "network":
      return t("浏览器自带的语音识别不可用或无法联网。可以在设置中改用其他语音识别服务。");
    case "empty":
      return t("没有识别到语音。");
    case "no-speech":
      return t("没有听到声音，录音未发送识别。请检查麦克风，或在设置中调低静音阈值。");
    case "provider":
      return error.detail ? t("语音识别失败：{detail}", { detail: error.detail }) : t("语音识别失败。");
  }
}

/** Whether an error is fixed in the voice settings, so the panel offers a link there. */
export function voiceErrorNeedsSettings(error: VoiceError): boolean {
  return error.kind === "not-configured" || error.kind === "provider" || error.kind === "network";
}

export function terminalBlockMessage(block: TerminalVoiceBlock): string {
  switch (block) {
    case "detached":
      return t("终端当前无法输入（未连接或已结束），未插入文字。");
    case "takeover":
      return t("AI 正在接管该终端，未插入文字。");
    case "copy-mode":
      return t("终端处于复制模式，未插入文字。");
    case "broadcast":
      return t("命令广播已开启，语音输入不会同时写入多个终端。请关闭广播后重试，或复制文字。");
  }
}

export function cleanupNoteMessage(note: string): string {
  switch (note) {
    case "rules":
      return t("AI 整理没有成功，已改用规则去掉口头语、重复和改口。");
    case "added_content":
      return t("AI 整理结果添加了原话没有的内容，已保留原文。");
    case "dropped_content":
      return t("AI 整理结果丢失了较多内容，已保留原文。");
    case "empty":
    case "markup":
    case "too_long":
    case "not_a_command":
    case "rejected":
      return t("AI 整理结果不可用，已保留原文。");
  }
  return t("AI 整理失败，已保留原文：{note}", { note });
}
