import {
  IconArchive,
  IconCode,
  IconDatabase,
  IconFile,
  IconFileLink,
  IconFolder,
  IconFolderLink,
  IconImage,
  IconSettings,
  IconTerminal,
  type IconProps,
} from "../../ui/icons";

type NxIcon = (p: IconProps) => ReturnType<typeof IconFile>;

const BINARY_EXT = new Set([
  "png", "jpg", "jpeg", "gif", "webp", "bmp", "ico", "tiff", "psd", "heic", "avif",
  "zip", "tar", "gz", "tgz", "bz2", "xz", "zst", "7z", "rar", "jar", "war", "deb", "rpm", "apk", "dmg", "iso", "img",
  "so", "dll", "exe", "bin", "o", "a", "lib", "class", "pyc", "pyd", "wasm", "node",
  "mp3", "wav", "flac", "aac", "ogg", "oga", "m4a", "mp4", "m4v", "mov", "avi", "mkv", "webm", "ogv",
  "woff", "woff2", "ttf", "otf", "eot", "pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx",
  "db", "sqlite", "sqlite3", "mdb",
]);

export function extOf(name: string): string {
  const i = name.lastIndexOf(".");
  if (i <= 0 || i === name.length - 1) return "";
  return name.slice(i + 1).toLowerCase();
}

export function isEditableFile(name: string): boolean {
  return !BINARY_EXT.has(extOf(name));
}

export type FilePreviewKind = "image" | "pdf" | "audio" | "video";

// Formats every supported webview decodes; tiff, heic and psd stay download-only because most of them cannot.
const PREVIEW_EXT: Record<string, FilePreviewKind> = {
  png: "image", jpg: "image", jpeg: "image", gif: "image", webp: "image", bmp: "image", ico: "image", avif: "image",
  pdf: "pdf",
  mp3: "audio", wav: "audio", ogg: "audio", oga: "audio", m4a: "audio", aac: "audio", flac: "audio",
  mp4: "video", m4v: "video", webm: "video", ogv: "video",
};

const PREVIEW_MIME: Record<string, string> = {
  png: "image/png", jpg: "image/jpeg", jpeg: "image/jpeg", gif: "image/gif", webp: "image/webp", bmp: "image/bmp",
  ico: "image/x-icon", avif: "image/avif", pdf: "application/pdf",
  mp3: "audio/mpeg", wav: "audio/wav", ogg: "audio/ogg", oga: "audio/ogg", m4a: "audio/mp4", aac: "audio/aac",
  flac: "audio/flac", mp4: "video/mp4", m4v: "video/mp4", webm: "video/webm", ogv: "video/ogg",
};

// previewKind names the read-only viewer that shows a binary file, or null when the file opens as text or not at all.
export function previewKind(name: string): FilePreviewKind | null {
  return PREVIEW_EXT[extOf(name)] ?? null;
}

export function previewMime(name: string): string {
  return PREVIEW_MIME[extOf(name)] ?? "application/octet-stream";
}

// Above this size a viewer does not load the file: it is read whole into memory.
export const MAX_PREVIEW_BYTES = 20 * 1024 * 1024;

export type TextPreviewKind = "svg" | "html" | "markdown";

const TEXT_PREVIEW_EXT: Record<string, TextPreviewKind> = {
  svg: "svg", html: "html", htm: "html", xhtml: "html", md: "markdown", markdown: "markdown",
};

// textPreviewKind names the rendered view a text file offers next to its source.
export function textPreviewKind(name: string): TextPreviewKind | null {
  return TEXT_PREVIEW_EXT[extOf(name)] ?? null;
}

// isOpenableFile reports whether the app can open the file in a tab: as text or in a viewer.
export function isOpenableFile(name: string): boolean {
  return isEditableFile(name) || previewKind(name) !== null;
}

const EXTRACTABLE_SUFFIX = [
  ".tar.gz",
  ".tgz",
  ".tar.bz2",
  ".tbz2",
  ".tbz",
  ".tar.xz",
  ".txz",
  ".tar",
  ".zip",
];

export function isExtractableArchive(name: string): boolean {
  const lower = name.toLowerCase();
  return EXTRACTABLE_SUFFIX.some((s) => lower.endsWith(s));
}

const SCRIPT_EXT = new Set(["sh", "bash", "zsh", "fish", "py", "pl", "rb", "ps1", "bat", "cmd"]);
const CODE_EXT = new Set([
  "js", "mjs", "cjs", "ts", "tsx", "jsx", "vue", "svelte",
  "go", "rs", "java", "kt", "kts", "c", "h", "cc", "cpp", "hpp", "cs", "swift", "php", "lua",
  "css", "scss", "less", "html", "htm", "xml", "svg", "vue",
]);
const CONFIG_EXT = new Set([
  "conf", "cnf", "cfg", "ini", "yml", "yaml", "toml", "env", "properties", "service", "timer", "socket", "rules", "editorconfig",
]);
const ARCHIVE_EXT = new Set(["zip", "tar", "gz", "tgz", "bz2", "xz", "7z", "rar", "deb", "rpm", "jar", "war"]);
const IMAGE_EXT = new Set(["png", "jpg", "jpeg", "gif", "webp", "bmp", "ico", "svg", "tiff", "avif", "heic", "psd"]);
const DB_EXT = new Set(["sql", "db", "sqlite", "sqlite3", "mdb"]);
const LOG_EXT = new Set(["log", "pid", "lock", "out", "err"]);

const CONFIG_NAMES = new Set([
  ".bashrc", ".bash_profile", ".bash_logout", ".profile", ".zshrc", ".gitconfig", ".npmrc",
  ".wget-hsts", ".editorconfig", ".dockerignore", ".gitignore", ".env", ".vimrc", ".tmux.conf",
  "dockerfile", "makefile", "nginx.conf", "passwd", "fstab", "hosts", "hostname", "resolv.conf",
  "crontab", "sudoers", "mime.types", "fastcgi_params",
]);

export interface FileVisual {
  Icon: NxIcon;
  tone: string;
}

interface EntryKinds {
  kind: string;
  targetKind?: string;
}

// A symlink whose target is a directory browses like a directory; deleting it still removes only the link.
export function entryIsDir(entry: EntryKinds): boolean {
  return entry.kind === "dir" || (entry.kind === "symlink" && entry.targetKind === "dir");
}

// A symlink without a resolved target kind points at nothing the backend could reach (dangling or inaccessible).
export function entryIsBrokenLink(entry: EntryKinds): boolean {
  return entry.kind === "symlink" && !entry.targetKind;
}

export function fileVisual(name: string, kind: string, targetKind?: string): FileVisual {
  if (kind === "dir") return { Icon: IconFolder, tone: "text-amber-400/90" };
  if (kind === "symlink") {
    if (targetKind === "dir") return { Icon: IconFolderLink, tone: "text-amber-300/90" };
    if (!targetKind) return { Icon: IconFileLink, tone: "text-red-400/80" };
    return { Icon: IconFileLink, tone: "text-blue-300" };
  }

  const ext = extOf(name);
  const lower = name.toLowerCase();
  if (ARCHIVE_EXT.has(ext)) return { Icon: IconArchive, tone: "text-amber-300/90" };
  if (IMAGE_EXT.has(ext)) return { Icon: IconImage, tone: "text-neutral-400" };
  if (DB_EXT.has(ext)) return { Icon: IconDatabase, tone: "text-purple-300" };
  if (SCRIPT_EXT.has(ext)) return { Icon: IconTerminal, tone: "text-green-400" };
  if (CODE_EXT.has(ext)) return { Icon: IconCode, tone: "text-blue-300" };
  if (CONFIG_EXT.has(ext) || CONFIG_NAMES.has(lower)) return { Icon: IconSettings, tone: "text-purple-300" };
  if (LOG_EXT.has(ext)) return { Icon: IconFile, tone: "text-neutral-500" };
  if (ext === "md" || ext === "txt" || ext === "csv" || ext === "tsv") {
    return { Icon: IconFile, tone: "text-neutral-500" };
  }
  return { Icon: IconFile, tone: "text-neutral-500" };
}

export function formatSize(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 ** 2) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1024 ** 3) return `${(n / 1024 ** 2).toFixed(1)} MB`;
  return `${(n / 1024 ** 3).toFixed(2)} GB`;
}
