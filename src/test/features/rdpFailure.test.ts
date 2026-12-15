import { ownText } from "../../ui/errorText";
import { describe, expect, it } from "vitest";
import { classifyFailure } from "../../features/remote/connectFlow";
import { describeRdpFailure, describeVncFailure, parseNstatus, stripBuildPaths } from "../../features/remote/rdpFailure";
import { engineFailureOf, redactSecrets } from "../../features/remote/RdpClient";
import { parseResolutionInput, followSize } from "../../features/remote/resolution";
import type { EngineFailure } from "../../features/remote/remoteTypes";

const CI_PATH = "/home/runner/work/IronRDP/IronRDP/crates/ironrdp-async/src/connector.rs:107";
const rdp = (patch: Partial<EngineFailure>): EngineFailure => ({ protocol: "rdp", stage: "connect", message: "x", ...patch });
const credssp = (code: string): EngineFailure => {
  const text = `[CredSSP @ ${CI_PATH}] CredSSP: InvalidToken: CredSSP server returned an error status; status is NSTATUS code ${code}`;
  return rdp({ message: stripBuildPaths(text.split("\n")[0]), detail: text, rdpKind: 0 });
};

describe("describeRdpFailure", () => {
  it.each([
    ["0xC000006D", "incorrect username or password"],
    ["0xc000006a", "incorrect password"],
    ["0xC0000064", "the username does not exist"],
    ["0xC0000071", "the password has expired"],
    ["0xC0000224", "the password must be changed first"],
    ["0xC0000072", "the account is disabled"],
    ["0xC0000234", "the account is locked"],
    ["0xC000006E", "the account is restricted"],
    ["0xC000015B", "this account does not have remote sign-in permission"],
    ["0xC0000193", "the account has expired"],
  ])("explains the logon status %s", (code, phrase) => {
    const text = describeRdpFailure(credssp(code));
    expect(text.title).toContain("Sign-in denied");
    expect(text.title).toContain(phrase);
    expect(text.detail).toContain("NSTATUS");
  });

  it("maps 0xC00700EA to the generic login-rejected message without naming a cause", () => {
    const text = describeRdpFailure(credssp("0xc00700ea"));
    expect(text.title).toBe("Sign-in denied");
    expect(text.advice).toContain("username");
    expect(text.advice).toContain("domain");
    expect(text.advice).not.toMatch(/locked|expired|disabled/);
  });

  it("maps an unknown status and a CredSSP error without a status to the generic message", () => {
    expect(describeRdpFailure(credssp("0xdeadbeef")).title).toBe("Sign-in denied");
    expect(describeRdpFailure(rdp({ message: "CredSSP: something", detail: "CredSSP: something", rdpKind: 0 })).title).toBe("Sign-in denied");
  });

  it("never puts a CI path or raw engine text in the headline, but keeps it in the details", () => {
    for (const code of ["0xC000006D", "0xc00700ea"]) {
      const text = describeRdpFailure(credssp(code));
      expect(`${text.title}${text.advice}`).not.toMatch(/runner|\.rs|CredSSP:|NSTATUS/);
      expect(text.detail).toContain("/home/runner/work/IronRDP");
    }
  });

  it("explains each IronRDP error kind", () => {
    expect(describeRdpFailure(rdp({ rdpKind: 1 })).title).toContain("Sign-in denied");
    expect(describeRdpFailure(rdp({ rdpKind: 2 })).title).toContain("Sign-in denied");
    expect(describeRdpFailure(rdp({ rdpKind: 3 })).title).toContain("denied access");
    expect(describeRdpFailure(rdp({ rdpKind: 5 })).title).toContain("relay");
    expect(describeRdpFailure(rdp({ rdpKind: 6 })).advice).toContain("NLA");
  });

  it("reads RDCleanPath status, TLS alert and relay Winsock codes", () => {
    expect(describeRdpFailure(rdp({ rdpKind: 4, httpStatus: 403 })).title).toContain("certificate");
    expect(describeRdpFailure(rdp({ rdpKind: 4, httpStatus: 401 })).title).toContain("ticket");
    expect(describeRdpFailure(rdp({ rdpKind: 4, tlsAlert: 48 })).title).toContain("TLS");
    expect(describeRdpFailure(rdp({ rdpKind: 4, wsaError: 10061 })).title).toContain("refused the connection");
    expect(describeRdpFailure(rdp({ rdpKind: 4, wsaError: 10060 })).title).toContain("timed out");
    expect(describeRdpFailure(rdp({ rdpKind: 4, wsaError: 11001 })).title).toContain("not found");
    expect(describeRdpFailure(rdp({ rdpKind: 4, wsaError: 10050 })).title).toContain("Cannot connect");
    expect(describeRdpFailure(rdp({ rdpKind: 4 })).title).toContain("handshake");
  });

  it("points a host that offers only TLS 1.0/1.1 at the legacy TLS option", () => {
    const text = describeRdpFailure(rdp({ rdpKind: 4, tlsAlert: 70 }));
    expect(text.title).toContain("legacy TLS");
    expect(text.advice).toContain("Allow legacy TLS (1.0/1.1)");
  });

  it("maps the connector state error honestly, with a retry hint and the raw text", () => {
    const raw = "[invalid state (this is a bug) @ crates/ironrdp-connector/src/lib.rs:405] general error";
    const text = describeRdpFailure(rdp({ message: stripBuildPaths(raw), detail: raw, rdpKind: 0 }));
    expect(text.title).toBe("The RDP connection failed during the handshake");
    expect(text.advice).toContain("Reconnect");
    expect(text.advice).not.toMatch(/bug|general error/);
    expect(text.detail).toContain("lib.rs:405");
  });

  it("falls back to a generic message for engine text and keeps the app's own messages", () => {
    const unknown = describeRdpFailure(rdp({ message: "weird engine thing" }));
    expect(unknown.title).toBe("RDP connection failed");
    expect(unknown.advice).not.toContain("weird");
    expect(unknown.detail).toContain("weird engine thing");
    const own = describeRdpFailure(rdp({ message: ownText("Loading the remote desktop component timed out") }));
    expect(own.advice).toBe("Loading the remote desktop component timed out");
    const backend = describeRdpFailure(rdp({ message: "Unable to connect to the remote desktop" }));
    expect(backend.advice).toBe("Unable to connect to the remote desktop");
    const legacy = describeRdpFailure(rdp({ message: "远程桌面连接失败" }));
    expect(legacy.advice).toBe("远程桌面连接失败");
    expect(describeRdpFailure(rdp({ message: "", wasConnected: true })).title).toContain("interrupted");
  });
});

describe("helpers", () => {
  it("parses NSTATUS codes in any case and pads them", () => {
    expect(parseNstatus("status is NSTATUS code 0xc000006d")).toBe("C000006D");
    expect(parseNstatus("NSTATUS code 0x5")).toBe("00000005");
    expect(parseNstatus("nothing")).toBeNull();
  });

  it("strips absolute and relative source locations", () => {
    expect(stripBuildPaths(`[CredSSP @ ${CI_PATH}] CredSSP: bad`)).toBe("[CredSSP] CredSSP: bad");
    expect(stripBuildPaths("[x @ crates/a/src/lib.rs:405] general error")).toBe("[x] general error");
    expect(stripBuildPaths("plain text")).toBe("plain text");
  });

  it("describes VNC failures without raw English headlines", () => {
    expect(describeVncFailure({ protocol: "vnc", stage: "security", message: "Authentication failed" }).title).toBe("VNC security negotiation failed");
    const chinese = describeVncFailure({ protocol: "vnc", stage: "connect", message: "无法连接到主机" });
    expect(chinese.advice).toBe("无法连接到主机");
  });
});

describe("classifyFailure with readable text", () => {
  it("treats every CredSSP failure as a login rejection that is never retried", () => {
    const failure = classifyFailure(credssp("0xc00700ea"));
    expect(failure.kind).toBe("auth");
    expect(failure.title).toBe("Sign-in denied");
    expect(failure.detail).toContain("NSTATUS");
    expect(failure.message).not.toMatch(/runner|\.rs/);
  });

  it("carries title and details for connector and relay failures", () => {
    const failure = classifyFailure(rdp({ rdpKind: 4, wsaError: 10061 }));
    expect(failure).toMatchObject({ kind: "fatal", title: "The remote host refused the connection" });
    expect(classifyFailure(rdp({ rdpKind: 4, wsaError: 10061, wasConnected: true })).kind).toBe("retryable");
  });
});

describe("resolution input", () => {
  it("accepts the usual separators and rejects bad sizes", () => {
    expect(parseResolutionInput("1600 x 900")).toEqual({ ok: true, width: 1600, height: 900 });
    expect(parseResolutionInput("1366×768")).toEqual({ ok: true, width: 1366, height: 768 });
    expect(parseResolutionInput("100x100")).toMatchObject({ ok: false });
    expect(parseResolutionInput("9000x9000")).toMatchObject({ ok: false });
    expect(parseResolutionInput("big")).toMatchObject({ ok: false });
  });

  it("rounds a window-sized desktop down to even numbers", () => {
    expect(followSize(1281, 721)).toEqual({ width: 1280, height: 720 });
    expect(followSize(100, 100)).toEqual({ width: 640, height: 480 });
  });
});

describe("secret redaction", () => {
  it("removes the password and ticket from detail and message", () => {
    const error = {
      kind: () => 0,
      rdcleanpathDetails: () => undefined,
      backtrace: () => "auth with hunter2 ticket tkt-123 failed\nframe hunter2",
    };
    const failure = engineFailureOf(error, ["hunter2", "tkt-123", ""]);
    expect(failure.detail).toBe("auth with *** ticket *** failed\nframe ***");
    expect(failure.message).not.toMatch(/hunter2|tkt-123/);
    expect(JSON.stringify(failure)).not.toMatch(/hunter2|tkt-123/);
    expect(redactSecrets("keep", [""])).toBe("keep");
  });
});
