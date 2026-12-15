import { useEffect, useState } from "react";
import { Markdown } from "../ai/Markdown";
import { t } from "../../i18n";
import type { TextPreviewKind } from "./fileTypes";

// The preview never loads anything from the network or runs scripts: the frame is sandboxed without any token, and
// this policy keeps images and fonts to inline data. Relative links of the page would resolve against the app, so
// they stay unresolved as well.
const HTML_PREVIEW_CSP =
  "default-src 'none'; img-src data:; media-src data:; font-src data:; style-src 'unsafe-inline'; form-action 'none'";

// htmlPreviewDocument puts the policy first in the head of the page. A link target of _blank needs a popup the
// sandbox refuses, so a click cannot navigate the preview away. Meta refreshes are removed: CSP does not cover them.
export function htmlPreviewDocument(source: string): string {
  const head =
    `<meta http-equiv="Content-Security-Policy" content="${HTML_PREVIEW_CSP}">` + `<base target="_blank">`;
  const body = source.replace(/<meta\b[^>]*http-equiv\s*=\s*["']?\s*refresh[^>]*>/gi, "");
  const doctype = /^﻿?\s*<!doctype[^>]*>/i.exec(body);
  if (!doctype) return head + body;
  return body.slice(0, doctype[0].length) + head + body.slice(doctype[0].length);
}

function SvgPreview({ text }: { text: string }) {
  const [url, setUrl] = useState("");
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    // An SVG shown as an image runs no scripts and loads no external resources.
    const next = URL.createObjectURL(new Blob([text], { type: "image/svg+xml" }));
    setUrl(next);
    setFailed(false);
    return () => URL.revokeObjectURL(next);
  }, [text]);
  if (failed) {
    return (
      <div className="flex h-full items-center justify-center p-6 text-[12px] text-neutral-400" role="status">
        {t("The SVG cannot be rendered; check that its content is complete")}
      </div>
    );
  }
  return (
    <div className="flex h-full items-center justify-center overflow-auto p-4">
      {url && (
        <img src={url} alt={t("SVG preview")} className="max-h-full max-w-full object-contain" onError={() => setFailed(true)} />
      )}
    </div>
  );
}

export function TextPreview({ kind, text }: { kind: TextPreviewKind; text: string }) {
  if (kind === "svg") return <SvgPreview text={text} />;
  if (kind === "html") {
    return (
      <iframe
        title={t("HTML preview")}
        sandbox=""
        referrerPolicy="no-referrer"
        srcDoc={htmlPreviewDocument(text)}
        className="h-full w-full border-0 bg-white"
        data-testid="html-preview"
      />
    );
  }
  return (
    <div className="h-full overflow-auto px-5 py-4" data-testid="markdown-preview">
      <Markdown text={text} />
    </div>
  );
}
