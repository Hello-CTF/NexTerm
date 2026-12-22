import { useEffect, useState, type ComponentType } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { type Asset } from "../../ipc/commands";
import { WEB } from "../../ipc/env";
import { PromptModal } from "../../ui/PromptModal";
import { DialogHost } from "../../ui/DialogHost";
import { MultilinePasteDialogHost } from "../../features/terminal/MultilinePasteDialog";
import { StateMarkDialogHost } from "../../features/session/StateMarkDialogHost";
import { Lazy } from "../../ui/LazyBoundary";
import { ContextMenu, type ContextMenuState } from "../../ui/ContextMenu";
import { AssetEditor, JumpPalette } from "../lazyPanels";
import type { JumpScope } from "../JumpPalette";
import { jumpAttentionOf } from "../jump/jumpAttention";
import { ShortcutsOverlayHost } from "./ShortcutsOverlay";
import { VoiceHost } from "../../features/voice/VoiceHost";
import { HelperPanelHost } from "../../features/terminal/HelperPanelHost";

// LazyAuthGate loads the account gate only under WEB, so the desktop does not pull the auth store into env mocks of terminal tests.
function LazyAuthGate() {
  const [gate, setGate] = useState<ComponentType | null>(null);
  useEffect(() => {
    if (!WEB) return;
    let alive = true;
    void import("../../features/auth/AuthGate").then((m) => {
      if (alive) setGate(() => m.AuthGate);
    });
    return () => {
      alive = false;
    };
  }, []);
  if (!gate) return null;
  const Gate = gate;
  return <Gate />;
}

export interface AppDialogsProps {
  jumpScope: JumpScope | null;
  setJumpScope: (scope: JumpScope | null) => void;
  editingAsset: Asset | null;
  setEditingAsset: (asset: Asset | null) => void;
  workspaceMenu: ContextMenuState | null;
  onCloseWorkspaceMenu: () => void;
  // onOpenAi shows the AI sidebar the way the shell does, including as the overlay drawer on narrow layouts.
  onOpenAi: () => void;
}

// AppDialogs hosts the app-level overlays: the jump palette, the palette's asset editor,
// the workspace switcher menu, the shortcut cheat sheet, the account gate, the prompt/dialog hosts
// and the voice input shortcut with its floating panel.
export function AppDialogs({
  jumpScope,
  setJumpScope,
  editingAsset,
  setEditingAsset,
  workspaceMenu,
  onCloseWorkspaceMenu,
  onOpenAi,
}: AppDialogsProps) {
  const queryClient = useQueryClient();
  return (
    <>
      {jumpScope && (
        <Lazy fallback="none" overlay>
          <JumpPalette
            key={jumpScope}
            scope={jumpScope}
            onClose={() => setJumpScope(null)}
            onEditAsset={(asset) => setEditingAsset(asset)}
            attentionOf={jumpAttentionOf}
            onOpenAi={onOpenAi}
          />
        </Lazy>
      )}
      {editingAsset && (
        <Lazy fallback="none" overlay>
          <AssetEditor
            kind="asset"
            initial={editingAsset}
            onClose={() => setEditingAsset(null)}
            onSaved={() => {
              setEditingAsset(null);
              void queryClient.invalidateQueries({ queryKey: ["assets"] });
              void queryClient.invalidateQueries({ queryKey: ["asset-search"] });
              void queryClient.invalidateQueries({ queryKey: ["credentials"] });
            }}
          />
        </Lazy>
      )}
      <ContextMenu state={workspaceMenu} onClose={onCloseWorkspaceMenu} />
      <ShortcutsOverlayHost />
      <LazyAuthGate />
      <PromptModal />
      <DialogHost />
      <MultilinePasteDialogHost />
      <StateMarkDialogHost />
      <HelperPanelHost />
      <VoiceHost onOpenAi={onOpenAi} />
    </>
  );
}
