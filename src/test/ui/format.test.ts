import { afterEach, describe, expect, it } from "vitest";
import { applyLocale, ENGLISH_UI, formatDateTime } from "../../i18n";
import { formatBytes, formatClock, formatTime, formatTimestamp } from "../../ui/format";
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
    expect(plain(formatClock(at))).toBe("11:05:09 PM");
    applyLocale("de", {}, {});
    expect(formatTime(at)).toBe("31.12.2026, 23:05");
    expect(formatTimestamp(at)).toBe("31.12.2026, 23:05:09");
    applyLocale("zh-CN", {}, {});
    expect(formatTime(at)).toBe("2026年12月31日 23:05");
    expect(formatClock(at)).toBe("23:05:09");
  });

  it("shows a dash for a time that is no date instead of failing", () => {
    expect(formatTimestamp(Number.NaN)).toBe("—");
    expect(formatDateTime(1e20)).toBe("—");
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
