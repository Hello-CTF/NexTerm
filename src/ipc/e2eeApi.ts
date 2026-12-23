import { call } from "./commands";
import type {
  E2EEAddress, E2EEDisableStartRequest, E2EEEnableStartRequest, E2EEKeptAddresses, E2EEResetPasswordRequest, E2EERestoreRequest, E2EEWorkspaceDeleteRequest,
  E2EEWorkspaceExportRequest, E2EEWorkspaceItemRef, E2EEWorkspaceItemsRequest, E2EEWorkspaceTransferRequest,
} from "./generated/types";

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

  // Turning encryption on and off (internal/sync/e2ee_switch_ipc.go). The start and resume commands answer after minutes,
  // when they are done or need the user; switchStatus shows their progress and asks no server.
  enableCheck: () => call("sync_e2ee_enable_check"),
  enableRetired: () => call("sync_e2ee_enable_retired"),
  enablePrepare: (label?: string) => call("sync_e2ee_enable_prepare", { args: { label } }),
  enableConfirmKey: (id: string, groups: string[]) => call("sync_e2ee_enable_confirm_key", { args: { id, groups } }),
  enableStart: (args: E2EEEnableStartRequest) => call("sync_e2ee_enable_start", { args }),
  /** Also ends the attempt of another device, and forgets the keys this device prepared. */
  enableCancel: () => call("sync_e2ee_enable_cancel"),
  disableCheck: () => call("sync_e2ee_disable_check"),
  disablePrepare: () => call("sync_e2ee_disable_prepare"),
  disableStart: (args: E2EEDisableStartRequest) => call("sync_e2ee_disable_start", { args }),
  disableCancel: () => call("sync_e2ee_disable_cancel"),
  switchStatus: () => call("sync_e2ee_switch_status"),
  switchResume: () => call("sync_e2ee_switch_resume"),
  switchGiveUp: () => call("sync_e2ee_switch_give_up"),

  // Decisions about a stopped account (internal/sync/e2ee_decisions.go). Each names the account the user was shown.
  acceptRestored: (args: E2EERestoreRequest) => call("sync_e2ee_accept_restored", { args }),
  /** Reads the copy of an own request back first. `acceptDamage` goes on after "copy_damaged", and only from its warning. */
  confirmDisabled: (account: E2EEAddress, acceptDamage = false) => call("sync_e2ee_confirm_disabled", { args: { account, ...(acceptDamage ? { acceptDamage } : {}) } }),
  confirmOrdinary: (account: E2EEAddress) => call("sync_e2ee_confirm_ordinary", { args: { account } }),
  forget: (account: E2EEAddress) => call("sync_e2ee_forget", { args: { account } }),
  /** Without `confirmed` it only tells which addresses lose their keys. */
  forgetEverywhere: (account: E2EEAddress, confirmed?: E2EEKeptAddresses) => call("sync_e2ee_forget_everywhere", { args: { account, confirmed } }),
  rejoin: (account: E2EEAddress) => call("sync_e2ee_rejoin", { args: { account } }),

  // The readable data the server still holds for an encrypted account (internal/sync/e2ee_workspace_ipc.go). Transfer and
  // export answer when they are done; workspaceStatus shows their progress and the one of the deletion on the server.
  workspaceStatus: () => call("sync_e2ee_workspace_status"),
  workspaceInventory: () => call("sync_e2ee_workspace_inventory"),
  workspaceItems: (args: E2EEWorkspaceItemsRequest) => call("sync_e2ee_workspace_items", args),
  workspaceTransfer: (args: E2EEWorkspaceTransferRequest = {}) => call("sync_e2ee_workspace_transfer", args),
  workspaceExport: (args: E2EEWorkspaceExportRequest) => call("sync_e2ee_workspace_export", args),
  /**
   * Without an option the items are lost with the deletion. `keepAccount` settles them for the version of the encrypted
   * account, and `undo` takes either back, which is possible until the deletion is confirmed.
   */
  workspaceGiveUp: (items: E2EEWorkspaceItemRef[], options: { undo?: boolean; keepAccount?: boolean } = {}) => call("sync_e2ee_workspace_give_up", { items, ...options }),
  /** Repeats the values of the inventory the user saw; the server refuses any other. */
  workspaceDelete: (args: E2EEWorkspaceDeleteRequest) => call("sync_e2ee_workspace_delete", args),
  workspaceStop: () => call("sync_e2ee_workspace_stop"),
};
