import { createContext } from "react";

/**
 * Opens the sign-in form of the account card while the account stays signed in. A problem with the reason "sign_in_again"
 * offers it wherever it is shown; a window closes itself first. Null where there is no such form.
 */
export const OpenSignIn = createContext<(() => void) | null>(null);
