import { readdirSync, readFileSync } from "node:fs";
import { afterEach, describe, expect, it, vi } from "vitest";
import { applyEnglish } from "./english";
import { applyLocale, formatDateTime, formatNumber, getLocale, initI18n, setLocale, t, translateMessage } from "../i18n";
import englishServer from "../i18n/locales/en/server.json";
import { compileServerCatalog, matchServer, translateServer } from "../i18n/server";
import { matchLocale, resolveLocale, systemLocale } from "../i18n/locales";

afterEach(() => applyEnglish());

describe("locale detection", () => {
  it("maps language tags to the supported languages", () => {
    expect(matchLocale("zh-CN")).toBe("zh-CN");
    expect(matchLocale("zh")).toBe("zh-CN");
    expect(matchLocale("zh-Hans-SG")).toBe("zh-CN");
    expect(matchLocale("zh-TW")).toBe("zh-TW");
    expect(matchLocale("zh-HK")).toBe("zh-TW");
    expect(matchLocale("zh-Hant")).toBe("zh-TW");
    expect(matchLocale("en-GB")).toBe("en");
    expect(matchLocale("ja_JP")).toBe("ja");
    expect(matchLocale("pt-BR")).toBeNull();
    expect(matchLocale("")).toBeNull();
  });

  it("takes the first supported system language, English for an unsupported one", () => {
    expect(systemLocale(["pt-BR", "de-AT", "en"])).toBe("de");
    expect(systemLocale(["pt-BR", "zh-CN"])).toBe("zh-CN");
    expect(systemLocale(["pt-BR"])).toBe("en");
    expect(systemLocale([])).toBe("en");
  });

  it("runs tests in the source language", () => {
    expect(resolveLocale()).toBe("en");
  });
});

describe("t", () => {
  it("shows the source text and fills placeholders without a catalog", () => {
    expect(t("Save")).toBe("Save");
    expect(t("{count} hosts, {name} online", { count: 3, name: "web" })).toBe("3 hosts, web online");
    expect(t("Missing {value}")).toBe("Missing {value}");
  });

  it("uses the catalog and the language's plural forms", () => {
    applyLocale("de", { Save: "Speichern", "{count} hosts": { one: "{count} Host", other: "{count} Hosts" } }, {});
    expect(getLocale()).toBe("de");
    expect(t("Save")).toBe("Speichern");
    expect(t("{count} hosts", { count: 1 })).toBe("1 Host");
    expect(t("{count} hosts", { count: 4 })).toBe("4 Hosts");
    expect(t("Untranslated")).toBe("Untranslated");
  });

  it("gives English plural forms from the partial English catalog", () => {
    applyLocale("en", { "{count} hosts": { one: "{count} host", other: "{count} hosts" } }, {});
    expect(t("{count} hosts", { count: 1 })).toBe("1 host");
    expect(t("{count} hosts", { count: 2 })).toBe("2 hosts");
  });

  it("chooses plural forms by the first numeric parameter when there is no count", () => {
    applyLocale("en", { "Restored {successCount} workspaces": { one: "Restored {successCount} workspace", other: "Restored {successCount} workspaces" } }, {});
    expect(t("Restored {successCount} workspaces", { successCount: 1 })).toBe("Restored 1 workspace");
    expect(t("Restored {successCount} workspaces", { successCount: 3 })).toBe("Restored 3 workspaces");
  });

  it("formats numbers for the interface language", () => {
    applyLocale("de", {}, {});
    expect(formatNumber(1234.5)).toBe("1.234,5");
  });
});

describe("translateMessage", () => {
  const zhCN = {
    Disconnected: "连接已断开",
    "Could not connect to %s: %v": "连接 %s 失败: %v",
    "Command %d did not run": "第 %d 条命令未执行",
    "Permission denied": "权限不足",
  };
  const de = {
    Disconnected: "Getrennt",
    "Could not connect to %s: %v": "Verbindung zu %s fehlgeschlagen: %v",
    "Permission denied": "Zugriff verweigert",
  };

  it("leaves text alone in the source language", () => {
    expect(translateMessage("Disconnected")).toBe("Disconnected");
  });

  it("renders backend messages in Simplified Chinese, exact, with arguments and with a wrapped error", () => {
    applyLocale("zh-CN", {}, zhCN);
    expect(translateMessage("Disconnected")).toBe("连接已断开");
    expect(translateMessage("Command 12 did not run")).toBe("第 12 条命令未执行");
    expect(translateMessage("Could not connect to web-01: Permission denied")).toBe("连接 web-01 失败: 权限不足");
    expect(translateMessage("Could not connect to web-01: dial tcp: refused")).toBe("连接 web-01 失败: dial tcp: refused");
    expect(translateMessage("An unknown message")).toBe("An unknown message");
  });

  it("renders backend messages in another language", () => {
    applyLocale("de", {}, de);
    expect(translateMessage("Disconnected")).toBe("Getrennt");
    expect(translateMessage("Could not connect to web-01: Permission denied")).toBe("Verbindung zu web-01 fehlgeschlagen: Zugriff verweigert");
  });

  it("does not match arbitrary text against a template with too little literal text", () => {
    const catalog = { "%s: %v": "%s：%v", "%s (%s)": "%s（%s）", "Permission denied": "权限不足" };
    applyLocale("zh-CN", {}, catalog);
    expect(translateMessage("open /tmp/x: Permission denied")).toBe("open /tmp/x: Permission denied");
    expect(translateMessage("dial tcp 10.0.0.1:22 (timeout)")).toBe("dial tcp 10.0.0.1:22 (timeout)");
    expect(translateMessage("Permission denied")).toBe("权限不足");
  });

  it("matches interface text that arrives as a message", () => {
    applyLocale("zh-CN", { "Operation canceled": "操作已取消" }, {});
    expect(translateMessage("Operation canceled")).toBe("操作已取消");
  });
});

describe("loading and choosing a language", () => {
  it("loads a language's catalogs and returns to the source language", async () => {
    await initI18n("zh-CN");
    expect(getLocale()).toBe("zh-CN");
    expect(t("Save")).toBe("保存");
    expect(translateMessage("The credential vault is locked; unlock it first")).toMatch(/[一-鿿]/);
    await initI18n("en");
    expect(getLocale()).toBe("en");
    expect(t("Save")).toBe("Save");
    expect(t("{length} hosts", { length: 1 })).toBe("1 host");
  });

  it("keeps the product terms of Simplified Chinese", async () => {
    await initI18n("zh-CN");
    const ui = JSON.parse(readFileSync(new URL("../i18n/locales/zh-CN/ui.json", import.meta.url), "utf8")) as Record<string, string>;
    const values = Object.values(ui).join("\n");
    expect(values).toContain("持久终端");
    expect(values).toContain("临时终端");
    await initI18n("en");
  });

  it("keeps revoke and undo apart", async () => {
    await initI18n("zh-CN");
    expect(t("Revoke link")).toBe("撤销链接");
    expect(t("Revoke")).toBe("撤销");
    expect(t("Undo")).not.toBe(t("Revoke"));
    await initI18n("en");
  });

  it("loads every language's catalogs", async () => {
    for (const locale of ["zh-CN", "zh-TW", "ja", "ko", "de", "fr", "es", "ru"] as const) {
      await initI18n(locale);
      expect(getLocale()).toBe(locale);
      expect(t("Settings")).not.toBe("Settings");
    }
  });

  it("saves the choice and reloads, or clears it to follow the system", () => {
    const store = new Map<string, string>();
    const reload = vi.fn();
    vi.stubGlobal("localStorage", {
      getItem: (key: string) => store.get(key) ?? null,
      setItem: (key: string, value: string) => store.set(key, value),
      removeItem: (key: string) => store.delete(key),
    });
    vi.stubGlobal("location", { reload });
    setLocale("ja");
    expect(store.get("nexterm.locale")).toBe("ja");
    setLocale(null);
    expect(store.has("nexterm.locale")).toBe(false);
    expect(reload).toHaveBeenCalledTimes(2);
  });

  it("formats dates for the interface language", () => {
    applyLocale("en", {}, {});
    expect(formatDateTime(Date.UTC(2026, 0, 2), { timeZone: "UTC", month: "long" })).toBe("January");
  });
});

describe("plural forms", () => {
  it("count with the placeholder in front of the counted noun, whichever parameter comes first", () => {
    applyEnglish();
    expect(t("Reconnecting (attempt {attempt}, retrying in {seconds} seconds)", { attempt: 3, seconds: 1 })).toBe("Reconnecting (attempt 3, retrying in 1 second)");
    expect(t("Reconnecting (attempt {attempt}, retrying in {seconds} seconds)", { attempt: 1, seconds: 4 })).toBe("Reconnecting (attempt 1, retrying in 4 seconds)");
    expect(t("{done} / {total} records", { done: 0, total: 1 })).toBe("0 / 1 record");
  });
});

describe("server catalog matching", () => {
  const VERB = /%(?:\[\d+\])?[-+# 0]*\d*(?:\.\d+)?[sdvqwxXfgtT]/g;
  const english = compileServerCatalog(englishServer as Record<string, string>);

  it("matches every backend message to its own template rather than a more general one", () => {
    // %s, %v and %w print a string or an error the same way, so templates that differ only there are one message.
    const same = (key: string) => key.replace(/%[vw]/g, "%s");
    const wrong: string[] = [];
    for (const key of Object.keys(englishServer)) {
      if (!VERB.test(key)) continue;
      VERB.lastIndex = 0;
      let next = 0;
      const text = key.replace(VERB, (verb) => (verb.endsWith("d") ? String(7 + next++) : `alpha (beta) gamma${next++}`)).replaceAll("%%", "%");
      const found = matchServer(english, text);
      if (found && "template" in found && same(found.template.target) !== same(key)) wrong.push(`${key} => ${found.template.target}`);
    }
    expect(wrong).toEqual([]);
  });

  it("does not read a library error chain as the subject of a backend message", () => {
    expect(matchServer(english, "ssh: handshake failed: ssh: unable to authenticate")).toBeNull();
    expect(matchServer(english, "open /x: file does not exist")).toBeNull();
    expect(matchServer(english, "Credential does not exist")).not.toBeNull();
  });
});

describe("server catalog argument order", () => {
  const root = new URL("../i18n/locales/", import.meta.url);
  const VERB = /%(?:\[\d+\])?[-+# 0]*\d*(?:\.\d+)?[sdvqwxXfgtT]/g;
  const catalogs = readdirSync(root, { withFileTypes: true })
    .filter((entry) => entry.isDirectory() && entry.name !== "en")
    .map((entry) => [entry.name, JSON.parse(readFileSync(new URL(`${entry.name}/server.json`, root), "utf8")) as Record<string, string>] as const);
  const catalogOf = (locale: string) => compileServerCatalog(catalogs.find(([name]) => name === locale)![1]);

  it("renders the default-template notice in Simplified Chinese", () => {
    expect(translateServer(catalogOf("zh-CN"), 'In /tmp/MobaXterm.ini, "Default" is the default template for new sessions and is not imported as a host')).toBe(
      '/tmp/MobaXterm.ini 中的 "Default" 是新会话的默认模板，不作为主机导入',
    );
  });

  it("puts reordered checksum file names back in their places in Spanish", () => {
    const es = catalogOf("es");
    expect(translateServer(es, "SHA256SUMS is missing a checksum for nexterm.deb")).toBe("Falta la suma de verificación de nexterm.deb en SHA256SUMS");
  });

  it("never reuses unindexed verbs in a different order than the English source", () => {
    const bad: string[] = [];
    for (const [locale, catalog] of catalogs) {
      for (const [source, target] of Object.entries(catalog)) {
        const sourceVerbs = source.match(VERB) ?? [];
        const targetVerbs = target.match(VERB) ?? [];
        if (sourceVerbs.some((verb) => verb.includes("["))) bad.push(`${locale}: indexed source ${source}`);
        if (sourceVerbs.length < 2 || targetVerbs.every((verb) => verb.includes("["))) continue;
        const kinds = (verbs: string[]) => verbs.map((verb) => verb.at(-1)).join("");
        if (targetVerbs.some((verb) => verb.includes("[")) || kinds(sourceVerbs) !== kinds(targetVerbs)) bad.push(`${locale}: ${source}`);
      }
    }
    expect(bad).toEqual([]);
  });
});
