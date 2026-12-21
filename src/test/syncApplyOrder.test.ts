import { describe, expect, it } from "vitest";
import { orderApplySet } from "../features/settings/SyncCard";

describe("orderApplySet", () => {
  it("applies credentials before the groups and assets that reference them, keeping the rest in order", () => {
    const ordered = orderApplySet([
      { id: "g1", kind: "group" },
      { id: "s1", kind: "snippet" },
      { id: "a1", kind: "asset" },
      { id: "c1", kind: "credential" },
      { id: "g2", kind: "group" },
      { id: "c2", kind: "credential" },
      { id: "t1", kind: "tombstone" },
    ]);
    expect(ordered.map((o) => o.id)).toEqual(["c1", "c2", "g1", "g2", "a1", "s1", "t1"]);
  });
});
