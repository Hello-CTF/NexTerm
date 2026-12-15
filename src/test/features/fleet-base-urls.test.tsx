/** @vitest-environment jsdom */
// FLEET149 enrollment URLs: client-side validation aligns with the server-side normalizeBaseURL rules;
// super-admin ordered edits (add/remove/move up/down) are saved via PUT /fleet/base-urls, subject to the server-normalized response.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { click, deferred, flush, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "web";
  return { fetch: vi.fn() };
});

import { validateBaseURL, MAX_BASE_URLS } from "../../features/fleet/baseUrlValidation";
import { BaseUrlsSection } from "../../features/fleet/BaseUrlsSection";

interface RecordedCall {
  url: string;
  method: string;
  body?: unknown;
}

function routePut(response?: { base_urls: { url: string; insecure?: boolean }[] }): RecordedCall[] {
  const calls: RecordedCall[] = [];
  mocks.fetch.mockImplementation(async (url: string, init: RequestInit) => {
    const u = String(url);
    const method = init.method ?? "GET";
    const body = init.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ url: u, method, ...(body === undefined ? {} : { body }) });
    return {
      ok: true,
      status: 200,
      text: async () => JSON.stringify(response ?? body),
    };
  });
  vi.stubGlobal("fetch", mocks.fetch);
  return calls;
}

let mounted: MountedView | undefined;

async function expandSection(label: "Expand to edit" | "Expand" = "Expand to edit"): Promise<void> {
  const button = [...document.querySelectorAll("button")].find(
    (b) => b.textContent?.trim() === label,
  );
  if (!button) throw new Error(`Expand button not found: ${label}`);
  click(button);
  await flush();
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.unstubAllGlobals();
});

describe("validateBaseURL follows server rules", () => {
  it("accepts HTTPS URLs and removes trailing slashes", () => {
    expect(validateBaseURL("https://a.example.com/", false)).toEqual({
      url: "https://a.example.com",
      error: null,
    });
    expect(validateBaseURL("  https://a.example.com/base  ", false)).toEqual({
      url: "https://a.example.com/base",
      error: null,
    });
  });

  it("requires insecure for public cleartext HTTP and allows private or local addresses", () => {
    expect(validateBaseURL("http://nexterm.example.com", false).error).toContain("HTTPS");
    expect(validateBaseURL("http://nexterm.example.com", true).error).toBeNull();
    expect(validateBaseURL("http://192.168.1.8:8080", false).error).toBeNull();
    expect(validateBaseURL("http://localhost:1420", false).error).toBeNull();
    expect(validateBaseURL("http://127.0.0.1", false).error).toBeNull();
  });

  it("rejects invalid schemes, userinfo, query parameters, fragments, empty values, and overlong URLs", () => {
    expect(validateBaseURL("ftp://a.example.com", false).error).toContain("http://");
    expect(validateBaseURL("https://user:pw@a.example.com", false).error).toContain("user info");
    expect(validateBaseURL("https://a.example.com?x=1", false).error).toContain("query parameters");
    expect(validateBaseURL("https://a.example.com#frag", false).error).toContain("a fragment");
    expect(validateBaseURL("   ", false).error).toContain("cannot be empty");
    expect(validateBaseURL(`https://a.example.com/${"x".repeat(2100)}`, false).error).toContain("cannot exceed 2048 characters");
    expect(validateBaseURL("not a url", false).error).toContain("Invalid enrollment address format");
  });
});

describe("BaseUrlsSection superadmin editing", () => {
  const entries = [{ url: "https://a.example.com" }, { url: "https://b.example.com" }];

  it("reorders entries with move buttons, saves the new order with PUT, and uses the server response", async () => {
    const calls = routePut({ base_urls: [{ url: "https://b.example.com" }, { url: "https://a.example.com" }] });
    let saved: { url: string; insecure?: boolean }[] | null = null;
    mounted = mount(
      createElement(BaseUrlsSection, {
        entries,
        isAdmin: true,
        onSaved: (list) => {
          saved = list;
        },
      }),
    );
    await expandSection();
    await flushUntil(() => document.body.textContent?.includes("#2") ?? false);

    const downButton = document.querySelector<HTMLButtonElement>('button[aria-label="Move https://a.example.com down"]');
    expect(downButton).not.toBeNull();
    click(downButton as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("Unsaved changes") ?? false);

    const saveButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Save changes"));
    click(saveButton as HTMLButtonElement);
    await flushUntil(() => saved !== null);

    const put = calls.find((c) => c.method === "PUT");
    expect(put?.url).toBe("/fleet/base-urls");
    expect(put?.body).toEqual({ base_urls: [{ url: "https://b.example.com" }, { url: "https://a.example.com" }] });
    expect(saved).toEqual([{ url: "https://b.example.com" }, { url: "https://a.example.com" }]);
    expect(document.body.textContent).not.toContain("Unsaved changes");
  });

  it("shows inline errors for invalid additions, blocks duplicates, and appends valid addresses", async () => {
    routePut();
    mounted = mount(createElement(BaseUrlsSection, { entries, isAdmin: true, onSaved: () => undefined }));
    await expandSection();
    await flushUntil(() => document.body.textContent?.includes("#2") ?? false);

    const input = document.querySelector<HTMLInputElement>('input[aria-label="New enrollment address"]');
    expect(input).not.toBeNull();

    setInputValue(input as HTMLInputElement, "http://public.example.com");
    const addButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Add");
    click(addButton as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("HTTPS") ?? false);
    expect(document.body.textContent).not.toContain("#3");

    setInputValue(input as HTMLInputElement, "https://a.example.com");
    click(addButton as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("already in the list") ?? false);

    setInputValue(input as HTMLInputElement, "https://c.example.com/");
    click(addButton as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("https://c.example.com") ?? false);
    expect(document.body.textContent).toContain("#3");
  });

  it("disables the add button after reaching the limit", async () => {
    routePut();
    const full = Array.from({ length: MAX_BASE_URLS }, (_, i) => ({ url: `https://h${i}.example.com` }));
    mounted = mount(createElement(BaseUrlsSection, { entries: full, isAdmin: true, onSaved: () => undefined }));
    await expandSection();
    await flushUntil(() => document.body.textContent?.includes(`#${MAX_BASE_URLS}`) ?? false);

    const addButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Add");
    expect((addButton as HTMLButtonElement).disabled).toBe(true);
  });

  it("sends the remaining entries to the server after deleting and saving", async () => {
    const calls = routePut({ base_urls: [{ url: "https://b.example.com" }] });
    let saved: { url: string; insecure?: boolean }[] | null = null;
    mounted = mount(createElement(BaseUrlsSection, {
      entries,
      isAdmin: true,
      onSaved: (list) => {
        saved = list;
      },
    }));
    await expandSection();
    await flushUntil(() => document.body.textContent?.includes("#2") ?? false);

    const removeButton = document.querySelector<HTMLButtonElement>('button[aria-label="Delete https://a.example.com"]');
    click(removeButton as HTMLButtonElement);
    const saveButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Save changes"));
    await flushUntil(() => !(saveButton as HTMLButtonElement).disabled);
    click(saveButton as HTMLButtonElement);
    await flushUntil(() => saved !== null);

    expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ base_urls: [{ url: "https://b.example.com" }] });
  });
});

describe("BaseUrlsSection read-only regular users", () => {
  it("omits inputs and action buttons and explains that only superadmins can edit", async () => {
    mounted = mount(
      createElement(BaseUrlsSection, { entries: [{ url: "https://a.example.com" }], isAdmin: false, onSaved: () => undefined }),
    );
    await flushUntil(() => document.body.textContent?.includes("1 address ·") ?? false);
    expect(document.body.textContent).not.toContain("#1");

    await expandSection("Expand");
    await flushUntil(() => document.body.textContent?.includes("#1") ?? false);
    expect(document.querySelector('input[aria-label="New enrollment address"]')).toBeNull();
    expect(document.querySelector('button[aria-label="Move https://a.example.com up"]')).toBeNull();
    expect(document.body.textContent).toContain("Only a super administrator can change this.");
  });
});

describe("BaseUrlsSection collapsed by default", () => {
  it("renders only the summary row by default and shows the list and editor after expansion", async () => {
    mounted = mount(
      createElement(BaseUrlsSection, {
        entries: [{ url: "https://a.example.com" }, { url: "https://b.example.com" }],
        isAdmin: true,
        onSaved: () => undefined,
      }),
    );
    await flushUntil(() => document.body.textContent?.includes("2 addresses") ?? false);
    expect(document.body.textContent).toContain("https://a.example.com");
    expect(document.querySelector("code")).toBeNull();
    expect(document.querySelector('input[aria-label="New enrollment address"]')).toBeNull();
    const toggle = [...document.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Expand to edit",
    );
    expect(toggle?.getAttribute("aria-expanded")).toBe("false");

    await expandSection();
    await flushUntil(() => document.body.textContent?.includes("#2") ?? false);
    expect(document.querySelector('input[aria-label="New enrollment address"]')).not.toBeNull();
    const collapse = [...document.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Collapse",
    );
    expect(collapse?.getAttribute("aria-expanded")).toBe("true");
  });
});

describe("BaseUrlsSection empty-list guidance", () => {
  it("shows actionable guidance to superadmins and an admin-contact hint to regular users", async () => {
    mounted = mount(createElement(BaseUrlsSection, { entries: [], isAdmin: true, onSaved: () => undefined }));
    await flushUntil(() => document.body.textContent?.includes("Not configured") ?? false);
    expect(document.body.textContent).toContain("new devices cannot enroll");
    await expandSection();
    await flushUntil(() => document.body.textContent?.includes("No enrollment address is configured") ?? false);
    expect(document.body.textContent).toContain("Add a server address that devices can reach below");
    mounted.unmount();

    mounted = mount(createElement(BaseUrlsSection, { entries: [], isAdmin: false, onSaved: () => undefined }));
    await flushUntil(() => document.body.textContent?.includes("Contact a super administrator") ?? false);
    expect(document.body.textContent).toContain("new devices cannot enroll");
    await expandSection("Expand");
    await flushUntil(() => document.body.textContent?.includes("No enrollment address is configured") ?? false);
  });
});

describe("BaseUrlsSection save race (R1-5)", () => {
  it("locks every edit control while PUT is in flight and uses the server list after the response arrives", async () => {
    const put = deferred<{ ok: boolean; status: number; text: () => Promise<string> }>();
    mocks.fetch.mockImplementation(async (_url: string, init: RequestInit) => {
      if ((init.method ?? "GET") === "PUT") return put.promise;
      return { ok: true, status: 200, text: async () => JSON.stringify({ base_urls: [] }) };
    });
    vi.stubGlobal("fetch", mocks.fetch);

    mounted = mount(
      createElement(BaseUrlsSection, {
        entries: [{ url: "https://a.example.com" }, { url: "https://b.example.com" }],
        isAdmin: true,
        onSaved: () => undefined,
      }),
    );
    await expandSection();
    await flushUntil(() => document.body.textContent?.includes("#2") ?? false);

    const downButton = document.querySelector<HTMLButtonElement>('button[aria-label="Move https://a.example.com down"]');
    click(downButton as HTMLButtonElement);
    const saveButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.includes("Save changes"));
    await flushUntil(() => !(saveButton as HTMLButtonElement).disabled);
    click(saveButton as HTMLButtonElement);
    await flushUntil(() => document.body.textContent?.includes("Saving") ?? false);

    const input = document.querySelector<HTMLInputElement>('input[aria-label="New enrollment address"]');
    const addButton = [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Add");
    const upButton = document.querySelector<HTMLButtonElement>('button[aria-label="Move https://b.example.com up"]');
    const removeButton = document.querySelector<HTMLButtonElement>('button[aria-label="Delete https://a.example.com"]');
    expect(input?.disabled).toBe(true);
    expect((addButton as HTMLButtonElement).disabled).toBe(true);
    expect(upButton?.disabled).toBe(true);
    expect(removeButton?.disabled).toBe(true);
    expect((saveButton as HTMLButtonElement).disabled).toBe(true);

    put.resolve({
      ok: true,
      status: 200,
      text: async () => JSON.stringify({ base_urls: [{ url: "https://b.example.com" }, { url: "https://a.example.com" }] }),
    });
    await flushUntil(() => document.body.textContent?.includes("Saving") === false);

    expect(input?.disabled).toBe(false);
    const order = [...document.querySelectorAll("code")].map((c) => c.textContent);
    expect(order).toEqual(["https://b.example.com", "https://a.example.com"]);
    expect(document.body.textContent).not.toContain("Unsaved changes");
  });
});
