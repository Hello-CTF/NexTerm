/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { chooseSelectOption, click, clickButton, flush, mount, mountWithClient, setInputValue, waitFor, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  discover: vi.fn(),
  sync: vi.fn(),
  watchStatus: vi.fn(),
  setWatch: vi.fn(),
  groupList: vi.fn(),
  ask: vi.fn(),
  mobileShell: vi.fn(() => false),
  call: vi.fn(),
}));

vi.mock("../../ipc/inventoryApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/inventoryApi")>();
  return {
    ...actual,
    inventoryApi: {
      discover: mocks.discover,
      sync: mocks.sync,
      sshWatchStatus: mocks.watchStatus,
      setSshWatch: mocks.setWatch,
    },
  };
});
vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return { ...actual, assetApi: { ...actual.assetApi, groupList: mocks.groupList }, call: mocks.call };
});
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});
vi.mock("../../app/phoneApp", () => ({ isPhoneApp: mocks.mobileShell }));

import { InventoryDialog } from "../../features/explorer/InventoryDialog";
import { ResetLiveOperationRegistry } from "../../features/explorer/InventoryTargetActions";
import { useUi } from "../../app/store";
import { useAuth } from "../../features/auth/store";

const DISCOVERY = {
  source: "docker-context",
  items: [
    { key: "context/prod", kind: "docker-context", name: "prod", host: "ssh://ops@prod", port: null, username: null, authKind: null, keyPath: null, credId: null, options: {} },
    { key: "context/local", kind: "docker-context", name: "local", host: "unix:///docker.sock", port: null, username: null, authKind: null, keyPath: null, credId: null, options: {} },
  ],
  warnings: [],
};
const DOCKER_TARGET = { type: "context", name: "prod", dockerEndpoint: "ssh://ops@prod.example" };
const EXEC_DISCOVERY = {
  source: "docker-context",
  items: [
    { key: "context/prod", kind: "docker-context", name: "prod", host: "ssh://ops@prod.example", port: null, username: null, authKind: null, keyPath: null, credId: null, options: { inventoryTarget: DOCKER_TARGET } },
  ],
  warnings: [],
};
const K8S_DISCOVERY = {
  source: "kubernetes",
  items: [
    { key: "pod/ops/api-0", kind: "kubernetes", name: "ops/api-0", host: null, port: null, username: null, authKind: null, keyPath: null, credId: null, options: { inventoryTarget: { type: "pod", context: "staging", namespace: "ops", pod: "api-0", container: "app", containers: ["app", "sidecar"] } } },
    { key: "context/staging", kind: "kubernetes", name: "staging", host: null, port: null, username: null, authKind: null, keyPath: null, credId: null, options: { inventoryTarget: { type: "context", name: "staging", cluster: "staging-cluster" } } },
  ],
  warnings: [],
};
const SYNC_RESULT = { groupId: "g1", created: 1, updated: 0, removed: 0, unchanged: 0, warnings: [] };
const DOCKER_SESSION = { id: "sess-1", assetId: "asset-1", name: "prod-host", kind: "docker", status: "connected" as const, tabs: [], createdAt: 1 };

let mounted: MountedView | undefined;

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  ResetLiveOperationRegistry();
  useAuth.setState({ user: null });
  useUi.setState({ sessions: [] });
  mocks.groupList.mockResolvedValue([{ id: "g1", parentId: null, name: "fleet", sort: 0, createdAt: 1, updatedAt: 1 }]);
  mocks.discover.mockResolvedValue(DISCOVERY);
  mocks.sync.mockResolvedValue(SYNC_RESULT);
  mocks.watchStatus.mockResolvedValue({ watching: false, path: "/home/demo/.ssh/config", lastSyncAt: null, lastResult: null, lastError: "" });
  mocks.setWatch.mockResolvedValue({ watching: true, path: "/tmp/config", groupId: "g1", lastSyncAt: 1, lastResult: SYNC_RESULT, lastError: "" });
  mocks.ask.mockResolvedValue(false);
  mounted = mountWithClient(createElement(InventoryDialog, { onClose: () => undefined }));
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  useUi.setState({ accountEpoch: 0, sessions: [] });
  useAuth.setState({ user: null });
  ResetLiveOperationRegistry();
});

describe("dynamic inventory dialog on a multi-user server", () => {
  const TEXTS = [
    "The multi-user server does not support importing from a server path: it would read SSH config and private keys on the server",
    "The multi-user server does not support importing from a server path: it would read Docker contexts on the server",
    "The multi-user server does not support importing from kubeconfig: it would read the kubeconfig on the server, which shares credentials across accounts",
  ];

  it("disables every server-reading source with its reason and never calls the IPC", async () => {
    mounted?.unmount();
    useAuth.setState({ user: { id: "u1", username: "alice" } as never });
    mounted = mountWithClient(createElement(InventoryDialog, { onClose: () => undefined }));
    await flush();
    const c = mounted.container;
    const buttons = [...c.querySelectorAll<HTMLButtonElement>(".nx-segment-item")];
    expect(buttons).toHaveLength(3);
    for (const button of buttons) expect(button.disabled).toBe(true);
    const notes = [...c.querySelectorAll('[role="note"]')].map((n) => n.textContent);
    for (const text of TEXTS) expect(notes).toContain(`↳ ${text}`);
    const find = (label: string) => [...c.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label)!;
    expect(find("Preview").disabled).toBe(true);
    expect(find("Sync now and turn on auto sync").disabled).toBe(true);
    click(find("Preview"));
    await flush();
    expect(mocks.discover).not.toHaveBeenCalled();
    expect(mocks.sync).not.toHaveBeenCalled();
    expect(mocks.setWatch).not.toHaveBeenCalled();
  });

  it("keeps the sources usable without an account", () => {
    const buttons = [...mounted!.container.querySelectorAll<HTMLButtonElement>(".nx-segment-item")];
    for (const button of buttons) expect(button.disabled).toBe(false);
    expect(mounted!.container.querySelector('[role="note"]')).toBeNull();
  });
});

describe("dynamic inventory dialog", () => {
  it("discovers read-only candidates and syncs only selected Docker keys", async () => {
    clickButton(mounted!.container, "Docker contexts");
    chooseSelectOption(mounted!.container, "Sync to group", "fleet");
    clickButton(mounted!.container, "Preview");
    await waitFor(() => expect(mocks.discover).toHaveBeenCalledWith("docker-context", undefined));
    await waitFor(() => expect(mounted!.container.querySelectorAll('input[aria-label^="Select inventory item"]').length).toBe(2));
    const local = mounted!.container.querySelector<HTMLInputElement>('input[aria-label="Select inventory item local"]')!;
    expect(local.checked).toBe(true);
    click(local);
    clickButton(mounted!.container, "Sync selected hosts");
    await waitFor(() => expect(mocks.sync).toHaveBeenCalledWith({ source: "docker-context", groupId: "g1", keys: ["context/prod"] }));
    expect(mounted!.container.textContent).toContain("Added 1");
  });

  it("requires confirmation before synchronizing an empty selection", async () => {
    clickButton(mounted!.container, "Docker contexts");
    clickButton(mounted!.container, "Preview");
    await waitFor(() => expect(mocks.discover).toHaveBeenCalledWith("docker-context", undefined));
    await waitFor(() => expect(mounted!.container.querySelectorAll('input[aria-label^="Select inventory item"]').length).toBe(2));
    clickButton(mounted!.container, "Deselect all");
    clickButton(mounted!.container, "Sync selected hosts");
    await flush();
    expect(mocks.ask).toHaveBeenCalledWith(expect.stringContaining("Continuing will remove all assets this source imported under the current account"), expect.objectContaining({ kind: "warning" }));
    expect(mocks.sync).not.toHaveBeenCalled();
  });

  it("never syncs when A's empty-selection confirmation resolves true after an account switch", async () => {
    mounted?.unmount();
    // A and B share the one QueryClient, exactly like the running app.
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const mountDialog = () =>
      mount(createElement(QueryClientProvider, { client }, createElement(InventoryDialog, { onClose: () => undefined })));

    // A opens the dialog, discovers Docker candidates, and starts an empty-selection sync;
    // the confirmation stays pending across the account switch.
    let resolveAsk!: (value: boolean) => void;
    mocks.ask.mockImplementation(() => new Promise((resolve) => {
      resolveAsk = resolve;
    }));
    mocks.watchStatus.mockResolvedValue({ watching: true, path: "/home/a/.ssh/config", groupId: "g1", lastSyncAt: 1, lastResult: null, lastError: "" });
    mounted = mountDialog();
    clickButton(mounted!.container, "Docker contexts");
    clickButton(mounted!.container, "Preview");
    await waitFor(() => expect(mocks.discover).toHaveBeenCalledWith("docker-context", undefined));
    await waitFor(() => expect(mounted!.container.querySelectorAll('input[aria-label^="Select inventory item"]').length).toBe(2));
    clickButton(mounted!.container, "Deselect all");
    clickButton(mounted!.container, "Sync selected hosts");
    await waitFor(() => expect(mocks.ask).toHaveBeenCalled());

    // Account switch: the epoch bumps, the asset tree remounts the dialog, and the account
    // query keys reset (the accountSwitch wiring), all before B loads its own state.
    act(() => {
      useUi.getState().advanceAccountEpoch();
    });
    mounted?.unmount();
    await act(async () => {
      await client.resetQueries({ queryKey: ["inventory-ssh-watch"] });
    });

    // B loads its own watch status on the same client.
    mocks.watchStatus.mockResolvedValue({ watching: true, path: "/home/b/.ssh/config", groupId: "g1", lastSyncAt: 2, lastResult: null, lastError: "" });
    mounted = mountDialog();
    await waitFor(() =>
      expect(client.getQueryData(["inventory-ssh-watch"])).toMatchObject({ watching: true, path: "/home/b/.ssh/config" }),
    );
    const groupCallsAfterBLoads = mocks.groupList.mock.calls.length;

    // A's confirmation resolves true late: the empty-keys sync must never fire.
    resolveAsk(true);
    await flush();

    expect(mocks.sync).not.toHaveBeenCalled();
    expect(mocks.groupList.mock.calls.length).toBe(groupCallsAfterBLoads);
    expect(client.getQueryData(["inventory-ssh-watch"])).toMatchObject({ watching: true, path: "/home/b/.ssh/config" });
    // A's sync result badges must not render in B's dialog.
    expect(mounted!.container.textContent).not.toMatch(/Added \d/);
    expect(mounted!.container.textContent).not.toContain("Removed 1");
  });

  it("starts SSH watching with the selected path and group", async () => {
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="~/.ssh/config"]')!, "/tmp/config");
    chooseSelectOption(mounted!.container, "Sync to group", "fleet");
    clickButton(mounted!.container, "Sync now and turn on auto sync");
    await waitFor(() => expect(mocks.setWatch).toHaveBeenCalledWith({ enabled: true, path: "/tmp/config", groupId: "g1" }));
    expect(mounted!.container.textContent).toContain("Turn off auto sync");
    expect(mounted!.container.textContent).toContain("Added 1");
  });

  it("keeps B's watch cache and UI when A's setSshWatch resolves late after an account switch", async () => {
    mounted?.unmount();
    // A and B share the one QueryClient, exactly like the running app.
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const mountDialog = () =>
      mount(createElement(QueryClientProvider, { client }, createElement(InventoryDialog, { onClose: () => undefined })));

    // A's watch status loads first.
    mocks.watchStatus.mockResolvedValue({ watching: false, path: "/home/a/.ssh/config", groupId: null, lastSyncAt: null, lastResult: null, lastError: "" });
    mounted = mountDialog();
    await waitFor(() => expect(mocks.watchStatus).toHaveBeenCalled());

    // A starts watching; the RPC stays pending across the account switch.
    let resolveWatch!: (value: unknown) => void;
    mocks.setWatch.mockImplementation(() => new Promise((resolve) => {
      resolveWatch = resolve;
    }));
    setInputValue(mounted!.container.querySelector<HTMLInputElement>('input[placeholder="~/.ssh/config"]')!, "/home/a/.ssh/config");
    clickButton(mounted!.container, "Sync now and turn on auto sync");
    await waitFor(() => expect(mocks.setWatch).toHaveBeenCalledWith({ enabled: true, path: "/home/a/.ssh/config" }));

    // Account switch: the epoch bumps, the asset tree remounts the dialog, and the account
    // query keys reset (the accountSwitch wiring), all before B loads its own state.
    act(() => {
      useUi.getState().advanceAccountEpoch();
    });
    mounted?.unmount();
    await act(async () => {
      await client.resetQueries({ queryKey: ["inventory-ssh-watch"] });
    });

    // B loads its own watch status on the same client.
    mocks.watchStatus.mockResolvedValue({ watching: true, path: "/home/b/.ssh/config", groupId: "g1", lastSyncAt: 2, lastResult: null, lastError: "" });
    mounted = mountDialog();
    const pathInput = mounted!.container.querySelector<HTMLInputElement>('input[placeholder="~/.ssh/config"]')!;
    await waitFor(() =>
      expect(client.getQueryData(["inventory-ssh-watch"])).toMatchObject({ watching: true, path: "/home/b/.ssh/config" }),
    );
    // The path-sync effect commits to the DOM on the next flush after the cache write.
    await flush();
    expect(pathInput.value).toBe("/home/b/.ssh/config");

    // A's late resolve must only settle the old component, never write B's cache or UI.
    resolveWatch({ watching: true, path: "/home/a/.ssh/config", groupId: "group-a", lastSyncAt: 1, lastResult: SYNC_RESULT, lastError: "" });
    await flush();

    expect(client.getQueryData(["inventory-ssh-watch"])).toMatchObject({ watching: true, path: "/home/b/.ssh/config" });
    expect(pathInput.value).toBe("/home/b/.ssh/config");
    expect(mounted!.container.textContent).not.toContain("/home/a/.ssh/config");
    expect(mounted!.container.textContent).not.toContain("group-a");
  });

  it("restores the active watch path and group when reopened", async () => {
    mounted?.unmount();
    mocks.watchStatus.mockResolvedValue({
      watching: true,
      path: "/custom/ssh-config",
      groupId: "g1",
      lastSyncAt: 1,
      lastResult: null,
      lastError: "",
    });
    mocks.discover.mockResolvedValue({ source: "ssh-config", items: [], warnings: [] });
    mounted = mountWithClient(createElement(InventoryDialog, { onClose: () => undefined }));
    const path = mounted!.container.querySelector<HTMLInputElement>('input[placeholder="~/.ssh/config"]')!;
    const group = mounted!.container.querySelector<HTMLButtonElement>("#inventory-group")!;
    await waitFor(() => expect(mocks.watchStatus).toHaveBeenCalled());
    await waitFor(() => expect(mounted!.container.textContent).toContain("Turn off auto sync"));
    await waitFor(() => {
      expect(path.value).toBe("/custom/ssh-config");
      expect(group.textContent).toBe("fleet");
    });
    clickButton(mounted!.container, "Preview");
    await waitFor(() => expect(mocks.discover).toHaveBeenCalledWith("ssh-config", "/custom/ssh-config"));
    clickButton(mounted!.container, "Sync all");
    await waitFor(() => expect(mocks.sync).toHaveBeenCalledWith({ source: "ssh-config", path: "/custom/ssh-config", groupId: "g1" }));
  });

  it("states the Kubernetes inventory-only context and one-shot pod exec boundary", () => {
    clickButton(mounted!.container, "Kubernetes");
    expect(mounted!.container.textContent).toContain("the pods under the current context");
    expect(mounted!.container.textContent).toContain("does not change the cluster");
    expect(mounted!.container.textContent).toContain("You can run one-off commands on a pod");
    expect(mounted!.container.textContent).toContain("you cannot open an interactive terminal");
  });

  it("executes a discovered docker context target through the dialog", async () => {
    act(() => {
      useUi.setState({ sessions: [DOCKER_SESSION] });
    });
    mocks.discover.mockResolvedValue(EXEC_DISCOVERY);
    clickButton(mounted!.container, "Docker contexts");
    clickButton(mounted!.container, "Preview");
    await flush();
    await waitFor(() => expect(mounted!.container.querySelectorAll('input[aria-label^="Select inventory item"]').length).toBe(1));

    clickButton(mounted!.container, "Run commands");
    expect(mounted!.container.textContent).toContain("context/prod");
    // Server mode (the web transport under test) requires the caller's own
    // managed session for docker-context exec.
    setInputValue(mounted!.container.querySelector('input[aria-label="Commands"]')!, "uname -a");
    setInputValue(mounted!.container.querySelector('input[aria-label="Containers"]')!, "web");
    chooseSelectOption(mounted!.container, "Managed session", "prod-host");
    mocks.call.mockResolvedValue({ output: "Linux\n", exitCode: 0 });
    clickButton(mounted!.container, "Run");
    await flush();

    expect(mocks.call).toHaveBeenCalledTimes(1);
    const [cmd, args] = mocks.call.mock.calls[0];
    expect(cmd).toBe("inventory_target_exec");
    expect(args.args).toMatchObject({
      kind: "docker-context",
      target: DOCKER_TARGET,
      action: "exec",
      container: "web",
      command: ["uname", "-a"],
      sessionId: "sess-1",
    });
    await waitFor(() => expect(mounted!.container.textContent).toContain("Linux"));
    expect(mounted!.container.textContent).toContain("Exit code 0");
  });

  it("offers exec only for executable kubernetes candidates", async () => {
    mocks.discover.mockResolvedValue(K8S_DISCOVERY);
    clickButton(mounted!.container, "Kubernetes");
    clickButton(mounted!.container, "Preview");
    await flush();
    await waitFor(() => expect(mounted!.container.querySelectorAll('input[aria-label^="Select inventory item"]').length).toBe(2));

    // The pod candidate offers the exec disclosure; the context candidate does not.
    const disclosures = [...mounted!.container.querySelectorAll("button")].filter((button) => button.textContent?.trim() === "Run commands");
    expect(disclosures.length).toBe(1);
    clickButton(mounted!.container, "Run commands");
    expect(mounted!.container.textContent).toContain("ops/api-0");
    const select = mounted!.container.querySelector<HTMLButtonElement>('button[aria-label="Containers"]')!;
    click(select);
    expect([...mounted!.container.querySelectorAll('[role="listbox"] [role="option"]')].map((option) => option.textContent)).toEqual(["app", "sidecar"]);
    click(select);
    // Kubernetes pod exec runs through the server-side gate, no managed session.
    expect(mounted!.container.querySelector('button[aria-label="Managed session"]')).toBeNull();
  });

  it("keeps an in-flight exec bound to its launching account across an account switch", async () => {
    // Account owners cannot import Docker contexts from the server, so the candidate list is loaded
    // before the account signs in; the exec binding under test only depends on the account at launch.
    mocks.discover.mockResolvedValue(EXEC_DISCOVERY);
    clickButton(mounted!.container, "Docker contexts");
    clickButton(mounted!.container, "Preview");
    await flush();
    await waitFor(() => expect(mounted!.container.querySelectorAll('input[aria-label^="Select inventory item"]').length).toBe(1));
    act(() => {
      useAuth.setState({ user: { id: "user-a", username: "a", display_name: "A", role: "user", state: "active", must_change_password: false, mfa_enabled: false, created_at: 1, updated_at: 1, last_login_at: 1 } });
      useUi.setState({ sessions: [DOCKER_SESSION] });
    });
    clickButton(mounted!.container, "Run commands");
    setInputValue(mounted!.container.querySelector('input[aria-label="Commands"]')!, "true");
    setInputValue(mounted!.container.querySelector('input[aria-label="Containers"]')!, "web");
    chooseSelectOption(mounted!.container, "Managed session", "prod-host");
    let resolveExec!: (value: { output: string; exitCode: number }) => void;
    mocks.call.mockImplementation(() => new Promise<{ output: string; exitCode: number }>((resolve) => { resolveExec = resolve; }));
    clickButton(mounted!.container, "Run");
    await flush();
    expect(mounted!.container.textContent).toContain("Running…");

    // Account switch: the tracked operation stays bound to user-a with the
    // switch-back note, and its late settle never renders on user-b's page.
    act(() => {
      useAuth.setState({ user: { id: "user-b", username: "b", display_name: "B", role: "user", state: "active", must_change_password: false, mfa_enabled: false, created_at: 1, updated_at: 1, last_login_at: 1 } });
    });
    await flush();
    expect(mounted!.container.textContent).toContain("switch back to the account that started it to cancel");

    await act(async () => { resolveExec({ output: "A-SECRET\n", exitCode: 0 }); });
    await flush();
    expect(mounted!.container.textContent).not.toContain("A-SECRET");
  });
});

describe("inventory sources in the phone apps", () => {
  it("keeps the SSH config and explains why docker and kubectl sources are off", async () => {
    mocks.mobileShell.mockReturnValue(true);
    try {
      mounted = mountWithClient(createElement(InventoryDialog, { onClose: () => undefined }));
      await flush();
      const disabled = (label: string) => [...mounted!.container.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === label)?.disabled;
      expect([disabled("SSH config file"), disabled("Docker contexts"), disabled("Kubernetes")]).toEqual([false, true, true]);
      expect(mounted.container.querySelector('[role="note"]')?.textContent).toContain("docker and kubectl");
    } finally {
      mocks.mobileShell.mockReturnValue(false);
    }
  });
});
