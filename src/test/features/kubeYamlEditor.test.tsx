/** @vitest-environment jsdom */

import { afterEach, describe, expect, it, vi } from "vitest";
import { act, createElement } from "react";
import { openSearchPanel, searchPanelOpen } from "@codemirror/search";
import { EditorView } from "@codemirror/view";
import { flush, mount, type MountedView } from "./reactTestUtils";

const language = vi.hoisted(() => ({ load: vi.fn() }));
vi.mock("../../features/files/fileLanguages", () => ({ loadFileLanguageExtension: language.load }));

import { KubeYamlEditor } from "../../features/kube/KubeYamlEditor";
import { YamlModal } from "../../features/kube/KubeYamlDialogs";
import { CREATE_TEMPLATE, getApplyConflicts, parseChange } from "../../features/kube/kubeYaml";

let mounted: MountedView | undefined;
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("KubeYamlEditor", () => {
  it("shows the initial text and reports edits", async () => {
    language.load.mockResolvedValue([]);
    const onChange = vi.fn();
    mounted = mount(createElement(KubeYamlEditor, { initial: "kind: Pod\n", label: "YAML of web", onChange }));
    const content = mounted.container.querySelector('[aria-label="YAML of web"]') as HTMLElement;
    expect(content.textContent).toContain("kind: Pod");
    const view = EditorView.findFromDOM(content)!;
    view.dispatch({ changes: { from: view.state.doc.length, insert: "metadata: {}\n" } });
    expect(onChange).toHaveBeenLastCalledWith("kind: Pod\nmetadata: {}\n");
    // A selection change is not an edit.
    view.dispatch({ selection: { anchor: 0 } });
    expect(onChange).toHaveBeenCalledTimes(1);
    // The YAML language pack loads on demand without replacing the text.
    await flush();
    expect(language.load).toHaveBeenCalledWith("object.yaml");
    expect(view.state.doc.toString()).toContain("metadata");
  });

  it("stays a plain text editor when the language pack fails or arrives after closing", async () => {
    language.load.mockRejectedValueOnce(new Error("offline"));
    mounted = mount(createElement(KubeYamlEditor, { initial: "a: 1\n", label: "YAML", onChange: vi.fn() }));
    await flush();
    expect(mounted.container.textContent).toContain("a: 1");
    mounted.unmount();
    let resolve: (value: unknown[]) => void = () => undefined;
    language.load.mockReturnValueOnce(new Promise((done) => { resolve = done; }));
    mounted = mount(createElement(KubeYamlEditor, { initial: "b: 2\n", label: "YAML", onChange: vi.fn() }));
    mounted.unmount();
    mounted = undefined;
    resolve([]);
    await flush();
  });
});

describe("KubeYamlEditor in its dialog", () => {
  it("closes the editor's search panel on the first Escape and the dialog on the next", async () => {
    language.load.mockResolvedValue([]);
    const onClose = vi.fn();
    mounted = mount(createElement(YamlModal, { title: "Edit web", onClose, footer: null, children: createElement(KubeYamlEditor, { initial: "a: 1\n", label: "YAML", onChange: vi.fn() }) }));
    await flush();
    const content = document.body.querySelector('[aria-label="YAML"]') as HTMLElement;
    const view = EditorView.findFromDOM(content)!;
    const escape = () => act(() => {
      content.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", keyCode: 27, bubbles: true, cancelable: true }));
    });
    act(() => { view.focus(); openSearchPanel(view); });
    expect(searchPanelOpen(view.state)).toBe(true);
    escape();
    expect(searchPanelOpen(view.state)).toBe(false);
    expect(onClose).not.toHaveBeenCalled();
    escape();
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});

describe("kubeYaml", () => {
  it("reads apply conflicts only from a field manager conflict", () => {
    expect(getApplyConflicts({ code: "conflict", detail: { kind: "kube_field_conflict", conflicts: [{ field: ".spec.replicas", message: "m" }, null] } })).toEqual([{ field: ".spec.replicas", message: "m" }]);
    expect(getApplyConflicts({ code: "conflict", message: "The object changed" })).toBeNull();
    expect(getApplyConflicts({ code: "bad_param", detail: { kind: "kube_field_conflict", conflicts: [] } })).toBeNull();
    expect(getApplyConflicts(null)).toBeNull();
    expect(getApplyConflicts({ code: "conflict", detail: { kind: "other", conflicts: [] } })).toBeNull();
  });

  it("parses changed field paths", () => {
    expect(parseChange("+ a.b")).toEqual({ kind: "added", path: "a.b" });
    expect(parseChange("- a")).toEqual({ kind: "removed", path: "a" });
    expect(parseChange("~ spec")).toEqual({ kind: "changed", path: "spec" });
    expect(parseChange("odd")).toEqual({ kind: "changed", path: "odd" });
    expect(CREATE_TEMPLATE).toContain("kind: ConfigMap");
  });
});
