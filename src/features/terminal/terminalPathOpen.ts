import { fileLinkHostMatches, type TerminalLinkEntry } from "./terminalLinks";
import { resolveTerminalPath } from "./terminalPathLinks";
import { t } from "../../i18n";

export interface PathTarget {
  /** The path as printed. */
  path: string;
  line?: number;
  col?: number;
  /** The working directory when the path was found (OSC 7), and the host that reported it. */
  cwd: string | null;
  cwdHost: string | null;
  windows: boolean;
}

export interface PathOpenDeps {
  sessionId: string;
  // The session host's name, or null when unknown.
  sessionHost: () => string | null | Promise<string | null>;
  homePath: () => Promise<string | null>;
  listDirectory: (sessionId: string, dir: string) => Promise<TerminalLinkEntry[]>;
  canOpenFile: (name: string) => boolean;
  openFile: (sessionId: string, path: string, position?: { line: number; col?: number }) => void;
  openDirectory: (sessionId: string, path: string) => void;
  notify: (kind: "info" | "error", text: string) => void;
  confirm: (message: string, title: string) => Promise<boolean>;
  describeError: (error: unknown) => string;
}

/** `path:line:col` for people, with the location the link carries. */
export function describePathTarget(path: string, line?: number, col?: number): string {
  return `${path}${line ? `:${line}` : ""}${line && col ? `:${col}` : ""}`;
}

function splitParent(path: string): { parent: string; name: string } | null {
  const trimmed = path.replace(/\/+$/, "");
  const index = trimmed.lastIndexOf("/");
  if (index < 0 || trimmed === "" || /^[A-Za-z]:$/.test(trimmed)) return null;
  const name = trimmed.slice(index + 1);
  let parent = index === 0 ? "/" : trimmed.slice(0, index);
  if (/^[A-Za-z]:$/.test(parent)) parent += "/";
  return { parent, name };
}

/**
 * Opens a path found in terminal output in the file editor. This is the only
 * step that touches the file system: the parent directory is listed once to
 * learn whether the file exists and what it is.
 */
export async function openTerminalPath(target: PathTarget, deps: PathOpenDeps): Promise<void> {
  const shown = describePathTarget(target.path, target.line, target.col);
  if (target.cwdHost) {
    const matches = fileLinkHostMatches(target.cwdHost, await deps.sessionHost());
    if (matches === false) {
      deps.notify("info", t("The terminal is now on another host, {host}; not opened: {shown}", { host: target.cwdHost, shown }));
      return;
    }
    if (matches === null) {
      const ok = await deps.confirm(
        t("The terminal is on host {host}, which cannot be confirmed as this session's host.\n\n{shown}\n\nOpen it in this session?", { host: target.cwdHost, shown }),
        t("Open file path"),
      );
      if (!ok) return;
    }
  }
  const needsHome = target.path === "~" || /^~[\\/]/.test(target.path);
  let home: string | null = null;
  if (needsHome) {
    try {
      home = await deps.homePath();
    } catch {
      home = null;
    }
  }
  const resolved = resolveTerminalPath(target.path, { cwd: target.cwd, home, windows: target.windows });
  if (!resolved) {
    deps.notify("info", t("Cannot tell which directory {shown} is in", { shown }));
    return;
  }
  const split = splitParent(resolved);
  if (!split) {
    deps.openDirectory(deps.sessionId, resolved);
    return;
  }
  let entries: TerminalLinkEntry[];
  try {
    entries = await deps.listDirectory(deps.sessionId, split.parent);
  } catch (error) {
    deps.notify("error", t("Cannot open {path}: {describeError}", { path: resolved, describeError: deps.describeError(error) }));
    return;
  }
  const same = target.windows
    ? (a: string) => a.toLowerCase() === split.name.toLowerCase()
    : (a: string) => a === split.name;
  const entry = entries.find((candidate) => same(candidate.name));
  if (!entry) {
    deps.notify("error", t("File not found: {path}", { path: resolved }));
    return;
  }
  const path = entry.path || resolved;
  if (entry.kind === "dir" || (entry.kind === "symlink" && entry.targetKind === "dir")) {
    deps.openDirectory(deps.sessionId, path);
    return;
  }
  if (entry.kind === "symlink" && !entry.targetKind) {
    deps.notify("error", t("The link target does not exist or cannot be accessed: {path}", { path: resolved }));
    return;
  }
  if (!deps.canOpenFile(entry.name)) {
    deps.notify("info", t("“{name}” cannot be opened in the app; you can download it and open it locally", { name: entry.name }));
    return;
  }
  deps.openFile(deps.sessionId, path, target.line ? { line: target.line, ...(target.col ? { col: target.col } : {}) } : undefined);
}
