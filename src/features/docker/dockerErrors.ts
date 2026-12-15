import { describeError, errorSearchText } from "../../ui/errorText";
import { t } from "../../i18n";

const DOCKER_UNAVAILABLE_HINTS: { pattern: RegExp; hint: string }[] = [
  {
    pattern: /Cannot connect to the Docker daemon|error during connect|Is the docker daemon running/i,
    hint: t("Cannot connect to the Docker service on this host. Make sure Docker is installed and running."),
  },
  {
    pattern: /command not found|executable file not found|exit status 127/i,
    hint: t("Docker is not installed on this host (or is not in PATH)"),
  },
];

// Codes the backend uses when the host itself cannot run Docker; their
// messages are already user-facing.
const DOCKER_HOST_CODES = new Set(["docker_not_installed", "docker_unavailable", "docker_forbidden"]);

function dockerErrorCode(e: unknown): string {
  return e && typeof e === "object" && typeof (e as { code?: unknown }).code === "string" ? (e as { code: string }).code : "";
}

export function isDockerNotInstalled(e: unknown): boolean {
  return dockerErrorCode(e) === "docker_not_installed";
}

// dockerHostUnavailableText explains a host without a usable Docker (not installed or the daemon not running), or
// returns null for any other error.
export function dockerHostUnavailableText(e: unknown): string | null {
  const code = dockerErrorCode(e);
  if (code === "docker_not_installed") return t("Docker is not installed on this host. Install it and try again.");
  if (code === "docker_unavailable") return t("Docker is not running on this host. Start it and try again.");
  return null;
}

export function describeDockerError(e: unknown): string {
  if (DOCKER_HOST_CODES.has(dockerErrorCode(e))) {
    const message = (e as { message?: unknown }).message;
    if (typeof message === "string" && message) return message;
  }
  const raw = describeError(e);
  const search = errorSearchText(e);
  for (const { pattern, hint } of DOCKER_UNAVAILABLE_HINTS) {
    if (pattern.test(search)) return `${raw} · ${hint}`;
  }
  return raw;
}
