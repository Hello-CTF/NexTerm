import { describe, expect, it } from "vitest";
import { downsampleToPcm16, levelOf, pcmToBase64 } from "../../../features/voice/audioCapture";
import { insertAtCaret, replaceInserted } from "../../../features/voice/voiceText";
import { matchKeybinding } from "../../../app/keybindings";

describe("audio conversion", () => {
  it("downsamples 48 kHz to 16 kHz by averaging and clamps to 16-bit", () => {
    const out = downsampleToPcm16(Float32Array.from([1, 1, 1, -1, -1, -1, 0.5, 0.5, 0.5, 2, 2, 2]), 48000);
    expect(Array.from(out)).toEqual([32767, -32768, 16384, 32767]);
  });

  it("keeps 16 kHz input as is and stretches slower input to the right duration", () => {
    expect(downsampleToPcm16(Float32Array.from([0, 0.5]), 16000)).toHaveLength(2);
    expect(downsampleToPcm16(Float32Array.from([0, 0.5]), 8000)).toHaveLength(4);
  });

  it("encodes PCM as little-endian base64", () => {
    expect(pcmToBase64(Int16Array.from([1, -2]))).toBe(btoa(String.fromCharCode(1, 0, 0xfe, 0xff)));
  });

  it("measures silence as zero", () => {
    expect(levelOf(new Float32Array(128))).toBe(0);
  });
});

describe("composer insertion", () => {
  it("inserts at the caret with a space only between Latin words", () => {
    expect(insertAtCaret("fix the", 7, "login bug")).toEqual({ value: "fix the login bug", caret: 17 });
    expect(insertAtCaret("修复", 2, "登录问题")).toEqual({ value: "修复登录问题", caret: 6 });
    expect(insertAtCaret("", 0, "hello")).toEqual({ value: "hello", caret: 5 });
    expect(insertAtCaret("a  b", 2, "x").value).toBe("a x b");
  });

  it("swaps the inserted version in place and leaves user edits alone", () => {
    expect(replaceInserted("ask: um fix it", "um fix it", "Fix it.")).toBe("ask: Fix it.");
    expect(replaceInserted("rewritten by hand", "um fix it", "Fix it.")).toBeNull();
  });
});

describe("voice shortcut", () => {
  const voiceChord = (event: Parameters<typeof matchKeybinding>[0]) => matchKeybinding(event, "voiceInput");
  const base = { code: "Space", key: " ", ctrlKey: false, metaKey: false, shiftKey: true, altKey: false };
  it("needs the primary modifier and Shift, and nothing else", () => {
    const primary = voiceChord({ ...base, ctrlKey: true }) || voiceChord({ ...base, metaKey: true });
    expect(primary).toBe(true);
    expect(voiceChord({ ...base, ctrlKey: true, metaKey: true })).toBe(false);
    expect(voiceChord({ ...base, ctrlKey: true, altKey: true })).toBe(false);
    expect(voiceChord({ ...base, ctrlKey: true, shiftKey: false })).toBe(false);
  });
});
