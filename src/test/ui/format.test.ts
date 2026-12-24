import { afterEach, describe, expect, it, vi } from "vitest";
import { applyLocale, ENGLISH_UI, formatDateTime } from "../../i18n";
import { formatBytes, formatClock, formatListTime, formatTime, formatTimestamp } from "../../ui/format";
import {
  formatBytes as fleetFormatBytes,
  formatTime as fleetFormatTime,
} from "../../features/fleet/format";

describe("formatTime", () => {
  it("returns the never placeholder for 0", () => {
    expect(formatTime(0)).toBe("Never");
  });

  it("shows date and time to the minute", () => {
    expect(plain(formatTime(new Date(2026, 0, 2, 3, 4).getTime()))).toBe("Jan 2, 2026, 3:04 AM");
  });
});

// ICU versions differ in the kind of space before AM and PM.
const plain = (text: string) => text.replace(/\s/g, " ");

describe("times in the interface language", () => {
  const at = new Date(2026, 11, 31, 23, 5, 9).getTime();
  afterEach(() => applyLocale("en", ENGLISH_UI, {}));

  it("follow the language chosen in the app, not the system", () => {
    expect(plain(formatTimestamp(at))).toBe("Dec 31, 2026, 11:05:09 PM");
    expect(formatClock(at)).toBe("23:05:09");
    applyLocale("de", {}, {});
    expect(formatTime(at)).toBe("31.12.2026, 23:05");
    expect(formatTimestamp(at)).toBe("31.12.2026, 23:05:09");
    applyLocale("zh-CN", {}, {});
    expect(formatTime(at)).toBe("2026年12月31日 23:05");
    expect(formatClock(at)).toBe("23:05:09");
  });

  it("keep the time of day two-digit with 24 hours, and lists as wide, in every language", () => {
    const early = new Date(2026, 0, 2, 7, 4, 5).getTime();
    for (const locale of ["en", "de", "es", "fr", "ja", "ko", "ru", "zh-CN", "zh-TW"] as const) {
      applyLocale(locale, locale === "en" ? ENGLISH_UI : {}, {});
      expect(formatClock(early)).toBe("07:04:05");
      expect(formatClock(new Date(2026, 0, 2).getTime())).toBe("00:00:00");
      expect(formatListTime(early)).toMatch(/ 07:04$/);
      expect(formatListTime(early)).toHaveLength(formatListTime(at).length);
      expect(formatListTime(at).length).toBeLessThanOrEqual(19);
    }
  });

  it("build one formatter for many values of the same kind", () => {
    const build = vi.spyOn(Intl, "DateTimeFormat");
    for (let i = 0; i < 500; i++) formatDateTime(at + i, { dateStyle: "long", timeStyle: "long" });
    expect(build.mock.calls.length).toBe(1);
  });

  it("shows a dash for a time that is no date instead of failing", () => {
    expect(formatTimestamp(Number.NaN)).toBe("—");
    expect(formatDateTime(1e20)).toBe("—");
    expect(formatClock(Number.NaN)).toBe("—");
  });
});

describe("formatBytes", () => {
  it("shows a placeholder for invalid input", () => {
    expect(formatBytes(Number.NaN)).toBe("—");
    expect(formatBytes(-1)).toBe("—");
  });

  it("uses 1024-based units with one decimal place", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(1023)).toBe("1023 B");
    expect(formatBytes(1024)).toBe("1.0 KiB");
    expect(formatBytes(1536)).toBe("1.5 KiB");
    expect(formatBytes(150 * 1024)).toBe("150 KiB");
    expect(formatBytes(2 * 1024 * 1024)).toBe("2.0 MiB");
  });
});

describe("fleet/format re-export", () => {
  it("uses the same implementation as ui/format", () => {
    expect(fleetFormatBytes).toBe(formatBytes);
    expect(fleetFormatTime).toBe(formatTime);
  });
});
