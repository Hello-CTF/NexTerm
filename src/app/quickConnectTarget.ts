export type QuickConnectProtocol = "rdp" | "vnc";

export interface QuickConnectTarget {
  host: string;
  port: number;
  username: string | null;
  // Absent for SSH, the default; rdp:// and vnc:// targets carry their protocol.
  protocol?: QuickConnectProtocol;
  // SSH options read from a pasted ssh command; a plain user@host target carries none of them.
  keyPath?: string;
  certPath?: string;
  agentSocket?: string;
  forwardAgent?: boolean;
  proxyCommand?: string;
  // The saved SSH asset that stands for the command's jump host, resolved by the palette.
  jumpAssetId?: string;
}

const DEFAULT_SSH_PORT = 22;
const DEFAULT_PORT: Record<QuickConnectProtocol, number> = { rdp: 3389, vnc: 5900 };

export function parseQuickConnectTarget(raw: string): QuickConnectTarget | null {
  let input = raw.trim();
  if (!input) return null;
  let explicitScheme = false;
  let protocol: QuickConnectProtocol | undefined;
  const scheme = /^([a-z][a-z0-9+.-]*):\/\//i.exec(input);
  if (scheme) {
    const name = scheme[1].toLowerCase();
    if (name === "rdp" || name === "vnc") protocol = name;
    else if (name !== "ssh") return null;
    explicitScheme = true;
    input = input.slice(scheme[0].length);
  }
  if (input.includes("/") || /\s/.test(input)) return null;

  let username: string | null = null;
  const at = input.lastIndexOf("@");
  if (at >= 0) {
    username = input.slice(0, at);
    input = input.slice(at + 1);
    if (!username) return null;
  }

  let host = input;
  let port = protocol ? DEFAULT_PORT[protocol] : DEFAULT_SSH_PORT;
  let explicitPort = false;
  if (input.startsWith("[")) {
    const close = input.indexOf("]");
    if (close < 0) return null;
    host = input.slice(1, close);
    const rest = input.slice(close + 1);
    if (rest) {
      if (!rest.startsWith(":")) return null;
      const parsed = parsePort(rest.slice(1));
      if (parsed === null) return null;
      port = parsed;
      explicitPort = true;
    }
  } else {
    const colon = input.lastIndexOf(":");
    if (colon >= 0) {
      if (input.indexOf(":") !== colon) return null;
      const parsed = parsePort(input.slice(colon + 1));
      if (parsed === null) return null;
      host = input.slice(0, colon);
      port = parsed;
      explicitPort = true;
    }
  }
  if (!host) return null;
  if (!explicitScheme && !username && !explicitPort) return null;
  // VNC has no user name in the URL form this parser accepts.
  if (protocol === "vnc" && username) return null;
  return protocol ? { host, port, username, protocol } : { host, port, username };
}

function parsePort(raw: string): number | null {
  if (!/^\d+$/.test(raw)) return null;
  const port = Number(raw);
  if (port < 1 || port > 65535) return null;
  return port;
}

export function formatQuickConnectTarget(target: QuickConnectTarget): string {
  const host = target.host.includes(":") ? `[${target.host}]` : target.host;
  const base = target.username ? `${target.username}@${host}` : host;
  const defaultPort = target.protocol ? DEFAULT_PORT[target.protocol] : DEFAULT_SSH_PORT;
  const address = target.port === defaultPort ? base : `${base}:${target.port}`;
  return target.protocol ? `${target.protocol}://${address}` : address;
}

// The jump host named by -J or -o ProxyJump, matched against saved SSH assets because a temporary connection cannot
// describe a hop of its own.
export interface SshCommandJump {
  host: string;
  port: number;
  username: string | null;
  // Whether the hop named its port; a hop given by alias matches an asset name whatever its port.
  explicitPort: boolean;
  raw: string;
}

export interface ParsedSshCommand {
  target: QuickConnectTarget;
  jump: SshCommandJump | null;
  // Options and arguments the connection does not use, as typed, so the palette can show them.
  ignored: string[];
}

// Options of OpenSSH's ssh(1) that take an argument; every other letter is a flag of its own.
const SSH_ARG_FLAGS = new Set("BbcDEeFIiJLlmOoPpQRSWw".split(""));
const SSH_PLAIN_FLAGS = new Set("46AaCfGgKkMNnqsTtVvXxYy".split(""));

// tokenizeShell splits a pasted command line as a POSIX shell would for plain words: single quotes are literal,
// double quotes honour backslash before \ " $ ` and newline, and a backslash elsewhere escapes the next character.
// It returns null for an unterminated quote or a trailing backslash.
export function tokenizeShell(raw: string): string[] | null {
  const tokens: string[] = [];
  let current = "";
  let inToken = false;
  for (let index = 0; index < raw.length; index++) {
    const char = raw[index];
    if (char === "'") {
      const end = raw.indexOf("'", index + 1);
      if (end < 0) return null;
      current += raw.slice(index + 1, end);
      inToken = true;
      index = end;
    } else if (char === '"') {
      inToken = true;
      let closed = false;
      for (index++; index < raw.length; index++) {
        const inner = raw[index];
        if (inner === '"') {
          closed = true;
          break;
        }
        if (inner === "\\" && index + 1 < raw.length && '\\"$`\n'.includes(raw[index + 1])) {
          index++;
          if (raw[index] !== "\n") current += raw[index];
        } else {
          current += inner;
        }
      }
      if (!closed) return null;
    } else if (char === "\\") {
      if (index + 1 >= raw.length) return null;
      index++;
      // A backslash before a line break continues the line, as in a command pasted over several lines.
      if (raw[index] === "\n" || (raw[index] === "\r" && raw[index + 1] === "\n")) {
        if (raw[index] === "\r") index++;
        continue;
      }
      current += raw[index];
      inToken = true;
    } else if (/\s/.test(char)) {
      if (inToken) tokens.push(current);
      current = "";
      inToken = false;
    } else {
      current += char;
      inToken = true;
    }
  }
  if (inToken) tokens.push(current);
  return tokens;
}

export function isSshCommandQuery(raw: string): boolean {
  return /^\s*(?:\S*[\\/])?ssh(?:\.exe)?\s/i.test(raw);
}

// parseSshCommand reads a pasted OpenSSH command line such as "ssh -p 2222 -i ~/.ssh/id_ed25519 deploy@10.0.0.5".
// Options may come before or after the destination, as ssh(1) accepts; a value set twice keeps the first one, as
// ssh does, and the later one is listed as ignored. It returns null when the text is not a usable ssh command.
export function parseSshCommand(raw: string): ParsedSshCommand | null {
  const tokens = tokenizeShell(raw.trim());
  if (!tokens || tokens.length < 2) return null;
  if (!/^(?:.*[\\/])?ssh(?:\.exe)?$/i.test(tokens[0])) return null;

  const ignored: string[] = [];
  let destination: SshDestination | null = null;
  // Fields set from callbacks live on one object, so type narrowing does not assume they stay null.
  const seen: {
    port: number | null;
    username: string | null;
    hostName: string | null;
    keyPath: string | null;
    certPath: string | null;
    agentSocket: string | null;
    forwardAgent: boolean | null;
    proxyCommand: string | null;
    jumpRaw: string | null;
    // ProxyJump and ProxyCommand exclude each other; ssh keeps whichever came first.
    proxySet: boolean;
    failed: boolean;
  } = {
    port: null, username: null, hostName: null, keyPath: null, certPath: null, agentSocket: null,
    forwardAgent: null, proxyCommand: null, jumpRaw: null, proxySet: false, failed: false,
  };

  const setPort = (value: string, typed: string) => {
    const parsed = parsePort(value.trim());
    if (parsed === null) {
      seen.failed = true;
      return;
    }
    if (seen.port === null) seen.port = parsed;
    else ignored.push(typed);
  };
  const setUser = (value: string, typed: string) => {
    if (!value) {
      seen.failed = true;
      return;
    }
    if (seen.username === null) seen.username = value;
    else ignored.push(typed);
  };
  const setJump = (value: string, typed: string) => {
    if (seen.proxySet) {
      ignored.push(typed);
      return;
    }
    seen.proxySet = true;
    if (value.trim().toLowerCase() !== "none") seen.jumpRaw = value.trim();
  };
  const setOption = (option: string, typed: string) => {
    const match = /^\s*([A-Za-z]+)\s*(?:=\s*|\s+)(.*)$/s.exec(option);
    if (!match) {
      seen.failed = true;
      return;
    }
    const value = match[2].trim().replace(/^"(.*)"$/s, "$1");
    switch (match[1].toLowerCase()) {
      case "port":
        setPort(value, typed);
        return;
      case "user":
        setUser(value, typed);
        return;
      case "hostname":
        if (seen.hostName === null && value) seen.hostName = value;
        else ignored.push(typed);
        return;
      case "identityfile":
        if (seen.keyPath === null && value && value.toLowerCase() !== "none") seen.keyPath = value;
        else ignored.push(typed);
        return;
      case "certificatefile":
        if (seen.certPath === null && value && value.toLowerCase() !== "none") seen.certPath = value;
        else ignored.push(typed);
        return;
      case "identityagent":
        // SSH_AUTH_SOCK is the default agent; "none" turns the agent off, which a connection here cannot express.
        if (value === "SSH_AUTH_SOCK" && seen.agentSocket === null) return;
        if (seen.agentSocket === null && value && value.toLowerCase() !== "none") seen.agentSocket = value;
        else ignored.push(typed);
        return;
      case "forwardagent": {
        const answer = value.toLowerCase();
        if (seen.forwardAgent === null && (answer === "yes" || answer === "true")) seen.forwardAgent = true;
        else if (seen.forwardAgent === null && (answer === "no" || answer === "false")) seen.forwardAgent = false;
        else ignored.push(typed);
        return;
      }
      case "proxyjump":
        setJump(value, typed);
        return;
      case "proxycommand":
        if (seen.proxySet || !value) {
          ignored.push(typed);
          return;
        }
        seen.proxySet = true;
        if (value.toLowerCase() !== "none") seen.proxyCommand = value;
        return;
      default:
        ignored.push(typed);
    }
  };
  const applyFlag = (flag: string, value: string | null) => {
    const typed = value === null ? `-${flag}` : `-${flag} ${value}`;
    switch (flag) {
      case "p":
        setPort(value!, typed);
        return;
      case "l":
        setUser(value!, typed);
        return;
      case "i":
        if (seen.keyPath === null && value) seen.keyPath = value;
        else ignored.push(typed);
        return;
      case "J":
        setJump(value!, typed);
        return;
      case "o":
        setOption(value!, typed);
        return;
      case "A":
        if (seen.forwardAgent === null) seen.forwardAgent = true;
        else ignored.push(typed);
        return;
      default:
        ignored.push(typed);
    }
  };

  let index = 1;
  let optionsEnded = false;
  let hasOption = false;
  while (index < tokens.length && !seen.failed) {
    const token = tokens[index++];
    if (!optionsEnded && token === "--") {
      optionsEnded = true;
      continue;
    }
    if (!optionsEnded && token.length > 1 && token.startsWith("-")) {
      hasOption = true;
      // A cluster such as -NfL 8080:host:80: letters up to the first one that takes an argument, which consumes the
      // rest of the cluster or else the next word.
      for (let at = 1; at < token.length && !seen.failed; at++) {
        const flag = token[at];
        if (SSH_ARG_FLAGS.has(flag)) {
          let value = token.slice(at + 1);
          if (!value) {
            if (index >= tokens.length) return null;
            value = tokens[index++];
          }
          applyFlag(flag, value);
          break;
        }
        if (!SSH_PLAIN_FLAGS.has(flag)) return null;
        applyFlag(flag, null);
      }
      continue;
    }
    if (destination === null) {
      destination = parseSshDestination(token);
      if (!destination) return null;
      // ssh reads the destination where it stands, so its user and port count before options typed after it.
      if (destination.username !== null && seen.username === null) seen.username = destination.username;
      if (destination.port !== null && seen.port === null) seen.port = destination.port;
      continue;
    }
    // The first word after the destination starts the remote command; everything from there on belongs to it.
    ignored.push(tokens.slice(index - 1).join(" "));
    break;
  }
  if (seen.failed || destination === null) return null;
  // "ssh prod" or "ssh how do I add a key" is a search or a question, not a command to dial: a command names a
  // user, uses the ssh:// form, or passes at least one option.
  if (!hasOption && destination.username === null && !destination.uri) return null;

  const host = seen.hostName ?? destination.host;
  if (!SSH_HOST.test(host)) return null;

  const target: QuickConnectTarget = { host, port: seen.port ?? DEFAULT_SSH_PORT, username: seen.username };
  if (seen.keyPath) target.keyPath = seen.keyPath;
  if (seen.certPath) target.certPath = seen.certPath;
  if (seen.agentSocket) target.agentSocket = seen.agentSocket;
  if (seen.forwardAgent) target.forwardAgent = true;
  if (seen.proxyCommand) target.proxyCommand = seen.proxyCommand;

  let jump: SshCommandJump | null = null;
  if (seen.jumpRaw !== null) {
    const hops = seen.jumpRaw.split(",").map((hop) => hop.trim()).filter(Boolean);
    // The destination is dialed through the hop next to it; earlier hops belong to that jump host's own route.
    const last = hops[hops.length - 1];
    const parsedHop = last ? parseSshDestination(last, true) : null;
    if (!parsedHop) return null;
    if (hops.length > 1) ignored.push(`-J ${hops.slice(0, -1).join(",")}`);
    jump = {
      host: parsedHop.host,
      port: parsedHop.port ?? DEFAULT_SSH_PORT,
      username: parsedHop.username,
      explicitPort: parsedHop.port !== null,
      raw: last,
    };
  }
  return { target, jump, ignored };
}

// parseSshDestination reads [user@]host or ssh://[user@]host[:port]. ssh(1) treats host:port as a host name, so
// that form is accepted only as a jump hop, which ssh -J does parse that way. A bare IPv6 address is accepted.
interface SshDestination {
  host: string;
  port: number | null;
  username: string | null;
  uri: boolean;
}

// A host name or an IPv4 or IPv6 address (with an optional zone); anything else is not a host to dial.
const SSH_HOST = /^(?:[A-Za-z0-9_](?:[A-Za-z0-9_.-]*[A-Za-z0-9_])?|[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*(?:%[A-Za-z0-9_.-]+)?)$/;

function parseSshDestination(raw: string, hop = false): SshDestination | null {
  let input = raw;
  let uri = false;
  if (/^ssh:\/\//i.test(input)) {
    uri = true;
    input = input.slice("ssh://".length).replace(/\/$/, "");
  }
  if (!input || input.includes("/") || /\s/.test(input)) return null;
  let username: string | null = null;
  const at = input.lastIndexOf("@");
  if (at >= 0) {
    username = input.slice(0, at);
    input = input.slice(at + 1);
    if (!username) return null;
  }
  let host = input;
  let port: number | null = null;
  if (input.startsWith("[")) {
    const close = input.indexOf("]");
    if (close < 0) return null;
    host = input.slice(1, close);
    const rest = input.slice(close + 1);
    if (rest) {
      if (!rest.startsWith(":") || (!uri && !hop)) return null;
      port = parsePort(rest.slice(1));
      if (port === null) return null;
    }
  } else {
    const colons = (input.match(/:/g) ?? []).length;
    if (colons === 1) {
      if (!uri && !hop) return null;
      const colon = input.indexOf(":");
      port = parsePort(input.slice(colon + 1));
      if (port === null) return null;
      host = input.slice(0, colon);
    }
  }
  if (!host || host.startsWith("-") || !SSH_HOST.test(host)) return null;
  return { host, port, username, uri };
}
