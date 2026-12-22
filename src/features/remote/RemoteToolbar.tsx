import { useEffect, useRef, useState, type ReactNode } from "react";
import { ContextMenu, type ContextMenuState, type MenuItem } from "../../ui/ContextMenu";
import { IconChevronDown, IconChevronLeft, IconClose, IconMaximize, IconMore } from "../../ui/icons";
import { filterCombos, MODIFIER_LABEL, type KeyCombo } from "./keys";
import { RELEASE_CHORD_LABEL } from "../../app/inputCapture";
import { formatBinding, useKeybindings } from "../../app/keybindings";
import type { LeftDockToggle } from "../../app/workspace/leftDockToggle";
import { FIXED_SCALES, MODIFIER_KEYS, RESOLUTION_PRESETS, type ModifierKey, type RemoteProtocol, type ScaleMode } from "./remoteTypes";
import type { TouchMode } from "./touchGestures";
import { t } from "../../i18n";

export type ResolutionChoice = "follow" | { width: number; height: number };

export interface RemoteToolbarProps {
  protocol: RemoteProtocol;
  visible: boolean;
  scale: ScaleMode;
  onScale: (mode: ScaleMode) => void;
  held: ReadonlySet<ModifierKey>;
  onToggleHeld: (key: ModifierKey) => void;
  onCombo: (combo: KeyCombo) => void;
  clipboardEnabled: boolean;
  onSendClipboard: () => void;
  onFetchClipboard: () => void;
  // Chooses files to send; given on touch, where nothing can be dropped on the desktop.
  onSendFiles?: () => void;
  resolution: ResolutionChoice;
  onResolution: (choice: ResolutionChoice) => void;
  // Asks for a typed width and height; absent where the host cannot prompt.
  onCustomResolution?: () => void;
  // The size the server currently shows, for the VNC note.
  desktopSize?: { width: number; height: number };
  viewOnly: boolean;
  onViewOnly: (viewOnly: boolean) => void;
  captured: boolean;
  onReleaseKeyboard: () => void;
  fullscreen: boolean;
  canFullscreen: boolean;
  onFullscreen: () => void;
  touch: boolean;
  touchMode: TouchMode;
  onTouchMode: (mode: TouchMode) => void;
  onDisconnect: () => void;
  // The toolbar stays on screen while true: a menu is open or a modifier is held.
  onPinnedChange: (pinned: boolean) => void;
  onReveal: () => void;
  // The left dock toggle, given when the desktop's tab strip, which normally carries it, is hidden.
  leftDock?: LeftDockToggle | null;
}

function percentLabel(scale: number): string {
  return `${Math.round(scale * 100)}%`;
}

function scaleLabel(scale: ScaleMode): string {
  return scale === "fit" ? t("Fit to window") : percentLabel(scale);
}

function resolutionLabel(choice: ResolutionChoice): string {
  return choice === "follow" ? t("Follow window") : `${choice.width} x ${choice.height}`;
}

function ToolButton({
  children,
  onClick,
  pressed,
  title,
  disabled,
  danger,
  label,
}: {
  children: ReactNode;
  onClick: (event: React.MouseEvent<HTMLButtonElement>) => void;
  pressed?: boolean;
  title?: string;
  disabled?: boolean;
  danger?: boolean;
  label?: string;
}) {
  return (
    <button
      type="button"
      className={`nx-btn nx-btn-ghost nx-btn-sm ${pressed ? "is-active" : ""} ${danger ? "text-red-400" : ""}`}
      aria-pressed={pressed}
      aria-label={label}
      title={title}
      disabled={disabled}
      // Keep the remote screen's focus: a toolbar click must not drop the keyboard capture.
      onMouseDown={(event) => event.preventDefault()}
      onClick={onClick}
    >
      {children}
    </button>
  );
}

// The key-combination picker: grouped, searchable.
function ComboPopover({ onPick, onClose }: { onPick: (combo: KeyCombo) => void; onClose: () => void }) {
  const [query, setQuery] = useState("");
  const rootRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  useEffect(() => {
    inputRef.current?.focus();
    const onDown = (event: PointerEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) onClose();
    };
    window.addEventListener("pointerdown", onDown, true);
    return () => window.removeEventListener("pointerdown", onDown, true);
  }, [onClose]);
  const combos = filterCombos(query);
  const groups = [...new Set(combos.map((combo) => combo.group))];
  return (
    <div
      ref={rootRef}
      role="dialog"
      aria-label={t("Send key combination")}
      className="nx-popover pointer-events-auto absolute top-full left-1/2 z-30 mt-1 w-[min(18rem,calc(100vw-1.5rem))] -translate-x-1/2 rounded-md border border-[var(--nx-border-strong)] bg-[var(--nx-bg-raised)] p-2 shadow-lg"
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onClose();
        }
      }}
    >
      <input
        ref={inputRef}
        className="nx-input mb-2"
        placeholder={t("Search key combinations")}
        aria-label={t("Search key combinations")}
        value={query}
        onChange={(event) => setQuery(event.target.value)}
      />
      <div className="max-h-64 overflow-y-auto">
        {combos.length === 0 && <div className="nx-hint px-1 py-2">{t("No matching key combinations")}</div>}
        {groups.map((group) => (
          <div key={group} role="group" aria-label={group}>
            <div className="px-1 pt-1 pb-0.5 text-[11px] text-[var(--nx-fg-soft)]">{group}</div>
            {combos
              .filter((combo) => combo.group === group)
              .map((combo) => (
                <button
                  key={combo.id}
                  type="button"
                  className="flex w-full items-baseline justify-between gap-3 rounded px-2 py-1.5 text-left text-[12.5px] hover:bg-neutral-800 pointer-coarse:min-h-10 pointer-coarse:items-center"
                  onClick={() => {
                    onPick(combo);
                    onClose();
                  }}
                >
                  <span className="font-mono">{combo.label}</span>
                  {combo.hint && <span className="truncate text-[11.5px] text-[var(--nx-fg-soft)]">{combo.hint}</span>}
                </button>
              ))}
          </div>
        ))}
      </div>
    </div>
  );
}

export function RemoteToolbar(props: RemoteToolbarProps) {
  const { protocol, scale, held } = props;
  const [menu, setMenu] = useState<ContextMenuState | null>(null);
  const [comboOpen, setComboOpen] = useState(false);
  const pinned = menu !== null || comboOpen || held.size > 0;
  const sidebarKey = formatBinding(useKeybindings().toggleSidebar);
  const pinnedRef = useRef(props.onPinnedChange);
  pinnedRef.current = props.onPinnedChange;
  useEffect(() => {
    pinnedRef.current(pinned);
  }, [pinned]);

  const openMenu = (event: React.MouseEvent<HTMLElement>, items: MenuItem[], title?: string) => {
    const rect = event.currentTarget.getBoundingClientRect();
    setComboOpen(false);
    setMenu({ x: rect.left, y: rect.bottom + 4, items, title });
  };

  const scaleItems = (): MenuItem[] => [
    { kind: "item", label: t("Fit to window"), accel: scale === "fit" ? t("Current") : undefined, onSelect: () => props.onScale("fit") },
    ...FIXED_SCALES.map<MenuItem>((value) => ({
      kind: "item",
      label: percentLabel(value),
      accel: scale === value ? t("Current") : undefined,
      // noVNC can only show the picture at its own size or fitted.
      disabled: protocol === "vnc" && value !== 1,
      onSelect: () => props.onScale(value),
    })),
  ];

  const clipboardItems = (): MenuItem[] => [
    { kind: "item", label: t("Send local clipboard to remote"), disabled: !props.clipboardEnabled || props.viewOnly, onSelect: props.onSendClipboard },
    { kind: "item", label: t("Fetch remote clipboard to local"), disabled: !props.clipboardEnabled, onSelect: props.onFetchClipboard },
    ...(props.onSendFiles
      ? [{
          kind: "item" as const,
          label: t("Send files…"),
          hint: protocol === "rdp" ? undefined : t("VNC carries text only"),
          disabled: protocol !== "rdp" || !props.clipboardEnabled || props.viewOnly,
          onSelect: props.onSendFiles,
        }]
      : []),
    ...(props.clipboardEnabled ? [] : [{ kind: "item" as const, label: t("The clipboard is turned off for this asset"), disabled: true }]),
  ];

  const resolutionItems = (): MenuItem[] => {
    if (protocol !== "rdp") {
      const size = props.desktopSize && props.desktopSize.width > 0 ? t("Currently {width} x {height}.", { width: props.desktopSize.width, height: props.desktopSize.height }) : "";
      return [
        { kind: "group", label: t("Resolution") },
        { kind: "item", label: t("VNC resolution is decided by the server"), hint: t("The {size} client cannot be changed; adjust it on the server.", { size }), disabled: true },
      ];
    }
    const current = props.resolution;
    const isPreset = current !== "follow" && RESOLUTION_PRESETS.some((p) => p.width === current.width && p.height === current.height);
    return [
      { kind: "group", label: t("Resolution (this connection only)") },
      { kind: "item", label: t("Follow window size"), accel: current === "follow" ? t("Current") : undefined, onSelect: () => props.onResolution("follow") },
      ...RESOLUTION_PRESETS.map<MenuItem>((preset) => ({
        kind: "item",
        label: `${preset.width} x ${preset.height}`,
        accel: current !== "follow" && current.width === preset.width && current.height === preset.height ? t("Current") : undefined,
        onSelect: () => props.onResolution({ ...preset }),
      })),
      ...(props.onCustomResolution
        ? [{ kind: "item" as const, label: t("Custom…"), accel: current !== "follow" && !isPreset ? t("Current") : undefined, onSelect: props.onCustomResolution }]
        : []),
      { kind: "separator" },
      { kind: "item", label: t("To keep using a resolution, change it in the asset settings"), disabled: true },
    ];
  };

  const moreItems = (): MenuItem[] => {
    const items: MenuItem[] = [];
    if (props.touch) {
      items.push(
        { kind: "group", label: t("Touch mode") },
        { kind: "item", label: t("Tap directly"), accel: props.touchMode === "direct" ? t("Current") : undefined, onSelect: () => props.onTouchMode("direct") },
        { kind: "item", label: t("Virtual trackpad"), accel: props.touchMode === "trackpad" ? t("Current") : undefined, onSelect: () => props.onTouchMode("trackpad") },
        { kind: "separator" },
      );
    }
    items.push(
      { kind: "item", label: props.viewOnly ? t("Exit read-only mode") : t("Read-only mode"), hint: props.viewOnly ? t("Keyboard and mouse input is not being sent") : t("When on, keyboard and mouse input is not sent"), onSelect: () => props.onViewOnly(!props.viewOnly) },
      { kind: "item", label: t("Release keyboard"), accel: RELEASE_CHORD_LABEL, disabled: !props.captured, onSelect: props.onReleaseKeyboard },
      { kind: "separator" },
      { kind: "item", label: t("Disconnect"), hint: t("The session ends after disconnecting"), danger: true, onSelect: props.onDisconnect },
    );
    return items;
  };

  return (
    <>
      <div
        className={`pointer-events-none absolute inset-x-2 top-1.5 z-20 flex justify-center transition-opacity duration-150 ${props.visible || pinned ? "opacity-100" : "opacity-0"}`}
        role="toolbar"
        aria-label={t("Remote desktop toolbar")}
        data-testid="remote-toolbar"
        data-visible={props.visible || pinned ? "true" : "false"}
      >
        <div className={`relative flex max-w-full items-center gap-0.5 overflow-x-auto rounded-full border border-[var(--nx-border-strong)] bg-[color-mix(in_srgb,var(--nx-bg-raised)_92%,transparent)] px-1.5 py-1 shadow-lg backdrop-blur ${props.visible || pinned ? "pointer-events-auto" : ""}`}>
          {props.leftDock && (
            <ToolButton
              onClick={props.leftDock.toggle}
              pressed={props.leftDock.open}
              title={props.leftDock.open ? t("Collapse left sidebar ({value})", { value: sidebarKey }) : t("Expand left sidebar ({value})", { value: sidebarKey })}
              label={props.leftDock.open ? t("Collapse left sidebar") : t("Expand left sidebar")}
            >
              <IconChevronLeft size={13} className={props.leftDock.open ? "" : "rotate-180"} />
            </ToolButton>
          )}
          <ToolButton onClick={(event) => openMenu(event, scaleItems(), t("Zoom"))} title={t("Zoom: {value}", { value: scaleLabel(scale) })}>
            {t("Zoom")}
            <IconChevronDown size={11} />
          </ToolButton>
          <ToolButton onClick={() => setComboOpen((open) => !open)} pressed={comboOpen} title={t("Send a key combination, such as Ctrl+Alt+Del")}>
            {t("Keys")}
            <IconChevronDown size={11} />
          </ToolButton>
          {MODIFIER_KEYS.map((key) => (
            <ToolButton key={key} pressed={held.has(key)} onClick={() => props.onToggleHeld(key)} title={t("Hold {value}, then click again to release", { value: MODIFIER_LABEL[key] })} disabled={props.viewOnly}>
              {MODIFIER_LABEL[key]}
            </ToolButton>
          ))}
          <ToolButton
            onClick={(event) => openMenu(event, resolutionItems(), t("Resolution"))}
            title={protocol === "rdp" ? t("Resolution: {value} (this connection only)", { value: resolutionLabel(props.resolution) }) : t("VNC resolution is decided by the server")}
          >
            {t("Resolution")}
            <IconChevronDown size={11} />
          </ToolButton>
          <ToolButton onClick={(event) => openMenu(event, clipboardItems(), t("Clipboard"))} title={t("Clipboard")}>
            {t("Clipboard")}
            <IconChevronDown size={11} />
          </ToolButton>
          {props.canFullscreen && (
            <ToolButton onClick={props.onFullscreen} pressed={props.fullscreen} title={props.fullscreen ? t("Exit full screen") : t("Full screen")} label={t("Full screen")}>
              <IconMaximize size={13} />
            </ToolButton>
          )}
          <ToolButton onClick={(event) => openMenu(event, moreItems())} title={t("More")} label={t("More")}>
            <IconMore size={13} />
          </ToolButton>
          <ToolButton onClick={props.onDisconnect} title={t("The session ends after disconnecting")} label={t("Disconnect")} danger>
            <IconClose size={13} />
          </ToolButton>
        </div>
        {/* Outside the scrolling row, which would clip it. */}
        {comboOpen && <ComboPopover onPick={props.onCombo} onClose={() => setComboOpen(false)} />}
        <div className="sr-only" aria-live="polite">
          {props.viewOnly ? t("Read-only mode") : ""}
          {protocol === "rdp" ? t("Resolution {value}", { value: resolutionLabel(props.resolution) }) : ""}
        </div>
      </div>
      <ContextMenu state={menu} onClose={() => setMenu(null)} />
    </>
  );
}
