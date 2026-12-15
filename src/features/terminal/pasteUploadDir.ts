import { t } from "../../i18n";
// Asset option keys for files pasted or dropped into a terminal (validated the same way by internal/store).
// PASTE_UPLOAD_DIR_KEY is the directory as the file channel (SFTP) sees it; PASTE_TERMINAL_DIR_KEY is the same
// directory as the shell sees it, for chrooted SFTP accounts whose view differs from the shell's.
export const PASTE_UPLOAD_DIR_KEY = "pasteUploadDir";
export const PASTE_TERMINAL_DIR_KEY = "pasteTerminalDir";
// PASTE_NO_RANDOM_DIR_KEY uploads files straight into the upload directory instead of a per-paste private directory.
export const PASTE_NO_RANDOM_DIR_KEY = "pasteNoRandomDir";

// BACKUP_BEFORE_OVERWRITE_KEY keeps a .nexterm-bak copy on the host when AI file tools or a Compose redeploy overwrite
// an existing file (validated as a boolean by internal/store; off by default).
export const BACKUP_BEFORE_OVERWRITE_KEY = "backupBeforeOverwrite";

// FILE_CHANNEL_KEY keeps an SSH host's files on SFTP when set to "sftp"; unset serves them through the NexTerm file
// channel when the host allows it (validated by internal/store).
export const FILE_CHANNEL_KEY = "fileChannel";

// DEFAULT_PASTE_DIR is used when the asset configures no upload directory.
export const DEFAULT_PASTE_DIR = "/tmp";

const UNSAFE_PATH_CHARS = /[\p{Cc}\p{Cf}\u2028\u2029]/u;

export type PasteDirResult = { ok: true; value: string } | { ok: false; error: string };

// normalizePasteDir accepts an absolute POSIX directory and returns it without duplicate or trailing slashes and
// "." segments. Control and format characters and ".." segments are rejected. Empty input means "not configured".
export function normalizePasteDir(raw: string): PasteDirResult {
  if (UNSAFE_PATH_CHARS.test(raw)) return { ok: false, error: t("The path cannot contain control characters") };
  const value = raw.replace(/^ +| +$/g, "");
  if (!value) return { ok: true, value: "" };
  if (!value.startsWith("/")) return { ok: false, error: t("The path must be an absolute path starting with /") };
  const segments: string[] = [];
  for (const segment of value.split("/")) {
    if (segment === "" || segment === ".") continue;
    if (segment === "..") return { ok: false, error: t("The path cannot contain .. segments") };
    segments.push(segment);
  }
  return { ok: true, value: `/${segments.join("/")}` };
}

export interface PasteDirSettings {
  // uploadDir is where the file channel creates the per-paste directory.
  uploadDir: string;
  // terminalDir is the same directory as the shell sees it; links inserted into the terminal start with it.
  terminalDir: string;
  // custom reports whether the asset configured its own upload directory.
  custom: boolean;
  // flat uploads straight into uploadDir, with a random suffix on each file name, instead of creating a private
  // random directory first. Anyone who can list that directory can see and read the files.
  flat: boolean;
}

// DEFAULT_PASTE_DIRS keeps the original behaviour: upload to /tmp and link /tmp.
export const DEFAULT_PASTE_DIRS: PasteDirSettings = { uploadDir: DEFAULT_PASTE_DIR, terminalDir: DEFAULT_PASTE_DIR, custom: false, flat: false };

export type PasteDirSettingsResult = { ok: true; settings: PasteDirSettings } | { ok: false; error: string };

// validatePasteDirOptions normalises the two form values. A terminal path requires an upload directory.
export function validatePasteDirOptions(
  uploadRaw: string,
  terminalRaw: string,
): { ok: true; uploadDir: string; terminalDir: string } | { ok: false; error: string } {
  const upload = normalizePasteDir(uploadRaw);
  if (!upload.ok) return { ok: false, error: t("Invalid paste upload directory: {error}", { error: upload.error }) };
  const terminal = normalizePasteDir(terminalRaw);
  if (!terminal.ok) return { ok: false, error: t("Invalid matching path in the terminal: {error}", { error: terminal.error }) };
  if (terminal.value && !upload.value) {
    return { ok: false, error: t("To fill in the matching path in the terminal, you must also set the paste upload directory") };
  }
  return { ok: true, uploadDir: upload.value, terminalDir: terminal.value };
}

// pasteDirSettings reads the paste directories from asset options; missing options mean the default /tmp.
export function pasteDirSettings(options: Record<string, unknown> | null | undefined): PasteDirSettingsResult {
  const read = (key: string): string | null => {
    const value = options?.[key];
    if (value === undefined || value === null) return "";
    return typeof value === "string" ? value : null;
  };
  const uploadRaw = read(PASTE_UPLOAD_DIR_KEY);
  const terminalRaw = read(PASTE_TERMINAL_DIR_KEY);
  if (uploadRaw === null || terminalRaw === null) return { ok: false, error: t("The paste upload directory must be a string") };
  const flatRaw = options?.[PASTE_NO_RANDOM_DIR_KEY];
  if (flatRaw !== undefined && flatRaw !== null && typeof flatRaw !== "boolean") {
    return { ok: false, error: t("No random directory must be a boolean") };
  }
  const flat = flatRaw === true;
  const result = validatePasteDirOptions(uploadRaw, terminalRaw);
  if (!result.ok) return result;
  if (!result.uploadDir) return { ok: true, settings: { ...DEFAULT_PASTE_DIRS, flat } };
  return {
    ok: true,
    settings: { uploadDir: result.uploadDir, terminalDir: result.terminalDir || result.uploadDir, custom: true, flat },
  };
}

// joinPastePath appends a relative name to a normalised absolute directory.
export function joinPastePath(dir: string, name: string): string {
  return dir === "/" ? `/${name}` : `${dir}/${name}`;
}

// terminalPastePath maps a path under the upload directory to the path the shell sees.
export function terminalPastePath(settings: PasteDirSettings, uploadPath: string): string {
  const prefix = settings.uploadDir === "/" ? "" : settings.uploadDir;
  if (uploadPath !== settings.uploadDir && !uploadPath.startsWith(`${prefix}/`)) return uploadPath;
  const rest = uploadPath.slice(prefix.length).replace(/^\//, "");
  return rest ? joinPastePath(settings.terminalDir, rest) : settings.terminalDir;
}
