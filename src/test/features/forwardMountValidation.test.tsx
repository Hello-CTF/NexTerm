/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, click, deferred, flush, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  forwardEnv: vi.fn(),
  forwardList: vi.fn(),
  forwardCreate: vi.fn(),
  forwardCreateSocks: vi.fn(),
  forwardRetry: vi.fn(),
  mountList: vi.fn(),
  mountCreate: vi.fn(),
  platform: vi.fn(),
  assetGet: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    forwardApi: {
      env: mocks.forwardEnv,
      list: mocks.forwardList,
      create: mocks.forwardCreate,
      createSocks: mocks.forwardCreateSocks,
      retry: mocks.forwardRetry,
      remove: vi.fn(),
    },
    mountApi: {
      list: mocks.mountList,
      create: mocks.mountCreate,
      remove: vi.fn(),
    },
    assetApi: { get: mocks.assetGet },
    systemApi: { platform: mocks.platform },
    sessionApi: {},
  };
});

import { ForwardPanel } from "../../features/forward/ForwardPanel";
import { MountPanel } from "../../features/files/MountPanel";
import { useUi } from "../../app/store";

let mounted: MountedView | undefined;
beforeEach(() => {
  vi.clearAllMocks();
  vi.useFakeTimers();
  document.body.replaceChildren();
  mocks.forwardEnv.mockResolvedValue({ listenHost: "127.0.0.1" });
  mocks.forwardList.mockResolvedValue([]);
  mocks.mountList.mockResolvedValue([]);
  mocks.platform.mockResolvedValue("windows");
  useUi.setState({ pushToast: mocks.toast, sessions: [], workspaces: [], activeWorkspaceId: null });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  vi.useRealTimers();
});

function mountForward(): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(
    createElement(QueryClientProvider, { client }, createElement(ForwardPanel, { sessionId: "s" })),
  );
  return client;
}

function mountMountPanel(sessionId: string | null = "s1"): void {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(
    createElement(
      QueryClientProvider,
      { client },
      createElement(MountPanel, { sessionId: sessionId ?? undefined }),
    ),
  );
}

async function advance(ms: number): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

function blur(element: HTMLElement): void {
  act(() => {
    element.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
  });
}

function fieldError(input: HTMLInputElement): HTMLElement | null {
  const id = input.getAttribute("aria-describedby");
  if (!id) return null;
  return document.getElementById(id);
}

function inputBy(selector: string): HTMLInputElement {
  const input = mounted!.container.querySelector<HTMLInputElement>(selector);
  if (!input) throw new Error(`input not found: ${selector}`);
  return input;
}

function setViewportWidth(width: number): void {
  Object.defineProperty(window, "innerWidth", { value: width, configurable: true });
}

describe("ForwardPanel inline validation on submit", () => {
  it("invalid listen port errors only on submit: inline field linked, focus lands on the listen port, no toast", async () => {
    mountForward();
    await flush();
    const listenPort = inputBy('input[placeholder="13306"]');
    setInputValue(listenPort, "70000");
    expect(listenPort.getAttribute("aria-invalid")).toBeNull();
    clickButton(mounted!.container, "Create");
    expect(listenPort.getAttribute("aria-invalid")).toBe("true");
    const error = fieldError(listenPort);
    expect(error?.getAttribute("role")).toBe("alert");
    expect(error?.textContent).toBe("Local port must be an integer between 1 and 65535");
    expect(listenPort.parentElement?.contains(error)).toBe(true);
    expect(document.activeElement).toBe(listenPort);
    expect(mocks.forwardCreate).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("listen port errors immediately on blur, no waiting", async () => {
    mountForward();
    await flush();
    const listenPort = inputBy('input[placeholder="13306"]');
    setInputValue(listenPort, "abc");
    blur(listenPort);
    expect(listenPort.getAttribute("aria-invalid")).toBe("true");
    expect(fieldError(listenPort)?.textContent).toBe("Local port must be an integer between 1 and 65535");
  });

  it("target port validates automatically after ~500ms idle, no blur needed", async () => {
    mountForward();
    await flush();
    const targetPort = inputBy('input[aria-label="Target port"]');
    setInputValue(targetPort, "22.5");
    await advance(499);
    expect(targetPort.getAttribute("aria-invalid")).toBeNull();
    expect(fieldError(targetPort)).toBeNull();
    await advance(1);
    expect(targetPort.getAttribute("aria-invalid")).toBe("true");
    expect(fieldError(targetPort)?.textContent).toBe("Target port must be an integer between 1 and 65535");
  });

  it("blur after fixing clears the error immediately", async () => {
    mountForward();
    await flush();
    const listenPort = inputBy('input[placeholder="13306"]');
    setInputValue(listenPort, "abc");
    blur(listenPort);
    expect(fieldError(listenPort)).not.toBeNull();
    setInputValue(listenPort, "13306");
    blur(listenPort);
    expect(listenPort.getAttribute("aria-invalid")).toBeNull();
    expect(fieldError(listenPort)).toBeNull();
  });

  it("env resolves after the blur error: the existing alert text updates with the current label", async () => {
    const env = deferred<{ listenHost: string }>();
    mocks.forwardEnv.mockReturnValue(env.promise);
    mountForward();
    await flush();
    const listenPort = inputBy('input[placeholder="13306"]');
    setInputValue(listenPort, "70000");
    blur(listenPort);
    expect(fieldError(listenPort)?.textContent).toBe("Local port must be an integer between 1 and 65535");
    env.resolve({ listenHost: "0.0.0.0" });
    await flush();
    expect(fieldError(listenPort)?.textContent).toBe("Listening port must be an integer between 1 and 65535");
  });

  it("env switches within 500ms of input: the idle callback uses the switched label", async () => {
    const env = deferred<{ listenHost: string }>();
    mocks.forwardEnv.mockReturnValue(env.promise);
    mountForward();
    await flush();
    const listenPort = inputBy('input[placeholder="13306"]');
    setInputValue(listenPort, "70000");
    env.resolve({ listenHost: "0.0.0.0" });
    await flush();
    expect(listenPort.getAttribute("aria-invalid")).toBeNull();
    await advance(500);
    expect(listenPort.getAttribute("aria-invalid")).toBe("true");
    expect(fieldError(listenPort)?.textContent).toBe("Listening port must be an integer between 1 and 65535");
  });

  it("with multiple invalid fields focus lands on the first invalid field in order", async () => {
    mountForward();
    await flush();
    const listenPort = inputBy('input[placeholder="13306"]');
    const targetHost = inputBy('input[aria-label="Target host"]');
    const targetPort = inputBy('input[aria-label="Target port"]');
    setInputValue(listenPort, "70000");
    setInputValue(targetHost, " ");
    setInputValue(targetPort, "0");

    clickButton(mounted!.container, "Create");
    expect(listenPort.getAttribute("aria-invalid")).toBe("true");
    expect(targetHost.getAttribute("aria-invalid")).toBe("true");
    expect(targetPort.getAttribute("aria-invalid")).toBe("true");
    expect(fieldError(targetHost)?.textContent).toBe("Target host cannot be empty");
    expect(document.activeElement).toBe(listenPort);

    setInputValue(listenPort, "13306");
    clickButton(mounted!.container, "Create");
    expect(document.activeElement).toBe(targetHost);

    setInputValue(targetHost, "10.0.0.8");
    clickButton(mounted!.container, "Create");
    expect(document.activeElement).toBe(targetPort);

    setInputValue(targetPort, "3306");
    clickButton(mounted!.container, "Create");
    await flush();
    expect(mocks.forwardCreate).toHaveBeenCalledWith("s", 13306, "10.0.0.8", 3306);
    expect(mounted!.container.querySelector('[role="alert"]')).toBeNull();
  });

  it("SOCKS mode validates only the listen port; target fields are not rendered", async () => {
    mountForward();
    await flush();
    const listenPort = inputBy('input[placeholder="13306"]');
    clickButton(mounted!.container, "SOCKS5 proxy");
    expect(mounted!.container.querySelector('input[aria-label="Target host"]')).toBeNull();
    setInputValue(listenPort, "99999");
    clickButton(mounted!.container, "Create");
    expect(listenPort.getAttribute("aria-invalid")).toBe("true");
    expect(fieldError(listenPort)?.textContent).toBe("Local port must be an integer between 1 and 65535");
    expect(document.activeElement).toBe(listenPort);
    expect(mocks.forwardCreateSocks).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("error text wraps without overflow at 320/390 narrow widths", async () => {
    for (const width of [320, 390]) {
      setViewportWidth(width);
      mountForward();
      await flush();
      const listenPort = inputBy('input[placeholder="13306"]');
      const targetPort = inputBy('input[aria-label="Target port"]');
      setInputValue(listenPort, "70000");
      setInputValue(targetPort, "70000");
      blur(listenPort);
      blur(targetPort);
      for (const input of [listenPort, targetPort]) {
        const error = fieldError(input);
        expect(error?.className).toContain("break-words");
        expect(error?.className).not.toContain("whitespace-nowrap");
      }
      expect(listenPort.closest("div")?.className).toContain("shrink-0");
      expect(inputBy('input[aria-label="Target host"]').closest("div")?.className).toContain("flex-1");
      mounted!.unmount();
      mounted = undefined;
    }
    setViewportWidth(1024);
  });
});

describe("MountPanel inline validation on submit", () => {
  it("empty remote path on submit: inline error and focus on the remote path, no toast", async () => {
    mountMountPanel();
    await flush();
    const remotePath = inputBy('input[aria-label="Remote path"]');
    clickButton(mounted!.container, "Mount");
    expect(remotePath.getAttribute("aria-invalid")).toBe("true");
    const error = fieldError(remotePath);
    expect(error?.getAttribute("role")).toBe("alert");
    expect(error?.textContent).toBe("Remote path cannot be empty");
    expect(remotePath.parentElement?.contains(error)).toBe(true);
    expect(document.activeElement).toBe(remotePath);
    expect(mocks.mountCreate).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("empty mount point and remote path: both fields error, focus lands on the mount point", async () => {
    mountMountPanel();
    await flush();
    const localPoint = inputBy('input[aria-label="Local mount point"]');
    const remotePath = inputBy('input[aria-label="Remote path"]');
    setInputValue(localPoint, "");
    clickButton(mounted!.container, "Mount");
    expect(localPoint.getAttribute("aria-invalid")).toBe("true");
    expect(fieldError(localPoint)?.textContent).toBe("Mount point cannot be empty");
    expect(remotePath.getAttribute("aria-invalid")).toBe("true");
    expect(fieldError(remotePath)?.textContent).toBe("Remote path cannot be empty");
    expect(document.activeElement).toBe(localPoint);
    expect(mocks.mountCreate).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("remote path errors immediately on blur; blur after fixing clears immediately", async () => {
    mountMountPanel();
    await flush();
    const remotePath = inputBy('input[aria-label="Remote path"]');
    blur(remotePath);
    expect(remotePath.getAttribute("aria-invalid")).toBe("true");
    expect(fieldError(remotePath)?.textContent).toBe("Remote path cannot be empty");
    setInputValue(remotePath, "user@host:/data");
    blur(remotePath);
    expect(remotePath.getAttribute("aria-invalid")).toBeNull();
    expect(fieldError(remotePath)).toBeNull();
  });

  it("mount point validates automatically after ~500ms idle, no blur needed", async () => {
    mountMountPanel();
    await flush();
    const localPoint = inputBy('input[aria-label="Local mount point"]');
    setInputValue(localPoint, " ");
    await advance(499);
    expect(localPoint.getAttribute("aria-invalid")).toBeNull();
    expect(fieldError(localPoint)).toBeNull();
    await advance(1);
    expect(localPoint.getAttribute("aria-invalid")).toBe("true");
    expect(fieldError(localPoint)?.textContent).toBe("Mount point cannot be empty");
  });

  it("valid input submits successfully with no inline errors", async () => {
    mocks.mountCreate.mockResolvedValue({ id: "m1" });
    mountMountPanel();
    await flush();
    setInputValue(inputBy('input[aria-label="Remote path"]'), "user@host:/data");
    clickButton(mounted!.container, "Mount");
    await flush();
    expect(mocks.mountCreate).toHaveBeenCalledWith({
      sessionId: "s1",
      remotePath: "user@host:/data",
      localPoint: "Z:",
      username: undefined,
      password: undefined,
    });
    expect(mounted!.container.querySelector('[role="alert"]')).toBeNull();
    expect(mocks.toast).toHaveBeenCalledWith("success", "Mounted Z:. Remote files are accessible on this computer");
  });

  it("error text wraps without overflow at 320/390 narrow widths", async () => {
    for (const width of [320, 390]) {
      setViewportWidth(width);
      mountMountPanel();
      await flush();
      const localPoint = inputBy('input[aria-label="Local mount point"]');
      const remotePath = inputBy('input[aria-label="Remote path"]');
      setInputValue(localPoint, "");
      blur(localPoint);
      blur(remotePath);
      for (const input of [localPoint, remotePath]) {
        const error = fieldError(input);
        expect(error?.className).toContain("break-words");
        expect(error?.className).not.toContain("whitespace-nowrap");
      }
      expect(localPoint.closest("div")?.className).toContain("shrink-0");
      expect(remotePath.closest("div")?.className).toContain("flex-1");
      expect(remotePath.closest("div")?.className).toContain("max-[560px]:min-w-[140px]");
      mounted!.unmount();
      mounted = undefined;
    }
    setViewportWidth(1024);
  });
});

describe("MountPanel credential collapse accessibility", () => {
  function credsToggle(): HTMLButtonElement {
    const toggle = [...mounted!.container.querySelectorAll("button")].find((b) =>
      b.textContent?.includes("Use different credentials"),
    );
    if (!toggle) throw new Error("credential collapse button not found");
    return toggle;
  }

  it("collapse button aria-controls points at the credential panel; the summary shows configured when credentials are filled", async () => {
    mountMountPanel();
    await flush();
    const toggle = credsToggle();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    const panelId = toggle.getAttribute("aria-controls");
    expect(panelId).toBeTruthy();
    expect(toggle.textContent).not.toContain("Configured");

    click(toggle);
    await flush();
    const userInput = inputBy('input[aria-label="Mount username (optional)"]');
    expect(userInput.closest("div")?.id).toBe(panelId);

    setInputValue(userInput, "alice");
    click(toggle);
    await flush();
    expect(mounted!.container.querySelector('input[aria-label="Mount username (optional)"]')).toBeNull();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.textContent).toContain("Configured");
  });

  it("summary does not show configured while credentials stay empty", async () => {
    mountMountPanel();
    await flush();
    const toggle = credsToggle();
    click(toggle);
    await flush();
    click(toggle);
    await flush();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.textContent).not.toContain("Configured");
  });
});

function actionButton(text: string): HTMLButtonElement {
  const button = [...mounted!.container.querySelectorAll("button")].find(
    (candidate) => candidate.textContent?.trim() === text,
  );
  if (!button) throw new Error(`button not found: ${text}`);
  return button;
}

function credentialsToggle(): HTMLButtonElement {
  const button = [...mounted!.container.querySelectorAll("button")].find((candidate) =>
    candidate.textContent?.includes("Use different credentials"),
  );
  if (!button) throw new Error("credential collapse button not found");
  return button;
}

function selectWorkspaceTab(activeTabId: string): void {
  useUi.setState({
    activeWorkspaceId: "ws1",
    workspaces: [
      {
        id: "ws1",
        kind: "session",
        title: "ws",
        sessionId: "s1",
        closable: true,
        activePaneId: "p1",
        panes: [
          {
            id: "p1",
            activeTabId,
            tabs: [
              { id: "mount", kind: "mount", title: "Mount", sessionId: "s1", closable: true },
              { id: "forward", kind: "forward", title: "Forward", sessionId: "s", closable: true },
              { id: "terminal", kind: "terminal", title: "Terminal", sessionId: "s1", closable: true },
            ],
          },
        ],
      },
    ],
  });
}

describe("MountPanel platform defaults and connection constraints", () => {
  it("Windows defaults to Z:; Linux stays empty with a /mnt/point example", async () => {
    mountMountPanel();
    await flush();
    expect(inputBy('input[aria-label="Local mount point"]').value).toBe("Z:");
    expect(inputBy('input[aria-label="Local mount point"]').placeholder).toBe("Z:");

    mounted!.unmount();
    mounted = undefined;
    mocks.platform.mockResolvedValue("linux");
    mountMountPanel();
    await flush();
    const localPoint = inputBy('input[aria-label="Local mount point"]');
    expect(localPoint.value).toBe("");
    expect(localPoint.placeholder).toBe("/mnt/point");
    expect(inputBy('input[aria-label="Remote path"]').placeholder).toBe("user@host:/data");
    const headers = [...mounted!.container.querySelectorAll("th")].map((th) => th.textContent?.trim());
    expect(headers).toContain("Local mount point");
    expect(headers).not.toContain("Mount time");
  });

  it("mount is disabled without sessionId or with a local session, prompting to connect an SSH asset first", async () => {
    mountMountPanel(null);
    await flush();
    expect(actionButton("Mount").disabled).toBe(true);
    expect(mounted!.container.textContent).toContain("Connect an SSH asset first");

    mounted!.unmount();
    mounted = undefined;
    useUi.setState({
      sessions: [
        {
          id: "s1",
          assetId: null,
          name: "This Device",
          kind: "local",
          status: "connected",
          tabs: [],
          createdAt: 1,
        },
      ],
    });
    mountMountPanel();
    await flush();
    expect(actionButton("Mount").disabled).toBe(true);
    expect(mounted!.container.textContent).toContain("Connect an SSH asset first");
  });

  it("a successful mount clears this round of credentials and collapses; the next request carries none", async () => {
    mocks.mountCreate.mockResolvedValue({ id: "m1" });
    mountMountPanel();
    await flush();
    const toggle = credentialsToggle();
    click(toggle);
    await flush();
    setInputValue(inputBy('input[aria-label="Mount username (optional)"]'), "alice");
    setInputValue(inputBy('input[aria-label="Mount password (optional)"]'), "secret");
    setInputValue(inputBy('input[aria-label="Remote path"]'), "user@host:/one");
    clickButton(mounted!.container, "Mount");
    await flush();

    expect(mocks.mountCreate).toHaveBeenNthCalledWith(1, {
      sessionId: "s1",
      remotePath: "user@host:/one",
      localPoint: "Z:",
      username: "alice",
      password: "secret",
    });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.textContent).not.toContain("Configured");

    setInputValue(inputBy('input[aria-label="Remote path"]'), "user@host:/two");
    clickButton(mounted!.container, "Mount");
    await flush();
    expect(mocks.mountCreate).toHaveBeenNthCalledWith(2, {
      sessionId: "s1",
      remotePath: "user@host:/two",
      localPoint: "Z:",
      username: undefined,
      password: undefined,
    });
    click(toggle);
    await flush();
    expect(inputBy('input[aria-label="Mount username (optional)"]').value).toBe("");
    expect(inputBy('input[aria-label="Mount password (optional)"]').value).toBe("");
  });

  it("polling stops when hidden and refetches immediately when visible again", async () => {
    selectWorkspaceTab("mount");
    mountMountPanel();
    await flush();
    expect(mocks.mountList).toHaveBeenCalledTimes(1);
    await advance(15000);
    expect(mocks.mountList).toHaveBeenCalledTimes(2);

    act(() => selectWorkspaceTab("terminal"));
    await advance(30000);
    expect(mocks.mountList).toHaveBeenCalledTimes(2);
    act(() => selectWorkspaceTab("mount"));
    await flush();
    expect(mocks.mountList).toHaveBeenCalledTimes(3);
  });
});

describe("MountPanel defaults the target to the current asset", () => {
  function useSshSession(): void {
    useUi.setState({
      sessions: [
        { id: "s1", assetId: "a1", name: "prod-host", kind: "ssh", status: "connected", tabs: [], createdAt: 1 },
      ],
    });
  }

  function mockAsset(host: string, username: string | null): void {
    mocks.assetGet.mockResolvedValue({
      id: "a1",
      kind: "ssh",
      name: "prod-host",
      host,
      username,
    });
  }

  it("Linux prefills user@host: and names the target asset; Windows prefills \\\\host\\", async () => {
    useSshSession();
    mockAsset("10.0.0.8", "root");
    mocks.platform.mockResolvedValue("linux");
    mountMountPanel();
    await flushUntil(() => inputBy('input[aria-label="Remote path"]').value === "root@10.0.0.8:");
    expect(mounted!.container.textContent).toContain("Default target is the current asset \"prod-host\"");

    mounted!.unmount();
    mounted = undefined;
    mocks.platform.mockResolvedValue("windows");
    mountMountPanel();
    await flushUntil(() => inputBy('input[aria-label="Remote path"]').value === "\\\\10.0.0.8\\");
  });

  it("IPv6 hosts are prefilled with brackets; no user@ without a username", async () => {
    useSshSession();
    mockAsset("2001:db8::1", null);
    mocks.platform.mockResolvedValue("linux");
    mountMountPanel();
    await flushUntil(() => inputBy('input[aria-label="Remote path"]').value === "[2001:db8::1]:");
  });

  it("asset resolution completing after user edits does not overwrite the input", async () => {
    useSshSession();
    mockAsset("10.0.0.8", "root");
    mocks.platform.mockResolvedValue("linux");
    mountMountPanel();
    await flushUntil(() => inputBy('input[aria-label="Remote path"]').value === "root@10.0.0.8:");
    const remotePath = inputBy('input[aria-label="Remote path"]');
    setInputValue(remotePath, "other:/x");
    await advance(1000);
    expect(remotePath.value).toBe("other:/x");
  });

  it("the current asset is prefilled again after a successful mount", async () => {
    useSshSession();
    mockAsset("10.0.0.8", "root");
    mocks.platform.mockResolvedValue("linux");
    mocks.mountCreate.mockResolvedValue({ id: "m1" });
    mountMountPanel();
    await flushUntil(() => inputBy('input[aria-label="Remote path"]').value === "root@10.0.0.8:");
    const remotePath = inputBy('input[aria-label="Remote path"]');
    setInputValue(inputBy('input[aria-label="Local mount point"]'), "/mnt/data");
    setInputValue(remotePath, "root@10.0.0.8:/data");
    clickButton(mounted!.container, "Mount");
    await flush();
    expect(mocks.mountCreate).toHaveBeenCalledWith({
      sessionId: "s1",
      remotePath: "root@10.0.0.8:/data",
      localPoint: "/mnt/data",
      username: undefined,
      password: undefined,
    });
    expect(remotePath.value).toBe("root@10.0.0.8:");
  });
});

describe("ForwardPanel env status, polling, and browser wording", () => {
  it("create is disabled while the env query is pending and 127.0.0.1 is not the default listen address", async () => {
    const env = deferred<{ listenHost: string }>();
    mocks.forwardEnv.mockReturnValue(env.promise);
    mountForward();
    await flush();
    expect(actionButton("Create").disabled).toBe(true);
    expect(mounted!.container.textContent).toContain("Checking forwarding environment");
    expect(mounted!.container.textContent).not.toContain("127.0.0.1:13306");

    env.resolve({ listenHost: "0.0.0.0" });
    await flush();
    expect(actionButton("Create").disabled).toBe(false);
    expect(mounted!.container.textContent).toContain("0.0.0.0:13306");
    expect(mocks.forwardCreate).not.toHaveBeenCalled();
  });

  it("falls back to the environment listenHost for runtime entries that omit it", async () => {
    mocks.forwardEnv.mockResolvedValue({ listenHost: "0.0.0.0" });
    mocks.forwardList.mockResolvedValue([
      {
        id: "legacy-forward",
        sessionId: "s",
        listenPort: 13306,
        targetHost: "10.0.0.8",
        targetPort: 3306,
        kind: "local",
        createdAt: 1,
      },
    ]);
    mountForward();
    await flush();

    const row = mounted!.container.querySelector("tbody tr");
    expect(row?.textContent).toContain("0.0.0.0:13306");
    expect(row?.textContent).not.toContain("127.0.0.1:13306");
  });

  it("env query failure shows the error and a retry; create stays forbidden until recovery", async () => {
    mocks.forwardEnv
      .mockRejectedValueOnce(new Error("env probe failed"))
      .mockResolvedValueOnce({ listenHost: "0.0.0.0" });
    mountForward();
    await flush();
    expect(actionButton("Create").disabled).toBe(true);
    expect(mounted!.container.textContent).toContain("Could not check the forwarding environment: env probe failed");

    clickButton(mounted!.container, "Retry");
    await flush();
    expect(mocks.forwardEnv).toHaveBeenCalledTimes(2);
    expect(actionButton("Create").disabled).toBe(false);
    expect(mounted!.container.textContent).toContain("0.0.0.0:13306");
  });

  it("later refresh failures keep the old list and show a non-blocking notice", async () => {
    mocks.forwardList
      .mockResolvedValueOnce([
        {
          id: "f1",
          sessionId: "s",
          listenHost: "127.0.0.1",
          listenPort: 13306,
          targetHost: "10.0.0.8",
          targetPort: 3306,
          kind: "local",
          createdAt: 1,
        },
      ])
      .mockRejectedValueOnce(new Error("temporarily offline"));
    const client = mountForward();
    await flush();
    expect(mounted!.container.textContent).toContain("10.0.0.8");

    clickButton(mounted!.container, "Refresh");
    await flush();
    expect(mocks.forwardList).toHaveBeenCalledTimes(2);
    expect(client.getQueryState(["forwards"])?.status).toBe("error");
    expect(mounted!.container.textContent).toContain("10.0.0.8");
    expect(mounted!.container.textContent).toContain("Could not refresh the forwarding list: temporarily offline");
    expect(mounted!.container.textContent).toContain("The last successful result is kept");
    expect(actionButton("Create").disabled).toBe(false);
  });

  it("polling stops when hidden and refetches immediately when visible again", async () => {
    selectWorkspaceTab("forward");
    mountForward();
    await flush();
    expect(mocks.forwardList).toHaveBeenCalledTimes(1);
    await advance(5000);
    expect(mocks.forwardList).toHaveBeenCalledTimes(2);

    act(() => selectWorkspaceTab("terminal"));
    await advance(10000);
    expect(mocks.forwardList).toHaveBeenCalledTimes(2);
    act(() => selectWorkspaceTab("forward"));
    await flush();
    expect(mocks.forwardList).toHaveBeenCalledTimes(3);
  });

  it("web remote forwarding names the NexTerm host as the target; static forwarding wording stays consistent", async () => {
    mocks.forwardCreate.mockResolvedValue({ id: "f1", kind: "local" });
    mountForward();
    await flush();
    clickButton(mounted!.container, "Remote forwarding");
    expect(mounted!.container.textContent).toContain("The host running NexTerm");
    expect(mounted!.container.textContent).not.toContain("This computer");
    expect(mounted!.container.textContent).not.toContain("Local service");
    expect(inputBy('input[aria-label="Target host"]').placeholder).toContain("machine running NexTerm");

    clickButton(mounted!.container, "Local forwarding");
    clickButton(mounted!.container, "Create");
    await flush();
    expect(mocks.toast).toHaveBeenCalledWith(
      "success",
      "Forward ready → 127.0.0.1:13306 (only reachable from The host running NexTerm)",
    );
  });
});

describe("ForwardPanel and MountPanel session scope", () => {
  function forwardRow(id: string, sessionId: string, targetHost: string) {
    return {
      id,
      sessionId,
      listenHost: "127.0.0.1",
      listenPort: 13306,
      targetHost,
      targetPort: 3306,
      kind: "local",
      createdAt: 1,
    };
  }

  function mountForwardSessionless(): void {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(
      createElement(QueryClientProvider, { client }, createElement(ForwardPanel, {})),
    );
  }

  it("forward list shows only the current session by default and all sessions after switching", async () => {
    mocks.forwardList.mockResolvedValue([
      forwardRow("f1", "s", "10.0.0.8"),
      forwardRow("f2", "other", "10.0.0.9"),
    ]);
    mountForward();
    await flush();
    expect(mounted!.container.textContent).toContain("10.0.0.8");
    expect(mounted!.container.textContent).not.toContain("10.0.0.9");

    clickButton(mounted!.container, "Current session only");
    await flush();
    expect(mounted!.container.textContent).toContain("10.0.0.9");
    expect(
      [...mounted!.container.querySelectorAll("button")].some(
        (b) => b.textContent?.trim() === "All sessions",
      ),
    ).toBe(true);
  });

  it("keeps a failed forward visible and retries it only through a connected session for the same asset", async () => {
    useUi.setState({ sessions: [{ id: "s", assetId: "asset-1", name: "owner", kind: "ssh", status: "connected", tabs: [], createdAt: 1 }] });
    mocks.forwardList.mockResolvedValue([{
      ...forwardRow("f1", "old-session", "10.0.0.8"),
      hostId: "asset-1",
      status: "failed",
      error: "远端监听已断开",
    }]);
    mocks.forwardRetry.mockResolvedValue({ id: "f1" });
    mountForward();
    await flush();

    expect(mounted!.container.textContent).toContain("远端监听已断开");
    clickButton(mounted!.container, "Retry");
    await flushUntil(() => mocks.toast.mock.calls.some(([kind, text]) => kind === "success" && text === "Forward restored"));
    expect(mocks.forwardRetry.mock.calls.some(([id, connectedSession]) => id === "f1" && connectedSession === "s")).toBe(true);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Forward restored");
  });

  it("a sessionless forward tab shows all and renders no scope toggle button", async () => {
    mocks.forwardList.mockResolvedValue([
      forwardRow("f1", "s", "10.0.0.8"),
      forwardRow("f2", "other", "10.0.0.9"),
    ]);
    mountForwardSessionless();
    await flush();
    expect(mounted!.container.textContent).toContain("10.0.0.8");
    expect(mounted!.container.textContent).toContain("10.0.0.9");
    for (const label of ["Current session only", "All sessions"]) {
      expect(
        [...mounted!.container.querySelectorAll("button")].some(
          (b) => b.textContent?.trim() === label,
        ),
      ).toBe(false);
    }
  });

  it("mount list requests the current session and excludes unmanaged and other-session entries", async () => {
    mocks.mountList.mockResolvedValue([
      { id: "m1", localPoint: "Z:", remote: "owner@host:/data", sessionId: "s1", managed: true, createdAt: 1 },
      { id: "m2", localPoint: "Y:", remote: "system@host:/data", sessionId: null, managed: false, createdAt: null },
      { id: "m3", localPoint: "X:", remote: "other@host:/data", sessionId: "s2", managed: true, createdAt: 1 },
    ]);
    mountMountPanel("s1");
    await flush();
    expect(mocks.mountList).toHaveBeenCalledWith({ sessionId: "s1", forceRefresh: true });
    expect(mounted!.container.textContent).toContain("owner@host:/data");
    expect(mounted!.container.textContent).not.toContain("system@host:/data");
    expect(mounted!.container.textContent).not.toContain("other@host:/data");
    expect(
      [...mounted!.container.querySelectorAll("button")].filter(
        (button) => button.textContent?.trim() === "Unmount",
      ),
    ).toHaveLength(1);
  });

  it("sessionless mount panel shows a connection prompt without requesting a global mount list", async () => {
    mountMountPanel(null);
    await flush();
    expect(mocks.mountList).not.toHaveBeenCalled();
    expect(mounted!.container.textContent).toContain("Connect an SSH asset to view mounts");
  });
});
