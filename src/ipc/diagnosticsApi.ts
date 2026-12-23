import { call } from "./commands";

export interface DiagnosticsCapture {
  name: string;
  path: string;
  sizeBytes: number;
  timeMs: number;
  archive?: string;
}

export interface DiagnosticsStatus {
  armed: boolean;
  active: boolean;
  activeDir?: string;
  root: string;
  canOpenFolder: boolean;
  captures: DiagnosticsCapture[];
}

export interface DiagnosticsNamedValue {
  name: string;
  value: number;
}

export interface DiagnosticsPacked {
  /** Empty when nothing was packed because the names to mask could not be read. */
  path: string;
  /** The recording goes on; the archive holds everything up to untilMs. */
  recording: boolean;
  untilMs: number;
  /** The names to mask could not be read. */
  namesMissing?: boolean;
}

// One performance window (or the start line) from the web view; numbers and short names only. A value that was not
// measured is left out, which is not the same as zero.
export interface FrontendPerfReport {
  kind: "start" | "window";
  agent?: string;
  navigation?: string;
  previousPage?: "none" | "closed" | "lost";
  viewWidth?: number;
  viewHeight?: number;
  windowMs?: number;
  lagMaxMs?: number;
  lagP95Ms?: number;
  fps?: number;
  maxFrameGapMs?: number;
  mutations?: number;
  domChurn?: DiagnosticsNamedValue[];
  animations?: number;
  ipc?: DiagnosticsNamedValue[];
  events?: DiagnosticsNamedValue[];
  storeSets?: number;
  storeKeys?: DiagnosticsNamedValue[];
  domNodes?: number;
  xterms?: number;
  hidden?: boolean;
  focused?: boolean;
  longTasks?: number;
  longTaskMsMax?: number;
  heapUsedMB?: number;
}

// One-shot debug capture: arming applies to the next launch only and disarms itself.
export const diagnosticsApi = {
  status: () => call("diagnostics_status") as Promise<DiagnosticsStatus>,
  arm: (armed: boolean) => call("diagnostics_arm", { armed }) as Promise<DiagnosticsStatus>,
  openFolder: (path = "") => call("diagnostics_open_folder", { path }) as Promise<unknown>,
  revealArchive: (path: string) => call("diagnostics_reveal_archive", { path }) as Promise<unknown>,
  pack: (path: string, withoutNames = false) => call("diagnostics_pack", withoutNames ? { path, withoutNames } : { path }) as Promise<DiagnosticsPacked>,
  stop: () => call("diagnostics_stop") as Promise<DiagnosticsStatus>,
  /** Copies an archive to a target of pickSavePath. */
  saveArchive: (path: string, target: string) => call("diagnostics_save_archive", { path, target }) as Promise<unknown>,
  remove: (path: string) => call("diagnostics_delete", { path }) as Promise<DiagnosticsStatus>,
  clear: () => call("diagnostics_clear") as Promise<DiagnosticsStatus>,
  reportFrontend: (report: FrontendPerfReport) => call("diagnostics_report_frontend", report) as Promise<unknown>,
};
