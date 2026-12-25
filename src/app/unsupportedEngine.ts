import { t } from "../i18n";

// The style sheet lives in cascade layers. An engine without them (WebKit before 15.4, that is iOS 15.0-15.3 and
// macOS 12.0-12.2, and Chromium before 99) drops nearly every rule, and the page is an unusable list of controls.
export function engineTooOld(): boolean {
  return !("CSSLayerBlockRule" in window);
}

/** Shows what to update in place of the interface. Everything here must work without the style sheet. */
export function showEngineTooOld(root: HTMLElement): void {
  const light = document.documentElement.dataset.nxTheme === "light";
  Object.assign(document.body.style, { margin: "0", background: light ? "#f4f6fa" : "#17191e", color: light ? "#232a35" : "#d3d8e1" });
  const box = document.createElement("main");
  box.setAttribute("role", "alert");
  Object.assign(box.style, { maxWidth: "440px", margin: "0 auto", padding: "88px 24px", font: "16px/1.6 system-ui, sans-serif" });
  const title = document.createElement("h1");
  title.style.fontSize = "20px";
  title.textContent = t("This device needs an update to show NexTerm");
  const text = document.createElement("p");
  text.textContent = t(
    "Its browser engine is too old for the interface. Update the system (iOS or iPadOS 15.4, macOS 12.3 or later), Android System WebView or the browser, then open NexTerm again. Your data stays as it is.",
  );
  box.append(title, text);
  root.replaceChildren(box);
}
