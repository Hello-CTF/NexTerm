import { useUi } from "../../app/store";
import { t } from "../../i18n";

export const ACCOUNT_CHANGED = t("The account or its sign-in changed in the meantime, so nothing was done. Check what is shown now, and repeat the step if you still want it.");

/** After the user confirmed a step that must not run any more. Returning without a word would look like a broken button. */
export const reportAccountChanged = () => useUi.getState().pushToast("error", ACCOUNT_CHANGED);
