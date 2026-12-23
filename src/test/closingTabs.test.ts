import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { forgetTabClosing, tabIsClosing, whileClosingTab } from "../ipc/closingTabs";

beforeEach(() => { vi.useFakeTimers(); });
afterEach(() => {
  forgetTabClosing("k");
  vi.useRealTimers();
});

it("marks a tab during its close and shortly after, not for good", async () => {
  const retry = vi.fn();
  expect(tabIsClosing("k", retry)).toBe(false);
  await whileClosingTab("k", async () => { expect(tabIsClosing("k", retry)).toBe(true); });
  expect(tabIsClosing("k", retry)).toBe(true);
  await vi.advanceTimersByTimeAsync(60_000);
  expect(tabIsClosing("k", retry)).toBe(false);
  expect(retry).not.toHaveBeenCalled();
});

it("forgets the mark when the tab is opened again", async () => {
  await whileClosingTab("k", async () => undefined);
  forgetTabClosing("k");
  expect(tabIsClosing("k", vi.fn())).toBe(false);
});

it("brings back a stream that ended during a failed close", async () => {
  const retry = vi.fn();
  const failure = new Error("refused");
  await expect(whileClosingTab("k", async () => {
    tabIsClosing("k", retry);
    throw failure;
  })).rejects.toBe(failure);
  await vi.advanceTimersByTimeAsync(0);
  expect(retry).toHaveBeenCalledTimes(1);
  expect(tabIsClosing("k", retry)).toBe(false);
});

it("stays marked when a failed kill is followed by a detach at once", async () => {
  const retry = vi.fn();
  await whileClosingTab("k", async () => {
    tabIsClosing("k", retry);
    throw new Error("timeout");
  }).catch(() => whileClosingTab("k", async () => undefined));
  await vi.advanceTimersByTimeAsync(0);
  expect(tabIsClosing("k", vi.fn())).toBe(true);
  expect(retry).not.toHaveBeenCalled();
});

it("brings a stream back after a failed close although another view attached the tab meanwhile", async () => {
  const retry = vi.fn();
  await whileClosingTab("k", async () => {
    tabIsClosing("k", retry);
    forgetTabClosing("k");
    throw new Error("refused");
  }).catch(() => undefined);
  await vi.advanceTimersByTimeAsync(0);
  expect(retry).toHaveBeenCalledTimes(1);
});

it("does not wait for a close that is never answered", async () => {
  const retry = vi.fn();
  void whileClosingTab("k", () => new Promise(() => undefined));
  expect(tabIsClosing("k", retry)).toBe(true);
  await vi.advanceTimersByTimeAsync(5 * 60_000);
  expect(retry).toHaveBeenCalledTimes(1);
  expect(tabIsClosing("k", retry)).toBe(false);
});
