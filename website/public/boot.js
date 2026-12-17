// Runs before first paint: picks the page language and theme so the page never flashes the wrong one.
// A saved choice wins; otherwise /en/ means English, and the root page follows the browser (Chinese for zh*, else English).
(function () {
  var language = null;
  var theme = null;
  try {
    language = localStorage.getItem("nexterm.site.language");
    theme = localStorage.getItem("nexterm.site.theme");
  } catch {
    // Storage can be unavailable (private mode); fall back to the defaults below.
  }
  if (language !== "en" && language !== "zh") {
    var browser = ((navigator.languages && navigator.languages[0]) || navigator.language || "").toLowerCase();
    language = location.pathname.indexOf("/en") === 0 ? "en" : browser.indexOf("zh") === 0 ? "zh" : "en";
  }
  document.documentElement.lang = language === "en" ? "en" : "zh-CN";
  var system = window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark";
  document.documentElement.dataset.theme = theme === "light" || theme === "dark" ? theme : system;
})();
