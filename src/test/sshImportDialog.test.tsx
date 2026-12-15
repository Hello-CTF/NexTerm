/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  click,
  clickButton,
  flush,
  mount,
  setInputValue,
  chooseSelectOption,
  waitFor,
  type MountedView,
} from "./features/reactTestUtils";
import type { SshImportPreviewDto } from "../ipc/types";

const mocks = vi.hoisted(() => {
  (window as unknown as Record<string, unknown>).__NEXTERM_TRANSPORT__ = "desktop";
  return {
    preview: vi.fn(),
    apply: vi.fn(),
    groupList: vi.fn(),
    sessionConnect: vi.fn(),
    toast: vi.fn(),
  };
});
const platformMocks = vi.hoisted(() => ({ mac: true, mobile: false }));
vi.mock("../app/platform", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../app/platform")>();
  return { ...actual, isMac: () => platformMocks.mac, isMobile: () => platformMocks.mobile };
});
const gateMocks = vi.hoisted(() => ({
  ensureVaultInit: vi.fn(),
  vaultStatus: { initialized: true, unlocked: true },
}));
vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    assetApi: { ...actual.assetApi, groupList: mocks.groupList },
    sessionApi: { connect: mocks.sessionConnect },
    sshImportApi: { preview: mocks.preview, apply: mocks.apply },
  };
});
vi.mock("../features/credentials/useVaultInitGate", () => ({
  useVaultInitGate: () => ({
    ensureVaultInit: gateMocks.ensureVaultInit,
    vaultInitGate: null,
    vaultStatus: gateMocks.vaultStatus,
  }),
}));

import { SshImportDialog } from "../features/explorer/SshImportDialog";
import { useUi } from "../app/store";

const PREVIEW: SshImportPreviewDto = {
  source: "ssh-config",
  path: "/home/demo/.ssh/config",
  hosts: [
    {
      id: "h0",
      alias: "bastion",
      hostname: "bastion.example.com",
      port: 22,
      username: "admin",
      identityFiles: [],
      keyName: "",
      keyFingerprint: "",
      proxyJump: "",
      authMethod: "agent",
      source: "ssh-config",
      action: "add",
      warnings: [],
    },
    {
      id: "h1",
      alias: "web-01",
      hostname: "127.0.0.1",
      port: 22,
      username: "deploy",
      identityFiles: [],
      keyName: "",
      keyFingerprint: "",
      proxyJump: "",
      authMethod: "agent",
      source: "ssh-config",
      action: "skip-duplicate",
      warnings: ["Alias web-01 already exists with the same endpoint"],
    },
    {
      id: "h2",
      alias: "nat-01",
      hostname: "nat-new.example.com",
      port: 22,
      username: "root",
      identityFiles: [],
      keyName: "",
      keyFingerprint: "",
      proxyJump: "",
      authMethod: "agent",
      source: "ssh-config",
      action: "conflict-alias",
      warnings: ["Alias nat-01 is already used by an asset with a different endpoint"],
    },
  ],
  keys: [
    {
      id: "k0",
      aliases: ["id_rsa_demo"],
      fingerprint: "SHA256:abc123",
      keyType: "ssh-rsa",
      path: "/home/demo/.ssh/id_rsa_demo",
      source: "ssh-config",
      action: "add",
      warnings: [],
    },
    {
      id: "k1",
      aliases: ["id_ed25519_demo"],
      fingerprint: "SHA256:def456",
      keyType: "ssh-ed25519",
      path: "/home/demo/.ssh/id_ed25519_demo",
      source: "ssh-config",
      action: "add",
      warnings: [],
    },
  ],
  diagnostics: [
    { code: "host-pattern-skipped", source: "~/.ssh/config:12", message: "Wildcard pattern skipped" },
    { code: "duplicate-alias", source: "~/.ssh/config:20", message: "Host merged" },
  ],
  truncated: false,
};

let mounted: MountedView | undefined;

function mountDialog(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(
    createElement(
      QueryClientProvider,
      { client },
      createElement(SshImportDialog, { onClose: () => undefined }),
    ),
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  platformMocks.mac = true;
  platformMocks.mobile = false;
  useUi.setState({ pushToast: mocks.toast, appDialog: null });
  gateMocks.ensureVaultInit.mockResolvedValue(true);
  gateMocks.vaultStatus = { initialized: true, unlocked: true };
  mocks.groupList.mockResolvedValue([{ id: "g1", parentId: null, name: "Production", sort: 0, createdAt: 1, updatedAt: 1 }]);
  mocks.preview.mockResolvedValue(PREVIEW);
  mocks.apply.mockResolvedValue({
    assetsCreated: 2,
    assetsUpdated: 0,
    credentialsCreated: 1,
    credentialsUpdated: 0,
    skipped: 1,
    warnings: [],
  });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("SSH import dialog", () => {
  it("requires explicit confirmation before previewing a Termius source", async () => {
    mounted = mountDialog();
    clickButton(mounted.container, "Termius");
    const previewButton = [...mounted.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Preview",
    )!;
    expect(previewButton.disabled).toBe(true);

    const confirmBox = [...mounted.container.querySelectorAll<HTMLInputElement>("input[type=checkbox]")][0]!;
    click(confirmBox);
    await flush();
    expect(previewButton.disabled).toBe(false);

    clickButton(mounted.container, "Preview");
    await waitFor(() =>
      expect(mocks.preview).toHaveBeenCalledWith({
        source: "termius",
        path: undefined,
        confirmed: true,
      }),
    );
  });

  it("disables Termius with a reason on non-macOS desktop platforms", () => {
    platformMocks.mac = false;
    mounted = mountDialog();
    const button = [...mounted.container.querySelectorAll("button")].find(
      (candidate) => candidate.textContent?.trim() === "Termius",
    ) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    expect(mounted.container.textContent).toContain("supported on macOS only");
    expect(mocks.preview).not.toHaveBeenCalled();
  });

  it("passes the selected group and normalized common tags to apply", async () => {
    mounted = mountDialog();
    await waitFor(() => expect(mocks.groupList).toHaveBeenCalled());
    await flush();
    chooseSelectOption(mounted.container, "Import to group", "Production");
    setInputValue(mounted.container.querySelector<HTMLInputElement>("#ssh-import-tags")!, " prod, PROD, 欧洲 ");
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();
    clickButton(mounted.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    expect(mocks.apply).toHaveBeenCalledWith(expect.objectContaining({ groupId: "g1", tags: "prod, 欧洲" }));
  });

  it("shows conflict badges, diagnostics, and default selections in preview", async () => {
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Add");
    expect(text).toContain("Duplicate · skipped");
    expect(text).toContain("Alias conflict");
    expect(text).toContain("Wildcard Host not imported as a host");
    expect(text).toContain("Repeated Host merged");
    expect(text).not.toContain("duplicate-alias");
    expect(text).toContain("3 hosts (1 can be added)");

    const bastionBox = mounted.container.querySelector<HTMLInputElement>(
      'input[aria-label="Import host bastion"]',
    )!;
    expect(bastionBox.checked).toBe(true);
    const dupBox = mounted.container.querySelector<HTMLInputElement>(
      'input[aria-label="Import host web-01"]',
    );
    expect(dupBox).toBeNull();
  });

  it("shows import results and refreshes queries after applying", async () => {
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();

    clickButton(mounted.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    await flush();
    expect(mounted.container.textContent).toContain("Hosts added 2");
    expect(mocks.apply).toHaveBeenCalledWith({
      source: "ssh-config",
      path: undefined,
      hosts: [
        { id: "h0", action: "import" },
        { id: "h1", action: "skip" },
        { id: "h2", action: "skip" },
      ],
      keys: [
        { id: "k0", action: "import" },
        { id: "k1", action: "import" },
      ],
    });
    expect(mocks.toast).toHaveBeenCalledWith(
      "success",
      expect.stringContaining("Import complete"),
    );
    expect(mocks.sessionConnect).not.toHaveBeenCalled();
  });

  it("allows conflicts to switch to overwrite and passes them to apply", async () => {
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();

    const strategy = mounted.container.querySelector<HTMLButtonElement>(
      'button[aria-label="Conflict handling for host nat-01"]',
    )!;
    expect(strategy.textContent).toBe("Skip");
    chooseSelectOption(mounted.container, "Conflict handling for host nat-01", "Overwrite items with the same name");

    clickButton(mounted.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    const args = mocks.apply.mock.calls[0]![0] as {
      hosts: { id: string; action: string }[];
    };
    expect(args.hosts).toContainEqual({ id: "h2", action: "overwrite" });
  });

  it("clears a stale preview instead of allowing another apply", async () => {
    mocks.apply.mockRejectedValue({ code: "bad_param", message: "The import preview has changed; preview again before importing" });
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();
    clickButton(mounted.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    await waitFor(() => expect(mounted!.container.textContent).toContain("preview again before importing"));
    expect(mounted.container.querySelector("button.nx-btn-primary")?.textContent).toBe("Preview");
    expect(mounted.container.textContent).not.toContain("Import selected");
  });

  it("shows preview errors and allows returning", async () => {
    mocks.preview.mockRejectedValue({ code: "bad_param", message: "SSH config file not found /x" });
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();
    expect(mounted.container.querySelector("[role=alert]")?.textContent).toContain(
      "SSH config file not found /x",
    );
    clickButton(mounted.container, "Back");
    await flush();
    expect(mounted.container.querySelector("[role=alert]")).toBeNull();
  });
});

describe("quick import from the SSH ~/.ssh directory", () => {
  it("hides the path input and omits the old path after switching from a config path to ~/.ssh", async () => {
    mounted = mountDialog();
    const pathInput = mounted.container.querySelector<HTMLInputElement>('input[placeholder="~/.ssh/config"]')!;
    setInputValue(pathInput, "/home/demo/.ssh/config");
    await flush();

    clickButton(mounted.container, "~/.ssh directory");
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("automatically discovers supported private keys");
    expect(text).toContain("no original files are modified");
    expect(mounted.container.querySelector('input[placeholder="~/.ssh/config"]')).toBeNull();
    expect(mounted.container.querySelector<HTMLInputElement>("#ssh-import-tags")?.value).toBe("");

    clickButton(mounted.container, "Preview");
    await waitFor(() =>
      expect(mocks.preview).toHaveBeenCalledWith({
        source: "ssh-home",
        path: undefined,
      }),
    );
    await flush();

    clickButton(mounted.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    expect(mocks.apply).toHaveBeenCalledWith(
      expect.objectContaining({ source: "ssh-home", path: undefined }),
    );
  });

  it("shows counts and selects new items by default; the single import button sends every row with the choice made for it", async () => {
    mounted = mountDialog();
    clickButton(mounted.container, "~/.ssh directory");
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("Import SSH hosts and keys");
    expect(text).toContain("3 hosts (1 can be added)");
    expect(text).toContain("2 keys (2 can be added)");
    expect(text).toContain("1 hosts selected · 2 keys");
    const bastionBox = mounted.container.querySelector<HTMLInputElement>(
      'input[aria-label="Import host bastion"]',
    )!;
    expect(bastionBox.checked).toBe(true);
    const edBox = mounted.container.querySelector<HTMLInputElement>(
      'input[aria-label="Import key id_ed25519_demo"]',
    )!;
    expect(edBox.checked).toBe(true);

    // Uncheck one host and one key; switch the conflicting host to overwrite.
    click(bastionBox);
    click(edBox);
    await flush();
    chooseSelectOption(mounted.container, "Conflict handling for host nat-01", "Overwrite items with the same name");
    await flush();
    expect(mounted.container.textContent).toContain("1 hosts selected · 1 keys");
    expect(mounted.container.textContent).toContain("1 of them overwrite existing items");
    expect(mounted.container.textContent).not.toContain("Import the checked new items");

    clickButton(mounted.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    expect(gateMocks.ensureVaultInit).toHaveBeenCalled();
    expect(mocks.apply).toHaveBeenCalledWith({
      source: "ssh-home",
      path: undefined,
      hosts: [
        { id: "h0", action: "skip" },
        { id: "h1", action: "skip" },
        { id: "h2", action: "overwrite" },
      ],
      keys: [
        { id: "k0", action: "import" },
        { id: "k1", action: "skip" },
      ],
    });
  });

  it("aborts import when the vault is uninitialized and the user cancels initialization", async () => {
    gateMocks.ensureVaultInit.mockResolvedValue(false);
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();

    clickButton(mounted.container, "Import selected");
    await waitFor(() => expect(gateMocks.ensureVaultInit).toHaveBeenCalled());
    await flush();
    expect(mocks.apply).not.toHaveBeenCalled();
    expect(mounted.container.textContent).toContain("Import selected");
  });
});

// Regression: a Go nil slice marshals as JSON null, and the dialog used to read
// .length on warnings, crashing the whole app UI when importing ~/.ssh on
// Windows ("Cannot read properties of null (reading 'length')").
describe("SSH import dialog tolerates null list fields", () => {
  it("renders the preview when hosts and keys carry null warnings/aliases", async () => {
    const nulled: SshImportPreviewDto = {
      ...PREVIEW,
      hosts: PREVIEW.hosts.map((host) => ({ ...host, warnings: null as unknown as string[] })),
      keys: PREVIEW.keys.map((key) => ({
        ...key,
        aliases: null as unknown as string[],
        warnings: null as unknown as string[],
      })),
      diagnostics: null as unknown as SshImportPreviewDto["diagnostics"],
    };
    mocks.preview.mockResolvedValue(nulled);
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();

    const text = mounted.container.textContent ?? "";
    expect(text).toContain("3 hosts (1 can be added)");
    expect(text).toContain("2 keys (2 can be added)");
    // key rows fall back to the fingerprint when aliases is null
    expect(text).toContain("SHA256:abc123");
  });

  it("renders the empty state when hosts and keys are null", async () => {
    const nulled = {
      ...PREVIEW,
      hosts: null as unknown as SshImportPreviewDto["hosts"],
      keys: null as unknown as SshImportPreviewDto["keys"],
      diagnostics: null as unknown as SshImportPreviewDto["diagnostics"],
    };
    mocks.preview.mockResolvedValue(nulled);
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();

    expect(mounted.container.textContent).toContain("No hosts or keys found to import");
  });
});

function manyHostsPreview(count: number): SshImportPreviewDto {
  const template = PREVIEW.hosts[0]!;
  return {
    ...PREVIEW,
    hosts: [
      ...Array.from({ length: count }, (_, index) => ({
        ...template,
        id: `m${index}`,
        alias: index % 2 === 0 ? `web-${index}` : `db-${index}`,
        hostname: `10.0.${Math.floor(index / 250)}.${index % 250}`,
        group: index % 2 === 0 ? "生产/网站" : "生产/数据库",
      })),
      { ...PREVIEW.hosts[1]!, id: "dup" },
      { ...PREVIEW.hosts[2]!, id: "conflict", alias: "nat-01" },
      {
        ...template,
        id: "endpoint",
        alias: "bastion-copy",
        action: "conflict-endpoint" as const,
        warnings: ["地址 bastion.example.com:22 已作为 \"bastion\" 导入"],
      },
      {
        ...template,
        id: "blocked",
        alias: "behind-loop",
        proxyJump: "loop",
        action: "blocked-jump" as const,
        warnings: ["跳板链经由 \"loop\" 形成循环"],
      },
    ],
    keys: [],
    diagnostics: [
      { code: "match-skipped", source: "/home/demo/.ssh/config:40", message: "Match blocks are not supported; their settings are skipped" },
      { code: "match-skipped", source: "/home/demo/.ssh/config:52", message: "Match blocks are not supported; their settings are skipped" },
    ],
  };
}

function hostBoxes(container: HTMLElement): HTMLInputElement[] {
  return [...container.querySelectorAll<HTMLInputElement>('input[type=checkbox][aria-label^="Import host "]')];
}

function appliedHosts(): Record<string, string> {
  const args = mocks.apply.mock.calls[0]![0] as { hosts: { id: string; action: string }[] };
  return Object.fromEntries(args.hosts.map((host) => [host.id, host.action]));
}

describe("SSH import preview of a large source", () => {
  async function openPreview(count: number) {
    mocks.preview.mockResolvedValue(manyHostsPreview(count));
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();
    return mounted;
  }

  it("filters by text and status, and bulk selection only touches the listed rows", async () => {
    const view = await openPreview(40);
    expect(hostBoxes(view.container)).toHaveLength(40);
    expect(view.container.textContent).toContain("40 hosts selected · 0 keys");

    clickButton(view.container, "Deselect all");
    await flush();
    expect(view.container.textContent).toContain("0 hosts selected · 0 keys");

    setInputValue(view.container.querySelector<HTMLInputElement>('input[aria-label="Filter hosts"]')!, "数据库");
    await flush();
    expect(hostBoxes(view.container)).toHaveLength(20);
    clickButton(view.container, "Select filtered results");
    await flush();
    expect(view.container.textContent).toContain("20 hosts selected · 0 keys");

    setInputValue(view.container.querySelector<HTMLInputElement>('input[aria-label="Filter hosts"]')!, "");
    await flush();
    clickButton(view.container, "Conflict 2");
    await flush();
    expect(hostBoxes(view.container)).toHaveLength(0);
    expect(view.container.textContent).toContain("nat-01");
    expect(view.container.textContent).toContain("bastion-copy");
    clickButton(view.container, "Overwrite all conflicts");
    await flush();
    // An endpoint conflict has no asset of that name to overwrite; keeping both is chosen per row.
    chooseSelectOption(view.container, "Conflict handling for host bastion-copy", "Import anyway (keep both)");
    await flush();
    expect(view.container.textContent).toContain("22 hosts selected · 0 keys");

    clickButton(view.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    const sent = appliedHosts();
    expect(sent.m1).toBe("import");
    expect(sent.m0).toBe("skip");
    expect(sent.conflict).toBe("overwrite");
    expect(sent.endpoint).toBe("import");
    expect(sent.dup).toBe("skip");
    expect(sent.blocked).toBe("skip");
  });

  it("renders a long list in pages and still imports the rows that are not rendered yet", async () => {
    const view = await openPreview(450);
    expect(hostBoxes(view.container)).toHaveLength(200);
    clickButton(view.container, "Show the other 254 hosts");
    await flush();
    expect(hostBoxes(view.container)).toHaveLength(400);
    clickButton(view.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    const sent = appliedHosts();
    expect(Object.values(sent).filter((action) => action === "import")).toHaveLength(450);
  });

  it("groups diagnostics with their location above the hosts", async () => {
    const view = await openPreview(3);
    const details = view.container.querySelector("details")!;
    expect(details.querySelector("summary")?.textContent).toContain("Diagnostics 2");
    expect(details.querySelector("summary")?.textContent).toContain("Match blocks skipped ×2");
    expect(details.textContent).toContain("/home/demo/.ssh/config:52");
    const firstRow = hostBoxes(view.container)[0]!;
    expect(details.compareDocumentPosition(firstRow) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("lists what was not imported with the reason after applying, and can start another import", async () => {
    const view = await openPreview(3);
    click(hostBoxes(view.container)[0]!);
    await flush();
    clickButton(view.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    await waitFor(() => expect(view.container.textContent).toContain("5 items not imported"));
    const text = view.container.textContent ?? "";
    expect(text).toContain("web-0");
    expect(text).toContain("Not selected");
    expect(text).toContain("Already exists; no import needed");
    expect(text).toContain("Alias conflict; skipping was chosen");
    expect(text).toContain("The address already exists; skipping was chosen");
    expect(text).toContain("Jump host configuration cannot be imported");
    expect(text).toContain("形成循环");
    expect(text).toContain("Match blocks skipped");

    clickButton(view.container, "Continue import");
    await flush();
    expect(view.container.querySelector("button.nx-btn-primary")?.textContent).toBe("Preview");
  });
});

describe("SSH import from pasted or uploaded config text", () => {
  it("sends the pasted text for preview and apply and no path", async () => {
    mounted = mountDialog();
    setInputValue(mounted.container.querySelector<HTMLInputElement>('input[placeholder="~/.ssh/config"]')!, "/old/path");
    clickButton(mounted.container, "Paste or upload content");
    await flush();
    expect(mounted.container.querySelector('input[placeholder="~/.ssh/config"]')).toBeNull();
    const previewButton = [...mounted.container.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Preview")!;
    expect(previewButton.disabled).toBe(true);
    setInputValue(mounted.container.querySelector("textarea")!, "Host bastion\n  HostName bastion.example.com\n");
    await flush();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    expect(mocks.preview).toHaveBeenCalledWith({
      source: "ssh-config",
      path: undefined,
      text: "Host bastion\n  HostName bastion.example.com\n",
    });
    await flush();
    clickButton(mounted.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    expect(mocks.apply).toHaveBeenCalledWith(
      expect.objectContaining({ source: "ssh-config", path: undefined, text: "Host bastion\n  HostName bastion.example.com\n" }),
    );
  });

  it("starts on pasted content on a phone", async () => {
    platformMocks.mobile = true;
    mounted = mountDialog();
    await flush();
    expect(mounted.container.querySelector("textarea")).not.toBeNull();
    expect(mounted.container.querySelector('input[placeholder="~/.ssh/config"]')).toBeNull();
  });

  it("fills the text from an uploaded file and refuses one over the size limit", async () => {
    mounted = mountDialog();
    clickButton(mounted.container, "Paste or upload content");
    await flush();
    const upload = mounted.container.querySelector<HTMLInputElement>('input[type=file]')!;
    // The file's text is handed over as an already-resolved promise so the read settles inside the act scope.
    const pick = async (file: File, content?: string) => {
      if (content !== undefined) Object.defineProperty(file, "text", { value: () => Promise.resolve(content) });
      Object.defineProperty(upload, "files", { configurable: true, value: [file] });
      await act(async () => {
        upload.dispatchEvent(new Event("change", { bubbles: true }));
        await Promise.resolve();
      });
      await flush();
    };
    const content = "Host up\n  HostName up.example.com\n";
    await pick(new File([content], "config"), content);
    expect(mounted.container.querySelector("textarea")!.value).toBe(content);
    await pick(new File([new Uint8Array((1 << 20) + 1)], "huge"));
    await waitFor(() => expect(mounted!.container.querySelector("[role=alert]")?.textContent).toContain("1 MB"));
    expect(mounted.container.querySelector("textarea")!.value).toBe("Host up\n  HostName up.example.com\n");
  });
});

describe("copying imported keys into the vault", () => {
  const ENCRYPTED: SshImportPreviewDto = {
    ...PREVIEW,
    keys: [PREVIEW.keys[0]!, { ...PREVIEW.keys[1]!, encrypted: true }],
  };
  const copyBox = (container: HTMLElement) =>
    [...container.querySelectorAll<HTMLInputElement>("label input[type=checkbox]")].find((box) =>
      box.closest("label")?.textContent?.includes("Copy the key content into the credential vault"),
    )!;

  async function openPreview() {
    mocks.preview.mockResolvedValue(ENCRYPTED);
    mounted = mountDialog();
    clickButton(mounted.container, "Preview");
    await waitFor(() => expect(mocks.preview).toHaveBeenCalled());
    await flush();
    return mounted;
  }

  it("keeps file references by default and asks nothing", async () => {
    const view = await openPreview();
    expect(copyBox(view.container).checked).toBe(false);
    expect(view.container.querySelector("input[type=password]")).toBeNull();
    clickButton(view.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    const args = mocks.apply.mock.calls[0]![0] as Record<string, unknown>;
    expect(args.copyKeys).toBeUndefined();
    expect(args.keyPassphrases).toBeUndefined();
  });

  it("asks for the passphrase of an encrypted key, sends it, and shows how each key was stored", async () => {
    mocks.apply.mockResolvedValue({
      assetsCreated: 1,
      assetsUpdated: 0,
      credentialsCreated: 2,
      credentialsUpdated: 0,
      skipped: 2,
      warnings: [],
      keys: [
        { id: "k0", name: "id_rsa_demo", outcome: "copied", reason: "" },
        { id: "k1", name: "id_ed25519_demo", outcome: "referenced", reason: "The passphrase is incorrect; imported by file reference" },
      ],
    });
    const view = await openPreview();
    click(copyBox(view.container));
    await flush();
    const fields = [...view.container.querySelectorAll<HTMLInputElement>("input[type=password]")];
    expect(fields.map((field) => field.getAttribute("aria-label"))).toEqual(["Passphrase for key id_ed25519_demo"]);
    setInputValue(fields[0]!, "not it");
    await flush();
    clickButton(view.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    expect(mocks.apply).toHaveBeenCalledWith(
      expect.objectContaining({ copyKeys: true, keyPassphrases: { k1: "not it" } }),
    );
    await waitFor(() => expect(view.container.textContent).toContain("Key import results"));
    const text = view.container.textContent ?? "";
    expect(text).toContain("Copied to the credential vault");
    expect(text).toContain("Not copied");
    expect(text).toContain("The passphrase is incorrect");
    expect(view.container.querySelector("input[type=password]")).toBeNull();
  });

  it("does not send the passphrase of a key that is not imported", async () => {
    const view = await openPreview();
    click(copyBox(view.container));
    await flush();
    setInputValue(view.container.querySelector<HTMLInputElement>("input[type=password]")!, "secret");
    await flush();
    click(view.container.querySelector<HTMLInputElement>('input[aria-label="Import key id_ed25519_demo"]')!);
    await flush();
    expect(view.container.querySelector("input[type=password]")).toBeNull();
    clickButton(view.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    expect(mocks.apply).toHaveBeenCalledWith(expect.objectContaining({ copyKeys: true, keyPassphrases: {} }));
  });

  it("says so and keeps file references while the vault is locked", async () => {
    gateMocks.vaultStatus = { initialized: true, unlocked: false };
    const view = await openPreview();
    expect(copyBox(view.container).disabled).toBe(true);
    expect(view.container.textContent).toContain("The credential vault is locked");
    clickButton(view.container, "Import selected");
    await waitFor(() => expect(mocks.apply).toHaveBeenCalled());
    expect((mocks.apply.mock.calls[0]![0] as Record<string, unknown>).copyKeys).toBeUndefined();
  });
});
