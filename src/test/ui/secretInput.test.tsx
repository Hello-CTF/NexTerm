/** @vitest-environment jsdom */

import { createElement, useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { SecretInput, isMaskedSecret, replaceMaskedSecret } from "../../ui/SecretInput";
import { dictationField } from "../../features/voice/voiceField";
import { click, mount, setInputValue, type MountedView } from "../features/reactTestUtils";

const MASK = "••••••••••••";
let mounted: MountedView | undefined;

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function Controlled({ initial, onValue }: { initial: string; onValue?: (value: string) => void }) {
  const [value, setValue] = useState(initial);
  return createElement(SecretInput, {
    "aria-label": "Secret",
    value,
    onChange: (next: string) => {
      setValue(next);
      onValue?.(next);
    },
  });
}

function parts(container: HTMLElement) {
  const input = container.querySelector<HTMLInputElement>('input[aria-label="Secret"]');
  const toggle = container.querySelector<HTMLButtonElement>("button[aria-pressed]");
  if (!input || !toggle) throw new Error("secret input not rendered");
  return { input, toggle };
}

describe("SecretInput", () => {
  it("hides a typed secret until the eye button shows it", () => {
    const onValue = vi.fn();
    mounted = mount(createElement(Controlled, { initial: "", onValue }));
    const { input, toggle } = parts(mounted.container);
    expect(input.type).toBe("password");
    setInputValue(input, "sk-test");
    expect(onValue).toHaveBeenLastCalledWith("sk-test");
    click(toggle);
    expect(input.type).toBe("text");
    expect(toggle.getAttribute("aria-pressed")).toBe("true");
    click(toggle);
    expect(input.type).toBe("password");
  });

  it("keeps a stored mask hidden and lets it be replaced", () => {
    mounted = mount(createElement(Controlled, { initial: "••••••••••••" }));
    const { input, toggle } = parts(mounted.container);
    expect(toggle.disabled).toBe(true);
    expect(input.type).toBe("password");
    setInputValue(input, "••••••••••••new-key");
    expect(parts(mounted.container).input.value).toBe("new-key");
    expect(parts(mounted.container).toggle.disabled).toBe(false);
  });

  it.each(["*abc", "...*x", "•a"])("stores %s exactly as typed, one key at a time", (secret) => {
    const onValue = vi.fn();
    mounted = mount(createElement(Controlled, { initial: "", onValue }));
    for (let end = 1; end <= secret.length; end++) setInputValue(parts(mounted.container).input, secret.slice(0, end));
    expect(onValue).toHaveBeenLastCalledWith(secret);
  });

  it("recognizes backend masks only", () => {
    expect(isMaskedSecret(MASK)).toBe(true);
    expect(isMaskedSecret("****")).toBe(false);
    expect(isMaskedSecret("*")).toBe(false);
    expect(isMaskedSecret("••••")).toBe(false);
    expect(isMaskedSecret("")).toBe(false);
    expect(isMaskedSecret("sk-•••")).toBe(false);
  });
});

describe("replaceMaskedSecret", () => {
  it("drops the mask characters from an edit of a stored mask", () => {
    expect(replaceMaskedSecret(MASK, `${MASK}sk-new`)).toBe("sk-new");
    expect(replaceMaskedSecret(MASK, MASK.slice(1))).toBe("");
    expect(replaceMaskedSecret(MASK, MASK)).toBe(MASK);
    expect(replaceMaskedSecret(MASK, "ab*cd")).toBe("ab*cd");
    expect(replaceMaskedSecret("sk-old", "sk-old•")).toBe("sk-old•");
  });

  it("is never a voice input target, hidden or revealed", () => {
    mounted = mount(createElement(Controlled, { initial: "s3cret" }));
    const input = mounted.container.querySelector("input")!;
    expect(dictationField(input)).toBeNull();
    click(mounted.container.querySelector("button")!);
    expect(input.type).toBe("text");
    expect(dictationField(input)).toBeNull();
  });
});
