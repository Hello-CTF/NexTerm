import { t } from "../../i18n";

// previewViewerName is how a preview-link viewer is shown: the name it set, else 「访客 N」 by its join order.
export function previewViewerName(viewer: { name?: string; ordinal: number }): string {
  return viewer.name || t("访客 {ordinal}", { ordinal: viewer.ordinal });
}
