import { beforeEach, describe, expect, it, vi } from "vitest";

const call = vi.hoisted(() => vi.fn());
vi.mock("../ipc/commands", () => ({ call }));

import { e2eeApi } from "../ipc/e2eeApi";
import { ipcContractManifest } from "../ipc/generated/manifest";

const reset = { url: "https://nexterm.example", username: "user", newPassword: "new" } as Parameters<
  typeof e2eeApi.resetPassword
>[0];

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
});
