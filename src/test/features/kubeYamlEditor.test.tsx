/** @vitest-environment jsdom */

import { afterEach, describe, expect, it, vi } from "vitest";
import { createElement } from "react";
import { EditorView } from "@codemirror/view";
import { flushUntil, mount, type MountedView } from "./reactTestUtils";
import { KubeYamlEditor } from "../../features/kube/KubeYamlEditor";
import { CREATE_TEMPLATE, getApplyConflicts, parseChange } from "../../features/kube/kubeYaml";

let mounted: MountedView | undefined;
afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
});

describe("KubeYamlEditor", () => {
  it("shows the initial text and reports edits", async () => {
    const onChange = vi.fn();
    mounted = mount(createElement(KubeYamlEditor, { initial: "kind: Pod\n", label: "YAML of web", onChange }));
    const content = mounted.container.querySelector('[aria-label="YAML of web"]') as HTMLElement;
    expect(content.textContent).toContain("kind: Pod");
    const view = EditorView.findFromDOM(content)!;
    view.dispatch({ changes: { from: view.state.doc.length, insert: "metadata: {}\n" } });
    expect(onChange).toHaveBeenLastCalledWith("kind: Pod\nmetadata: {}\n");
    // The YAML language pack loads on demand without replacing the text.
    await flushUntil(() => view.state.doc.toString().includes("metadata"));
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
