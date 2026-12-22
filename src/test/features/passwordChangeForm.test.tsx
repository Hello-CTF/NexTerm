/** @vitest-environment jsdom */
import { afterEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, flush, mount, setInputValue, type MountedView } from "./reactTestUtils";
import { PasswordChangeForm } from "../../ui/PasswordChangeForm";
import { buttonWithText, passwordField } from "./passwordFormTestUtils";

let view: MountedView | undefined;

afterEach(() => {
  view?.unmount();
  view = undefined;
});

function check(label: string): string | null | undefined {
  return view!.container.querySelector(`li[aria-label^="${label}"]`)?.getAttribute("aria-label");
}

describe("PasswordChangeForm", () => {
  it("turns each rule green as it holds and only then enables submit", async () => {
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    view = mount(createElement(PasswordChangeForm, { requireCurrent: true, submitLabel: "Confirm change", onSubmit, onCancel: vi.fn() }));
    const submit = () => buttonWithText(view!.container, "Confirm change")!;
    expect(submit().disabled).toBe(true);
    expect(check("At least 8 characters")).toContain("Not met");

    setInputValue(passwordField(view.container, "Current password")!, "old-pass");
    setInputValue(passwordField(view.container, "New password")!, "short");
    await flush();
    expect(check("At least 8 characters")).toContain("Not met");

    setInputValue(passwordField(view.container, "New password")!, "long-enough-1");
    setInputValue(passwordField(view.container, "Confirm new password")!, "long-enough-2");
    await flush();
    expect(check("At least 8 characters")).toContain("Met");
    expect(check("The two entries do not match")).toContain("Not met");
    expect(passwordField(view.container, "Confirm new password")!.getAttribute("aria-invalid")).toBe("true");
    expect(submit().disabled).toBe(true);

    setInputValue(passwordField(view.container, "Confirm new password")!, "long-enough-1");
    await flush();
    expect(check("The two entries match")).toContain("Met");
    expect(submit().disabled).toBe(false);
    click(submit());
    await flush();
    expect(onSubmit).toHaveBeenCalledWith("old-pass", "long-enough-1");
  });

  it("shows a thrown error inline and keeps the form", async () => {
    const onSubmit = vi.fn().mockRejectedValue(new Error("当前密码不正确"));
    view = mount(createElement(PasswordChangeForm, { requireCurrent: true, submitLabel: "Confirm change", onSubmit, onCancel: vi.fn() }));
    setInputValue(passwordField(view.container, "Current password")!, "wrong");
    setInputValue(passwordField(view.container, "New password")!, "long-enough-1");
    setInputValue(passwordField(view.container, "Confirm new password")!, "long-enough-1");
    await flush();
    click(buttonWithText(view.container, "Confirm change")!);
    await flush();
    await flush();
    expect(view.container.querySelector('[role="alert"]')?.textContent).toContain("当前密码不正确");
  });

  it("reveals each field with its own toggle", async () => {
    view = mount(createElement(PasswordChangeForm, { requireCurrent: false, submitLabel: "Set password", onSubmit: vi.fn(), onCancel: vi.fn() }));
    expect(passwordField(view.container, "Current password")).toBeNull();
    const next = passwordField(view.container, "New password")!;
    const confirm = passwordField(view.container, "Confirm new password")!;
    expect(next.type).toBe("password");
    expect(confirm.type).toBe("password");
    click(next.parentElement!.querySelector<HTMLButtonElement>('button[aria-label="Show password"]')!);
    await flush();
    expect(next.type).toBe("text");
    expect(confirm.type).toBe("password");
    click(confirm.parentElement!.querySelector<HTMLButtonElement>('button[aria-label="Show password"]')!);
    await flush();
    expect(confirm.type).toBe("text");
    expect(next.parentElement!.querySelector('button[aria-label="Hide password"]')).not.toBeNull();
  });
});
