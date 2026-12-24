import { describe, expect, it } from "vitest";
import type { E2EEProblem, E2EESwitchStatus } from "../../../ipc/generated/types";
import { switchOutcome } from "../../../features/e2ee/switchOutcome";

const problem = (reason: string): E2EEProblem => ({ reason, message: "" });
const status = (more: Partial<E2EESwitchStatus> = {}): E2EESwitchStatus => ({ phase: "", started: false, disable: false, unconfirmed: false, elsewhere: false, ...more });

describe("switchOutcome", () => {
  it.each(["already_on", "unexpected_objects", "still_encrypted", "not_member"])("knows that %s means on", (reason) => {
    for (const disable of [true, false]) expect(switchOutcome(disable, problem(reason), status(), true)).toBe("on");
  });

  it.each(["switched_by_other", "copy_damaged", "not_encrypted"])("knows that %s means off although the request stays open", (reason) => {
    expect(switchOutcome(true, problem(reason), status({ unconfirmed: true, disable: true, mode: "active" }), true)).toBe("off");
  });

  it.each(["key_stored", "account_key_needed", "switch_moved", "forbidden_by_operator", "key_not_prepared", "key_not_confirmed", "sign_in_again"])("knows that %s means still off", (reason) => {
    expect(switchOutcome(false, problem(reason), null, true)).toBe("off");
  });

  // The server refuses a request to turn encryption off with "switch_moved" when its copy changed: nothing was switched.
  it("does not read a refusal to turn encryption off as off", () => {
    expect(switchOutcome(true, problem("switch_moved"), status({ mode: "disabling" }), true)).toBe("on");
    expect(switchOutcome(true, problem("switch_moved"), null, true)).toBe("on");
  });

  // The server refuses the old session before it looks at the request, so only an earlier request can leave it open.
  it.each([null, status(), status({ mode: "active" })])("takes a session that must be renewed as nothing done (%j)", (known) => {
    expect(switchOutcome(true, problem("sign_in_again"), known, true)).toBe("on");
    expect(switchOutcome(false, problem("sign_in_again"), known && { ...known, mode: undefined }, true)).toBe("off");
  });
  it("keeps an earlier request open when the session must be renewed", () => {
    expect(switchOutcome(true, problem("sign_in_again"), status({ unconfirmed: true, disable: true }), true)).toBe("unknown");
    expect(switchOutcome(false, problem("sign_in_again"), status({ phase: "switching", unconfirmed: true }), true)).toBe("unknown");
  });

  it("believes the state that the key log of the account proves", () => {
    const stopped = (state: string): E2EEProblem => ({ ...problem("stopped"), state });
    expect(switchOutcome(true, stopped("disabled"), null, false)).toBe("off");
    for (const state of ["needs_approval", "removed", "switched_elsewhere"]) expect(switchOutcome(false, stopped(state), null, true)).toBe("on");
  });

  it("stays open while the phase of turning on is, also after a clear refusal", () => {
    expect(switchOutcome(false, problem("forbidden_by_operator"), status({ phase: "switching", unconfirmed: true }), true)).toBe("unknown");
    expect(switchOutcome(false, problem("switch_moved"), status({ phase: "prepared" }), true)).toBe("off");
  });

  it("does not take an open request to turn encryption off for one to turn it on", () => {
    expect(switchOutcome(false, problem("copy_damaged"), status({ unconfirmed: true, disable: true }), false)).toBe("off");
  });

  it("follows the status for every other reason", () => {
    expect(switchOutcome(false, problem("throttled"), status({ unconfirmed: true }), true)).toBe("unknown");
    expect(switchOutcome(false, null, status({ phase: "switching" }), false)).toBe("unknown");
    expect(switchOutcome(false, problem("conflict"), status({ mode: "active" }), true)).toBe("on");
    expect(switchOutcome(true, problem("conflict"), status({ mode: "ordinary" }), true)).toBe("off");
    expect(switchOutcome(true, problem("conflict"), status(), true)).toBe("on");
    expect(switchOutcome(false, problem("conflict"), status(), true)).toBe("off");
  });

  it("leaves the outcome open only for a request that may have been sent", () => {
    for (const last of [null, problem("offline"), problem("unconfirmed")]) expect(switchOutcome(true, last, null, true)).toBe("unknown");
    expect(switchOutcome(true, null, null, false)).toBe("on");
    expect(switchOutcome(false, problem("offline"), null, false)).toBe("off");
    expect(switchOutcome(false, problem("wrong_password"), null, true)).toBe("off");
  });
});
