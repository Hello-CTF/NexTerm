/** @vitest-environment jsdom */
import { afterEach, describe, expect, it, vi } from "vitest";
import enServer from "../../i18n/locales/en/server.json";
import zhServer from "../../i18n/locales/zh-CN/server.json";
import zhUi from "../../i18n/locales/zh-CN/ui.json";
import deServer from "../../i18n/locales/de/server.json";
import deUi from "../../i18n/locales/de/ui.json";
import type { Catalog } from "../../i18n";

// The error text rule must take the same branch in every language: only the wording differs. Each case loads the
// interface modules afresh, because text built when a module loads is translated then.
type Setup = { locale: "en" | "zh-CN" | "de"; ui: Catalog | null; server: Record<string, unknown> };

const LOCALES: Setup[] = [
  { locale: "en", ui: null, server: enServer },
  { locale: "zh-CN", ui: zhUi as Catalog, server: zhServer },
  { locale: "de", ui: deUi as Catalog, server: deServer },
];

async function load(setup: Setup) {
  vi.resetModules();
  const i18n = await import("../../i18n");
  i18n.applyLocale(setup.locale, setup.ui ?? i18n.ENGLISH_UI, setup.server as Catalog);
  const errorText = await import("../../ui/errorText");
  const server = (key: string) => setup.server[key] as string;
  const ui = (key: string) => (setup.ui?.[key] as string | undefined) ?? key;
  return { i18n, errorText, server, ui };
}

function fill(template: string, ...args: Array<string | number>): string {
  let next = 0;
  return template.replace(/%[sdvw]/g, () => String(args[next++]));
}

afterEach(async () => {
  vi.resetModules();
  const { applyEnglish } = await import("../english");
  applyEnglish();
});

// Messages exactly as the Go code writes them (internal/transport/ssh/errors.go, forward/service.go,
// app/production/ai_command_generate.go, remotedesktop/service.go).
const REFUSED_GUIDANCE = "The target host refused the connection. Make sure the host is online and the SSH port is open.";
const REFUSED = `SSH connection to 203.0.113.10:2222 failed: ${REFUSED_GUIDANCE}`;
const PROXY_GUIDANCE = "Proxy connection failed; check the proxy address, credentials, and whether the proxy allows connecting to the target";
const PROXY_EXIT = `SSH connection to 203.0.113.10:22 (via proxy nc) failed: ${PROXY_GUIDANCE} (The proxy command exited with code 3. Error output: boom)`;
const AI_REJECTED = "The AI service rejected the request; check the key and model settings in the model profile";
const LISTEN_RAW = "listen tcp 127.0.0.1:8080: bind: address already in use";
const HANDSHAKE_RAW = "ssh: handshake failed: ssh: unable to authenticate, attempted methods [none password], no supported methods remain";
const NOT_EXIST_RAW = "open /x: file does not exist";

describe.each(LOCALES)("error text in $locale", (setup) => {
  it("shows a refused SSH connection as one translated sentence", async () => {
    const { errorText, server } = await load(setup);
    expect(errorText.describeError({ code: "ssh", message: REFUSED })).toBe(fill(server("SSH connection to %s failed: %s"), "203.0.113.10:2222", server(REFUSED_GUIDANCE)));
  });

  it("keeps the proxy command detail apart from the SSH guidance", async () => {
    const { errorText, server } = await load(setup);
    const detail = fill(server("The proxy command exited with code %d. Error output: %s"), 3, "boom");
    expect(errorText.describeError({ code: "ssh", message: PROXY_EXIT })).toBe(
      fill(server("SSH connection to %s failed: %s (%s)"), fill(server("%s (via proxy %s)"), "203.0.113.10:22", "nc"), server(PROXY_GUIDANCE), detail),
    );
  });

  it("names the failed AI operation instead of a file error", async () => {
    const { errorText, server, ui } = await load(setup);
    const known = { code: "internal", message: `AI command generation failed: ${AI_REJECTED}` };
    expect(errorText.describeError(known)).toBe(fill(server("AI command generation failed: %s"), server(AI_REJECTED)));
    // An unclassified provider error keeps the label and a generic next step; the raw text stays under Details.
    const raw = { code: "internal", message: "AI command generation failed: Post \"https://api.example/v1\": unexpected EOF" };
    const shown = errorText.describeError(raw);
    expect(shown).toBe(fill(server("AI command generation failed: %s"), ui("The operation did not succeed. Try again later; if it still fails, check the details")));
    expect(errorText.describeErrorDetail(raw)).toContain("unexpected EOF");
  });

  it("explains a busy forwarding port and keeps the backend text", async () => {
    await load(setup);
    const { describeForwardError } = await import("../../features/forward/forwardErrors");
    const { t } = await import("../../i18n");
    const message = `Failed to listen on the forwarding port: ${LISTEN_RAW}`;
    const raw = fill(setup.server["Failed to listen on the forwarding port: %s"] as string, LISTEN_RAW);
    expect(describeForwardError({ code: "internal", message }, 8080)).toBe(
      t("Port {port} is already in use by another program. Choose a different port. ({raw})", { port: 8080, raw }),
    );
  });

  it("does not take a raw library error for a backend message", async () => {
    const { errorText, ui } = await load(setup);
    expect(errorText.readableMessage(HANDSHAKE_RAW)).toBe(false);
    expect(errorText.readableMessage(NOT_EXIST_RAW)).toBe(false);
    expect(errorText.describeError({ code: "ssh", message: HANDSHAKE_RAW })).toBe(
      ui("The SSH connection or operation failed. Check the host address, account, and network and try again."),
    );
    expect(errorText.describeError({ code: "io", message: NOT_EXIST_RAW })).toBe(
      ui("Reading or writing the file failed. Check disk space and file permissions, then try again."),
    );
    // Raw text that is shown stays as the library wrote it, never half translated.
    for (const raw of [HANDSHAKE_RAW, NOT_EXIST_RAW, "file does not exist", "handshake failed: EOF", "read failed: connection reset by peer"]) {
      expect(errorText.readableMessage(raw)).toBe(false);
      expect(errorText.describeError(new Error(raw))).toBe(raw);
      expect(errorText.describeError({ code: "internal", message: raw })).toBe(ui("An internal app error occurred. Try again later; if it still fails, check the details"));
    }
  });

  it("still recognizes a backend message whose subject is a name, a path or a message", async () => {
    const { i18n, server } = await load(setup);
    expect(i18n.knownMessage("Credential does not exist")).toBe(true);
    expect(i18n.translateMessage("Credential does not exist")).toBe(fill(server("%s does not exist"), server("Credential")));
    expect(i18n.translateMessage("/srv/data is not a folder")).toBe(fill(server("%s is not a folder"), "/srv/data"));
    expect(i18n.translateMessage("Mount disk failed: mount: /mnt: wrong fs type")).toBe(fill(server("%s failed: %s"), server("Mount disk"), "mount: /mnt: wrong fs type"));
  });

  it("matches a specific template before a general one", async () => {
    const { i18n, server } = await load(setup);
    for (const key of ["Restart failed: %s", "Sampling failed: %v", "AI cleanup failed: %s"]) {
      expect(i18n.translateMessage(fill(key, "boom"))).toBe(fill(server(key), "boom"));
    }
  });

  it("translates a rejected rule, path or group default whose subject the backend names in a label", async () => {
    const { errorText, server } = await load(setup);
    const rule = { code: "bad_param", message: "Argument error: Rule #3: The rule name cannot exceed 128 characters" };
    expect(errorText.describeError(rule)).toBe(
      fill(server("Argument error: %s"), fill(server("Rule #%d: %w"), 3, fill(server("The rule name cannot exceed %d characters"), 128))),
    );
    const reason = "The path must be an absolute path starting with /";
    const paste = { code: "bad_param", message: `Argument error: The paste upload directory is invalid: ${reason}` };
    expect(errorText.describeError(paste)).toBe(fill(server("Argument error: %s"), fill(server("The paste upload directory is invalid: %w"), server(reason))));
    const missing = "The default credential does not exist. Select one again in the group connection defaults.";
    const group = { code: "bad_param", message: `Argument error: Group "prod": ${missing}` };
    expect(errorText.describeError(group)).toBe(fill(server("Argument error: %s"), fill(server('Group "%s": %w'), "prod", server(missing))));
  });

  it("names a failed target command instead of an internal app error", async () => {
    const { errorText, server, ui } = await load(setup);
    const message = "Running the command on the target failed: docker-context target action failed: dial unix /var/run/docker.sock: connect: no such file or directory";
    const shown = errorText.describeError({ code: "internal", message });
    expect(shown).toBe(fill(server("Running the command on the target failed: %s"), ui("The operation did not succeed. Try again later; if it still fails, check the details")));
    expect(errorText.describeErrorDetail({ code: "internal", message })).toContain("docker.sock");
  });

  it("translates a speech recognition failure the backend wrote", async () => {
    const { server } = await load(setup);
    const { voiceRemoteError } = await import("../../features/voice/voiceSession");
    expect(voiceRemoteError({ code: "timeout", message: "Speech recognition timed out" })).toEqual({ kind: "provider", detail: server("Speech recognition timed out") });
    expect(voiceRemoteError({ code: "internal", message: "read tcp: connection reset by peer" })).toEqual({ kind: "provider", detail: "read tcp: connection reset by peer" });
  });

  it("recognizes a subject that is a single lowercase word unless the template is shaped like a library error", async () => {
    const { i18n, server } = await load(setup);
    expect(i18n.translateMessage("Command ps failed (exit code 1)")).toBe(fill(server("Command %s failed (exit code %d)"), "ps", 1));
    expect(i18n.knownMessage("ids cannot be empty")).toBe(true);
    expect(i18n.translateMessage("ids cannot be empty")).toBe(fill(server("%s cannot be empty"), "ids"));
    expect(i18n.translateMessage("bash runs code from standard input")).toBe(fill(server("%s runs code from standard input"), "bash"));
    for (const raw of ["file does not exist", "read failed: connection reset by peer", "file is empty"]) {
      expect(i18n.knownMessage(raw)).toBe(false);
      expect(i18n.translateMessage(raw)).toBe(raw);
    }
  });

  it("prefers an operation label to a template that opens with a wrapped error", async () => {
    const { i18n, server } = await load(setup);
    const message = "Failed to read SSH sessions: SHA256SUMS is missing a checksum for nexterm.zip";
    expect(i18n.operationLabel(message, "EXPLANATION")).toBe(fill(server("Failed to read %s sessions: %s"), "SSH", "EXPLANATION"));
    expect(i18n.translateMessage(message)).toBe(
      fill(server("Failed to read %s sessions: %s"), "SSH", fill(server("%s is missing a checksum for %s"), "SHA256SUMS", "nexterm.zip")),
    );
  });

  it("translates the advice of a remote desktop failure the backend wrote", async () => {
    const { server } = await load(setup);
    const { describeRdpFailure, describeVncFailure } = await import("../../features/remote/rdpFailure");
    const message = "Unable to connect to the remote desktop";
    expect(describeRdpFailure({ protocol: "rdp", stage: "connect", message }).advice).toBe(server(message));
    expect(describeVncFailure({ protocol: "vnc", stage: "connect", message }).advice).toBe(server(message));
  });
});

describe.each(LOCALES)("AI tool refusals in $locale", (setup) => {
  it("recognizes the refusal text the backend writes, and the Chinese text of older backends", async () => {
    const { server } = await load(setup);
    const { blockedOutcome } = await import("../../features/ai/panel/aiConfirmLabels");
    const reason = "Read-only permission mode forbids this operation";
    expect(blockedOutcome(`Denied by permission policy: ${reason}`)).toEqual({ by: "policy", reason: server(reason) });
    expect(blockedOutcome("The user rejected this operation")).toEqual({ by: "user", reason: "" });
    expect(blockedOutcome("权限策略已拒绝: 只读权限模式禁止此操作")).toEqual({ by: "policy", reason: "只读权限模式禁止此操作" });
    expect(blockedOutcome("用户拒绝了此操作")).toEqual({ by: "user", reason: "" });
    expect(blockedOutcome("exit status 1")).toBeNull();
  });
});

describe.each(LOCALES)("text the interface wrote in $locale", (setup) => {
  it("stays readable when it comes back as an error message, and raw text never does", async () => {
    const { errorText, i18n, ui } = await load(setup);
    const own = errorText.ownError(i18n.t("Loading the remote desktop component timed out"));
    expect(errorText.describeError({ code: "internal", message: own.message })).toBe(own.message);
    // A raw message shown once as it is must not count as the interface's own text later.
    expect(errorText.describeError(new Error("SQLITE_BUSY database is locked"))).toBe("SQLITE_BUSY database is locked");
    expect(errorText.describeError({ code: "db", message: "SQLITE_BUSY database is locked" })).toBe(
      ui("Reading or writing local data failed. Try again; if it still fails, restart the app."),
    );
  });
});

describe("wording checks without a server catalog", () => {
  it("recognize backend messages from the raw text", async () => {
    vi.resetModules();
    const i18n = await import("../../i18n");
    i18n.applyLocale("zh-CN", zhUi as Catalog, {});
    const { isStaleInteractionError } = await import("../../features/ai/panel/aiSidebarShared");
    expect(isStaleInteractionError({ code: "not_found", message: "AI task does not exist or has ended" })).toBe(true);
    expect(isStaleInteractionError({ code: "not_found", message: "something else" })).toBe(false);
  });
});

describe("counts split into one key per number", () => {
  it("read in Simplified Chinese as the single sentences did", async () => {
    const { i18n } = await load(LOCALES[1]);
    const { joinStats } = await import("../../ui/listText");
    const { t } = i18n;
    expect(joinStats([t("{count} hosts selected", { count: 3 }), t("{count} keys", { count: 2 })])).toBe("已选 3 台主机 · 2 个密钥");
    expect(joinStats([t("{count} characters", { count: 120 }), t("{count} tools", { count: 4 })])).toBe("120 字 · 4 个工具");
    expect(joinStats([t("{count} groups", { count: 2 }), t("{count} failed targets", { count: 1 })])).toBe("2 组 · 1 个失败目标");
    expect(
      joinStats([t("{count} local forwards", { count: 1 }), t("{count} remote forwards", { count: 0 }), t("{count} SOCKS5 proxies", { count: 2 }), t("refreshes every 5s")]),
    ).toBe("1 条本地转发 · 0 条远程转发 · 2 条 SOCKS5 代理 · 每 5 秒自动刷新");
    expect(t("Added {queued} downloads to {root}; {skipped}", { queued: 3, root: "/srv", skipped: t("{count} items skipped", { count: 2 }) })).toBe(
      "已加入 3 个下载任务到 /srv，2 项已跳过",
    );
  });

  it("use the singular for one item in English", async () => {
    const { i18n } = await load(LOCALES[0]);
    const { t } = i18n;
    expect(t("Import complete · {hosts} / {keys}", { hosts: t("{count} hosts added", { count: 1 }), keys: t("{count} keys added", { count: 2 }) })).toBe(
      "Import complete · 1 host added / 2 keys added",
    );
    expect(t("Added {queued} downloads to {root}; {skipped}", { queued: 1, root: "/srv", skipped: t("{count} items skipped", { count: 1 }) })).toBe(
      "Added 1 download to /srv; 1 item skipped",
    );
  });
});
