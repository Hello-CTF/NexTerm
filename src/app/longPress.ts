const LONG_PRESS_MS = 500;
const MOVE_TOLERANCE_PX = 12;

export function installLongPressContextMenu(): void {
  let timer = 0;
  let startX = 0;
  let startY = 0;
  let target: EventTarget | null = null;
  let fired = false;
  let pressing = false;
  let synthetic: Event | null = null;

  const cancel = () => {
    window.clearTimeout(timer);
    timer = 0;
    target = null;
  };

  window.addEventListener(
    "touchstart",
    (event) => {
      fired = false;
      pressing = true;
      if (event.touches.length !== 1) {
        cancel();
        return;
      }
      const el = event.target instanceof Element ? event.target : null;
      // Long-press inside xterm is its own text selection; do not intercept
      // The remote desktop surface turns a long press into a right click on the remote screen itself.
      if (!el || el.closest(".xterm, [data-remote-surface]")) return;
      const touch = event.touches[0];
      startX = touch.clientX;
      startY = touch.clientY;
      target = event.target;
      timer = window.setTimeout(() => {
        timer = 0;
        if (!(target instanceof Element) || !target.isConnected) return;
        fired = true;
        synthetic = new MouseEvent("contextmenu", {
          bubbles: true,
          cancelable: true,
          clientX: startX,
          clientY: startY,
          button: 2,
          buttons: 2,
        });
        try {
          target.dispatchEvent(synthetic);
        } finally {
          synthetic = null;
        }
      }, LONG_PRESS_MS);
    },
    { passive: true },
  );

  window.addEventListener(
    "touchmove",
    (event) => {
      if (!timer) return;
      const touch = event.touches[0];
      if (
        Math.abs(touch.clientX - startX) > MOVE_TOLERANCE_PX ||
        Math.abs(touch.clientY - startY) > MOVE_TOLERANCE_PX
      ) {
        cancel();
      }
    },
    { passive: true },
  );
  const release = () => {
    pressing = false;
    cancel();
  };
  window.addEventListener("touchend", release, { passive: true });
  window.addEventListener("touchcancel", release, { passive: true });

  // Android WebView fires its own contextmenu for a long press. One that arrives while the timer runs takes the
  // timer's place; one that arrives after the synthetic menu opened in the same press is swallowed, so a single
  // press never opens two menus.
  window.addEventListener(
    "contextmenu",
    (event) => {
      if (event === synthetic || !pressing) return;
      if (timer) {
        cancel();
        fired = true;
        return;
      }
      if (fired) {
        event.preventDefault();
        event.stopImmediatePropagation();
      }
    },
    true,
  );

  // Swallow the click right after lifting the finger when the menu is already open, to avoid accidental select/activate
  window.addEventListener(
    "click",
    (event) => {
      if (!fired) return;
      fired = false;
      event.preventDefault();
      event.stopPropagation();
    },
    true,
  );
}
