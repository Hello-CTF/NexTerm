import { useEffect, useRef } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";

import { TERMINAL_FONT_STACKS, XTERM_DARK_THEME } from "../terminal/xtermTheme";
import { activateUnicode11, scheduleWebglRenderer } from "../terminal/xtermAddons";
import { createSelectionAutoCopy } from "../terminal/selectionAutoCopy";
import { isAutomaticTerminalReply } from "../terminal/terminalResponses";
import { createUserInputGate } from "../terminal/userInputGate";
import { applyFollowerFont, type FollowerView } from "../terminal/followerFont";
import { measureTerminalGeometry } from "../terminal/terminalGeometry";
import { gridForViewport, validTerminalGrid, type TerminalGrid } from "../terminal/terminalGrid";

export interface PublicShareTerminalHandle {
  write: (bytes: Uint8Array) => void;
  reset: () => void;
  focus: () => void;
  // Host-size mode: render the host's PTY grid from the next byte on (after the bytes already written), scaling the
  // font to fit the window instead of refitting the grid.
  setHostSize: (cols: number, rows: number) => void;
  // The grid this window would fit at the normal font size, for asking the host to follow it; null before layout.
  localGrid: () => TerminalGrid | null;
}

export interface PublicShareTerminalProps {
  onInput: (data: string) => void;
  onSelectionCopy?: (text: string, error: unknown | null) => void;
  onHandle?: (handle: PublicShareTerminalHandle) => void;
  readOnly?: boolean;
  // Render the host's PTY size (setHostSize) rather than fitting the grid to the window: a viewer that refits would
  // wrap output written for another width and garble full-screen programs.
  followHost?: boolean;
}

const BASE_FONT_SIZE = 14;
const EMPTY_WRITE = new Uint8Array(0);

// A read-only viewer takes no input: xterm drops keys under disableStdin and marks its helper textarea readonly; the
// textarea also gets inputmode="none" so a tap on a phone does not raise the soft keyboard.
function applyReadOnly(term: Terminal, readOnly: boolean) {
  term.options.disableStdin = readOnly;
  term.options.cursorBlink = !readOnly;
  if (readOnly) term.textarea?.setAttribute("inputmode", "none");
  else term.textarea?.removeAttribute("inputmode");
}

export function PublicShareTerminal(props: PublicShareTerminalProps) {
  const hostRef = useRef<HTMLDivElement>(null);
  const termRef = useRef<Terminal | null>(null);
  const onInputRef = useRef(props.onInput);
  const onSelectionCopyRef = useRef(props.onSelectionCopy);
  const onHandleRef = useRef(props.onHandle);
  const readOnlyRef = useRef(props.readOnly);
  const followHostRef = useRef(props.followHost === true);
  onInputRef.current = props.onInput;
  onSelectionCopyRef.current = props.onSelectionCopy;
  onHandleRef.current = props.onHandle;
  readOnlyRef.current = props.readOnly;

  useEffect(() => {
    const host = hostRef.current;
    if (!host || termRef.current) return;
    const term = new Terminal({
      scrollback: 100_000,
      fontFamily: TERMINAL_FONT_STACKS.cascadia,
      fontSize: BASE_FONT_SIZE,
      cursorBlink: !readOnlyRef.current,
      disableStdin: readOnlyRef.current ?? false,
      allowProposedApi: true,
      theme: XTERM_DARK_THEME,
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    activateUnicode11(term);
    termRef.current = term;
    term.open(host);
    applyReadOnly(term, readOnlyRef.current ?? false);
    let disposed = false;
    const webgl = scheduleWebglRenderer(term, () => disposed);

    // In host-size mode the font shrinks until the host's grid fits the window (never past the normal size), which
    // keeps pointer selection exact where a CSS transform would not.
    const follower: FollowerView = { base: BASE_FONT_SIZE, following: true, zoom: "fit", scale: null, report: () => {} };
    const fitLocal = () => {
      try {
        if (followHostRef.current) applyFollowerFont(term, host, follower);
        else fit.fit();
      } catch {
      }
    };
    fitLocal();

    // A guest view never answers terminal queries: the host's terminal or
    // the server's headless screen does, so the shell gets one reply. Only
    // reply-shaped data raised by the guest's own input (a modified F3 looks
    // like a cursor report) goes through.
    const userInput = createUserInputGate(host);
    const dataDisposable = term.onData((data) => {
      if (readOnlyRef.current) return;
      if (!userInput.active() && isAutomaticTerminalReply(data)) return;
      onInputRef.current(data);
    });
    const autoCopy = createSelectionAutoCopy({
      isEnabled: () => true,
      getSelection: () => term.getSelection(),
      onCopied: (text) => onSelectionCopyRef.current?.(text, null),
      onError: (error) => onSelectionCopyRef.current?.("", error),
      delayMs: 0,
    });
    const selectionDisposable = term.onSelectionChange(() => autoCopy.notifySelectionChanged());

    const ro = new ResizeObserver(() => fitLocal());
    ro.observe(host);
    const onWindowResize = () => fitLocal();
    window.addEventListener("resize", onWindowResize);
    window.visualViewport?.addEventListener("resize", onWindowResize);

    onHandleRef.current?.({
      write: (bytes) => term.write(bytes),
      reset: () => term.reset(),
      focus: () => term.focus(),
      setHostSize: (cols, rows) => {
        if (!validTerminalGrid({ cols, rows })) return;
        // xterm parses writes asynchronously while resize applies at once: resize once the earlier bytes are parsed.
        term.write(EMPTY_WRITE, () => {
          if (disposed) return;
          if (term.cols !== cols || term.rows !== rows) term.resize(cols, rows);
          fitLocal();
        });
      },
      localGrid: () => {
        const geometry = measureTerminalGeometry(term, host);
        if (!geometry) return null;
        const current = term.options.fontSize || BASE_FONT_SIZE;
        const grid = gridForViewport(geometry.viewport, {
          widthPx: (geometry.metrics.widthPx * BASE_FONT_SIZE) / current,
          heightPx: (geometry.metrics.heightPx * BASE_FONT_SIZE) / current,
        });
        return grid && validTerminalGrid(grid) ? grid : null;
      },
    });

    return () => {
      ro.disconnect();
      window.removeEventListener("resize", onWindowResize);
      window.visualViewport?.removeEventListener("resize", onWindowResize);
      dataDisposable.dispose();
      userInput.dispose();
      selectionDisposable.dispose();
      autoCopy.dispose();
      disposed = true;
      webgl.cancel();
      term.dispose();
      termRef.current = null;
    };
  }, []);

  useEffect(() => {
    if (termRef.current) applyReadOnly(termRef.current, props.readOnly ?? false);
  }, [props.readOnly]);

  return <div ref={hostRef} className="h-full w-full min-h-0" />;
}
