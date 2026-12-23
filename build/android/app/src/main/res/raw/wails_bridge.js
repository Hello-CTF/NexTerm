// window.wails of the app page. MainActivity runs this file at document start in pages of the app origin, before any
// script of the page. The WebView adds window.nextermNative to the same pages; WailsJSBridge accepts its messages only
// from the main frame of the app origin, so a frame that gets hold of this code or object still reaches nothing.
//
// Messages to the app: "<method>\n<id>\n<payload>", where an empty id expects no reply.
// Replies: "<kind>\n<id>\n<payload>", kind being "result" or "error" for a runtime call and "value" for the others.
(function () {
  "use strict";
  const native = window.nextermNative;
  if (window !== window.top || !native) return;

  const pending = new Map();
  let sequence = 0;

  const send = (method, id, payload) => native.postMessage(method + "\n" + id + "\n" + payload);

  const request = (method, args) =>
    new Promise((resolve) => {
      sequence += 1;
      const id = String(sequence);
      pending.set(id, resolve);
      send(method, id, JSON.stringify(args));
    });

  native.onmessage = (event) => {
    const data = String(event.data);
    const first = data.indexOf("\n");
    const second = data.indexOf("\n", first + 1);
    if (first < 0 || second < 0) return;
    const kind = data.slice(0, first);
    const id = data.slice(first + 1, second);
    const payload = data.slice(second + 1);
    if (kind === "value") {
      const resolve = pending.get(id);
      pending.delete(id);
      if (resolve) resolve(JSON.parse(payload));
    } else if (kind === "result") {
      window._wailsAndroidCallback?.(id, payload, null);
    } else if (kind === "error") {
      window._wailsAndroidCallback?.(id, null, payload);
    }
  };

  window.wails = {
    // The two methods the Wails runtime calls.
    invoke: (message) => send("invoke", "", String(message)),
    invokeAsync: (id, payload) => send("invokeAsync", id, payload),
    // Methods of this app; each returns a promise.
    openExternal: (url) => request("openExternal", [url]),
    speechStatus: () => request("speechStatus", []),
    requestSpeechPermission: (session) => request("requestSpeechPermission", [session]),
    startSpeech: (session, language, onDevice) => request("startSpeech", [session, language, onDevice]),
    stopSpeech: (session) => request("stopSpeech", [session]),
    cancelSpeech: () => request("cancelSpeech", []),
    takeDeepLinks: () => request("takeDeepLinks", []),
    foldPosture: () => request("foldPosture", []),
    publishDownload: (requestId, path, name, mime) => request("publishDownload", [requestId, path, name, mime]),
    deleteDownload: (path) => request("deleteDownload", [path]),
    shareFile: (pathOrUri, mime) => request("shareFile", [pathOrUri, mime]),
    downloadFolderState: (name) => request("downloadFolderState", [name]),
    createDownloadFolder: (path) => request("createDownloadFolder", [path]),
    // Uploads of whole folders (DocumentFolders.java).
    pickFolder: () => request("pickFolder", []),
    listFolder: (token) => request("listFolder", [token]),
    copyDocument: (token, index) => request("copyDocument", [token, index]),
    cancelDocument: (token, index) => request("cancelDocument", [token, index]),
    releaseFolder: (token) => request("releaseFolder", [token]),
    // The camera scanner for QR codes (QrScanner.java).
    scanQr: (labels) => request("scanQr", [labels]),
    openAppSettings: () => request("openAppSettings", []),
    // Blocks screenshots, recordings and the picture in the recent apps while a secret is shown.
    setScreenProtect: (on) => request("setScreenProtect", [on]),
    setSystemBarsLight: (light) => request("setSystemBarsLight", [light]),
  };
})();
