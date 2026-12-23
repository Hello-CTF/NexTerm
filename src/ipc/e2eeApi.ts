import { call } from "./commands";
import type { E2EEResetPasswordRequest } from "./generated/types";

// The devices and the account key of an end-to-end encrypted account (internal/sync/e2ee_ipc.go). Native apps only: the
// server refuses every one of these commands, because a browser never holds the keys. Expected failures come back as
// `problem`; an account key, a QR text and a code are only ever part of the answer to their own command.
export const e2eeApi = {
  devices: () => call("sync_e2ee_devices"),
  requests: () => call("sync_e2ee_requests"),
  refuseRequest: (requestId: string) => call("sync_e2ee_request_refuse", { args: { requestId } }),

  pairShow: (label?: string) => call("sync_e2ee_pair_show", { args: { label } }),
  pairScan: (qrText: string, label?: string) => call("sync_e2ee_pair_scan", { args: { qrText, label } }),
  pairCode: (args: { requestId?: string; label?: string }) => call("sync_e2ee_pair_code", { args }),
  pairPoll: () => call("sync_e2ee_pair_poll"),
  pairEnterCode: (id: string, code: string) => call("sync_e2ee_pair_enter_code", { args: { id, code } }),
  pairConfirm: (id: string) => call("sync_e2ee_pair_confirm", { args: { id } }),
  /** Ends the flow with this id and no other one. */
  pairCancel: (id: string) => call("sync_e2ee_pair_cancel", { id }),

  /** Creates a key and shows it this once. Each call makes the key of the previous one useless. */
  keyNew: () => call("sync_e2ee_key_new"),
  keyReplace: (keyId: string) => call("sync_e2ee_key_replace", { args: { keyId } }),
  keyCheck: (accountKey: string) => call("sync_e2ee_key_check", { args: { accountKey } }),
  keyJoinCheck: (accountKey: string) => call("sync_e2ee_key_join_check", { args: { accountKey } }),
  keyJoinConfirm: (id: string, label?: string) => call("sync_e2ee_key_join_confirm", { args: { id, label } }),
  keyJoinCancel: () => call("sync_e2ee_key_join_cancel"),

  removeDevice: (args: { memberId: string; seenMemberIds: string[]; keyId?: string; keepAccountKey?: boolean }) =>
    call("sync_e2ee_device_remove", { args }),
  resetPassword: (args: E2EEResetPasswordRequest) => call("sync_e2ee_reset_password", { args }),
};
