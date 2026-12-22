import { create } from "zustand";
import { editList, liveItems, mergeLists, parseMergedList, type MergedList } from "../../app/mergedList";
import { createSyncedPreference } from "../../app/syncedPreference";
import { useUi } from "../../app/store";
import { t } from "../../i18n";
import { describeError } from "../../ui/errorText";

// The hidden hosts follow the account; showing them for a moment does not.
const hiddenAssets = createSyncedPreference<MergedList>({
  key: "explorer.hiddenAssets",
  localKey: "nexterm.hiddenAssets.v1",
  parse: (raw) => parseMergedList(raw, () => undefined, (id) => (typeof id === "string" && id !== "" ? { id } : null)),
  fallback: () => ({ items: [] }),
  reconcile: (account, saved) => mergeLists(account, saved),
});

const hiddenIds = () => liveItems(hiddenAssets.get()).map((item) => item.id);

function save(next: MergedList): void {
  hiddenAssets.set(next).catch((error: unknown) =>
    useUi.getState().pushToast("error", t("Save failed: {value}", { value: describeError(error) })),
  );
}

interface AssetVisibilityState {
  hiddenIds: string[];
  showHidden: boolean;
  setShowHidden: (v: boolean) => void;
  hide: (id: string) => void;
  unhide: (id: string) => void;
}

export const useAssetVisibility = create<AssetVisibilityState>((set, get) => ({
  hiddenIds: hiddenIds(),
  showHidden: false,
  setShowHidden: (showHidden) => set({ showHidden }),
  hide: (id) => {
    if (!get().hiddenIds.includes(id)) save(editList(hiddenAssets.get(), id, {}));
  },
  unhide: (id) => {
    if (get().hiddenIds.includes(id)) save(editList(hiddenAssets.get(), id, { removed: true }));
  },
}));

hiddenAssets.subscribe(() => {
  const next = hiddenIds();
  const shown = useAssetVisibility.getState().hiddenIds;
  if (next.length !== shown.length || next.some((id, index) => id !== shown[index])) useAssetVisibility.setState({ hiddenIds: next });
});
