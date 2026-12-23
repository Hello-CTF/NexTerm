import { describe, expect, it } from "vitest";
import { prettyValue, summarizeAudit } from "../features/settings/auditSummary";

describe("summarizeAudit", () => {
  it("leads with the known host name and shows the tool with its command for AI runs", () => {
    const line = summarizeAudit("exec", { tool: "run_command", args: { command: "systemctl restart nginx" }, run_id: "r-1" }, { host: "web-01" });
    expect(line).toBe("web-01 · run_command systemctl restart nginx");
    expect(line).not.toContain("r-1");
  });

  it("shows an MCP call's tool and client", () => {
    expect(summarizeAudit("mcp_call", { tool: "terminal_list", client: "cli", tokenId: "tok-1" })).toBe("terminal_list · cli");
  });

  it("shows sign-in method, stage, reason and address but never the user agent", () => {
    const line = summarizeAudit("login_failure", { stage: "password", reason: "rejected", client_ip: "10.0.0.9", user_agent: "Mozilla/5.0" });
    expect(line).toBe("password · rejected · 10.0.0.9");
    expect(line).not.toContain("Mozilla");
  });

  it("shows the administrator route and target user", () => {
    expect(summarizeAudit("admin_reset_user", { actor_id: "u-1", route: "POST /admin/users/{id}/reset", target_user_id: "u-2" })).toBe(
      "POST /admin/users/{id}/reset · → u-2",
    );
  });

  it("surfaces a plain host value and falls back to a few scalar pairs", () => {
    expect(summarizeAudit("session.open", { host: "web-01" })).toBe("web-01");
    expect(summarizeAudit("custom", { a: 1, b: "two", c: true, d: { nested: 1 }, e: 5, f: 6 })).toBe("a=1 b=two c=true e=5");
  });

  it("names the first production target and how many more", () => {
    const line = summarizeAudit("exec_batch_production_confirmation", {
      productionTargets: [{ hostname: "db-1" }, { hostname: "db-2" }],
      commandHash: "abc",
    });
    expect(line).toBe("db-1 +1");
  });

  it("joins a Kubernetes exec argv and keeps the cluster first", () => {
    expect(summarizeAudit("kube_exec", { cluster: "prod", operation: { command: ["ls", "-la"], namespace: "default", name: "api" } })).toBe(
      "prod · ls -la",
    );
  });

  it("clips long values and returns nothing for an empty payload", () => {
    const line = summarizeAudit("exec_batch", { command: "x".repeat(200) });
    expect(line.length).toBeLessThanOrEqual(80);
    expect(line.endsWith("…")).toBe(true);
    expect(summarizeAudit("device_online", {})).toBe("");
    expect(summarizeAudit("device_online", null, { host: "edge" })).toBe("edge");
  });
});

describe("prettyValue", () => {
  it("keeps strings and pretty-prints everything else", () => {
    expect(prettyValue("a b")).toBe("a b");
    expect(prettyValue({ a: [1] })).toBe('{\n  "a": [\n    1\n  ]\n}');
    expect(prettyValue(3)).toBe("3");
  });

  it("says which way the encryption of an account was being changed", () => {
    expect(summarizeAudit("e2ee_switch_begin", { disable: true, session_id: "s" })).toBe("Turn off encryption");
    expect(summarizeAudit("e2ee_switch_cancel", { disable: false, session_id: "s" })).toBe("Turn on encryption");
    expect(summarizeAudit("e2ee_enable", { session_id: "s" })).toBe("");
  });
});
