import { describe, expect, it } from "vitest";
import { isSshCommandQuery, parseSshCommand, tokenizeShell } from "../../app/quickConnectTarget";

describe("tokenizeShell", () => {
  it("honours quotes, escapes and line continuations", () => {
    expect(tokenizeShell(`ssh -o "ProxyCommand ssh -W %h:%p b" -i 'my key' a\\ b \\\n host`)).toEqual([
      "ssh", "-o", "ProxyCommand ssh -W %h:%p b", "-i", "my key", "a b", "host",
    ]);
    expect(tokenizeShell(`echo "a\\"b" ''`)).toEqual(["echo", 'a"b', ""]);
  });

  it("rejects unterminated quotes and a trailing backslash", () => {
    expect(tokenizeShell(`ssh "host`)).toBeNull();
    expect(tokenizeShell(`ssh 'host`)).toBeNull();
    expect(tokenizeShell(`ssh host\\`)).toBeNull();
  });
});

describe("parseSshCommand", () => {
  it("maps port, identity file and user@host", () => {
    expect(parseSshCommand("ssh -p 2222 -i ~/.ssh/id_ed25519 deploy@10.0.0.5")).toEqual({
      target: { host: "10.0.0.5", port: 2222, username: "deploy", keyPath: "~/.ssh/id_ed25519" },
      jump: null,
      ignored: [],
    });
  });

  it("accepts options after the destination and combined forms", () => {
    expect(parseSshCommand("ssh root@db -p2222 -oUser=other -A")?.target).toEqual({
      host: "db", port: 2222, username: "root", forwardAgent: true,
    });
    const parsed = parseSshCommand(`ssh -o Port=22 -o User=root -o "IdentityFile /k" -o HostName=10.1.1.1 alias`);
    expect(parsed?.target).toEqual({ host: "10.1.1.1", port: 22, username: "root", keyPath: "/k" });
    expect(parseSshCommand(`ssh -o "Port 2200" -l admin host`)?.target).toEqual({ host: "host", port: 2200, username: "admin" });
  });

  it("keeps the first value of an option, as ssh does, and lists the rest", () => {
    const parsed = parseSshCommand("ssh -l first -p 1 -i /a -i /b -p 2 second@host");
    expect(parsed?.target).toEqual({ host: "host", port: 1, username: "first", keyPath: "/a" });
    expect(parsed?.ignored).toEqual(["-i /b", "-p 2"]);
  });

  it("maps the other supported -o options", () => {
    const parsed = parseSshCommand(
      `ssh -o ForwardAgent=yes -o "ProxyCommand=nc -X 5 -x p:1080 %h %p" -o CertificateFile=~/c.pub -o IdentityAgent=/tmp/agent.sock h -l u`,
    );
    expect(parsed?.target).toEqual({
      host: "h", port: 22, username: "u", forwardAgent: true,
      proxyCommand: "nc -X 5 -x p:1080 %h %p", certPath: "~/c.pub", agentSocket: "/tmp/agent.sock",
    });
    expect(parsed?.ignored).toEqual([]);
  });

  it("lists unsupported options and the remote command, consuming option arguments", () => {
    const parsed = parseSshCommand("ssh -v -C -L 8080:localhost:80 -NfR 9000:x:1 -F cfg -o ServerAliveInterval=30 -4 u@h uptime -p 5");
    expect(parsed?.target).toEqual({ host: "h", port: 22, username: "u" });
    expect(parsed?.ignored).toEqual([
      "-v", "-C", "-L 8080:localhost:80", "-N", "-f", "-R 9000:x:1", "-F cfg", "-o ServerAliveInterval=30", "-4", "uptime -p 5",
    ]);
  });

  it("reads the jump host next to the destination and lists earlier hops", () => {
    expect(parseSshCommand("ssh -J bastion user@host")?.jump).toEqual({
      host: "bastion", port: 22, username: null, explicitPort: false, raw: "bastion",
    });
    const chained = parseSshCommand("ssh -J a@first:2201,ops@second:2202 host");
    expect(chained?.jump).toEqual({ host: "second", port: 2202, username: "ops", explicitPort: true, raw: "ops@second:2202" });
    expect(chained?.ignored).toEqual(["-J a@first:2201"]);
    expect(parseSshCommand("ssh -o ProxyJump=[fe80::1]:2200 host")?.jump).toMatchObject({ host: "fe80::1", port: 2200 });
    expect(parseSshCommand("ssh -J none host")?.jump).toBeNull();
  });

  it("keeps the first of ProxyJump and ProxyCommand", () => {
    const parsed = parseSshCommand(`ssh -J bastion -o "ProxyCommand nc %h %p" host`);
    expect(parsed?.jump?.host).toBe("bastion");
    expect(parsed?.target.proxyCommand).toBeUndefined();
    expect(parsed?.ignored).toEqual(["-o ProxyCommand nc %h %p"]);
  });

  it("parses IPv6 and ssh:// destinations", () => {
    expect(parseSshCommand("ssh root@fe80::1")?.target).toEqual({ host: "fe80::1", port: 22, username: "root" });
    expect(parseSshCommand("ssh -4 [::1]")?.target).toEqual({ host: "::1", port: 22, username: null });
    expect(parseSshCommand("ssh ssh://deploy@[2001:db8::2]:2222")?.target).toEqual({ host: "2001:db8::2", port: 2222, username: "deploy" });
    expect(parseSshCommand("ssh ssh://deploy@example.com:2222/")?.target).toEqual({ host: "example.com", port: 2222, username: "deploy" });
    // -p typed first wins over the URI's port, as in ssh.
    expect(parseSshCommand("ssh -p 22 ssh://example.com:2222")?.target.port).toBe(22);
  });

  it("returns null for input that is not a usable ssh command", () => {
    for (const input of [
      "",
      "ssh",
      "ssh -p 22",
      "scp a b",
      "sshx host",
      "ssh host:2222",
      "ssh [::1]:22",
      "ssh -p",
      "ssh -p abc host",
      "ssh -p 70000 host",
      "ssh -Z host",
      `ssh "host`,
      "ssh @host",
      "ssh -o Bogus host",
      // A search or a question that starts with "ssh" stays one: no user, option or ssh:// form.
      "ssh prod",
      "ssh into my server and check disk",
      "ssh 怎么配置密钥",
      // Not a host name or address.
      "ssh root@怎么配置",
      "ssh -o HostName=bad/host x",
    ]) {
      expect(parseSshCommand(input), input).toBeNull();
    }
  });

  it("accepts an ssh path and recognizes ssh queries", () => {
    expect(parseSshCommand("/usr/bin/ssh root@host")?.target.host).toBe("host");
    expect(isSshCommandQuery("ssh host")).toBe(true);
    expect(isSshCommandQuery("  ssh -p 22")).toBe(true);
    expect(isSshCommandQuery("sshd host")).toBe(false);
    expect(isSshCommandQuery("ssh")).toBe(false);
  });
});
