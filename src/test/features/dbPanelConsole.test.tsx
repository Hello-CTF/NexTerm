/** @vitest-environment jsdom */

import { stubCoarsePointer } from "../lib/coarsePointer";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { EditorView } from "@codemirror/view";
import {
  click,
  clickButton,
  flush,
  flushUntil as flushUntilRaw,
  mount,
  setInputValue,
  type MountedView,
} from "./reactTestUtils";

async function flushUntil(predicate: () => boolean): Promise<void> {
  if (predicate()) {
    await flush();
    return;
  }
  await flushUntilRaw(predicate);
}

const mocks = vi.hoisted(() => ({
  ask: vi.fn(),
  promptText: vi.fn(),
  schemas: vi.fn(),
  tables: vi.fn(),
  query: vi.fn(),
  redisScan: vi.fn(),
  redisInspect: vi.fn(),
  redisCommand: vi.fn(),
  redisSetTtl: vi.fn(),
  toast: vi.fn(),
  writeText: vi.fn(),
}));
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask, promptText: mocks.promptText };
});
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    dbApi: {
      schemas: mocks.schemas,
      tables: mocks.tables,
      query: mocks.query,
      columns: vi.fn(),
      redisScan: mocks.redisScan,
      redisInspect: mocks.redisInspect,
      redisCommand: mocks.redisCommand,
      redisSetTtl: mocks.redisSetTtl,
    },
    sessionApi: {},
    terminalApi: {},
    vaultApi: {},
  };
});

import { DbPanel } from "../../features/db/DbPanel";
import { useUi } from "../../app/store";

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.schemas.mockResolvedValue(["mydb"]);
  mocks.tables.mockResolvedValue([]);
  mocks.query.mockResolvedValue({
    columns: ["answer"],
    rows: [["42"]],
    rowsAffected: 1,
    durationMs: 3,
    truncated: false,
    error: null,
  });
  mocks.redisScan.mockResolvedValue([0, []]);
  mocks.redisInspect.mockResolvedValue({ key: "k1", keyType: "string", ttl: -1, value: "v" });
  mocks.redisCommand.mockResolvedValue("OK");
  mocks.redisSetTtl.mockResolvedValue(undefined);
  mocks.promptText.mockResolvedValue(null);
  mocks.ask.mockResolvedValue(true);
  mocks.writeText.mockResolvedValue(undefined);
  Object.defineProperty(window.navigator, "clipboard", {
    value: { writeText: mocks.writeText },
    configurable: true,
  });
  useUi.setState({ pushToast: mocks.toast, sessions: [] });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function mountRedis(): void {
  mounted = mount(createElement(DbPanel, { connId: "c1", kind: "redis" }));
}

function mountMysql(): void {
  mounted = mount(createElement(DbPanel, { connId: "c1", kind: "mysql" }));
}

function setSql(sql: string): void {
  const element = mounted?.container.querySelector<HTMLElement>(".cm-editor");
  const view = element ? EditorView.findFromDOM(element) : null;
  if (!view) throw new Error("SQL editor not found");
  act(() => {
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: sql } });
  });
}

function cmdInput(): HTMLInputElement {
  const input = mounted?.container.querySelector<HTMLInputElement>('input[aria-label="Redis command"]');
  if (!input) throw new Error("command input not found");
  return input;
}

async function expandConsole(): Promise<void> {
  const bar = [...(mounted?.container.querySelectorAll("button") ?? [])].find((b) =>
    b.textContent?.includes("Console"),
  );
  if (!bar) throw new Error("console collapse bar not found");
  click(bar);
  await flushUntil(
    () => mounted?.container.querySelector('input[aria-label="Redis command"]') !== null,
  );
}

function statusOut(): HTMLElement | null {
  return mounted?.container.querySelector<HTMLElement>('pre[role="status"]') ?? null;
}

function pressEnter(input: HTMLInputElement): void {
  act(() => {
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  });
}

async function selectKey(key: string): Promise<void> {
  mocks.redisScan.mockResolvedValue([0, [key]]);
  mountRedis();
  await flushUntil(() => mounted!.container.textContent?.includes(key) === true);
  const row = [...mounted!.container.querySelectorAll(".nx-row")].find((r) =>
    r.textContent?.includes(key),
  );
  if (!row) throw new Error(`key row not found: ${key}`);
  click(row);
  await flushUntil(() =>
    [...mounted!.container.querySelectorAll("button")].some(
      (b) => b.textContent?.trim() === "Change expiration",
    ),
  );
}

describe("DbPanel Redis console accessibility", () => {
  it("the command input has an accessible name and output is announced via a status region", async () => {
    mountRedis();
    await expandConsole();
    setInputValue(cmdInput(), "INFO memory");
    clickButton(mounted!.container, "Run");
    await flushUntil(() => statusOut()?.textContent === "OK");
    expect(mocks.redisCommand).toHaveBeenCalledWith("c1", ["INFO", "memory"]);
    expect(mocks.ask).not.toHaveBeenCalled();
  });

  it("the hint explains the dangerous-command confirmation rule, quoting and history", async () => {
    mountRedis();
    await expandConsole();
    const text = mounted!.container.textContent ?? "";
    expect(text).toContain("uses the Redis command protocol; SQL is not supported");
    expect(text).toContain("Dangerous commands require confirmation before running");
    expect(text).toContain("other commands run directly");
    expect(text).toContain("Arguments can be quoted");
    expect(text).not.toContain("quotes are not supported");
    expect(text).not.toContain("no confirmation step");
  });
});

function pressKey(input: HTMLInputElement, key: string, init: KeyboardEventInit = {}): void {
  act(() => {
    input.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init }));
  });
}

describe("DbPanel Redis console arguments and history", () => {
  it("sends quoted arguments as single redis-cli style arguments", async () => {
    mountRedis();
    await expandConsole();
    setInputValue(cmdInput(), `SET greeting "hello world\\n" 'it\\'s'`);
    pressEnter(cmdInput());
    await flushUntil(() => mocks.redisCommand.mock.calls.length === 1);
    expect(mocks.redisCommand).toHaveBeenCalledWith("c1", ["SET", "greeting", "hello world\n", "it's"]);
  });

  it("shows unbalanced quotes as an error without sending the command", async () => {
    mountRedis();
    await expandConsole();
    setInputValue(cmdInput(), 'SET k "open');
    pressEnter(cmdInput());
    await flushUntil(() => statusOut()?.textContent?.includes("Unbalanced quotes") === true);
    expect(mocks.redisCommand).not.toHaveBeenCalled();
  });

  it("walks command history with the arrow keys and ignores them during composition", async () => {
    mountRedis();
    await expandConsole();
    for (const command of ["GET a", "GET b"]) {
      setInputValue(cmdInput(), command);
      pressEnter(cmdInput());
      await flushUntil(() => mocks.redisCommand.mock.calls.at(-1)?.[1]?.join(" ") === command);
    }
    setInputValue(cmdInput(), "GET dr");
    pressKey(cmdInput(), "ArrowUp", { isComposing: true });
    expect(cmdInput().value).toBe("GET dr");
    pressKey(cmdInput(), "ArrowUp");
    expect(cmdInput().value).toBe("GET b");
    pressKey(cmdInput(), "ArrowUp");
    expect(cmdInput().value).toBe("GET a");
    pressKey(cmdInput(), "ArrowDown");
    expect(cmdInput().value).toBe("GET b");
    pressKey(cmdInput(), "ArrowDown");
    expect(cmdInput().value).toBe("GET dr");
  });

  it("recalls earlier commands with a button on touch, where the keyboard has no arrows", async () => {
    stubCoarsePointer();
    try {
      mountRedis();
      await expandConsole();
      for (const command of ["GET a", "GET b"]) {
        setInputValue(cmdInput(), command);
        pressEnter(cmdInput());
        await flushUntil(() => mocks.redisCommand.mock.calls.at(-1)?.[1]?.join(" ") === command);
      }
      const previous = mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Previous command"]')!;
      click(previous);
      expect(cmdInput().value).toBe("GET b");
      click(previous);
      expect(cmdInput().value).toBe("GET a");
    } finally {
      vi.unstubAllGlobals();
    }
  });
});

describe("DbPanel Redis console collapse", () => {
  it("collapsed to a one-line bar by default; expandable, and collapsing returns to the bar keeping an output preview", async () => {
    mountRedis();
    await flushUntil(() => mounted!.container.textContent?.includes("Console") === true);
    expect(mounted!.container.querySelector('input[aria-label="Redis command"]')).toBeNull();
    const bar = [...mounted!.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Console"),
    );
    expect(bar?.getAttribute("aria-expanded")).toBe("false");

    await expandConsole();
    setInputValue(cmdInput(), "INFO memory");
    pressEnter(cmdInput());
    await flushUntil(() => statusOut()?.textContent === "OK");

    clickButton(mounted!.container, "Collapse");
    await flushUntil(
      () => mounted!.container.querySelector('input[aria-label="Redis command"]') === null,
    );
    const collapsedBar = [...mounted!.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Console"),
    );
    expect(collapsedBar?.textContent).toContain("OK");
  });

  it("the collapse bar and collapse button are linked to the console region via aria-controls", async () => {
    mountRedis();
    await flushUntil(() => mounted!.container.textContent?.includes("Console") === true);
    const bar = [...mounted!.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Console"),
    );
    if (!bar) throw new Error("console collapse bar not found");
    const panelId = bar.getAttribute("aria-controls");
    expect(panelId).toBeTruthy();
    expect(bar.getAttribute("aria-expanded")).toBe("false");

    await expandConsole();
    const panel = mounted!.container.querySelector(".nx-redis-console");
    expect(panel?.id).toBe(panelId);
    const collapse = [...mounted!.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Collapse",
    );
    expect(collapse?.getAttribute("aria-expanded")).toBe("true");
    expect(collapse?.getAttribute("aria-controls")).toBe(panelId);

    clickButton(mounted!.container, "Collapse");
    await flushUntil(() => mounted!.container.querySelector(".nx-redis-console") === null);
    const collapsedBar = [...mounted!.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Console"),
    );
    expect(collapsedBar?.getAttribute("aria-expanded")).toBe("false");
    expect(collapsedBar?.getAttribute("aria-controls")).toBe(panelId);
  });
});

describe("DbPanel Redis console dangerous-command gate", () => {
  it("FLUSHALL asks for warning confirmation first; cancel does not execute", async () => {
    mocks.ask.mockResolvedValueOnce(false);
    mountRedis();
    await expandConsole();
    setInputValue(cmdInput(), "FLUSHALL");
    clickButton(mounted!.container, "Run");
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    expect(mocks.ask).toHaveBeenCalledWith(
      expect.stringContaining("FLUSHALL"),
      expect.objectContaining({ kind: "warning" }),
    );
    expect(mocks.redisCommand).not.toHaveBeenCalled();
    expect(statusOut()).toBeNull();
  });

  it("confirmed FLUSHALL actually executes and announces the result", async () => {
    mountRedis();
    await expandConsole();
    setInputValue(cmdInput(), "FLUSHALL");
    pressEnter(cmdInput());
    await flushUntil(() => statusOut()?.textContent === "OK");
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.redisCommand).toHaveBeenCalledWith("c1", ["FLUSHALL"]);
  });

  it.each([
    "FLUSHDB",
    "SHUTDOWN",
    "DEL",
    "UNLINK",
    "CONFIG",
    "DEBUG",
    "EVAL",
    "EVALSHA",
    "FCALL",
    "flushall",
  ])("%s is also gated; cancel does not execute", async (command) => {
    mocks.ask.mockResolvedValueOnce(false);
    mountRedis();
    await expandConsole();
    setInputValue(cmdInput(), command);
    pressEnter(cmdInput());
    await flushUntil(() => mocks.ask.mock.calls.length > 0);
    expect(mocks.ask).toHaveBeenCalledWith(
      expect.stringContaining(command.toUpperCase()),
      expect.objectContaining({ kind: "warning" }),
    );
    expect(mocks.redisCommand).not.toHaveBeenCalled();
  });
});

describe("DbPanel Redis edit TTL", () => {
  it("non-integer input errors immediately without calling the backend", async () => {
    await selectKey("k1");
    mocks.promptText.mockResolvedValueOnce("abc");
    clickButton(mounted!.container, "Change expiration");
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.redisSetTtl).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("whole number of seconds"));
  });

  it("decimal input is also rejected", async () => {
    await selectKey("k1");
    mocks.promptText.mockResolvedValueOnce("1.5");
    clickButton(mounted!.container, "Change expiration");
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.redisSetTtl).not.toHaveBeenCalled();
  });

  it.each(["-2", "-42"])("negatives other than -1 such as %s are rejected without calling the backend", async (input) => {
    await selectKey("k1");
    mocks.promptText.mockResolvedValueOnce(input);
    clickButton(mounted!.container, "Change expiration");
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.redisSetTtl).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("whole number of seconds"));
  });

  it("-1 is submitted as usual (never expire)", async () => {
    await selectKey("k1");
    mocks.promptText.mockResolvedValueOnce("-1");
    clickButton(mounted!.container, "Change expiration");
    await flushUntil(() => mocks.redisSetTtl.mock.calls.length > 0);
    expect(mocks.redisSetTtl).toHaveBeenCalledWith("c1", "k1", -1);
    await flushUntil(() => mocks.toast.mock.calls.some((c) => c[0] === "success"));
    expect(mocks.toast).toHaveBeenCalledWith("success", "Expiration time updated");
  });

  it("entering 0 warns that the key is deleted immediately, then submits after confirmation", async () => {
    await selectKey("k1");
    mocks.promptText.mockResolvedValueOnce("0");
    clickButton(mounted!.container, "Change expiration");
    await flushUntil(() => mocks.redisSetTtl.mock.calls.length > 0);
    expect(mocks.promptText).toHaveBeenCalledWith(
      expect.stringContaining("0 deletes the key immediately"),
      expect.anything(),
    );
    expect(mocks.redisSetTtl).toHaveBeenCalledWith("c1", "k1", 0);
    await flushUntil(() => mocks.toast.mock.calls.some((c) => c[0] === "success"));
    expect(mocks.toast).toHaveBeenCalledWith("success", "Expiration time updated");
  });

  it("backend failure reports the error, with no success toast and no refresh", async () => {
    await selectKey("k1");
    mocks.promptText.mockResolvedValueOnce("120");
    mocks.redisSetTtl.mockRejectedValueOnce(new Error("NOAUTH Authentication required."));
    clickButton(mounted!.container, "Change expiration");
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("error", "NOAUTH Authentication required.");
    expect(mocks.toast).not.toHaveBeenCalledWith("success", expect.anything());
    expect(mocks.redisInspect).toHaveBeenCalledTimes(1);
  });
});

describe("DbPanel MySQL accessibility", () => {
  it("the SQL editor has an accessible name and query results are announced via a status region", async () => {
    mountMysql();
    await flushUntil(() => mounted!.container.querySelector(".cm-content") !== null);
    expect(mounted!.container.querySelector(".cm-content")?.getAttribute("aria-label")).toBe(
      "SQL editor",
    );
    setSql("SELECT 42;");
    const run = [...mounted!.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Run"),
    );
    expect(run).toBeTruthy();
    click(run!);
    await flushUntil(() =>
      mounted!.container.querySelector('div[role="status"]')?.textContent?.includes("42") === true,
    );
    expect(mocks.query).toHaveBeenCalledTimes(1);
  });

  it("the run button and empty state state that the statement under the cursor runs", async () => {
    mountMysql();
    await flushUntil(() => mounted!.container.querySelector(".cm-content") !== null);
    const run = [...mounted!.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Run"),
    );
    expect(run?.title).toContain("Run the statement under the cursor");
    expect(run?.title).toContain("one statement at a time");
    const text = mounted!.container.textContent ?? "";
    expect(text).toContain("+Enter to run the statement under the cursor");
    expect(text).not.toContain("Run all");
  });
});

describe("DbPanel SQL statement under the cursor", () => {
  function editorView(): EditorView {
    return EditorView.findFromDOM(mounted!.container.querySelector<HTMLElement>(".cm-editor")!)!;
  }

  function runButton(): HTMLButtonElement {
    const run = [...mounted!.container.querySelectorAll("button")].find((b) => b.textContent?.includes("Run"));
    if (!run) throw new Error("run button not found");
    return run;
  }

  it("runs only the statement under the cursor when nothing is selected", async () => {
    mountMysql();
    await flushUntil(() => mounted!.container.querySelector(".cm-content") !== null);
    setSql("SELECT 1;\nSELECT 'a;b';\nSELECT 3;");
    act(() => {
      editorView().dispatch({ selection: { anchor: 13 } });
    });
    click(runButton());
    await flushUntil(() => mocks.query.mock.calls.length === 1);
    expect(mocks.query).toHaveBeenCalledWith("c1", "SELECT 'a;b';");
  });

  it("tells the user when there is no statement to run", async () => {
    mountMysql();
    await flushUntil(() => mounted!.container.querySelector(".cm-content") !== null);
    setSql("-- only a comment\n");
    click(runButton());
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("info", "No SQL statement to run");
    expect(mocks.query).not.toHaveBeenCalled();
  });
});

describe("DbPanel MySQL copy-CSV feedback", () => {
  it("opens a shortened cell in place when it is tapped, on touch only", async () => {
    stubCoarsePointer();
    try {
      await runQuery();
      const cell = () => mounted!.container.querySelector<HTMLElement>("td[title='42']")!;
      expect(cell().classList.contains("truncate")).toBe(true);
      click(cell());
      expect(cell().classList.contains("truncate")).toBe(false);
      click(cell());
      expect(cell().classList.contains("truncate")).toBe(true);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  async function runQuery(): Promise<void> {
    mountMysql();
    await flushUntil(() => mounted!.container.querySelector(".cm-content") !== null);
    setSql("SELECT 42;");
    const run = [...mounted!.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Run"),
    );
    if (!run) throw new Error("run button not found");
    click(run);
    await flushUntil(() =>
      [...mounted!.container.querySelectorAll("button")].some(
        (b) => b.textContent?.trim() === "Copy CSV",
      ),
    );
  }

  it("a success toast is shown after copying", async () => {
    await runQuery();
    clickButton(mounted!.container, "Copy CSV");
    await flushUntil(() => mocks.writeText.mock.calls.length > 0);
    expect(mocks.writeText).toHaveBeenCalledWith('answer\n"42"');
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("success", "CSV copied");
  });

  it("quotes column names, also equal ones, and copies the exact values", async () => {
    const reactError = vi.spyOn(console, "error").mockImplementation(() => undefined);
    mocks.query.mockResolvedValueOnce({
      columns: ["id", "id", "a,b", "=x"],
      rows: [["1", null, "", "=1+1"], ["+49 170 123", "-01:00:00", "@bob", 'say "hi"']],
      rowsAffected: 0,
      durationMs: 3,
      truncated: false,
      error: null,
    });
    await runQuery();
    expect(reactError.mock.calls.filter(([text]) => String(text).includes("same key"))).toEqual([]);
    clickButton(mounted!.container, "Copy CSV");
    await flushUntil(() => mocks.writeText.mock.calls.length > 0);
    expect(mocks.writeText).toHaveBeenCalledWith(
      ['id,id,"a,b",=x', '"1",,"","=1+1"', '"+49 170 123","-01:00:00","@bob","say ""hi"""'].join("\n"),
    );
  });

  it("announces the size of a long result, not the rows that change while it scrolls", async () => {
    mocks.query.mockResolvedValueOnce({
      columns: ["n"],
      rows: Array.from({ length: 5000 }, (_, index) => [String(index)]),
      rowsAffected: 0,
      durationMs: 3,
      truncated: true,
      error: null,
    });
    await runQuery();
    const status = [...mounted!.container.querySelectorAll('[role="status"]')];
    expect(status.map((element) => element.textContent)).toContain(
      "5000 rows, took 3ms The result has more than 5000 rows; only the first 5000 are shown. Add a LIMIT to narrow it down.",
    );
    expect(status.some((element) => element.querySelector("table"))).toBe(false);
    expect(mounted!.container.querySelectorAll("tbody tr").length).toBeLessThan(200);
  });

  it("a failure toast is shown instead of silence", async () => {
    await runQuery();
    mocks.writeText.mockRejectedValueOnce(new Error("clipboard unavailable"));
    clickButton(mounted!.container, "Copy CSV");
    await flushUntil(() => mocks.toast.mock.calls.length > 0);
    expect(mocks.toast).toHaveBeenCalledWith("error", "Copy failed: clipboard unavailable");
  });
});
