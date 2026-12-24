import { Fragment, memo, useEffect, useMemo, useState, type ReactNode } from "react";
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
import { MAX_DEPTH, fenceCode, markdownParser, type MarkdownNode } from "./markdownParser";
import { ensureHighlightTheme } from "./highlightTheme";
import { activeTerminalInsertTarget, insertCommandAtPrompt, selectHasActiveTerminal } from "../terminal/insertCommand";
import { t as tr } from "../../i18n";

// Longer text is shown without formatting: parsing and drawing it would freeze the page, longest on a phone.
const MAX_FORMATTED = 200_000;
const PLAIN_CHUNK = 10_000;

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

// info is all that stands on the line of the fence. A model can write a command there, so it is shown.
function CodeBlock({ lang, info = lang, code }: { lang: string; info?: string; code: string }) {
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
        <span className={`nx-md-pre-lang ${info === lang ? "" : "nx-md-pre-info"}`}>{info || "text"}</span>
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

const HEAD_CLASS = ["nx-md-h1", "nx-md-h2", "nx-md-h3", "nx-md-h4", "nx-md-h4", "nx-md-h4"];

interface Place {
  src: string;
  depth: number;
  // Lines inside a list or a quote are indented by it, which is no part of their text.
  nested?: boolean;
  quotes?: number;
  inLink?: boolean;
  inCell?: boolean;
}

const deeper = (at: Place): Place => ({ ...at, depth: at.depth + 1 });

function childrenOf(node: MarkdownNode): MarkdownNode[] {
  const out: MarkdownNode[] = [];
  for (let child = node.firstChild; child; child = child.nextSibling) out.push(child);
  return out;
}

let entityDecoder: HTMLTextAreaElement | null = null;

// A textarea holds text only, so nothing in it is loaded or run.
function decodeEntity(entity: string): string {
  entityDecoder ??= document.createElement("textarea");
  entityDecoder.innerHTML = entity;
  return entityDecoder.value;
}

function linkTarget(raw: string): string | null {
  const url = raw
    .replace(/^<(.*)>$/s, "$1")
    .replace(/\\([!-/:-@[-`{-~])|&(?:#\d+|#x[a-f\d]+|\w+);/gi, (match, escaped?: string) => escaped ?? decodeEntity(match));
  return safeWebUrl(url);
}

function anchor(key: number, href: string, label: ReactNode): ReactNode {
  return (
    <a key={key} className="nx-md-link" href={href} target="_blank" rel="noreferrer">
      {label}
    </a>
  );
}

function plainText(text: string, at: Place): string {
  const unquoted = at.nested ? text.replace(/\n[ \t]*(?:>[ \t]?)*[ \t]*/g, "\n") : text;
  return at.inCell ? unquoted.replaceAll("\\|", "|") : unquoted;
}

function inlineCode(node: MarkdownNode, at: Place): string {
  const marks = node.getChildren("CodeMark");
  const code = plainText(at.src.slice(marks[0].to, marks[marks.length - 1].from), at).replaceAll("\n", " ");
  return code.startsWith(" ") && code.endsWith(" ") && code.trim() ? code.slice(1, -1) : code;
}

// Without a target that is safe to open, a link or an image stays as it was written.
function renderLink(node: MarkdownNode, key: number, at: Place): ReactNode {
  const [open, close] = node.getChildren("LinkMark");
  const url = close && node.getChildren("URL").find((child) => child.from >= close.to);
  const href = url ? linkTarget(at.src.slice(url.from, url.to)) : null;
  if (!href || at.inLink) {
    if (href && node.name === "Image") return renderInline(node, open.to, close.from, deeper(at));
    return renderInline(node, node.from, node.to, deeper(at), close?.to);
  }
  const label = renderInline(node, open.to, close.from, { ...deeper(at), inLink: true });
  return node.name === "Image" ? ["!", anchor(key, href, label)] : anchor(key, href, label);
}

// renderInline shows the text of node between from and to. An address from target on is that of a link which stays as
// it was written.
function renderInline(node: MarkdownNode, from: number, to: number, at: Place, target = Infinity): ReactNode[] {
  if (at.depth > MAX_DEPTH) return [plainText(at.src.slice(from, to), at)];
  const out: ReactNode[] = [];
  let text = "";
  let pos = from;
  const push = (piece: ReactNode) => {
    if (text) out.push(plainText(text, at));
    text = "";
    out.push(piece);
  };
  for (const child of childrenOf(node)) {
    if (child.from < from) continue;
    if (child.to > to) break;
    // The marks of a quote stay in the text, because only plainText knows the start of a line.
    if (child.name === "QuoteMark") continue;
    text += at.src.slice(pos, child.from);
    pos = child.to;
    const source = at.src.slice(child.from, child.to);
    const inside = () => renderInline(child, child.from, child.to, deeper(at));
    switch (child.name) {
      case "EmphasisMark":
      case "StrikethroughMark":
        break;
      case "StrongEmphasis":
        push(<strong key={out.length} className="nx-md-bold">{inside()}</strong>);
        break;
      case "Emphasis":
        push(<em key={out.length} className="nx-md-em">{inside()}</em>);
        break;
      case "Strikethrough":
        push(<del key={out.length}>{inside()}</del>);
        break;
      case "InlineCode":
        push(<code key={out.length} className="nx-md-code">{inlineCode(child, at)}</code>);
        break;
      case "Escape":
        push(source.slice(1));
        break;
      case "Entity":
        push(decodeEntity(source));
        break;
      case "HardBreak":
        // The line break is the last character, and what is left of the next line follows it.
        text += "\n";
        break;
      case "Link":
      case "Image":
        push(renderLink(child, out.length, at));
        break;
      case "Autolink":
      case "URL": {
        const address = child.name === "URL" ? source : source.slice(1, -1);
        const href = at.inLink || child.from >= target ? null : linkTarget(address.startsWith("www.") ? `http://${address}` : address);
        if (href) push(anchor(out.length, href, address));
        else text += source;
        break;
      }
      default:
        // Raw HTML, and the marks of a link that stays literal.
        text += source;
    }
  }
  text += at.src.slice(pos, to);
  if (text) out.push(plainText(text, at));
  return out;
}

// joinCode leaves out blank lines at the end and nothing else: a blank can end a command.
function joinCode(lines: string[]): string {
  let end = lines.length;
  while (end > 0 && !lines[end - 1].trim()) end--;
  return lines.slice(0, end).join("\n");
}

function renderTable(node: MarkdownNode, at: Place): ReactNode {
  const row = (line: MarkdownNode): (MarkdownNode | null)[] => {
    // An empty cell has no node, only the delimiters around it.
    const cells: (MarkdownNode | null)[] = [];
    let cell: MarkdownNode | null = null;
    let leading = true;
    for (const child of childrenOf(line)) {
      if (child.name === "TableCell") {
        cell = child;
      } else if (child.name === "TableDelimiter") {
        if (cell || !leading) cells.push(cell);
        cell = null;
      }
      leading = false;
    }
    if (cell) cells.push(cell);
    return cells;
  };
  const header = row(node.getChild("TableHeader")!);
  const rows = node.getChildren("TableRow").map(row);
  const width = rows.reduce((most, cells) => Math.max(most, cells.length), header.length);
  // One cell fills up a short row, because a hostile table has many of them beside a wide one.
  const rest = (cells: unknown[], Cell: "th" | "td") =>
    cells.length < width ? <Cell colSpan={width - cells.length} /> : null;
  const content = (cell: MarkdownNode | null) =>
    cell ? renderInline(cell, cell.from, cell.to, { ...deeper(at), inCell: true }) : null;
  return (
    <div className="nx-md-table-wrap">
      <table className="nx-md-table">
        <thead>
          <tr>
            {header.map((cell, c) => (
              <th key={c}>{content(cell)}</th>
            ))}
            {rest(header, "th")}
          </tr>
        </thead>
        <tbody>
          {rows.map((cells, i) => (
            <tr key={i}>
              {cells.map((cell, c) => (
                <td key={c}>{content(cell)}</td>
              ))}
              {rest(cells, "td")}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function renderBlocks(node: MarkdownNode, at: Place): ReactNode[] {
  return childrenOf(node).map((child, i) => <Fragment key={i}>{renderBlock(child, at)}</Fragment>);
}

function renderBlock(node: MarkdownNode, at: Place): ReactNode {
  const inner = { ...deeper(at), nested: true };
  const heading = /^(?:ATX|Setext)Heading(\d)$/.exec(node.name);
  if (heading) {
    const marks = node.getChildren("HeaderMark");
    const from = node.name.startsWith("ATX") ? marks.shift()!.to : node.from;
    const source = at.src.slice(from, marks[0]?.from ?? node.to);
    const start = from + source.length - source.trimStart().length;
    return (
      <div className={HEAD_CLASS[Number(heading[1]) - 1]}>
        {renderInline(node, start, Math.max(start, from + source.trimEnd().length), at)}
      </div>
    );
  }
  switch (node.name) {
    case "QuoteMark":
    case "ListMark":
      return null;
    case "FencedCode": {
      const info = node.getChild("CodeInfo");
      const written = info ? at.src.slice(info.from, info.to) : "";
      const lang = /^[^\s{,]*/.exec(written)![0];
      return <CodeBlock lang={lang} info={written} code={joinCode(fenceCode(node, at.src, at.quotes ?? 0))} />;
    }
    case "CodeBlock":
      return <CodeBlock lang="" code={joinCode(node.getChildren("CodeText").map((part) => at.src.slice(part.from, part.to)).join("").split("\n"))} />;
    case "HorizontalRule":
      return <hr className="nx-md-hr" />;
    case "Blockquote":
      return (
        <blockquote className="nx-md-quote">
          {renderBlocks(node, { ...inner, quotes: (at.quotes ?? 0) + 1 })}
        </blockquote>
      );
    case "BulletList":
      return (
        <ul className="nx-md-ul">
          {renderBlocks(node, inner)}
        </ul>
      );
    case "OrderedList": {
      const mark = node.firstChild!.getChild("ListMark")!;
      return (
        <ol className="nx-md-ol" start={parseInt(at.src.slice(mark.from, mark.to), 10)}>
          {renderBlocks(node, inner)}
        </ol>
      );
    }
    case "ListItem":
      return (
        <li className={node.getChild("Task") ? "nx-md-task" : undefined}>
          {renderBlocks(node, inner)}
        </li>
      );
    case "Task": {
      const mark = node.getChild("TaskMarker")!;
      const done = at.src[mark.from + 1] !== " ";
      return (
        <p className="nx-md-p">
          {done ? "\u2611" : "\u2610"}
          {renderInline(node, mark.to, node.to, at)}
        </p>
      );
    }
    case "Table":
      return renderTable(node, at);
    case "Paragraph":
      return (
        <p className="nx-md-p">
          {renderInline(node, node.from, node.to, at)}
        </p>
      );
    default:
      // The definition of a link target.
      return (
        <p className="nx-md-p">
          {plainText(at.src.slice(node.from, node.to), at)}
        </p>
      );
  }
}

// createRenderer returns a function that renders a text and remembers its blocks. While an answer only grows by whole
// lines, everything before the last block is final, so just the rest is read and drawn again.
function createRenderer(): (text: string) => ReactNode[] {
  let known = "";
  let blocks: { from: number; element: ReactNode }[] = [];
  return (text) => {
    if (text === known) return blocks.map((block) => block.element);
    const last = known.endsWith("\n") && text.startsWith(known) ? blocks.pop() : undefined;
    if (!last) blocks = [];
    const start = last ? last.from : 0;
    const src = text.slice(start);
    for (const node of childrenOf(markdownParser.parse(src).topNode)) {
      const from = start + src.lastIndexOf("\n", node.from - 1) + 1;
      blocks.push({ from, element: <Fragment key={from}>{renderBlock(node, { src, depth: 0 })}</Fragment> });
    }
    known = text;
    return blocks.map((block) => block.element);
  };
}

// PlainText shows a text of any length. The browser lays out only the pieces in view.
function PlainText({ text }: { text: string }) {
  const pieces = useMemo(() => {
    const out: string[] = [];
    for (let from = 0; from < text.length; ) {
      const end = text.indexOf("\n", from + PLAIN_CHUNK);
      const to = end < 0 || end > from + 2 * PLAIN_CHUNK ? Math.min(text.length, from + 2 * PLAIN_CHUNK) : end;
      out.push(text.slice(from, to));
      from = text[to] === "\n" ? to + 1 : to;
    }
    return out;
  }, [text]);
  return (
    <>
      <p className="nx-hint" role="note">
        {tr("This text is too long to format, so it is shown as plain text.")}
      </p>
      <div>
        {pieces.map((piece, i) => (
          <div key={i} className="nx-md-plain">
            {piece}
          </div>
        ))}
      </div>
    </>
  );
}

export const Markdown = memo(function Markdown({
  text: written,
  className = "",
  streaming = false,
}: {
  text: string;
  className?: string;
  streaming?: boolean;
}) {
  const [render] = useState(createRenderer);
  const text = written.includes("\r") ? written.replace(/\r\n?/g, "\n") : written;
  const cut = streaming ? text.lastIndexOf("\n") + 1 : text.length;
  const stable = text.slice(0, cut);
  const tail = text.slice(cut);
  const plain = text.length > MAX_FORMATTED;
  const blocks = useMemo(() => (plain ? null : render(stable)), [plain, render, stable]);
  return (
    <div className={`nx-md ${className}`}>
      {blocks ? (
        <>
          {blocks}
          {tail ? <p className="nx-md-p">{tail}</p> : null}
        </>
      ) : (
        <PlainText text={text} />
      )}
    </div>
  );
});
