import { WEB } from "../ipc/env";
import { currentDeviceSignals, isMobileDevice } from "./device";

// The NexTerm app on a phone or tablet, whatever the size of its window; not a browser on one, where the server does
// the work.
export function isPhoneApp(): boolean {
  return !WEB && isMobileDevice(currentDeviceSignals());
}
