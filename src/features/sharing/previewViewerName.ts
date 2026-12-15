import { t } from "../../i18n";

// previewViewerName is how a preview-link viewer is shown: the name it set, else "Guest N" by its join order.
export function previewViewerName(viewer: { name?: string; ordinal: number }): string {
  return viewer.name || t("Guest {ordinal}", { ordinal: viewer.ordinal });
}
