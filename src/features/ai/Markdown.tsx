import { memo, useEffect, useMemo, useState, type ReactNode } from "react";
import type { StreamParser } from "@codemirror/language";
import { IconCopy, IconTerminal } from "../../ui/icons";
import { copyText } from "../../ui/clipboard";
import { useUi } from "../../app/store";
import { safeWebUrl } from "./urlSafety";
import {
  highlightSpans,
  loadParser,
  normalizeFenceLang,
  peekParser,
  spanClasses,
} from "./codeHighlight";
import { ensureHighlightTheme } from "./highlightTheme";
import { activeTerminalInsertTarget, insertCommandAtPrompt, selectHasActiveTerminal } from "../terminal/insertCommand";
import { t as tr } from "../../i18n";

type Block =
  | { kind: "code"; lang: string; code: string }
  | { kind: "heading"; level: number; text: string }
  | { kind: "ul"; items: string[] }
  | { kind: "ol"; items: string[] }
  | { kind: "quote"; text: string }
  | { kind: "hr" }
  | { kind: "table"; header: string[]; rows: string[][] }
  | { kind: "p"; text: string };

const FENCE = /^\s*```\s*([\w+-]*)\s*$/;
const HEADING = /^(#{1,6})\s+(.*)$/;
const UL = /^\s*[-*+]\s+(.*)$/;
const OL = /^\s*\d+[.)]\s+(.*)$/;
const HR = /^\s*([-*_])\1{2,}\s*$/;

function isTableSep(line: string): boolean {
  const t = line.trim();
  return t.includes("-") && t.includes("|") && /^\|?[\s:|-]+\|?$/.test(t);
}

function splitRow(line: string): string[] {
  let t = line.trim();
  if (t.startsWith("|")) t = t.slice(1);
  if (t.endsWith("|")) t = t.slice(0, -1);
  return t.split("|").map((c) => c.trim());
}

function isTableStart(lines: string[], i: number): boolean {
  return i + 1 < lines.length && lines[i].includes("|") && isTableSep(lines[i + 1]);
}

export function parseBlocks(text: string): Block[] {
  const out: Block[] = [];
  const lines = text.split("\n");
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];

    const fence = FENCE.exec(line);
    if (fence) {
      const lang = fence[1] ?? "";
      const body: string[] = [];
      i++;
      while (i < lines.length && !FENCE.test(lines[i])) {
        body.push(lines[i]);
        i++;
      }
      i++;
      out.push({ kind: "code", lang, code: body.join("\n").replace(/\s+$/, "") });
      continue;
    }

    if (!line.trim()) {
      i++;
      continue;
    }
    if (HR.test(line)) {
      out.push({ kind: "hr" });
      i++;
      continue;
    }

    if (isTableStart(lines, i)) {
      const header = splitRow(lines[i]);
      i += 2;
      const rows: string[][] = [];
      while (i < lines.length && lines[i].trim() && lines[i].includes("|")) {
        rows.push(splitRow(lines[i]));
        i++;
      }
      out.push({ kind: "table", header, rows });
      continue;
    }

    const h = HEADING.exec(line);
    if (h) {
      out.push({ kind: "heading", level: h[1].length, text: h[2].trim() });
      i++;
      continue;
    }

    if (UL.test(line)) {
      const items: string[] = [];
      while (i < lines.length && UL.test(lines[i])) {
        items.push(UL.exec(lines[i])![1]);
        i++;
      }
      out.push({ kind: "ul", items });
      continue;
    }

    if (OL.test(line)) {
      const items: string[] = [];
      while (i < lines.length && OL.test(lines[i])) {
        items.push(OL.exec(lines[i])![1]);
        i++;
      }
      out.push({ kind: "ol", items });
      continue;
    }

    if (line.startsWith(">")) {
      const quote: string[] = [];
      while (i < lines.length && lines[i].startsWith(">")) {
        quote.push(lines[i].replace(/^>\s?/, ""));
        i++;
      }
      out.push({ kind: "quote", text: quote.join("\n") });
      continue;
    }

    const para: string[] = [];
    while (
      i < lines.length &&
      lines[i].trim() &&
      !FENCE.test(lines[i]) &&
      !HEADING.test(lines[i]) &&
      !UL.test(lines[i]) &&
      !OL.test(lines[i]) &&
      !HR.test(lines[i]) &&
      !isTableStart(lines, i) &&
      !lines[i].startsWith(">")
    ) {
      para.push(lines[i]);
      i++;
    }
    if (!para.length) {
      para.push(lines[i++]);
    }
    out.push({ kind: "p", text: para.join("\n") });
  }
  return out;
}

function renderInline(text: string, keyBase: string): ReactNode[] {
  const out: ReactNode[] = [];
  let rest = text;
  let n = 0;

  while (rest.length) {
    const m = /`([^`]+)`/.exec(rest);
    if (!m) {
      out.push(...renderEmphasis(rest, `${keyBase}e${n}`));
      break;
    }
    if (m.index > 0) out.push(...renderEmphasis(rest.slice(0, m.index), `${keyBase}e${n}`));
    out.push(
      <code key={`${keyBase}c${n++}`} className="nx-md-code">
        {m[1]}
      </code>,
    );
    rest = rest.slice(m.index + m[0].length);
  }
  return out;
}

function renderEmphasis(text: string, keyBase: string): ReactNode[] {
  const out: ReactNode[] = [];
  const re = /\*\*([^*\n]+)\*\*|\*([^*\n]+)\*|\[([^\]\n]+)\]\(([^)\s]+)\)/g;
  let last = 0;
  let n = 0;
  let m: RegExpExecArray | null;

  while ((m = re.exec(text))) {
    if (m.index > last) out.push(text.slice(last, m.index));
    const key = `${keyBase}m${n++}`;
    if (m[1] !== undefined) {
      out.push(
        <strong key={key} className="nx-md-bold">
          {m[1]}
        </strong>,
      );
    } else if (m[2] !== undefined) {
      out.push(
        <em key={key} className="nx-md-em">
          {m[2]}
        </em>,
      );
    } else {
      const href = safeWebUrl(m[4]);
      if (href) {
        out.push(
          <a key={key} className="nx-md-link" href={href} target="_blank" rel="noreferrer">
            {m[3]}
          </a>,
        );
      } else {
        out.push(m[0]);
      }
    }
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

function CodeBody({ lang, code }: { lang: string; code: string }) {
  const canonical = normalizeFenceLang(lang);
  const [loaded, setLoaded] = useState<{ lang: string; parser: StreamParser<unknown> } | null>(() => {
    if (!canonical) return null;
    const parser = peekParser(canonical);
    return parser ? { lang: canonical, parser } : null;
  });

  useEffect(() => {
    if (!canonical) {
      setLoaded(null);
      return;
    }
    const cached = peekParser(canonical);
    if (cached) {
      setLoaded({ lang: canonical, parser: cached });
      return;
    }
    let alive = true;
    void loadParser(canonical).then((parser) => {
      if (alive) setLoaded(parser ? { lang: canonical, parser } : null);
    });
    return () => {
      alive = false;
    };
  }, [canonical]);

  const parser = loaded && loaded.lang === canonical ? loaded.parser : null;
  const spans = useMemo(() => {
    if (!canonical || !parser) return null;
    return highlightSpans(canonical, code, parser);
  }, [canonical, parser, code]);

  if (!spans) return <code>{code}</code>;
  return (
    <code>
      {spans.map((span, i) =>
        span.style ? (
          <span key={i} className={spanClasses(span.style)}>
            {span.text}
          </span>
        ) : (
          span.text
        ),
      )}
    </code>
  );
}

function CodeBlock({ lang, code }: { lang: string; code: string }) {
  const pushToast = useUi((s) => s.pushToast);
  const canInsert = useUi(selectHasActiveTerminal);
  ensureHighlightTheme();
  const insert = () => {
    const target = activeTerminalInsertTarget();
    if (!target) {
      pushToast("info", tr("Open a terminal first"));
      return;
    }
    void insertCommandAtPrompt(target, code).then((ok) => {
      if (ok) pushToast("success", tr("Typed into the terminal; press Enter to run it after checking"));
    });
  };
  return (
    <div className="nx-md-pre">
      <div className="nx-md-pre-bar">
        <span className="nx-md-pre-lang">{lang || "text"}</span>
        {canInsert && (
          <button
            className="nx-icon-btn nx-icon-btn-sm"
            title={tr("Insert into terminal (does not run)")}
            aria-label={tr("Insert into terminal")}
            onClick={insert}
          >
            <IconTerminal size={11} />
          </button>
        )}
        <button
          className="nx-icon-btn nx-icon-btn-sm"
          title={tr("Copy code")}
          aria-label={tr("Copy code")}
          onClick={() => {
            void copyText(code).then(
              () => pushToast("success", tr("Copied to clipboard")),
              () => pushToast("error", tr("Failed to copy: clipboard unavailable")),
            );
          }}
        >
          <IconCopy size={11} />
        </button>
      </div>
      <pre className="nx-md-pre-body">
        <CodeBody lang={lang} code={code} />
      </pre>
    </div>
  );
}

const HEAD_CLASS: Record<number, string> = {
  1: "nx-md-h1",
  2: "nx-md-h2",
  3: "nx-md-h3",
  4: "nx-md-h4",
  5: "nx-md-h4",
  6: "nx-md-h4",
};

function Table({ header, rows }: { header: string[]; rows: string[][] }) {
  const cols = Math.max(header.length, ...rows.map((r) => r.length), 1);
  return (
    <div className="nx-md-table-wrap">
      <table className="nx-md-table">
        <thead>
          <tr>
            {Array.from({ length: cols }, (_, c) => (
              <th key={c}>{renderInline(header[c] ?? "", `th${c}`)}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r, i) => (
            <tr key={i}>
              {Array.from({ length: cols }, (_, c) => (
                <td key={c}>{renderInline(r[c] ?? "", `td${i}-${c}`)}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export const Markdown = memo(function Markdown({
  text,
  className = "",
  streaming = false,
}: {
  text: string;
  className?: string;
  streaming?: boolean;
}) {
  const [stable, tail] = useMemo<[string, string]>(() => {
    if (!streaming) return [text, ""];
    const cut = text.lastIndexOf("\n");
    if (cut < 0) return ["", text];
    return [text.slice(0, cut + 1), text.slice(cut + 1)];
  }, [text, streaming]);
  const blocks = useMemo(() => parseBlocks(stable), [stable]);
  return (
    <div className={`nx-md ${className}`}>
      {blocks.map((b, i) => {
        const k = `b${i}`;
        switch (b.kind) {
          case "code":
            return <CodeBlock key={k} lang={b.lang} code={b.code} />;
          case "heading":
            return (
              <div key={k} className={HEAD_CLASS[b.level] ?? "nx-md-h4"}>
                {renderInline(b.text, k)}
              </div>
            );
          case "hr":
            return <hr key={k} className="nx-md-hr" />;
          case "quote":
            return (
              <blockquote key={k} className="nx-md-quote">
                {renderInline(b.text, k)}
              </blockquote>
            );
          case "ul":
            return (
              <ul key={k} className="nx-md-ul">
                {b.items.map((it, j) => (
                  <li key={j}>{renderInline(it, `${k}-${j}`)}</li>
                ))}
              </ul>
            );
          case "ol":
            return (
              <ol key={k} className="nx-md-ol">
                {b.items.map((it, j) => (
                  <li key={j}>{renderInline(it, `${k}-${j}`)}</li>
                ))}
              </ol>
            );
          case "table":
            return <Table key={k} header={b.header} rows={b.rows} />;
          default:
            return (
              <p key={k} className="nx-md-p">
                {renderInline(b.text, k)}
              </p>
            );
        }
      })}
      {tail ? <p className="nx-md-p">{tail}</p> : null}
    </div>
  );
});
