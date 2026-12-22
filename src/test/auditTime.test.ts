import { describe, expect, it } from "vitest";
import { formatDateTime } from "../i18n";
import { auditTime, formatDuration } from "../features/settings/auditTime";

const NOW = new Date(2026, 5, 10, 15, 30).getTime();
const at = (d: number, h: number, m: number) => new Date(2026, 5, d, h, m).getTime();

describe("auditTime", () => {
  it("reads recent records relatively and keeps the full time in the title", () => {
    expect(auditTime(NOW - 20_000, NOW).text).toBe("Just now");
    expect(auditTime(NOW - 3 * 60_000, NOW).text).toBe("3 min ago");
    expect(auditTime(at(10, 12, 10), NOW).text).toBe("3 hr ago");
    expect(auditTime(NOW, NOW).title).toBe(formatDateTime(NOW, { dateStyle: "medium", timeStyle: "medium" }));
  });

  it("shows yesterday with its clock time, then the weekday, then the date", () => {
    const yesterday = at(9, 14, 2);
    expect(auditTime(yesterday, NOW).text).toBe(`Yesterday ${formatDateTime(yesterday, { hour: "2-digit", minute: "2-digit" })}`);
    const earlier = at(6, 9, 0);
    expect(auditTime(earlier, NOW).text).toBe(formatDateTime(earlier, { weekday: "short", hour: "2-digit", minute: "2-digit" }));
    const old = at(1, 9, 0);
    expect(auditTime(old, NOW).text).toBe(formatDateTime(old, { dateStyle: "medium", timeStyle: "short" }));
  });

  it("keeps a time from the future absolute", () => {
    const future = NOW + 10 * 60_000;
    expect(auditTime(future, NOW).text).toBe(formatDateTime(future, { dateStyle: "medium", timeStyle: "short" }));
  });
});

describe("formatDuration", () => {
  it("switches units as the duration grows", () => {
    expect(formatDuration(15)).toBe("15ms");
    expect(formatDuration(1500)).toBe("1.5s");
    expect(formatDuration(42_000)).toBe("42s");
    expect(formatDuration(65_000)).toBe("1m 5s");
    expect(formatDuration(120_000)).toBe("2m");
    expect(formatDuration(86_400_000)).toBe("24h");
    expect(formatDuration(5_400_000)).toBe("1h 30m");
  });
});
