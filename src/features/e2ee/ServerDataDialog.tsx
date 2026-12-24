import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { e2eeApi } from "../../ipc/e2eeApi";
import type {
  E2EEProblem, E2EEWorkspaceConflict, E2EEWorkspaceEntry, E2EEWorkspaceFull, E2EEWorkspaceInventory, E2EEWorkspaceItem, E2EEWorkspaceItemRef, E2EEWorkspaceProgress, E2EEWorkspaceReview, E2EEWorkspaceStatus, E2EEWorkspaceTransferResult, E2EEWorkspaceWaiting,
} from "../../ipc/generated/types";
import { disabledReasonProps } from "../../app/disabledReason";
import { useUi } from "../../app/store";
import { usePolling } from "../../app/usePolling";
import { finishSave, isNativeMobileShell, pickSavePath } from "../../ui/dialogs";
import { describeError } from "../../ui/errorText";
import { formatBytes, formatTime } from "../../ui/format";
import { joinNames, joinSentences, joinStats, labeled } from "../../ui/listText";
import { ANDROID_PUBLIC_FOLDER, canShareDownload, isAndroidShell, shareDownload, takeDownloadShare, type DownloadShare } from "../../ui/mobileDownload";
import { t, translateMessage } from "../../i18n";
import { E2eeDialog } from "./E2eeDialog";
import { Notice, ProblemNotice, useGuardedPress } from "./parts";
import { NameNotes, ReviewFields, ReviewItems } from "./ReviewItems";
import { approval, isCut, reviewKey, reviewOf, withEarlierMarks } from "./reviewFields";
import { dataKindLabel, dataKindLost, dataKindWhat, deletionBlocked, fullListName, isWholeList, itemKey, itemName, itemPlace, itemRef, LIST_ALONG, recordsOf, referenceText, startsStrict, takesListAlong, unavailableText, viewOf, type DataView } from "./serverData";
import { SignInAgain } from "./switchParts";
import { FieldName, FieldNotes, isEmptyValue, ItemTitle, PlainValue } from "./FieldValue";

type Step = "look" | "run" | "conflicts" | "review" | "items" | "export" | "confirm" | "deleting" | "ended" | "unknown" | "done";

type NamedItem = E2EEWorkspaceItemRef & { name: string };

/** What the last action did, shown above the numbers that were read after it. */
interface Report {
  tone?: "success" | "info" | "warning";
  /** Several notes are shown as a list. */
  text?: string | readonly string[];
  problem?: E2EEProblem | null;
  error?: string;
  /** A saved file that only NexTerm can reach; passing it on is the way to get it. */
  share?: DownloadShare;
  /** Copied items that stay open, because the account lacks something they refer to. */
  waiting?: readonly E2EEWorkspaceWaiting[];
  /** Items that were not copied, because their list has no room. */
  full?: readonly E2EEWorkspaceFull[];
  /** Items that were to keep the version of the account, which has none that this device can use. */
  missing?: readonly NamedItem[];
  /** The refused export with a free path next to the file that is in its way. */
  saveAs?: { path: string; again: boolean };
}

/** What the user decided about conflicts: `drop` leaves an item deleted, so that no copy of it remains. */
interface Decisions {
  keep: readonly E2EEWorkspaceConflict[];
  drop: readonly E2EEWorkspaceConflict[];
  take: readonly E2EEWorkspaceConflict[];
  /** What the user has seen and agreed to. An item that is a conflict as well stands in `take` too. */
  approve: readonly E2EEWorkspaceReview[];
}

/** The account trusts keys of other types for this host; taking the version of the server adds one and replaces none. */
const addsKey = (item: E2EEWorkspaceConflict) => item.kind === "known_hosts" && !item.accountDeleted && item.fields.some(({ field }) => field === "keyType");
/** The user deleted this host key; bringing it back makes all devices trust it again. */
const bringsKeyBack = (item: E2EEWorkspaceConflict) => item.kind === "known_hosts" && item.accountDeleted;

/** What the user would trust again has to be on screen, or it cannot be decided here. */
const keyUnseen = (item: E2EEWorkspaceConflict) => bringsKeyBack(item) && !item.fields.some(({ field, server, serverCut }) => field === "fingerprint" && server !== "" && !serverCut);
/** Two quick commands can have one name, so the version of the server comes in addition and replaces none. */
const staysBeside = (item: E2EEWorkspaceConflict) => item.kind === "preferences" && !item.accountDeleted && /(?:^|\.)terminal\.quickCommands#/.test(item.id);

/** The items of these that are still open with the same content. */
async function stillOpen(items: readonly NamedItem[]): Promise<NamedItem[]> {
  const open = new Set<string>();
  for (const kind of new Set(items.map((item) => item.kind))) {
    let after = "";
    do {
      const page = await e2eeApi.workspaceItems({ kind, onlyOpen: true, ...(after ? { after } : {}) });
      if (page.problem) return [];
      for (const item of page.items) open.add(itemKey(item));
      after = page.next ?? "";
    } while (after);
  }
  return items.filter((item) => open.has(itemKey(item)));
}

const notKeptText = (n: number) =>
  t("Not decided, because the encrypted account has no version of them that this device can use: {n}. If you do not need the version of the server either, give them up.", { n });

/** Refusals that leave the confirmation open: the same numbers can be confirmed again. */
const ASK_AGAIN = new Set(["wrong_password", "two_factor_code_required", "wrong_two_factor_code", "throttled", "workspace_in_use"]);

/** Without a real answer the request may still have arrived. */
const LOST_ANSWER = new Set(["offline", "unconfirmed", "cancelled"]);

const PAGE = 200;

/** The reason of every setting that a transfer leaves out as a precaution, because the server may be manipulated. */
const SAFEGUARD = "safeguard";

/** Where a saved file goes, said before the place is chosen. */
function exportPlace(): string {
  if (isAndroidShell()) return t("The file goes to Downloads/NexTerm on this device. Other apps that may read your files can read it as well.");
  if (isNativeMobileShell()) return t("The file goes to the NexTerm folder in the Files app. Move it to another place: the folder is deleted when you remove NexTerm.");
  return t("You choose the place next. If that folder is backed up or synchronized with a cloud, the readable file goes there as well.");
}

/**
 * The readable data that the server still holds for an encrypted account: what there is, copying it into the encrypted
 * account or saving it to a file, giving up the rest, and the deletion. The window can be closed at any time. The server
 * and the backend of this device keep every decision, so opening it again goes on where it was.
 */
export function ServerDataDialog({ onClose }: { onClose: () => void }) {
  const [step, setStep] = useState<Step>("look");
  const [inventory, setInventory] = useState<E2EEWorkspaceInventory | null>(null);
  const [status, setStatus] = useState<E2EEWorkspaceStatus | null>(null);
  const [report, setReport] = useState<Report | null>(null);
  const [failed, setFailed] = useState<Report | null>(null);
  const [busy, setBusy] = useState(false);
  /** A run that this window started; its command reports the end. Any other run is only watched. */
  const [own, setOwn] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [conflicts, setConflicts] = useState<readonly E2EEWorkspaceConflict[]>([]);
  const [reviews, setReviews] = useState<readonly E2EEWorkspaceReview[]>([]);
  /** What the user put off since the last copy began, so that the next request does not ask for it again. */
  const passed = useRef<ReadonlySet<string>>(new Set());
  /** What came from the server in any copy of this window. */
  const brought = useRef(new Set<string>());
  const [items, setItems] = useState({ kind: "", undo: false });
  const [saveAgain, setSaveAgain] = useState(false);
  const live = useRef(true);
  const pushToast = useUi((s) => s.pushToast);

  /** Reads everything again. `last` tells what happened before and stays above the numbers. */
  const look = useCallback(async (last: Report | null = null) => {
    setStep("look");
    setReport(last);
    setFailed(null);
    setInventory(null);
    setOwn(false);
    setStopping(false);
    setBusy(true);
    try {
      const now = await e2eeApi.workspaceStatus();
      if (!live.current) return;
      setStatus(now);
      if (now.problem) return setFailed({ problem: now.problem });
      // While this device works the server is not asked, so the state next to a progress is "unknown".
      if (now.progress) return setStep("run");
      if (now.state === "unknown") return setFailed({ error: t("The server did not answer. Try again later.") });
      if (now.state === "deleting") return setStep("deleting");
      const read = await e2eeApi.workspaceInventory();
      if (!live.current) return;
      if (read.problem) return setFailed({ problem: read.problem });
      setInventory(read);
    } catch (cause) {
      if (live.current) setFailed({ error: describeError(cause) });
    } finally {
      if (live.current) setBusy(false);
    }
  }, []);

  useEffect(() => {
    live.current = true;
    void look();
    return () => {
      live.current = false;
    };
  }, [look]);

  usePolling(async () => {
    const now = await e2eeApi.workspaceStatus();
    if (!live.current) return;
    // An answer without the server knows no numbers; the last ones stay on screen.
    setStatus((last) => (now.problem && last ? { ...last, problem: now.problem } : now));
    if (step === "run") {
      if (!own && !now.progress && !now.problem) void look();
    } else if (!now.problem) {
      // Only "done" means that everything was deleted. Turning encryption off, for example, calls a deletion off.
      if (now.state === "done") setStep("done");
      else if (now.state === "") setStep("ended");
    }
  }, { intervalMs: 1500, enabled: step === "run" || step === "deleting" });

  const begin = () => {
    setReport(null);
    setStopping(false);
    setOwn(true);
    setStatus((last) => last && { ...last, progress: null });
    setStep("run");
  };

  const finish = (last: Report, open: readonly E2EEWorkspaceConflict[] = [], review: readonly E2EEWorkspaceReview[] = []) => {
    if (!live.current) return;
    if (open.length + review.length === 0) return void look(last);
    setReport(last);
    setOwn(false);
    setConflicts(open);
    setReviews(review);
    setStep(open.length > 0 ? "conflicts" : "review");
  };
  const notApprovedText = (n: number) => t("Not copied, because you have not approved what they hold: {n}. \"Copy now\" shows them again.", { n });
  const conflictsLater = () => {
    const rest = reviews.filter((item) => !conflicts.some((conflict) => itemKey(conflict) === itemKey(item)));
    passed.current = new Set([...passed.current, ...conflicts.map(itemKey)]);
    if (rest.length === 0) return void look();
    setReport(null);
    setConflicts([]);
    setReviews(rest);
    setStep("review");
  };

  const copiedText = (n: number) => t("Copied into the encrypted account and compared: {n}", { n });

  const marked = (result: E2EEWorkspaceTransferResult) => ({ ...result, review: withEarlierMarks(result.review, brought.current) });

  const transfer = async () => {
    passed.current = new Set();
    begin();
    try {
      const result = marked(await e2eeApi.workspaceTransfer());
      finish(result.problem
        ? { problem: result.problem }
        : { tone: result.waiting.length + result.full.length > 0 ? "info" : "success", text: copiedText(result.transferred), waiting: result.waiting, full: result.full }, result.problem ? [] : result.conflicts, result.problem ? [] : result.review);
    } catch (cause) {
      finish({ error: describeError(cause) });
    }
  };

  /** Whatever was not decided comes back. */
  const settle = async ({ keep, drop, take, approve }: Decisions) => {
    const decided = new Set([...keep, ...drop, ...take, ...approve].map(itemKey));
    let open = conflicts.filter((item) => !decided.has(itemKey(item)));
    let review = reviews.filter((item) => !decided.has(itemKey(item)) && !passed.current.has(reviewKey(item)));
    // A decision can be what another item waited for, so those are tried again.
    const waited = (report?.waiting ?? []).length > 0;
    begin();
    let settled = 0;
    const notes: string[] = [];
    const warnings: string[] = [];
    let missing: readonly NamedItem[] = [];
    let waiting: readonly E2EEWorkspaceWaiting[] = [];
    let full: readonly E2EEWorkspaceFull[] = [];
    const summary = (): Report => ({
      tone: warnings.length > 0 ? "warning" : "success",
      text: [...notes, ...(settled > 0 && notes.length === 0 ? [t("Your decisions are noted.")] : []), ...warnings],
      missing,
      waiting,
      full,
    });
    // The device learns the number only after the account took all of them, so a problem in between says 0.
    const replacing = take.some((item) => !item.accountDeleted && !addsKey(item) && !staysBeside(item));
    let sent = false;
    const failed = (cause: Report) => {
      if (sent && replacing) warnings.push(t("Some versions may already be replaced."));
      finish({ ...(settled + notes.length + warnings.length > 0 ? summary() : {}), ...cause });
    };
    try {
      let changed = 0;
      if (keep.length > 0) {
        const result = await e2eeApi.workspaceGiveUp(keep.map(itemRef), { keepAccount: true });
        if (result.problem) return finish({ problem: result.problem });
        changed += result.changed;
        settled += result.givenUp;
        if (result.missing > 0) {
          warnings.push(notKeptText(result.missing));
          missing = await stillOpen(keep).catch(() => []);
        }
      }
      if (drop.length > 0) {
        const result = await e2eeApi.workspaceGiveUp(drop.map(itemRef));
        if (result.problem) return failed({ problem: result.problem });
        changed += result.changed;
        settled += result.givenUp;
      }
      if (changed > 0) warnings.push(t("Changed on the server in the meantime, so they still need a decision: {n}", { n: changed }));
      if (take.length + approve.length > 0 || waited) {
        sent = true;
        const result = marked(await e2eeApi.workspaceTransfer({ ...(waited ? {} : { kinds: [...new Set([...take, ...approve].map((item) => item.kind))] }), useServer: take.map(itemRef), ...(approve.length > 0 ? { approve: approve.map(approval) } : {}) }));
        // The versions replaced before a stop or an error stay replaced.
        if (result.replaced > 0) notes.push(t("Replaced by the version of the server: {n}", { n: result.replaced }));
        if (result.problem) return failed({ problem: result.problem });
        notes.unshift(copiedText(result.transferred));
        waiting = result.waiting;
        full = result.full;
        // Only what the account holds in a form that must not be replaced comes back unchanged.
        const asked = new Set(take.map(itemKey));
        const refused = result.conflicts.filter((item) => asked.has(itemKey(item))).length;
        if (refused > 0) warnings.push(t("The version of the server could not be used for these items: {n}. The encrypted account holds something here that this version of NexTerm cannot read. Update NexTerm, or give up the version of the server.", { n: refused }));
        // The answer names every conflict of the kinds it was asked for. An item that changed takes the place of its old
        // row, and one that no longer differs is gone.
        const fresh = new Map(result.conflicts.filter((item) => !passed.current.has(itemKey(item))).map((item) => [itemPlace(item), item]));
        const kinds = new Set([...take, ...approve].map((item) => item.kind));
        const again = result.review.filter((item) => approve.some((seen) => itemPlace(seen) === itemPlace(item))).length;
        if (again > 0) warnings.push(t("Changed since you looked at them, so they were not copied: {n}. Look at them again.", { n: again }));
        review = [
          ...review.filter((item) => !waited && !kinds.has(item.kind)),
          ...result.review.filter((item) => !passed.current.has(reviewKey(item)) && !passed.current.has(itemKey(item))),
        ];
        const left = result.review.length - review.filter((item) => result.review.includes(item)).length;
        if (left > 0) notes.push(notApprovedText(left));
        const unchanged = (item: NamedItem) => {
          const now = fresh.get(itemPlace(item));
          return !now || itemKey(now) === itemKey(item);
        };
        missing = missing.filter(unchanged);
        for (const item of missing) fresh.delete(itemPlace(item));
        open = open.flatMap((item) => {
          const now = fresh.get(itemPlace(item));
          fresh.delete(itemPlace(item));
          return now ? [now] : waited || kinds.has(item.kind) ? [] : [item];
        });
        open = [...open, ...fresh.values()];
      }
      finish(summary(), open, review);
    } catch (cause) {
      failed({ error: describeError(cause) });
    }
  };

  /** The questions on screen, which an answer to the report above them leaves open. */
  const pending = () => (step === "conflicts" ? [conflicts, reviews] as const : step === "review" ? [[], reviews] as const : [[], []] as const);

  /** The copies are in the account, so these items are settled for it instead of being given up. */
  const keepCopies = async (items: readonly E2EEWorkspaceWaiting[]) => {
    const [open, review] = pending();
    begin();
    try {
      const result = await e2eeApi.workspaceGiveUp(items.map(itemRef), { keepAccount: true });
      if (result.problem) return finish({ problem: result.problem, waiting: items }, open, review);
      const warnings = [
        ...(result.missing > 0 ? [notKeptText(result.missing)] : []),
        ...(result.changed > 0 ? [t("Changed on the server in the meantime, so they still need a decision: {n}", { n: result.changed })] : []),
      ];
      const missing = result.missing > 0 ? await stillOpen(items).catch(() => []) : [];
      finish({ tone: warnings.length > 0 ? "warning" : "success", text: [...(result.givenUp > 0 ? [t("Your decisions are noted.")] : []), ...warnings], missing }, open, review);
    } catch (cause) {
      finish({ error: describeError(cause), waiting: items }, open, review);
    }
  };

  const giveUpMissing = async (items: readonly NamedItem[]) => {
    const [open, review] = pending();
    begin();
    try {
      const result = await e2eeApi.workspaceGiveUp(items.map(itemRef));
      finish(result.problem ? { problem: result.problem } : givenUp(result), open, review);
    } catch (cause) {
      finish({ error: describeError(cause) }, open, review);
    }
  };

  const save = async (again: boolean, suggested = "") => {
    const day = new Date();
    const two = (n: number) => String(n).padStart(2, "0");
    // With the time, so that a second export does not take the name of the first one, whose items are not in it.
    const name = `nexterm-server-data-${day.getFullYear()}${two(day.getMonth() + 1)}${two(day.getDate())}-${two(day.getHours())}${two(day.getMinutes())}${two(day.getSeconds())}.zip`;
    let path: string | null;
    try {
      path = suggested || await pickSavePath(name);
    } catch (cause) {
      if (live.current) setReport({ error: describeError(cause) });
      return;
    }
    if (!path || !live.current) return;
    begin();
    try {
      const result = await e2eeApi.workspaceExport({ path, ...(again ? { again } : {}) });
      // Only where the user chooses the place can a file be in the way.
      if (result.problem?.reason === "workspace_file_exists" && result.suggested) return finish({ problem: result.problem, saveAs: { path: result.suggested, again } });
      if (result.problem && !result.path) return finish({ problem: result.problem });
      if (!result.path) return finish({ tone: "warning", text: t("Nothing could be saved, so there is no file. Look at the numbers again.") });
      // Also after the window was closed: on a phone the file only gets to its visible place here.
      const where = (await finishSave(path, name)) ?? result.path ?? "";
      const taken = takeDownloadShare(path);
      const hidden = isAndroidShell() && !taken?.published;
      // A readable file gets no button to pass it on, unless the user cannot reach it otherwise.
      const share = hidden && canShareDownload(taken) ? taken : undefined;
      const place = hidden
        ? t("The file could not be put into {folder}. It is only inside NexTerm, where other apps do not see it, and it is not encrypted. Restart NexTerm and look in {folder}, or share the file from here if there is a button for it. Do not delete the data from the server before you have the file.", { folder: ANDROID_PUBLIC_FOLDER })
        : t("The file is at {path} and is not encrypted.", { path: where });
      if (result.problem) {
        // The file is complete, but the server did not note it, or its answer was lost.
        const unnoted = [place, LOST_ANSWER.has(result.problem.reason)
          ? t("It is not known whether its records count as saved. The numbers show it once the server answers.")
          : t("Records that were not saved before do not count as saved. Save again before you delete the data.")];
        if (!live.current) return pushToast("error", joinSentences(unnoted));
        return finish({ problem: result.problem, text: unnoted, share });
      }
      const text = hidden ? place : t("Saved to {path}, read back and compared. Records: {n}, size: {size}. The file is not encrypted.", { path: where, n: result.saved, size: formatBytes(result.bytes) });
      if (!live.current) return pushToast(hidden ? "error" : "success", text);
      const left = [
        ...(result.unavailable > 0 ? [t("Could not be saved and still need a decision: {n}", { n: result.unavailable })] : []),
        // Saved again, the difference is what counted as saved before.
        ...(!again && result.saved > result.exported ? [t("Changed on the server in the meantime, so they still need a decision: {n}", { n: result.saved - result.exported })] : []),
      ];
      finish({ tone: hidden || left.length > 0 ? "warning" : "success", text: [text, ...left], share });
    } catch (cause) {
      if (!live.current) return pushToast("error", t("Export failed: {value}", { value: describeError(cause) }));
      finish({ error: describeError(cause) });
    }
  };

  const stop = async () => {
    setStopping(true);
    try {
      const now = await e2eeApi.workspaceStop();
      if (live.current && now.problem) setReport({ problem: now.problem });
    } catch (cause) {
      if (!live.current) return;
      setStopping(false);
      setReport({ error: describeError(cause) });
    }
  };

  /** After a failure the server is asked what it does, because the request may have arrived although its answer did not. */
  const settleDeletion = async (failure: Report, digest: string) => {
    const now = await e2eeApi.workspaceStatus().catch(() => null);
    if (!live.current) return;
    if (!now || now.problem || now.state === "unknown") {
      // A refusal by name was made before anything was deleted; without an answer nothing is known.
      if (failure.problem && !LOST_ANSWER.has(failure.problem.reason)) return setFailedDeletion(failure);
      setReport(failure);
      return setStep("unknown");
    }
    setStatus(now);
    if (now.state === "deleting") return setStep("deleting");
    const refused = !!failure.problem && !LOST_ANSWER.has(failure.problem.reason);
    if (refused) return setFailedDeletion(failure);
    // An earlier deletion can be done as well, so the digest says which one it is.
    if (now.state === "done" && now.digest === digest) return setStep("done");
    void look({ ...failure, text: t("The server shows no deletion. Look at the numbers again before you confirm once more.") });
  };
  const setFailedDeletion = (failure: Report) => {
    if (failure.problem && ASK_AGAIN.has(failure.problem.reason)) return setReport(failure);
    void look(failure);
  };

  const remove = async (seen: E2EEWorkspaceInventory, password: string, code: string) => {
    setBusy(true);
    setReport(null);
    try {
      const result = await e2eeApi.workspaceDelete({ digest: seen.digest, deletable: seen.deletable, lost: seen.lost, accountKept: seen.accountKept, password, ...(code.trim() ? { code: code.trim() } : {}) });
      if (!live.current) return;
      if (result.problem && result.state === "unknown" && LOST_ANSWER.has(result.problem.reason)) {
        // The request may still arrive, so not even a status without a deletion would be an answer.
        setReport({ problem: result.problem });
        return setStep("unknown");
      }
      if (result.problem) return await settleDeletion({ problem: result.problem }, seen.digest);
      setStatus(result);
      setStep(result.state === "done" ? "done" : "deleting");
    } catch (cause) {
      if (live.current) await settleDeletion({ error: describeError(cause) }, seen.digest);
    } finally {
      if (live.current) setBusy(false);
    }
  };

  const guarded = useGuardedPress(step);
  const toSave = (entry: E2EEWorkspaceEntry) => entry.open - entry.unavailable + (saveAgain ? entry.exported : 0);
  const view = inventory && viewOf(inventory);
  const back = <button type="button" className="nx-btn nx-btn-outline" disabled={busy} onClick={() => { setReport(null); setStep("look"); }}>{t("Back")}</button>;
  const close = <button type="button" className="nx-btn nx-btn-ghost" onClick={onClose}>{t("Close")}</button>;
  const again = (label: string) => <button type="button" className="nx-btn nx-btn-primary" disabled={busy} onClick={guarded(() => void look())}>{label}</button>;
  const top = report && <ReportNotice report={report} onKeepCopies={(waiting) => guarded(() => void keepCopies(waiting))()} onGiveUp={(missing) => guarded(() => void giveUpMissing(missing))()} onSaveAs={(target) => guarded(() => void save(target.again, target.path))()} />;
  // A request to delete that is under way, and what the server or this device goes on with, keep their own window.
  const settled = ["run", "deleting", "ended", "unknown", "done"].includes(step) || (step === "confirm" && busy);
  const frame: Frame = { title: t("Readable data on the server"), step, settled, done: report && <ReportNotice report={report} />, onClose };

  if (step === "conflicts") return <Conflicts key={[...conflicts.map(itemKey), ...reviews.map(reviewKey)].join()} frame={frame} top={top} items={conflicts} reviews={reviews} onLater={conflictsLater} onApply={(decisions) => void settle(decisions)} />;
  if (step === "review") {
    return (
      <ReviewItems
        key={reviews.map(reviewKey).join()}
        frame={frame}
        top={top}
        items={reviews}
        onLater={() => void look({ tone: "info", text: notApprovedText(reviews.length) })}
        onApprove={(approve, rest) => {
          passed.current = new Set([...passed.current, ...rest.map(reviewKey)]);
          void settle({ keep: [], drop: [], take: [], approve });
        }}
      />
    );
  }
  if (step === "items") return <GiveUp frame={frame} kind={items.kind} undo={items.undo} onBack={() => void look()} onDone={(last) => void look(last)} />;
  if (step === "confirm" && inventory && view) return <Confirm key={inventory.digest} frame={frame} top={top} inventory={inventory} view={view} busy={busy} back={back} onDelete={(password, code) => void remove(inventory, password, code)} />;

  if (step === "export" && view) {
    return (
      <E2eeDialog {...frame} footer={<><button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => void save(saveAgain))}>{t("Save without encryption…")}</button>{back}{close}</>}>
        {top}
        <Notice tone="warning">{t("The file is not encrypted. Everyone who gets it can read it: conversations, output of terminals, commands and files.")}</Notice>
        <p>{exportPlace()}</p>
        {saveAgain && <p>{t("What you saved before is saved once more, in another file. It keeps counting as saved.")}</p>}
        <Lines entries={view.groups.export.filter((entry) => toSave(entry) > 0)} count={toSave} />
        <p className="nx-hint">{t("NexTerm reads the file back and compares it before an item counts as saved. It is a zip file, and NexTerm cannot import it again.")}</p>
      </E2eeDialog>
    );
  }
  if (step === "run") {
    return (
      <E2eeDialog {...frame} footer={<><button type="button" className="nx-btn nx-btn-outline" onClick={guarded(() => void stop())} {...disabledReasonProps(!stopping, t("Stopping…"))}>{stopping ? t("Stopping…") : t("Stop")}</button>{close}</>}>
        {top}
        <RunProgress progress={status?.progress ?? null} />
        <p className="nx-hint">{t("You can close this window; the work goes on while NexTerm is open. On a phone or tablet keep NexTerm in front. If it is interrupted, nothing is lost, and you can start it again.")}</p>
      </E2eeDialog>
    );
  }
  if (step === "deleting") {
    const total = status?.total ?? 0;
    const deleted = status?.deleted ?? 0;
    const text = t("The server deletes the data: {done} of {total}", { done: deleted, total });
    return (
      <E2eeDialog {...frame} footer={close}>
        <Progress text={text} done={deleted} total={total} />
        {status?.problem && <ProblemNotice problem={status.problem} />}
        <p>{t("The server goes on by itself, also when you close this window or NexTerm. A confirmed deletion cannot be stopped here.")}</p>
      </E2eeDialog>
    );
  }
  if (step === "unknown") {
    return (
      <E2eeDialog {...frame} footer={<>{again(t("Ask the server again"))}{close}</>}>
        <Notice tone="warning">{t("It is not known whether the deletion has started. The server was asked, but its answer did not arrive.")}</Notice>
        {top}
      </E2eeDialog>
    );
  }
  if (step === "ended") {
    return (
      <E2eeDialog {...frame} footer={<>{again(t("Look again"))}{close}</>}>
        <Notice tone="warning">{t("The deletion ended before everything was deleted, for example because encryption is being turned off or an administrator reset the account. What was deleted by then is gone; the rest is still on the server.")}</Notice>
      </E2eeDialog>
    );
  }
  if (step === "done") {
    const left = status?.left ?? 0;
    const missing = status?.missing ?? 0;
    return (
      <E2eeDialog {...frame} footer={<><button type="button" className="nx-btn nx-btn-primary" onClick={guarded(onClose)}>{t("Done")}</button><button type="button" className="nx-btn nx-btn-outline" onClick={guarded(() => void look())}>{left > 0 ? t("Look again") : t("Show what stays…")}</button></>}>
        <Notice tone={left + missing > 0 ? "info" : "success"}>{t("Records deleted from the server: {done} of {total}", { done: status?.deleted ?? 0, total: status?.total ?? 0 })}</Notice>
        {left > 0 && <Notice tone="warning">{t("Still there, because it changed or arrived after you confirmed: {n}. Look again and decide about it.", { n: left })}</Notice>}
        {missing > 0 && <Notice tone="warning">{t("Files that the server did not find: {n}. This run did NOT delete them. The server removes unfinished uploads by itself after about 2 hours. Other files may lie in the data directory of another server, where whoever runs it can read them. Ask whoever runs your server.", { n: missing })}</Notice>}
        <p>{t("Some data stays on the server in readable form, such as sign-in data and the audit log. The list of what the server holds names all of it.")}</p>
        <NobodyCan />
      </E2eeDialog>
    );
  }

  const blocked = inventory && view ? deletionBlocked(inventory, view) : "";
  return (
    <E2eeDialog
      {...frame}
      footer={
        <>
          {failed && !busy && <button type="button" className="nx-btn nx-btn-outline" onClick={() => void look()}>{t("Check again")}</button>}
          {inventory && inventory.deletable > 0 && (
            <button type="button" className="nx-btn nx-btn-outline" onClick={guarded(() => { setReport(null); setStep("confirm"); })} {...disabledReasonProps(blocked === "", blocked)}>{t("Delete from the server…")}</button>
          )}
          {close}
        </>
      }
    >
      {top}
      {failed && <ReportNotice report={failed} />}
      {failed?.problem?.reason === "not_encrypted" && <p>{t("Encryption was turned off for this account, so the server can read its data anyway. This window has nothing more to do.")}</p>}
      {busy && !inventory && <p role="status">{t("Reading what the server still holds…")}</p>}
      {inventory && view && (
        <>
          <p>{t("The browser stored this data before encryption was turned on. The server, and whoever runs it, can read it. Nothing is deleted before you confirm it at the end.")}</p>
          <p className="nx-hint">{t("The numbers count records. The command history, for example, has one for each command.")}</p>
          {view.groups.unknown.length > 0 && (
            <Notice tone="warning">
              <p>{t("This version of NexTerm does not know the data below. It stays on the server, and nothing can be deleted before NexTerm is updated on this device.")}</p>
              <p className="break-all">{joinNames(view.groups.unknown.map((entry) => labeled(dataKindLabel(entry.kind), String(entry.items))))}</p>
            </Notice>
          )}
          {inventory.deletable === 0 && view.groups.unknown.length === 0 && <Notice tone="success">{t("There is nothing left that can be deleted here.")}</Notice>}
          {view.stuck > 0 && <Notice tone="info">{t("Some items are not copied or saved (records: {n}). The reason is shown with the items. Look at them before you give them up.", { n: view.stuck })}</Notice>}
          {view.locked > 0 && <Notice tone="info">{t("Some of them are only locked ({n}): the server runs without the key of its credential vault. Ask whoever runs it to unlock the vault, then look again.", { n: view.locked })}</Notice>}
          <Section title={t("Copy into the encrypted account")} entries={view.groups.transfer} onItems={(kind, undo) => { setItems({ kind, undo }); setStep("items"); }}>
            {view.toCopy > 0 && <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => void transfer())}>{t("Copy now ({n})", { n: view.toCopy })}</button>}
            {view.groups.transfer.some((entry) => entry.kind === "preferences" && entry.open > 0) && <p className="nx-hint">{LIST_ALONG}</p>}
          </Section>
          <Section title={t("Save to a file")} hint={t("The encrypted account has no place for these. You can keep them in a file.")} entries={view.groups.export} onItems={(kind, undo) => { setItems({ kind, undo }); setStep("items"); }}>
            {view.toSave > 0 && <button type="button" className="nx-btn nx-btn-outline" onClick={guarded(() => { setReport(null); setSaveAgain(false); setStep("export"); })}>{t("Save to a file ({n})…", { n: view.toSave })}</button>}
            {view.saved > 0 && <button type="button" className="nx-btn nx-btn-outline" onClick={guarded(() => { setReport(null); setSaveAgain(true); setStep("export"); })}>{t("Save again ({n})…", { n: view.toSave + view.saved })}</button>}
          </Section>
          {view.groups.lost.length > 0 && (
            <div>
              <h3 className="font-medium text-neutral-200">{t("Lost with the deletion")}</h3>
              <p className="nx-hint">{t("There is no way to copy or save this. The deletion removes it for good.")}</p>
              <Lines entries={view.groups.lost} />
            </div>
          )}
          <Stays view={view} />
        </>
      )}
    </E2eeDialog>
  );
}

function givenUp(result: { givenUp: number; changed: number }): Report {
  return result.changed > 0
    ? { tone: "warning", text: t("Changed on the server in the meantime, so they still need a decision: {n}", { n: result.changed }) }
    : { tone: "info", text: t("Given up: {n}. Nothing is deleted yet.", { n: result.givenUp }) };
}

interface Frame {
  title: string;
  step: string;
  settled: boolean;
  done: ReactNode;
  onClose: () => void;
}

function ReportNotice({ report, onKeepCopies, onGiveUp, onSaveAs }: {
  report: Report;
  onKeepCopies?: (items: readonly E2EEWorkspaceWaiting[]) => void;
  onGiveUp?: (items: readonly NamedItem[]) => void;
  onSaveAs?: (target: { path: string; again: boolean }) => void;
}) {
  const { share, saveAs, waiting = [], missing = [], full = [] } = report;
  return (
    <>
      <ReportText report={report} />
      {share && <button type="button" className="nx-btn nx-btn-outline self-start" onClick={() => shareDownload(share)}>{t("Share")}</button>}
      {saveAs && onSaveAs && (
        <button type="button" className="nx-btn nx-btn-outline h-auto self-start whitespace-normal py-1.5 text-left [overflow-wrap:anywhere]" onClick={() => onSaveAs(saveAs)}>
          {t("Save as \"{name}\" (not encrypted)", { name: saveAs.path.split(/[\\/]/).pop() ?? saveAs.path })}
        </button>
      )}
      {missing.length > 0 && onGiveUp && (
        <div className="flex flex-col gap-1.5">
          <ul className="nx-e2ee-lost">{missing.map((item) => <li key={itemKey(item)} className="[overflow-wrap:anywhere]"><ItemTitle item={item} /></li>)}</ul>
          <button type="button" className="nx-btn nx-btn-danger self-start" onClick={() => onGiveUp(missing)}>{t("Give up ({n})", { n: missing.length })}</button>
          <p className="nx-hint">{t("Nobody has a copy of them after the deletion. Until you confirm it, you can take this back.")}</p>
        </div>
      )}
      {full.length > 0 && (
        <div className="flex flex-col gap-1.5" data-testid="full-lists">
          <Notice tone="warning">{t("Not copied, because their list has no more room: {n}. The list itself is unchanged. Remove entries that you no longer need from the list in the app, then copy again. Or give these up.", { n: full.length })}</Notice>
          <ul className="nx-e2ee-lost">
            {full.map((item) => (
              <li key={itemKey(item)} className="[overflow-wrap:anywhere]">
                <ItemTitle item={item} />
                {item.nameCut && <span className="block text-amber-300">{t("Only a part of this text is shown.")}</span>}
                <span className="nx-hint block">{t("Full list: {name}", { name: fullListName(item) })}</span>
              </li>
            ))}
          </ul>
          {onGiveUp && (
            <>
              <button type="button" className="nx-btn nx-btn-danger self-start" onClick={() => onGiveUp(full)}>{t("Give up ({n})", { n: full.length })}</button>
              <p className="nx-hint">{t("Nobody has a copy of them after the deletion. Until you confirm it, you can take this back.")}</p>
            </>
          )}
        </div>
      )}
      {waiting.length > 0 && (
        <div className="flex flex-col gap-1.5">
          <Notice tone="warning">{t("Copied, but still without a decision, because something they refer to is missing in the encrypted account: {n}. Copy what is missing or give it up, then copy again. Or leave the copies in the encrypted account as they are, without what is missing.", { n: waiting.length })}</Notice>
          <ul className="nx-e2ee-lost">
            {waiting.map((item) => (
              <li key={itemKey(item)} className="[overflow-wrap:anywhere]">
                <ItemTitle item={item} />
                <span className="nx-hint block">{t("Missing: {names}", { names: joinNames(item.missing.map(referenceText)) })}</span>
              </li>
            ))}
          </ul>
          {onKeepCopies && <button type="button" className="nx-btn nx-btn-outline self-start" onClick={() => onKeepCopies(waiting)}>{t("Leave the copies as they are ({n})", { n: waiting.length })}</button>}
        </div>
      )}
    </>
  );
}

function Notes({ text = [] }: { text?: Report["text"] }) {
  const notes = typeof text === "string" ? [text] : text;
  if (notes.length < 2) return notes.length > 0 ? <p className="break-words">{notes[0]}</p> : null;
  return <ul className="flex list-disc flex-col gap-1 pl-4">{notes.map((note) => <li key={note} className="break-words">{note}</li>)}</ul>;
}

function ReportText({ report }: { report: Report }) {
  // A stop can come after the file was written, so the text with its place stays.
  if (report.problem?.reason === "cancelled") return <Notice tone="info"><p>{t("Stopped. What was finished before stays finished.")}</p><Notes text={report.text} /></Notice>;
  // The backend uses this reason for a change of the encryption too; here it is always a copy, an export or a decision.
  if (report.problem?.reason === "switch_running") return <Notice tone="warning">{t("This device is still working on the data on the server. Wait until that is done, then try again.")}</Notice>;
  if (report.problem || report.error) return <><ProblemNotice problem={report.problem} error={report.error} /><Notes text={report.text} /></>;
  return report.text?.length ? <Notice tone={report.tone ?? "info"}><Notes text={report.text} /></Notice> : null;
}

function Progress({ text, done, total }: { text: string; done: number; total: number }) {
  return (
    <div className="flex flex-col gap-1.5">
      <p role="status">{text}</p>
      <progress className="nx-e2ee-progress" aria-label={text} max={total > 0 ? total : undefined} value={total > 0 ? done : undefined} />
    </div>
  );
}

/** The progress of the backend, for the window and the card. */
export function dataProgressText(progress: E2EEWorkspaceProgress | null): string {
  // The steps that count nothing have the total 0.
  if (!progress || progress.total <= 0) return t("Working…");
  const { done, total } = progress;
  const kind = progress.kind ? dataKindLabel(progress.kind) : "";
  const text = progress.step === "reading" ? t("Reading from the server: {done} of {total}", { done, total })
    : progress.step === "sending" ? t("Copying into the encrypted account: {done} of {total}", { done, total })
      : progress.step === "comparing" ? t("Comparing the copies: {done} of {total}", { done, total })
        : progress.step === "saving" ? t("Saving to the file: {done} of {total}", { done, total })
          : progress.step === "checking" ? t("Checking: {done} of {total}", { done, total })
            : t("Working…");
  return kind ? labeled(kind, text) : text;
}

function RunProgress({ progress }: { progress: E2EEWorkspaceProgress | null }) {
  return <Progress text={dataProgressText(progress)} done={progress?.done ?? 0} total={progress?.total ?? 0} />;
}

/** Kinds with a number, and what they contain where the name does not say it. */
function Lines({ entries, count = (entry) => entry.items }: { entries: readonly E2EEWorkspaceEntry[]; count?: (entry: E2EEWorkspaceEntry) => number }) {
  return (
    <ul className="nx-e2ee-data">
      {entries.map((entry) => (
        <li key={entry.kind}>
          <span className="text-neutral-200">{labeled(dataKindLabel(entry.kind), String(count(entry)))}</span>
          {dataKindWhat(entry.kind) && <span className="nx-hint block">{dataKindWhat(entry.kind)}</span>}
          {entry.fate === "lost" && dataKindLost(entry.kind) && <span className="nx-hint block">{dataKindLost(entry.kind)}</span>}
        </li>
      ))}
    </ul>
  );
}

function Section({ title, hint, entries, onItems, children }: { title: string; hint?: string; entries: readonly E2EEWorkspaceEntry[]; onItems: (kind: string, undo: boolean) => void; children: ReactNode }) {
  if (entries.length === 0) return null;
  return (
    <section className="flex flex-col items-start gap-1.5">
      <h3 className="font-medium text-neutral-200">{title}</h3>
      {hint && <p className="nx-hint">{hint}</p>}
      <ul className="nx-e2ee-data w-full">
        {entries.map((entry) => {
          const stats = [
            ...(entry.transferred > 0 ? [t("copied: {n}", { n: entry.transferred })] : []),
            ...(entry.exported > 0 ? [t("saved: {n}", { n: entry.exported })] : []),
            ...(entry.givenUp > 0 ? [t("given up: {n}", { n: entry.givenUp })] : []),
            ...(entry.accountKept > 0 ? [t("version of the encrypted account kept: {n}", { n: entry.accountKept })] : []),
            ...(entry.open > 0 ? [t("without a decision: {n}", { n: entry.open })] : []),
            ...(entry.unavailable > 0 ? [t("will not be copied or saved: {n}", { n: entry.unavailable })] : []),
          ];
          return (
            <li key={entry.kind} className="nx-e2ee-data-row">
              <span>
                <span className="text-neutral-200">{labeled(dataKindLabel(entry.kind), String(entry.items))}</span>
                <span className="nx-hint block">{joinStats(stats)}</span>
                {(entry.partial ?? []).map((part) => <span key={part} className="nx-hint block">{t("Not copied: {what}", { what: translateMessage(part) })}</span>)}
              </span>
              {entry.open > 0 && <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" aria-label={t("Give up items: {kind}", { kind: dataKindLabel(entry.kind) })} onClick={() => onItems(entry.kind, false)}>{t("Give up…")}</button>}
              {entry.givenUp + entry.accountKept > 0 && <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm" aria-label={t("Take back items: {kind}", { kind: dataKindLabel(entry.kind) })} onClick={() => onItems(entry.kind, true)}>{t("Take back…")}</button>}
            </li>
          );
        })}
      </ul>
      {children}
    </section>
  );
}

/** What the deletion does not reach. It is part of the answer, not a footnote. */
function Stays({ view }: { view: DataView }) {
  return (
    <>
      {view.groups.undecided.length > 0 && (
        <section>
          <h3 className="font-medium text-neutral-200">{t("Stays on the server, and its operator can read it")}</h3>
          <p className="nx-hint">{t("NexTerm does not delete this data yet.")}</p>
          <Lines entries={view.groups.undecided} />
        </section>
      )}
      {view.groups.kept.length > 0 && (
        <details>
          <summary className="cursor-pointer font-medium text-neutral-200">{t("Stays because the account needs it, or as a record")}</summary>
          <Lines entries={view.groups.kept} />
        </details>
      )}
      <NobodyCan />
    </>
  );
}

function NobodyCan() {
  return <p className="nx-hint">{t("Nobody can remove from here: backups of the server, logs it has already written, remains in its database files, and what AI providers received.")}</p>;
}

/** What the server's version of an entry holds that the account does not have. */
function ServerValues({ item }: { item: E2EEWorkspaceConflict }) {
  return (
    <ul className="my-1 flex flex-col gap-1">
      {item.fields.map(({ field, server, serverCut, secret }, index) => (secret || !isEmptyValue(server)) && (
        <li key={index} className="min-w-0">
          <FieldName field={field} plain={item.kind} />{" "}
          {secret ? <span className="nx-hint">{t("Set, but not shown here.")}</span> : <PlainValue field={field} text={server} kind={item.kind} block />}
          {!secret && <FieldNotes field={field} text={server} cut={serverCut} />}
        </li>
      ))}
    </ul>
  );
}

/** Every value that differs, with both versions. */
function Differences({ item, mine }: { item: E2EEWorkspaceConflict; mine: string }) {
  if (item.accountDeleted && item.fields.length > 0) return <><span className="nx-hint block">{t("Version of the server")}</span><ServerValues item={item} /></>;
  if (item.fields.length === 0) return <p className="text-amber-300">{item.accountDeleted ? t("What the server holds cannot be read here, so it cannot be shown.") : t("Your version cannot be read here, so the differences cannot be shown.")}</p>;
  const side = (title: string, field: string, text: string, cut?: boolean) => (
    <div>
      <span className="nx-hint block">{title}</span>
      <PlainValue field={field} text={text} kind={item.kind} block />
      <FieldNotes field={field} text={text} cut={cut} />
    </div>
  );
  return (
    <ul className="my-1 flex flex-col gap-2">
      {item.fields.map(({ field, server, account, serverCut, accountCut, secret }, index) => (
        <li key={index} className="flex min-w-0 flex-col gap-1">
          <FieldName field={field} plain={item.kind} />
          {secret ? <span className="nx-hint">{t("Different, but not shown here.")}</span> : (
            <div className="nx-e2ee-compare">
              {side(mine, field, account, accountCut)}
              {side(t("Version of the server"), field, server, serverCut)}
            </div>
          )}
        </li>
      ))}
    </ul>
  );
}

/** Names once more what the user saw above the choice. */
function ShownValues({ items }: { items: readonly E2EEWorkspaceConflict[] }) {
  return (
    <ul className="nx-e2ee-lost nx-e2ee-lost-full">
      {items.map((item) => <li key={itemKey(item)}><ItemTitle item={item} /><ServerValues item={item} /></li>)}
    </ul>
  );
}

function Conflicts({ frame, top, items, reviews, onLater, onApply }: {
  frame: Frame;
  top: ReactNode;
  items: readonly E2EEWorkspaceConflict[];
  /** What the versions of the server hold that the user has to see. Choosing such a version is no consent to it. */
  reviews: readonly E2EEWorkspaceReview[];
  onLater: () => void;
  onApply: (decisions: Decisions) => void;
}) {
  const [choices, setChoices] = useState<ReadonlyMap<string, "account" | "server">>(new Map());
  const [pages, setPages] = useState(1);
  const [sure, setSure] = useState(false);
  const [seen, setSeen] = useState<ReadonlySet<string>>(new Set());
  const shown = items.slice(0, pages * PAGE);
  const guarded = useGuardedPress(sure ? "replace" : "conflicts");
  const chosen = (what: "account" | "server") => items.filter((item) => choices.get(itemKey(item)) === what);
  // Where the account deleted the item, its side means that no copy remains. That is chosen one by one.
  const held = shown.filter((item) => !item.accountDeleted);
  // A command or another host key is decided one by one, next to what it says.
  const plain = shown.filter((item) => item.kind !== "known_hosts" && !reviewOf(item, reviews));
  const all = (what: "account" | "server") => setChoices(new Map([...choices, ...(what === "account" ? held : plain).map((item) => [itemKey(item), what] as const)]));
  const addedKeys = chosen("server").filter((item) => addsKey(item) || bringsKeyBack(item));
  const added = addedKeys.length;
  const replaces = chosen("server").filter((item) => !item.accountDeleted && !addsKey(item) && !staysBeside(item));
  const replaced = replaces.length;
  const onDevice = replaces.filter((item) => item.onDevice).length;
  const toSee = chosen("server").flatMap((item) => reviewOf(item, reviews) ?? []);
  const unseen = toSee.some((item) => !seen.has(reviewKey(item)));
  const apply = () => onApply({
    approve: toSee,
    // Without a version in the account there is nothing to keep there, so the version of the server is given up.
    keep: chosen("account").filter((item) => !item.accountDeleted && !item.onDevice),
    drop: chosen("account").filter((item) => item.accountDeleted || item.onDevice),
    take: chosen("server"),
  });
  if (sure) {
    const returning = chosen("server").filter((item) => item.accountDeleted && !bringsKeyBack(item));
    const back = returning.length;
    return (
      <E2eeDialog
        {...frame}
        step="replace"
        footer={
          <>
            <button type="button" className="nx-btn nx-btn-danger" onClick={guarded(apply)}>{replaced > onDevice ? t("Replace in the encrypted account ({n})", { n: replaced }) : replaced > 0 ? t("Use the version of the server ({n})", { n: replaced }) : t("Trust the added host keys ({n})", { n: added })}</button>
            <button type="button" className="nx-btn nx-btn-outline" onClick={() => setSure(false)}>{t("Back")}</button>
          </>
        }
      >
        {replaced > onDevice && <Notice tone="danger">{t("The version of the server replaces the current data in the encrypted account, on all your devices: {n}. Nobody can bring the replaced version back.", { n: replaced - onDevice })}</Notice>}
        {onDevice > 0 && <Notice tone="danger">{t("The version of the server goes into the encrypted account and replaces the one of this device as soon as this kind of data syncs here: {n}. Nobody can bring the replaced version back.", { n: onDevice })}</Notice>}
        {added > 0 && <Notice tone="warning">{t("Host keys that all your devices trust in addition: {n}. Go on only if you have checked the fingerprints.", { n: added })}</Notice>}
        {added > 0 && <ShownValues items={addedKeys} />}
        {back > 0 && <p>{t("Deleted items that come back on all your devices: {n}", { n: back })}</p>}
        {back > 0 && <ShownValues items={returning} />}
      </E2eeDialog>
    );
  }
  return (
    <E2eeDialog
      {...frame}
      wide
      footer={
        <>
          <button type="button" className="nx-btn nx-btn-primary" onClick={guarded(() => (replaced + added > 0 ? setSure(true) : apply()))} {...disabledReasonProps(choices.size > 0 && !unseen, unseen ? t("Look at what the chosen versions of the server hold, and tick that you recognize it.") : t("Choose a version first."))}>{t("Apply ({n})", { n: choices.size })}</button>
          <button type="button" className="nx-btn nx-btn-ghost" onClick={onLater}>{t("Decide later")}</button>
        </>
      }
    >
      {top}
      <p>{t("You have these items already, but with another content ({n}). Choose which version you want to keep.", { n: items.length })}</p>
      <p className="nx-hint">{t("If you keep your version, the one on the server goes with the deletion. You can take that back until you confirm it.")}</p>
      {shown.length > 1 && (
        <div className="flex flex-wrap gap-2">
          {held.length > 0 && <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => all("account")}>{held.some((item) => item.onDevice) ? t("Your version for all in the list ({n})", { n: held.length }) : t("Encrypted account for all in the list ({n})", { n: held.length })}</button>}
          {plain.length > 0 && <button type="button" className="nx-btn nx-btn-outline nx-btn-sm" onClick={() => all("server")}>{plain.length < shown.length ? t("Server for all in the list, except what needs a look ({n})", { n: plain.length }) : t("Server for all in the list ({n})", { n: plain.length })}</button>}
        </div>
      )}
      <ul className={reviews.length > 0 || shown.some((item) => item.fields.length > 0) ? "nx-e2ee-lost nx-e2ee-lost-full" : "nx-e2ee-lost"}>
        {shown.map((item) => {
          const key = itemKey(item);
          const review = reviewOf(item, reviews);
          const hostKey = item.kind === "known_hosts";
          const mine = item.onDevice ? t("Version of this device") : t("Version of the encrypted account");
          const choice = (what: "account" | "server", label: string, time: number, effect = "", blocked = "") => (
            <label className="flex items-start gap-2">
              <input type="radio" className="mt-0.5 h-4 w-4 shrink-0" name={key} checked={choices.get(key) === what} disabled={blocked !== ""} onChange={() => setChoices(new Map(choices).set(key, what))} />
              <span>
                {time > 0 ? t("{label} ({time})", { label, time: formatTime(time) }) : label}
                {effect && <span className="nx-hint block">{effect}</span>}
                {blocked && <span className="block text-amber-300">{blocked}</span>}
              </span>
            </label>
          );
          return (
            <li key={key}>
              <fieldset className="flex flex-col gap-1">
                <legend className="text-neutral-200 [overflow-wrap:anywhere]"><ItemTitle item={item} /></legend>
                {bringsKeyBack(item) && <p className="text-amber-300">{t("This host key was deleted, so it is no longer trusted. A manipulated server can offer it again, so that another computer can pretend to be the host.")}</p>}
                {hostKey && !item.accountDeleted && <p className="text-amber-300">{addsKey(item)
                  ? t("The server names a key of a type that you do not have for this host yet. A manipulated server can have added it, so that another computer can pretend to be the host.")
                  : t("The key of this host differs. The host may have been set up again or got a new key. It can also mean that another computer pretends to be the host. Compare the fingerprint on the host itself or ask whoever runs it. If you cannot check it, keep your version.")}</p>}
                <NameNotes item={item} />
                <Differences item={item} mine={mine} />
                {item.accountDeleted
                  ? choice("account", item.onDevice ? t("Leave it deleted, as on this device") : t("Leave it deleted, as in the encrypted account"), item.accountUpdatedAt, t("The version of the server is given up. Nobody has a copy after the deletion."))
                  : choice("account", mine, item.accountUpdatedAt, addsKey(item)
                    ? t("The key of the server is not trusted. The keys you have stay as they are.")
                    : item.onDevice ? t("It stays on this device as it is. The encrypted account has no version yet; it gets this one when this kind of data syncs here. The version of the server is given up.") : "")}
                {choice("server", item.accountDeleted ? t("Bring back the version of the server") : t("Version of the server"), item.serverUpdatedAt,
                  item.accountDeleted ? t("It comes back on all your devices.") : addsKey(item) ? t("All your devices trust this key as well. The keys you have stay as they are.") : staysBeside(item) ? t("It goes into the encrypted account next to the current one, so there are two with this name.") : item.onDevice
                    ? t("It goes into the encrypted account for all your devices, and replaces the one of this device as soon as this kind of data syncs here.")
                    : t("It replaces the current data in the encrypted account on all your devices."),
                  keyUnseen(item) ? t("The fingerprint cannot be shown here, so this key cannot be trusted again from here.") : "")}
                {takesListAlong(item) && <span className="nx-hint block pl-6">{LIST_ALONG}</span>}
                {review && (
                  <div className="flex flex-col gap-2 pl-6">
                    <p className="text-amber-300">{t("The version of the server holds this. A manipulated server can have changed or invented it.")}</p>
                    <ReviewFields item={review} />
                    {choices.get(key) === "server" && (
                      <label className="flex items-start gap-2">
                        <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" checked={seen.has(reviewKey(review))} onChange={(event) => {
                          const next = new Set(seen);
                          if (event.target.checked) next.add(reviewKey(review));
                          else next.delete(reviewKey(review));
                          setSeen(next);
                        }} />
                        <span>{isCut(review) ? t("I know that a part of it is not shown. Copy it anyway.") : t("I recognize this. Copy it.")}</span>
                      </label>
                    )}
                  </div>
                )}
              </fieldset>
            </li>
          );
        })}
      </ul>
      {shown.length < items.length && <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm self-start" onClick={() => setPages(pages + 1)}>{t("Show more")}</button>}
    </E2eeDialog>
  );
}

/**
 * The items of one kind without a decision, or with `undo` those that were given up. Each needs its own tick, or the one
 * that names the list it stands above.
 */
function GiveUp({ frame, kind, undo, onBack, onDone }: { frame: Frame; kind: string; undo: boolean; onBack: () => void; onDone: (report: Report) => void }) {
  const [items, setItems] = useState<readonly E2EEWorkspaceItem[]>([]);
  const [next, setNext] = useState<string | null>(null);
  const [given, setGiven] = useState<ReadonlySet<string>>(new Set());
  const [failed, setFailed] = useState<Report | null>(null);
  const [done, setDone] = useState<Report | null>(null);
  const [busy, setBusy] = useState(true);
  const live = useRef(true);

  const load = useCallback(async (after: string) => {
    const first = after === "";
    setBusy(true);
    setFailed(null);
    try {
      let found: E2EEWorkspaceItem[] = [];
      // The server has no list of only the given up items, so pages without one are passed over.
      do {
        const page = await e2eeApi.workspaceItems({ kind, ...(undo ? {} : { onlyOpen: true }), ...(after ? { after } : {}) });
        if (!live.current) return;
        if (page.problem) {
          setNext(after);
          return setFailed({ problem: page.problem });
        }
        found = undo ? page.items.filter((item) => item.state === "given_up" || item.state === "account_kept") : page.items;
        after = page.next ?? "";
      } while (after && found.length === 0);
      setItems((last) => (first ? found : [...last, ...found]));
      setNext(after || null);
    } catch (cause) {
      if (!live.current) return;
      setNext(after);
      setFailed({ error: describeError(cause) });
    } finally {
      if (live.current) setBusy(false);
    }
  }, [kind, undo]);
  useEffect(() => {
    live.current = true;
    void load("");
    return () => {
      live.current = false;
    };
  }, [load]);

  const guarded = useGuardedPress("items");
  const safeguards = items.filter((item) => item.unavailable === SAFEGUARD);
  const chosen = items.filter((item) => given.has(itemKey(item)));
  const apply = async () => {
    setBusy(true);
    setFailed(null);
    try {
      const result = await e2eeApi.workspaceGiveUp(chosen.map(itemRef), undo ? { undo } : {});
      if (!live.current) return;
      if (result.problem) return onDone({ problem: result.problem });
      onDone(undo && result.changed > 0
        ? { tone: "warning", text: t("Changed on the server in the meantime, so they still need a decision: {n}", { n: result.changed }) }
        : undo ? { tone: "info", text: t("Taken back: {n}. These items need a decision again.", { n: result.givenUp }) } : givenUp(result));
    } catch (cause) {
      // Some of them may be given up by now; the list is read again.
      if (live.current) onDone({ error: describeError(cause) });
    }
  };

  /** Gives up one group at once and stays in the list, so that the ticks of the other items are not lost. */
  const giveUpAll = async (list: readonly E2EEWorkspaceItem[]) => {
    setBusy(true);
    setFailed(null);
    setDone(null);
    try {
      const result = await e2eeApi.workspaceGiveUp(list.map(itemRef));
      if (!live.current) return;
      if (result.problem) return onDone({ problem: result.problem });
      if (result.changed > 0) return onDone(givenUp(result));
      const gone = new Set(list.map(itemKey));
      setItems((last) => last.filter((item) => !gone.has(itemKey(item))));
      setGiven((last) => new Set([...last].filter((key) => !gone.has(key))));
      setDone(givenUp(result));
      setBusy(false);
    } catch (cause) {
      if (live.current) onDone({ error: describeError(cause) });
    }
  };

  /** Without `all`, the button for the whole group is below the list, so the list shows every name without a scroll area. */
  const group = (title: string, all: ((n: number) => string) | null, list: readonly E2EEWorkspaceItem[]) => {
    if (list.length === 0) return null;
    // What stands for a whole list is only given up by its own tick: nobody has seen its entries.
    const wide = list.filter((item) => !isWholeList(item));
    const whole = wide.every((item) => given.has(itemKey(item)));
    const set = (keys: readonly string[], on: boolean) => {
      const now = new Set(given);
      for (const key of keys) {
        if (on) now.add(key);
        else now.delete(key);
      }
      setGiven(now);
    };
    return (
      <fieldset className="flex flex-col gap-2">
        <legend className="mb-1 font-medium text-neutral-200">{title}</legend>
        {all && wide.length > 1 && (
          <label className="flex items-start gap-2">
            <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" disabled={busy} checked={whole} onChange={() => set(wide.map(itemKey), !whole)} />
            <span>{all(recordsOf(wide))}</span>
          </label>
        )}
        <ul className={all ? "nx-e2ee-lost" : "nx-e2ee-lost nx-e2ee-lost-full"}>
          {list.map((item) => (
            <li key={itemKey(item)}>
              <label className="flex items-start gap-2">
                <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" disabled={busy} checked={given.has(itemKey(item))} onChange={(event) => set([itemKey(item)], event.target.checked)} />
                <span className="min-w-0 [overflow-wrap:anywhere]">
                  {undo ? itemName(item) : t("Give up: {name}", { name: itemName(item) })}
                  <span className="nx-hint block">{joinStats([...(item.records > 1 ? [t("Records: {n}", { n: item.records })] : []), formatBytes(item.bytes), ...(item.updatedAt ? [formatTime(item.updatedAt)] : [])])}</span>
                  {item.state === "account_kept" && <span className="nx-hint block">{t("You kept the version of the encrypted account.")}</span>}
                  {isWholeList(item) && <span className="nx-hint block">{t("This stands for the whole list, because the server cannot read its entries.")}</span>}
                  {!undo && refersTo(item).length > 0 && <span className="nx-hint block">{t("Refers to: {names}", { names: joinNames(refersTo(item).map(referenceText)) })}</span>}
                  {item.unavailable && item.unavailable !== SAFEGUARD && <span className="block text-amber-300">{unavailableText(item.unavailable)}</span>}
                </span>
              </label>
            </li>
          ))}
        </ul>
      </fieldset>
    );
  };

  return (
    <E2eeDialog
      {...frame}
      footer={
        <>
          <button type="button" className={`nx-btn ${undo ? "nx-btn-primary" : "nx-btn-danger"}`} onClick={guarded(() => void apply())} {...disabledReasonProps(chosen.length > 0 && !busy, busy ? t("Working…") : t("Choose the items first."))}>
            {undo ? t("Take back ({n})", { n: recordsOf(chosen) }) : t("Give up ({n})", { n: recordsOf(chosen) })}
          </button>
          <button type="button" className="nx-btn nx-btn-outline" onClick={onBack}>{t("Back")}</button>
        </>
      }
    >
      <h3 className="font-medium text-neutral-200">{dataKindLabel(kind)}</h3>
      <p>{undo
        ? t("You gave these items up, or kept the version of the encrypted account. Until you confirm the deletion you can take that back; they then need a decision again.")
        : t("Items you give up are not copied or saved. The deletion at the end removes them for good; until then they stay on the server, and you can take the decision back.")}</p>
      {failed && <ReportNotice report={failed} />}
      {undo && group(t("Decided"), (n) => t("Take back all items of this list ({n})", { n }), items)}
      {done && <ReportNotice report={done} />}
      {!undo && safeguards.length > 0 && (
        <div className="flex flex-col gap-2">
          <p className="text-amber-300">{unavailableText(SAFEGUARD)}</p>
          {group(t("Not taken over from the server"), null, safeguards)}
          {/* Below the names, so that nobody gives up settings without having seen which. */}
          <button type="button" className="nx-btn nx-btn-danger h-auto self-start whitespace-normal py-1.5 text-left" disabled={busy} onClick={guarded(() => void giveUpAll(safeguards))}>{t("Give up the copies of all settings listed above ({n})", { n: safeguards.length })}</button>
        </div>
      )}
      {!undo && group(t("Cannot be copied or saved"), (n) => t("Give up all items of this list that cannot be copied or saved ({n})", { n }), items.filter((item) => item.unavailable && item.unavailable !== SAFEGUARD))}
      {!undo && group(t("Can still be copied or saved"), (n) => t("Give up all items of this list that can still be copied or saved ({n})", { n }), items.filter((item) => !item.unavailable))}
      {busy && <p role="status">{t("Working…")}</p>}
      {!busy && !failed && items.length === 0 && <p>{undo ? t("There is nothing of this kind to take back.") : t("Every item of this kind has a decision.")}</p>}
      {/* A server that sends something else is not asked again and again. */}
      {!busy && next !== null && failed?.problem?.reason !== "workspace_unexpected" && <button type="button" className="nx-btn nx-btn-ghost nx-btn-sm self-start" onClick={() => void load(next)}>{failed ? t("Try again") : t("Show more")}</button>}
    </E2eeDialog>
  );
}

/** References that can still go wrong; the others are in the account or in a file. */
const refersTo = (item: E2EEWorkspaceItem) => (item.references ?? []).filter(({ state }) => state === "open" || state === "given_up");

/** The last question. It repeats the numbers the server checks, and the password lives only here. */
function Confirm({ frame, top, inventory, view, busy, back, onDelete }: {
  frame: Frame;
  top: ReactNode;
  inventory: E2EEWorkspaceInventory;
  view: DataView;
  busy: boolean;
  back: ReactNode;
  onDelete: (password: string, code: string) => void;
}) {
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [sure, setSure] = useState(false);
  const [hasFile, setHasFile] = useState(false);
  // Another inventory is another question, although the step has the same name.
  const guarded = useGuardedPress(`confirm ${inventory.digest}`);
  const decided = [...view.groups.transfer, ...view.groups.export];
  const saved = decided.reduce((sum, entry) => sum + entry.exported, 0);
  const copied = decided.reduce((sum, entry) => sum + entry.transferred, 0);
  const lost = [...decided.filter((entry) => entry.givenUp > 0).map((entry) => labeled(dataKindLabel(entry.kind), String(entry.givenUp))),
    ...view.groups.lost.map((entry) => labeled(dataKindLabel(entry.kind), String(entry.items)))];
  const missing = !sure || (saved > 0 && !hasFile) ? t("Confirm the notes above first.") : password === "" ? t("Enter the password first.") : busy ? t("Working…") : "";
  return (
    <E2eeDialog
      {...frame}
      footer={
        <>
          <button
            type="button"
            className="nx-btn nx-btn-danger"
            onClick={guarded(() => {
              setPassword("");
              setCode("");
              onDelete(password, code);
            })}
            {...disabledReasonProps(missing === "", missing)}
          >
            {busy ? t("Working…") : t("Delete for good ({n})", { n: inventory.deletable })}
          </button>
          {back}
          <button type="button" className="nx-btn nx-btn-ghost" onClick={frame.onClose}>{t("Close")}</button>
        </>
      }
    >
      {top}
      <Notice tone="danger">{t("The server deletes this data for good. Nobody can bring it back.")}</Notice>
      <ul className="nx-e2ee-data">
        <li>{t("Records that will be deleted from the server: {n}", { n: inventory.deletable })}</li>
        {copied > 0 && <li>{t("Of these, copied into the encrypted account: {n}", { n: copied })}</li>}
        {inventory.accountKept > 0 && <li>{t("Of these, where you kept the version in the encrypted account: {n}", { n: inventory.accountKept })}</li>}
        {saved > 0 && <li>{t("Of these, only in the files you saved: {n}", { n: saved })}</li>}
        <li className={inventory.lost > 0 ? "text-amber-300" : ""}>
          {t("Of these, lost because there is no copy: {n}", { n: inventory.lost })}
          {inventory.lost > 0 && <span className="nx-hint block">{joinNames(lost)}</span>}
        </li>
      </ul>
      {view.groups.lost.some(startsStrict) && (
        <p>{t("AI settings: if you turn encryption off later, the server starts with the stricter settings until you change them.")}</p>
      )}
      {view.groups.lost.some((entry) => entry.kind === "ai_permissions") && (
        <>
          <p>{t("If one host had a stricter AI permission mode than the others, AI on the server only reads until you choose the global mode in the browser. Settings synced from an app do not end this. Once you have chosen it, hosts that had a mode of their own follow it too, until an app syncs a mode for them.")}</p>
          <p className="nx-hint">{t("If several servers share the database, the others keep the deleted AI settings in memory until they restart.")}</p>
        </>
      )}
      {view.groups.undecided.length > 0 && (
        <p>{t("Stays on the server, and its operator can read it: {names}", { names: joinNames(view.groups.undecided.map((entry) => dataKindLabel(entry.kind))) })}</p>
      )}
      <NobodyCan />
      {saved > 0 && (
        <label className="flex items-start gap-2">
          <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" disabled={busy} checked={hasFile} onChange={(event) => setHasFile(event.target.checked)} />
          <span>{t("I still have all saved files and can open them. Each time I saved, NexTerm wrote another file.")}</span>
        </label>
      )}
      <label className="flex items-start gap-2">
        <input type="checkbox" className="mt-0.5 h-4 w-4 shrink-0" disabled={busy} checked={sure} onChange={(event) => setSure(event.target.checked)} />
        <span>{inventory.lost > 0 ? t("Delete the data for good, also what has no copy ({n}).", { n: inventory.lost }) : t("Delete the data from the server for good.")}</span>
      </label>
      <SignInAgain password={password} code={code} disabled={busy} onPassword={setPassword} onCode={setCode} />
    </E2eeDialog>
  );
}
