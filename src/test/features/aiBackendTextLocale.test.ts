import { afterEach, describe, expect, it } from "vitest";
import { applyLocale, ENGLISH_UI } from "../../i18n";
import zhServerCatalog from "../../i18n/locales/zh-CN/server.json";
import { permanentScopeText, statusText } from "../../features/ai/panel/aiSidebarShared";
import { cleanupNoteMessage } from "../../features/voice/voiceMessages";
import type { ConfirmItem } from "../../features/ai/conversation";

const zhServer = zhServerCatalog as Record<string, string>;

afterEach(() => applyLocale("en", ENGLISH_UI, {}));

describe("backend text shown outside errors", () => {
  it("translates the permanent scope of a confirmation card", () => {
    applyLocale("zh-CN", ENGLISH_UI, zhServer);
    const card = { permanentScope: "Modify files under /etc" } as ConfirmItem;
    expect(permanentScopeText(card)).toContain("修改 /etc 下的文件");
  });

  it("translates the takeover pause reason", () => {
    applyLocale("zh-CN", ENGLISH_UI, zhServer);
    expect(statusText({ phase: "paused", detail: "Paused by user" })).toContain(zhServer["Paused by user"]);
  });

  it("translates a failed cleanup note", () => {
    applyLocale("zh-CN", ENGLISH_UI, zhServer);
    expect(cleanupNoteMessage("Matches a custom dangerous rule")).toContain(zhServer["Matches a custom dangerous rule"]);
  });
});
