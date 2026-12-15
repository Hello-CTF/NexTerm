import { useEffect, useRef } from "react";
import { EditorView, keymap } from "@codemirror/view";
import { basicSetup } from "codemirror";
import { Compartment, EditorState } from "@codemirror/state";
import { indentWithTab } from "@codemirror/commands";
import { nxHighlight } from "../../ui/editorTheme";
import { loadFileLanguageExtension } from "../files/fileLanguages";

// KubeYamlEditor is the code editor of the YAML dialogs: the file editor's CodeMirror setup with YAML highlighting,
// which loads on demand. The text is uncontrolled after mount; onChange reports every edit.
export function KubeYamlEditor({ initial, label, onChange }: { initial: string; label: string; onChange: (text: string) => void }) {
  const hostRef = useRef<HTMLDivElement>(null);
  const onChangeRef = useRef(onChange);
  onChangeRef.current = onChange;
  const initialRef = useRef(initial);

  useEffect(() => {
    if (!hostRef.current) return;
    const language = new Compartment();
    const view = new EditorView({
      state: EditorState.create({
        doc: initialRef.current,
        extensions: [
          basicSetup,
          keymap.of([indentWithTab]),
          language.of([]),
          nxHighlight,
          EditorView.contentAttributes.of({ "aria-label": label }),
          EditorView.updateListener.of((update) => {
            if (update.docChanged) onChangeRef.current(update.state.doc.toString());
          }),
        ],
      }),
      parent: hostRef.current,
    });
    let active = true;
    // Without the language pack the editor stays usable as plain text.
    loadFileLanguageExtension("object.yaml")
      .then((extension) => {
        if (active) view.dispatch({ effects: language.reconfigure(extension) });
      })
      .catch(() => undefined);
    return () => {
      active = false;
      view.destroy();
    };
  }, [label]);

  return <div ref={hostRef} data-testid="kube-yaml-editor" className="min-h-0 flex-1 overflow-auto rounded border border-neutral-800 font-mono text-[12px]" />;
}
