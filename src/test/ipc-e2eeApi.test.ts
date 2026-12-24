import { beforeEach, describe, expect, it, vi } from "vitest";

const call = vi.hoisted(() => vi.fn());
vi.mock("../ipc/commands", () => ({ call }));

import { e2eeApi } from "../ipc/e2eeApi";
import { ipcContractManifest } from "../ipc/generated/manifest";

const reset = { url: "https://nexterm.example", username: "user", newPassword: "new" } as Parameters<
  typeof e2eeApi.resetPassword
>[0];

const account = { url: "https://nexterm.example", username: "user" };
const item = { kind: "hosts", id: "h1", hash: "x" };
const lost = { id: "o1", blobHash: "h1", bytes: 1 };

// One entry per wrapper: how the interface calls it, the command and the fields the backend reads.
const cases: Record<keyof typeof e2eeApi, [() => unknown, string, Record<string, unknown>?]> = {
  devices: [() => e2eeApi.devices(), "sync_e2ee_devices"],
  requests: [() => e2eeApi.requests(), "sync_e2ee_requests"],
  refuseRequest: [() => e2eeApi.refuseRequest("r1"), "sync_e2ee_request_refuse", { requestId: "r1" }],
  pairShow: [() => e2eeApi.pairShow("Phone"), "sync_e2ee_pair_show", { label: "Phone" }],
  pairScan: [() => e2eeApi.pairScan("qr", "Phone"), "sync_e2ee_pair_scan", { qrText: "qr", label: "Phone" }],
  pairCode: [() => e2eeApi.pairCode({ requestId: "r1" }), "sync_e2ee_pair_code", { requestId: "r1" }],
  pairPoll: [() => e2eeApi.pairPoll(), "sync_e2ee_pair_poll"],
  pairEnterCode: [() => e2eeApi.pairEnterCode("f1", "123"), "sync_e2ee_pair_enter_code", { id: "f1", code: "123" }],
  pairConfirm: [() => e2eeApi.pairConfirm("f1"), "sync_e2ee_pair_confirm", { id: "f1" }],
  pairCancel: [() => e2eeApi.pairCancel("f1"), "sync_e2ee_pair_cancel", { id: "f1" }],
  keyNew: [() => e2eeApi.keyNew(), "sync_e2ee_key_new"],
  keyReplace: [() => e2eeApi.keyReplace("k1"), "sync_e2ee_key_replace", { keyId: "k1" }],
  keyCheck: [() => e2eeApi.keyCheck("key"), "sync_e2ee_key_check", { accountKey: "key" }],
  keyJoinCheck: [() => e2eeApi.keyJoinCheck("key"), "sync_e2ee_key_join_check", { accountKey: "key" }],
  keyJoinConfirm: [
    () => e2eeApi.keyJoinConfirm("j1", "Phone"),
    "sync_e2ee_key_join_confirm",
    { id: "j1", label: "Phone" },
  ],
  keyJoinCancel: [() => e2eeApi.keyJoinCancel(), "sync_e2ee_key_join_cancel"],
  removeDevice: [
    () => e2eeApi.removeDevice({ memberId: "m1", seenMemberIds: ["m1", "m2"], keyId: "k1" }),
    "sync_e2ee_device_remove",
    { memberId: "m1", seenMemberIds: ["m1", "m2"], keyId: "k1" },
  ],
  resetPassword: [() => e2eeApi.resetPassword(reset), "sync_e2ee_reset_password", { ...reset }],
  enableCheck: [() => e2eeApi.enableCheck(), "sync_e2ee_enable_check"],
  enableRetired: [() => e2eeApi.enableRetired(), "sync_e2ee_enable_retired"],
  enablePrepare: [() => e2eeApi.enablePrepare("Phone"), "sync_e2ee_enable_prepare", { label: "Phone" }],
  enableConfirmKey: [() => e2eeApi.enableConfirmKey("k1", ["AAAA"]), "sync_e2ee_enable_confirm_key", { id: "k1", groups: ["AAAA"] }],
  enableStart: [() => e2eeApi.enableStart({ password: "p", code: "1", giveUp: [lost] }), "sync_e2ee_enable_start", { password: "p", code: "1", giveUp: [lost] }],
  enableCancel: [() => e2eeApi.enableCancel(), "sync_e2ee_enable_cancel"],
  disableCheck: [() => e2eeApi.disableCheck(), "sync_e2ee_disable_check"],
  disablePrepare: [() => e2eeApi.disablePrepare(), "sync_e2ee_disable_prepare"],
  disableStart: [() => e2eeApi.disableStart({ id: "d1", password: "p" }), "sync_e2ee_disable_start", { id: "d1", password: "p" }],
  disableCancel: [() => e2eeApi.disableCancel(), "sync_e2ee_disable_cancel"],
  switchStatus: [() => e2eeApi.switchStatus(), "sync_e2ee_switch_status"],
  switchResume: [() => e2eeApi.switchResume(), "sync_e2ee_switch_resume"],
  switchGiveUp: [() => e2eeApi.switchGiveUp(), "sync_e2ee_switch_give_up"],
  acceptRestored: [
    () => e2eeApi.acceptRestored({ token: "s1", unknown: "remove", unknownToken: "u1" }),
    "sync_e2ee_accept_restored",
    { token: "s1", unknown: "remove", unknownToken: "u1" },
  ],
  confirmDisabled: [() => e2eeApi.confirmDisabled(account), "sync_e2ee_confirm_disabled", { account }],
  confirmOrdinary: [() => e2eeApi.confirmOrdinary(account), "sync_e2ee_confirm_ordinary", { account }],
  forget: [() => e2eeApi.forget(account), "sync_e2ee_forget", { account }],
  forgetEverywhere: [
    () => e2eeApi.forgetEverywhere(account, { addresses: [account] }),
    "sync_e2ee_forget_everywhere",
    { account, confirmed: { addresses: [account] } },
  ],
  rejoin: [() => e2eeApi.rejoin(account), "sync_e2ee_rejoin", { account }],
  workspaceStatus: [() => e2eeApi.workspaceStatus(), "sync_e2ee_workspace_status"],
  workspaceInventory: [() => e2eeApi.workspaceInventory(), "sync_e2ee_workspace_inventory"],
  workspaceItems: [() => e2eeApi.workspaceItems({ kind: "hosts", onlyOpen: true }), "sync_e2ee_workspace_items", { kind: "hosts", onlyOpen: true }],
  workspaceTransfer: [() => e2eeApi.workspaceTransfer({ useServer: [item] }), "sync_e2ee_workspace_transfer", { useServer: [item] }],
  workspaceExport: [() => e2eeApi.workspaceExport({ path: "/tmp/a.zip" }), "sync_e2ee_workspace_export", { path: "/tmp/a.zip" }],
  workspaceGiveUp: [() => e2eeApi.workspaceGiveUp([item], { keepAccount: true }), "sync_e2ee_workspace_give_up", { items: [item], keepAccount: true }],
  workspaceDelete: [
    () => e2eeApi.workspaceDelete({ digest: "d", deletable: 2, lost: 1, accountKept: 1, password: "p" }),
    "sync_e2ee_workspace_delete",
    { digest: "d", deletable: 2, lost: 1, accountKept: 1, password: "p" },
  ],
  workspaceStop: [() => e2eeApi.workspaceStop(), "sync_e2ee_workspace_stop"],
};

describe("e2eeApi", () => {
  beforeEach(() => call.mockReset().mockResolvedValue({}));

  // A field in the wrong envelope is ignored by the backend without an error, so the envelope comes from the contract.
  it.each(Object.entries(cases))("%s sends its fields in the envelope of the contract", async (_name, entry) => {
    const [invoke, command, fields] = entry;
    await invoke();
    const { nested } = ipcContractManifest.commands[command as keyof typeof ipcContractManifest.commands];
    expect(call).toHaveBeenCalledOnce();
    expect(call.mock.calls[0]).toEqual(fields ? [command, nested ? { args: fields } : fields] : [command]);
  });

  it("accepts a damaged copy only when told to", async () => {
    await e2eeApi.confirmDisabled(account, true);
    expect(call).toHaveBeenLastCalledWith("sync_e2ee_confirm_disabled", { args: { account, acceptDamage: true } });
  });
});
