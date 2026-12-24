/** @vitest-environment jsdom */

import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  get: vi.fn(),
  connectAsset: vi.fn(),
  toast: vi.fn(),
  known: vi.fn(),
  ask: vi.fn(),
}));

vi.mock("../../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/commands")>();
  return {
    ...actual,
    assetApi: { ...actual.assetApi, get: mocks.get },
    sessionApi: { ...actual.sessionApi, connectionKnown: mocks.known },
  };
});
vi.mock("../../ui/dialogs", async (importOriginal) => ({ ...(await importOriginal<typeof import("../../ui/dialogs")>()), ask: mocks.ask }));

vi.mock("../../app/store", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../app/store")>();
  return { ...actual, connectAsset: mocks.connectAsset };
});

import {
  assetDeepLink,
  copyAssetDeepLink,
  hostDeepLink,
  openDeepLink,
  parseDeepLinkAssetId,
  parseHostDeepLinkId,
} from "../../app/deepLink";
import { useUi } from "../../app/store";
import type { Asset } from "../../ipc/commands";

function assetOf(extra: Partial<Asset> & { id: string; name: string }): Asset {
  return {
    groupId: null,
    kind: "ssh",
    host: "10.0.0.8",
    port: 22,
    username: "root",
    authKind: "password",
    keyPath: null,
    credId: null,
    options: {},
    tags: "",
    note: "",
    sort: 0,
    createdAt: 1,
    updatedAt: 1,
    deletedAt: null,
    builtin: false,
    ...extra,
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.known.mockResolvedValue({ known: true, viaJump: false, runsCommand: false });
  mocks.ask.mockResolvedValue(false);
  useUi.setState({ pushToast: mocks.toast });
});

describe("parseDeepLinkAssetId", () => {
  it("parses nexterm://connect/<id>", () => {
    expect(parseDeepLinkAssetId("nexterm://connect/a-1")).toBe("a-1");
    expect(parseDeepLinkAssetId("nexterm://connect/a-1/")).toBe("a-1");
    expect(parseDeepLinkAssetId("nexterm://connect/a%20b")).toBe("a b");
    expect(parseDeepLinkAssetId("  nexterm://connect/a-1  ")).toBe("a-1");
  });

  it("rejects other shapes", () => {
    expect(parseDeepLinkAssetId("")).toBeNull();
    expect(parseDeepLinkAssetId("nexterm://connect/")).toBeNull();
    expect(parseDeepLinkAssetId("nexterm://open/a-1")).toBeNull();
    expect(parseDeepLinkAssetId("nexterm://connect/a-1/extra")).toBeNull();
    expect(parseDeepLinkAssetId("https://connect/a-1")).toBeNull();
    expect(parseDeepLinkAssetId("nexterm://connect/%ZZ")).toBeNull();
  });
});

describe("openDeepLink", () => {
  it("opens the corresponding workspace when the asset exists", async () => {
    mocks.get.mockResolvedValue(assetOf({ id: "a-1", name: "web-1", credId: "cred-1" }));
    await openDeepLink("nexterm://connect/a-1");
    expect(mocks.get).toHaveBeenCalledWith("a-1");
    expect(mocks.connectAsset).toHaveBeenCalledWith({
      id: "a-1",
      name: "web-1",
      kind: "ssh",
      credId: "cred-1",
    });
  });

  it("asks with name and address before connecting to an asset nobody connected to here", async () => {
    mocks.get.mockResolvedValue(assetOf({ id: "a-1", name: "web-1" }));
    mocks.known.mockResolvedValue({ known: false, viaJump: false, runsCommand: false });
    await openDeepLink("nexterm://connect/a-1");
    expect(mocks.connectAsset).not.toHaveBeenCalled();
    expect(mocks.ask.mock.calls[0][0]).toContain("web-1");
    expect(mocks.ask.mock.calls[0][0]).toContain("root@10.0.0.8:22");

    mocks.ask.mockResolvedValue(true);
    mocks.known.mockRejectedValue(new Error("offline"));
    await openDeepLink("nexterm://connect/a-1");
    expect(mocks.ask).toHaveBeenCalledTimes(2);
    expect(mocks.connectAsset).toHaveBeenCalledTimes(1);
  });

  it("says in the question that connecting runs a command or signs in to a jump host", async () => {
    mocks.get.mockResolvedValue(assetOf({ id: "a-1", name: "web-1" }));
    const question = async () => {
      mocks.ask.mockClear();
      await openDeepLink("nexterm://connect/a-1");
      return mocks.ask.mock.calls[0][0] as string;
    };
    mocks.known.mockResolvedValue({ known: false, viaJump: false, runsCommand: false });
    expect(await question()).not.toMatch(/jump host|ProxyCommand/);
    mocks.known.mockResolvedValue({ known: false, viaJump: true, runsCommand: false });
    expect(await question()).toContain("sign in to the jump host");
    mocks.known.mockResolvedValue({ known: false, viaJump: false, runsCommand: true });
    expect(await question()).toContain("run that command");
    // The check failed: the settings of the asset itself still show it.
    mocks.known.mockRejectedValue(new Error("offline"));
    mocks.get.mockResolvedValue(assetOf({ id: "a-1", name: "web-1", options: { proxyCommand: "nc %h %p" } }));
    expect(await question()).toContain("run that command");
  });

  it("connects at once to an asset the user connected to before", async () => {
    mocks.get.mockResolvedValue(assetOf({ id: "a-1", name: "web-1" }));
    await openDeepLink("nexterm://connect/a-1");
    expect(mocks.known).toHaveBeenCalledWith("a-1");
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(mocks.connectAsset).toHaveBeenCalledTimes(1);
  });

  it("shows an error and does not connect when the asset is missing", async () => {
    mocks.get.mockRejectedValue({ code: "not_found", message: "missing" });
    await openDeepLink("nexterm://connect/nope");
    expect(mocks.connectAsset).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith(
      "error",
      expect.stringContaining("Failed to open the asset the link points to. Make sure the asset still exists and try again"),
    );
  });

  it("shows an error and does not connect when the asset is deleted", async () => {
    mocks.get.mockResolvedValue(assetOf({ id: "a-1", name: "web-1", deletedAt: 5 }));
    await openDeepLink("nexterm://connect/a-1");
    expect(mocks.connectAsset).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith(
      "error",
      expect.stringContaining("Failed to open the asset the link points to. Make sure the asset still exists and try again"),
    );
  });

  it("shows an error for an unrecognized link", async () => {
    await openDeepLink("nexterm://wat");
    expect(mocks.get).not.toHaveBeenCalled();
    expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining("Unrecognized"));
  });
});

describe("copyAssetDeepLink", () => {
  it("writes the nexterm:// link to the clipboard", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    expect(assetDeepLink("a-1")).toBe("nexterm://connect/a-1");
    copyAssetDeepLink("a-1");
    expect(writeText).toHaveBeenCalledWith("nexterm://connect/a-1");
    await vi.waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith("success", expect.stringContaining("Link copied")),
    );
  });

  it("shows a retry error when copying fails", async () => {
    Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
    copyAssetDeepLink("a-1");
    await vi.waitFor(() =>
      expect(mocks.toast).toHaveBeenCalledWith("error", "Copy failed. Try again."),
    );
  });
});

describe("host detail links", () => {
  function hostTabs() {
    return useUi.getState().workspaces.flatMap((w) => w.panes.flatMap((p) => p.tabs)).filter((t) => t.kind === "host");
  }

  it("round-trips asset and device ids", () => {
    expect(hostDeepLink("a-1")).toBe("nexterm://host/a-1");
    expect(parseHostDeepLinkId(hostDeepLink("a-1"))).toBe("a-1");
    expect(parseHostDeepLinkId(hostDeepLink("device/d-1"))).toBe("device/d-1");
    expect(parseHostDeepLinkId("nexterm://host/")).toBeNull();
    expect(parseHostDeepLinkId("nexterm://host/a/b")).toBeNull();
    expect(parseHostDeepLinkId("nexterm://connect/a-1")).toBeNull();
    expect(parseDeepLinkAssetId(hostDeepLink("a-1"))).toBeNull();
  });

  it("opens the detail page without connecting", async () => {
    useUi.setState({ workspaces: [], activeWorkspaceId: null });
    await openDeepLink(hostDeepLink("device/d-1"));
    expect(hostTabs().map((t) => t.assetId)).toEqual(["device/d-1"]);
    expect(mocks.connectAsset).not.toHaveBeenCalled();
    expect(mocks.get).not.toHaveBeenCalled();

    // A second host opens its own detail tab; reopening the first focuses it instead of adding another.
    await openDeepLink(hostDeepLink("a-2"));
    expect(hostTabs().map((t) => t.assetId)).toEqual(["device/d-1", "a-2"]);
    await openDeepLink(hostDeepLink("device/d-1"));
    expect(hostTabs().map((t) => t.assetId)).toEqual(["device/d-1", "a-2"]);
    expect(useUi.getState().workspaces.every((w) => w.kind === "tools")).toBe(true);
  });

  it("caps the host id length", () => {
    expect(parseHostDeepLinkId(hostDeepLink("a".repeat(256)))).toBe("a".repeat(256));
    expect(parseHostDeepLinkId(hostDeepLink("a".repeat(257)))).toBeNull();
  });

  it.each([["nexterm://host/"], ["nexterm://host/%ZZ"], [`nexterm://host/${"a".repeat(300)}`]])(
    "shows a toast and opens no page for %s",
    async (link) => {
      useUi.setState({ workspaces: [], activeWorkspaceId: null });
      await openDeepLink(link);
      expect(hostTabs()).toEqual([]);
      expect(mocks.toast).toHaveBeenCalledWith("error", "Invalid host link");
      expect(mocks.get).not.toHaveBeenCalled();
    },
  );
});
