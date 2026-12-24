/** @vitest-environment jsdom */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { clickButton, flushUntil, mount, setInputValue, type MountedView } from "./reactTestUtils";

const mocks = vi.hoisted(() => ({
  editYaml: vi.fn(),
  apply: vi.fn(),
  create: vi.fn(),
  ask: vi.fn(),
  toast: vi.fn(),
  close: vi.fn(),
  challenge: vi.fn(),
}));
vi.mock("../../ipc/kubeApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ipc/kubeApi")>();
  return { ...actual, kubeApi: { editYaml: mocks.editYaml, apply: mocks.apply, create: mocks.create } };
});
vi.mock("../../ui/dialogs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/dialogs")>();
  return { ...actual, ask: mocks.ask };
});
// The CodeMirror editor has its own test; a textarea stands in for it here.
vi.mock("../../features/kube/KubeYamlEditor", () => ({
  KubeYamlEditor: ({ initial, label, onChange }: { initial: string; label: string; onChange: (text: string) => void }) =>
    createElement("textarea", { "aria-label": label, defaultValue: initial, onChange: (event: { target: { value: string } }) => onChange(event.target.value) }),
}));

import { KubeCreateDialog, KubeEditDialog } from "../../features/kube/KubeYamlDialogs";
import { useUi } from "../../app/store";
import { handleAndroidBack } from "../../app/androidBack";

const DEPLOYMENTS = { group: "apps", version: "v1", resource: "deployments" };
const CHALLENGE = {
  code: "needs_confirm",
  message: "confirm",
  detail: {
    kind: "kube_production_confirmation",
    targetSetHash: "a".repeat(64),
    commandHash: "b".repeat(64),
    requiredEnvironmentNames: ["production"],
    productionTargets: [{ sessionId: "k-1", sessionName: "prod", environment: "production", assetId: "k-1" }],
  },
};

let mounted: MountedView | undefined;

beforeEach(() => {
  vi.clearAllMocks();
  document.body.replaceChildren();
  mocks.editYaml.mockResolvedValue("kind: Deployment\nspec:\n  replicas: 2\n");
  useUi.setState({ pushToast: mocks.toast });
});
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

function body(): string {
  return document.body.textContent ?? "";
}

function button(text: string): HTMLButtonElement {
  return clickableButton(text, false);
}

function clickableButton(text: string, click: boolean): HTMLButtonElement {
  const found = [...document.body.querySelectorAll("button")].find((element) => element.textContent?.trim() === text);
  if (!found) throw new Error(`button ${text} not found`);
  if (click) clickButton(document.body, text);
  return found;
}

function mountEdit() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  mounted = mount(
    createElement(
      QueryClientProvider,
      { client },
      createElement(KubeEditDialog, { assetId: "k-1", resource: DEPLOYMENTS, namespace: "apps", name: "web", onClose: mocks.close, onProductionChallenge: mocks.challenge }),
    ),
  );
}

function editor(): HTMLTextAreaElement {
  return document.body.querySelector("textarea") as HTMLTextAreaElement;
}

function pressEscape(target: EventTarget = document.activeElement ?? document.body): void {
  act(() => {
    target.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  });
}

describe("closing the YAML dialogs", () => {
  it("takes the focus and closes on Escape and Android back while nothing was edited", async () => {
    mountEdit();
    await flushUntil(() => editor() !== null);
    const dialog = document.body.querySelector('[role="dialog"]')!;
    expect(dialog.contains(document.activeElement)).toBe(true);
    pressEscape();
    await flushUntil(() => mocks.close.mock.calls.length === 1);
    act(() => { expect(handleAndroidBack()).toBe(true); });
    await flushUntil(() => mocks.close.mock.calls.length === 2);
    expect(mocks.ask).not.toHaveBeenCalled();
  });

  it("asks before edited YAML is lost, whichever way the dialog closes", async () => {
    mountEdit();
    await flushUntil(() => editor() !== null);
    act(() => setInputValue(editor(), "kind: Deployment\nspec:\n  replicas: 5\n"));
    mocks.ask.mockResolvedValue(false);
    pressEscape(editor());
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    clickButton(document.body, "Cancel");
    await flushUntil(() => mocks.ask.mock.calls.length === 2);
    act(() => { handleAndroidBack(); });
    await flushUntil(() => mocks.ask.mock.calls.length === 3);
    expect(mocks.close).not.toHaveBeenCalled();
    mocks.ask.mockResolvedValue(true);
    pressEscape(editor());
    await flushUntil(() => mocks.close.mock.calls.length === 1);
  });

  it("guards the text of a new object the same way", async () => {
    mounted = mount(createElement(KubeCreateDialog, { assetId: "k-1", namespace: "apps", onClose: mocks.close, onProductionChallenge: mocks.challenge }));
    act(() => setInputValue(editor(), "kind: ConfigMap\n"));
    mocks.ask.mockResolvedValue(false);
    pressEscape(editor());
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    expect(mocks.close).not.toHaveBeenCalled();
  });
});

describe("KubeEditDialog", () => {
  it("applies only after a dry run of the current text", async () => {
    mocks.apply.mockResolvedValueOnce({ dryRun: true, method: "server-side", changes: ["~ spec.replicas", "+ metadata.labels.tier"] }).mockResolvedValueOnce({ dryRun: false, method: "server-side", changes: [] });
    mountEdit();
    await flushUntil(() => Boolean(editor()));
    expect(button("Apply changes").disabled).toBe(true);
    setInputValue(editor(), "kind: Deployment\nspec:\n  replicas: 3\n");
    clickableButton("Review changes", true);
    await flushUntil(() => body().includes("spec.replicas"));
    expect(mocks.apply).toHaveBeenLastCalledWith(expect.objectContaining({ dryRun: true, force: false, original: "kind: Deployment\nspec:\n  replicas: 2\n", yaml: "kind: Deployment\nspec:\n  replicas: 3\n" }));
    expect(body()).toContain("+ metadata.labels.tier");
    expect(body()).toContain("Server-side apply as field manager nexterm");

    // Editing again invalidates the review.
    setInputValue(editor(), "kind: Deployment\nspec:\n  replicas: 4\n");
    expect(button("Apply changes").disabled).toBe(true);
    expect(body()).toContain("review it again");
    setInputValue(editor(), "kind: Deployment\nspec:\n  replicas: 3\n");
    expect(button("Apply changes").disabled).toBe(false);
    clickableButton("Apply changes", true);
    await flushUntil(() => mocks.close.mock.calls.length === 1);
    expect(mocks.apply).toHaveBeenLastCalledWith(expect.objectContaining({ dryRun: false, force: false }));
    expect(mocks.toast).toHaveBeenCalledWith("success", "Applied web");
  });

  it("shows validation errors and the merge patch fallback", async () => {
    mocks.apply.mockRejectedValueOnce({ code: "bad_param", message: "The YAML must keep the name web" }).mockResolvedValueOnce({ dryRun: true, method: "merge-patch", changes: [] });
    mountEdit();
    await flushUntil(() => Boolean(editor()));
    clickableButton("Review changes", true);
    await flushUntil(() => body().includes("must keep the name"));
    clickableButton("Review changes", true);
    await flushUntil(() => body().includes("merge patch"));
    expect(body()).toContain("The server reports no changes");
  });

  it("offers Force conflicts after a field manager conflict", async () => {
    const conflict = { code: "conflict", message: "conflict", detail: { kind: "kube_field_conflict", conflicts: [{ field: ".spec.replicas", message: 'conflict with "hpa"' }] } };
    mocks.apply.mockResolvedValueOnce({ dryRun: true, method: "server-side", changes: ["~ spec.replicas"] }).mockRejectedValueOnce(conflict).mockResolvedValueOnce({ dryRun: false, method: "server-side", changes: [] });
    mountEdit();
    await flushUntil(() => Boolean(editor()));
    clickableButton("Review changes", true);
    await flushUntil(() => !button("Apply changes").disabled);
    clickableButton("Apply changes", true);
    await flushUntil(() => body().includes(".spec.replicas") && body().includes("Other field managers own these fields"));
    mocks.ask.mockResolvedValueOnce(false);
    clickableButton("Force conflicts", true);
    await flushUntil(() => mocks.ask.mock.calls.length === 1);
    expect(mocks.apply).toHaveBeenCalledTimes(2);
    mocks.ask.mockResolvedValueOnce(true);
    clickableButton("Force conflicts", true);
    await flushUntil(() => mocks.close.mock.calls.length === 1);
    expect(mocks.apply).toHaveBeenLastCalledWith(expect.objectContaining({ dryRun: false, force: true }));
  });

  it("asks for the production confirmation and applies again with it", async () => {
    mocks.apply.mockResolvedValueOnce({ dryRun: true, method: "server-side", changes: [] }).mockRejectedValueOnce(CHALLENGE).mockResolvedValueOnce({ dryRun: false, method: "server-side", changes: [] });
    mountEdit();
    await flushUntil(() => Boolean(editor()));
    clickableButton("Review changes", true);
    await flushUntil(() => !button("Apply changes").disabled);
    clickableButton("Apply changes", true);
    await flushUntil(() => mocks.challenge.mock.calls.length === 1);
    const [, summary, retry] = mocks.challenge.mock.calls[0]!;
    expect(summary).toBe("kubectl apply --server-side deployments/web");
    act(() => (retry as (names: string[]) => void)(["production"]));
    await flushUntil(() => mocks.close.mock.calls.length === 1);
    expect(mocks.apply.mock.calls[2]![0]).toMatchObject({ productionConfirmation: expect.objectContaining({ confirmed: true }) });
  });

  it("reports an object that cannot be read", async () => {
    mocks.editYaml.mockRejectedValue({ code: "forbidden", message: "The cluster does not allow this: nope" });
    mountEdit();
    await flushUntil(() => body().includes("nope"));
    expect(button("Review changes").disabled).toBe(true);
    clickableButton("Cancel", true);
    expect(mocks.close).toHaveBeenCalled();
  });
});

function mountCreate(namespace = "apps") {
  mounted = mount(createElement(KubeCreateDialog, { assetId: "k-1", namespace, onClose: mocks.close, onProductionChallenge: mocks.challenge }));
}

describe("KubeCreateDialog", () => {
  it("validates, reports failed documents and creates nothing on a failed dry run", async () => {
    mocks.create.mockResolvedValueOnce({
      dryRun: true,
      failed: true,
      items: [
        { index: 0, kind: "ConfigMap", namespace: "apps", name: "one", created: false },
        { index: 1, kind: "Gadget", name: "g", created: false, error: "The cluster does not serve the kind Gadget in v1" },
      ],
    });
    mountCreate();
    expect(body()).toContain("Create from YAML in apps");
    setInputValue(editor(), "a: 1\n---\nb: 2\n");
    clickableButton("Create", true);
    await flushUntil(() => body().includes("Gadget"));
    expect(mocks.create).toHaveBeenCalledWith({ assetId: "k-1", namespace: "apps", yaml: "a: 1\n---\nb: 2\n", dryRun: false, productionConfirmation: undefined });
    expect(body()).toContain("Validation failed; nothing was created");
    expect(body()).toContain("ConfigMap apps/one: Valid");
    expect(mocks.close).not.toHaveBeenCalled();
  });

  it("creates every object and closes", async () => {
    mocks.create
      .mockResolvedValueOnce({ dryRun: true, failed: false, items: [{ index: 0, kind: "ConfigMap", namespace: "apps", name: "example", created: false }] })
      .mockResolvedValueOnce({ dryRun: false, failed: false, items: [{ index: 0, kind: "ConfigMap", namespace: "apps", name: "example", created: true }] });
    mountCreate();
    clickableButton("Validate", true);
    await flushUntil(() => body().includes("example: Valid"));
    expect(mocks.create.mock.calls[0]![0]).toMatchObject({ dryRun: true });
    clickableButton("Create", true);
    await flushUntil(() => mocks.close.mock.calls.length === 1);
    expect(mocks.toast).toHaveBeenCalledWith("success", "Objects created: 1");
  });

  it("shows partly created sets, errors and production challenges", async () => {
    mocks.create
      .mockRejectedValueOnce(CHALLENGE)
      .mockResolvedValueOnce({
        dryRun: false,
        failed: true,
        items: [
          { index: 0, kind: "Namespace", name: "team", created: true },
          { index: 1, kind: "ConfigMap", namespace: "apps", name: "late", created: false, error: "already exists" },
        ],
      })
      .mockRejectedValueOnce({ code: "bad_param", message: "The YAML is empty" });
    mountCreate("");
    expect(body()).toContain("Create from YAML");
    clickableButton("Create", true);
    await flushUntil(() => mocks.challenge.mock.calls.length === 1);
    expect(mocks.challenge.mock.calls[0]![1]).toBe("kubectl create -n - -f -");
    act(() => (mocks.challenge.mock.calls[0]![2] as (names: string[]) => void)(["production"]));
    await flushUntil(() => body().includes("Some objects could not be created"));
    expect(body()).toContain("Namespace team: Object created");
    expect(body()).toContain("late: already exists");
    clickableButton("Validate", true);
    await flushUntil(() => body().includes("The YAML is empty"));
  });

  it("marks documents that are checked once the objects before them exist", async () => {
    mocks.create.mockResolvedValueOnce({
      dryRun: true,
      failed: false,
      items: [
        { index: 0, kind: "Namespace", name: "team", created: false },
        { index: 1, kind: "ConfigMap", namespace: "team", name: "settings", created: false, deferred: true, error: 'Not found in the cluster: namespaces "team" not found' },
      ],
    });
    mountCreate("");
    clickableButton("Validate", true);
    await flushUntil(() => body().includes("settings"));
    expect(body()).toContain("ConfigMap team/settings: Checked when it is created, after the documents before it");
    expect(body()).not.toContain("Validation failed");
    const deferred = [...document.querySelectorAll('[data-testid="kube-create-results"] li')].find((item) => item.textContent?.includes("settings"));
    expect(deferred?.className).toContain("text-amber-300");
  });
});
