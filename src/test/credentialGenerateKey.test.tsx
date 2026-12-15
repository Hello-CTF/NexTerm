/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  clickButton,
  flush,
  mount,
  setInputValue,
  waitForRendered,
  type MountedView,
} from "./features/reactTestUtils";

const mocks = vi.hoisted(() => ({
  generateKey: vi.fn(),
  vaultStatus: vi.fn(),
  unlock: vi.fn(),
  promptText: vi.fn(),
  toast: vi.fn(),
}));
vi.mock("../ipc/commands", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ipc/commands")>();
  return {
    ...actual,
    vaultApi: { generateKey: mocks.generateKey, status: mocks.vaultStatus, unlock: mocks.unlock },
  };
});
vi.mock("../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../ui/dialogs")>();
  return { ...actual, promptText: mocks.promptText };
});

import { GenerateKeyModal } from "../features/credentials/GenerateKeyModal";
import { useUi } from "../app/store";

const GENERATED = {
  id: "cred-1",
  name: "deploy-key",
  algorithm: "ed25519",
  fingerprint: "SHA256:9f8e7d6c5b4a3210",
  publicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeDemoKey demo@deploy",
};

let mounted: MountedView | undefined;
const writeText = vi.fn();

function mountModal(): MountedView {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(
    createElement(
      QueryClientProvider,
      { client },
      createElement(GenerateKeyModal, { onClose: () => undefined, onSaved: () => undefined }),
    ),
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  useUi.setState({ pushToast: mocks.toast, appDialog: null });
  writeText.mockResolvedValue(undefined);
  Object.assign(navigator, { clipboard: { writeText } });
  mocks.generateKey.mockResolvedValue(GENERATED);
  mocks.vaultStatus.mockResolvedValue({ initialized: true, mode: "master", unlocked: true });
  mocks.promptText.mockResolvedValue(null);
  mocks.unlock.mockResolvedValue(undefined);
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("Generate key pair dialog", () => {
  it("disables generation when the name is empty", () => {
    mounted = mountModal();
    const button = [...mounted.container.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Generate and add to vault",
    )!;
    expect(button.disabled).toBe(true);
  });

  it("shows the fingerprint and authorized_keys public key after successful generation", async () => {
    mounted = mountModal();
    const nameInput = mounted.container.querySelector<HTMLInputElement>(
      'input[placeholder="For example: github-deploy"]',
    )!;
    setInputValue(nameInput, "deploy-key");
    clickButton(mounted.container, "Generate and add to vault");

    await waitForRendered(() =>
      expect(mocks.generateKey).toHaveBeenCalledWith("deploy-key", "ecdsa", undefined, { bits: 384 }),
    );
    await waitForRendered(() => expect(mounted!.container.textContent).toContain("SHA256:9f8e7d6c5b4a3210"));
    expect(mounted.container.textContent).toContain(GENERATED.publicKey);

    clickButton(mounted.container, "Copy");
    await flush();
    expect(writeText).toHaveBeenCalledWith(GENERATED.fingerprint);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Fingerprint copied");
  });

  it("passes the RSA algorithm and passphrase to IPC", async () => {
    mocks.generateKey.mockResolvedValue({ ...GENERATED, algorithm: "rsa", publicKey: "ssh-rsa AAAAB3Fake" });
    mounted = mountModal();
    clickButton(mounted.container, "RSA");
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[placeholder="For example: github-deploy"]')!,
      "legacy-key",
    );
    setInputValue(mounted.container.querySelector<HTMLInputElement>('input[type=password]')!, "hunter2");
    clickButton(mounted.container, "Generate and add to vault");

    await waitForRendered(() =>
      expect(mocks.generateKey).toHaveBeenCalledWith("legacy-key", "rsa", "hunter2", { bits: 4096 }),
    );
  });

  it("defaults to ECDSA P-384 and keeps Ed25519 selectable without a size", async () => {
    mounted = mountModal();
    const pressed = (label: string) =>
      [...mounted!.container.querySelectorAll("button")]
        .find((b) => b.textContent?.trim() === label)
        ?.getAttribute("aria-pressed");
    expect(pressed("ECDSA")).toBe("true");
    expect(pressed("P-384")).toBe("true");
    expect(mounted.container.textContent).toContain("P-256 (compatible)");
    expect(mounted.container.textContent).not.toMatch(/Recommended[^.]*Ed25519/);

    clickButton(mounted.container, "Ed25519");
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[placeholder="For example: github-deploy"]')!,
      "edge-key",
    );
    clickButton(mounted.container, "Generate and add to vault");
    await waitForRendered(() =>
      expect(mocks.generateKey).toHaveBeenCalledWith("edge-key", "ed25519", undefined, {}),
    );
  });

  it("passes the ECDSA curve size and a trimmed comment to IPC", async () => {
    mounted = mountModal();
    clickButton(mounted.container, "RSA");
    clickButton(mounted.container, "ECDSA");
    clickButton(mounted.container, "P-256 (compatible)");
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[placeholder="For example: github-deploy"]')!,
      "ops-key",
    );
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[placeholder="For example: you@laptop"]')!,
      "  ops@laptop ",
    );
    clickButton(mounted.container, "Generate and add to vault");

    await waitForRendered(() =>
      expect(mocks.generateKey).toHaveBeenCalledWith("ops-key", "ecdsa", undefined, {
        bits: 256,
        comment: "ops@laptop",
      }),
    );
  });

  it("starts with the name carried over from the new-credential dialog", () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    mounted = mount(
      createElement(
        QueryClientProvider,
        { client },
        createElement(GenerateKeyModal, { onClose: () => undefined, onSaved: () => undefined, initialName: "web-key" }),
      ),
    );
    expect(
      mounted.container.querySelector<HTMLInputElement>('input[placeholder="For example: github-deploy"]')!.value,
    ).toBe("web-key");
  });

  it("fills the private key passphrase from the random generator", async () => {
    mounted = mountModal();
    clickButton(mounted.container, "Generate random passphrase");
    const generated = mounted.container.querySelector('[data-testid="generated-password"]')!.textContent!;
    expect(generated).toHaveLength(20);
    clickButton(mounted.container, "Use this passphrase");
    expect(mounted.container.querySelector<HTMLInputElement>("input[type=password]")!.value).toBe(generated);
    expect(mounted.container.querySelector('[data-testid="generated-password"]')).toBeNull();

    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[placeholder="For example: github-deploy"]')!,
      "deploy-key",
    );
    clickButton(mounted.container, "Generate and add to vault");
    await waitForRendered(() =>
      expect(mocks.generateKey).toHaveBeenCalledWith("deploy-key", "ecdsa", generated, { bits: 384 }),
    );
  });

  it("shows an error toast on generation failure and preserves the form", async () => {
    mocks.generateKey.mockRejectedValue({ code: "bad_param", message: 'A credential named "deploy-key" already exists' });
    mounted = mountModal();
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[placeholder="For example: github-deploy"]')!,
      "deploy-key",
    );
    clickButton(mounted.container, "Generate and add to vault");

    await waitForRendered(() =>
      expect(mocks.toast).toHaveBeenCalledWith("error", expect.stringContaining('A credential named "deploy-key" already exists')),
    );
    expect(mounted.container.textContent).toContain("Generate and add to vault");
  });

  it("prompts for unlock before generating while locked and calls IPC only after a successful unlock", async () => {
    mocks.vaultStatus.mockResolvedValue({ initialized: true, mode: "master", unlocked: false });
    mocks.promptText.mockResolvedValue("right-password");
    mounted = mountModal();
    setInputValue(
      mounted.container.querySelector<HTMLInputElement>('input[placeholder="For example: github-deploy"]')!,
      "deploy-key",
    );
    clickButton(mounted.container, "Generate and add to vault");

    await waitForRendered(() =>
      expect(mocks.promptText).toHaveBeenCalledWith("Unlock the credential vault before generating a key", "", {
        secret: true,
      }),
    );
    await waitForRendered(() => expect(mocks.generateKey).toHaveBeenCalledWith("deploy-key", "ecdsa", undefined, { bits: 384 }));
  });

  it("reports unlock failure inline without generating and preserves the form", async () => {
    mocks.vaultStatus.mockResolvedValue({ initialized: true, mode: "master", unlocked: false });
    mocks.promptText.mockResolvedValue("wrong-password");
    mocks.unlock.mockRejectedValue({ code: "bad_master_password", message: "Incorrect protection password" });
    mounted = mountModal();
    const nameInput = mounted.container.querySelector<HTMLInputElement>(
      'input[placeholder="For example: github-deploy"]',
    )!;
    setInputValue(nameInput, "deploy-key");
    clickButton(mounted.container, "Generate and add to vault");

    await waitForRendered(() =>
      expect(mocks.toast).toHaveBeenCalledWith("error", "Unlock failed: Incorrect protection password"),
    );
    expect(mocks.generateKey).not.toHaveBeenCalled();
    await flush();
    expect(nameInput.value).toBe("deploy-key");
    expect(mounted.container.textContent).toContain("Generate and add to vault");
  });
});
