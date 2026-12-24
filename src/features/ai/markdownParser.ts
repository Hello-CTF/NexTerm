import { Autolink, type BlockContext, InlineContext, type LeafBlock, type Line, Strikethrough, Table, TaskList, parser, type MarkdownConfig } from "@lezer/markdown";

export type MarkdownNode = ReturnType<typeof parser.parse>["topNode"];

// Deeper containers are read as plain lines and deeper inline markup is shown as its source: a hostile file must neither
// recurse without end nor cost more than its length. A nested list counts twice, as list and as item.
export const MAX_DEPTH = 24;

// Matching brackets and emphasis takes quadratic time in one paragraph, so a longer one stays plain.
const MAX_INLINE = 10_000;

const limits: MarkdownConfig = {
  // A line of raw HTML is text here, and Markdown inside of it goes on working.
  remove: ["HTMLBlock"],
  parseBlock: [
    {
      name: "DepthLimit",
      before: "IndentedCode",
      parse(cx, line) {
        if (cx.depth < MAX_DEPTH) return false;
        cx.addElement(cx.elt("Paragraph", cx.lineStart + line.pos, cx.lineStart + line.text.length));
        cx.nextLine();
        return true;
      },
    },
  ],
  parseInline: [
    {
      name: "InlineLimit",
      before: "Escape",
      parse: (cx) => (cx.end - cx.offset > MAX_INLINE ? cx.end : -1),
    },
  ],
};

function column(text: string, to: number, from = 0, start = 0): number {
  let col = start;
  for (let i = from; i < to; i++) col += text[i] === "\t" ? 4 - (col % 4) : 1;
  return col;
}

// afterQuotes returns where the text of a line starts behind the marks of so many quotes, or -1 if one is missing.
function afterQuotes(line: string, quotes: number): number {
  let pos = 0;
  for (let i = 0; i < quotes; i++) {
    while (line[pos] === " " || line[pos] === "\t") pos++;
    if (line[pos] !== ">") return -1;
    pos++;
    if (line[pos] === " ") pos++;
  }
  return pos;
}

function containers(cx: BlockContext, name: string): number {
  let count = 0;
  for (let depth = 0; depth < cx.depth; depth++) if (cx.parentType(depth).name === name) count++;
  return count;
}

const FENCE = /^(?:`{3,}(?=[^`]*$)|~{3,})/;
const FENCE_END = /^(?:`{3,}|~{3,})[ \t]*$/;

function parseFence(cx: BlockContext, line: Line): boolean {
  const open = FENCE.exec(line.text.slice(line.pos))?.[0];
  if (!open) return false;
  const from = cx.lineStart + line.pos;
  const marks = [cx.elt("CodeMark", from, from + open.length)];
  const infoFrom = line.skipSpace(line.pos + open.length);
  const info = line.text.slice(infoFrom).trimEnd();
  if (info) marks.push(cx.elt("CodeInfo", cx.lineStart + infoFrom, cx.lineStart + infoFrom + info.length));
  const quotes = containers(cx, "Blockquote");
  const deepest = Math.max(line.baseIndent + 3, line.indent);
  const inList = containers(cx, "ListItem") > 0;
  let shown = false;
  while (cx.nextLine()) {
    const start = afterQuotes(line.text, quotes);
    if (start < 0) break;
    const rest = line.text.slice(start).trimStart();
    if (!rest.startsWith(open)) continue;
    const at = line.text.indexOf(open, start);
    const deep = column(line.text, at) > deepest;
    const end = FENCE_END.exec(rest)?.[0].trimEnd();
    if (!end) {
      if (deep) shown = true;
      continue;
    }
    // A closing line that is indented too deep closes in a list, where the indent is easily wrong. It does not if the
    // code shows a fence of its own there, which began with a language.
    if (deep && (shown || !inList)) {
      shown = false;
      continue;
    }
    marks.push(cx.elt("CodeMark", cx.lineStart + at, cx.lineStart + at + end.length));
    cx.nextLine();
    break;
  }
  cx.addElement(cx.elt("FencedCode", from, cx.prevLineEnd(), marks));
  return true;
}

// Code is copied into terminals, so a block has to hold the lines that were written, which CommonMark does not grant:
//   - A line that is indented less than its list item, such as the text of a heredoc, ends the item and cuts the block.
//     Here a fence stays open until it is closed, or until the quote around it ends.
//   - A fence that is indented by four columns or more makes one line of inline code, or code that shows its own fence.
const fences: MarkdownConfig = {
  remove: ["FencedCode"],
  parseBlock: [
    {
      name: "Fence",
      before: "IndentedCode",
      parse: parseFence,
      leaf: () => ({
        nextLine(cx: BlockContext, line: Line, leaf: LeafBlock) {
          if (line.indent < line.baseIndent + 4 || !FENCE.test(line.text.slice(line.pos))) return false;
          if (!leaf.parsers.some((other) => other !== this && other.finish(cx, leaf))) {
            const end = leaf.start + leaf.content.length;
            cx.addLeafElement(leaf, cx.elt("Paragraph", leaf.start, end, cx.parser.parseInline(leaf.content, leaf.start)));
          }
          return true;
        },
        finish: () => false,
      }),
    },
  ],
};

// fenceCode returns the lines of a fenced block without the marks of the quotes around it and without the indent of the
// fence. A tab counts as indent only if the fence is indented by tabs: otherwise it belongs to the code.
export function fenceCode(node: MarkdownNode, src: string, quotes: number): string[] {
  const lineOf = (pos: number) => src.lastIndexOf("\n", pos - 1) + 1;
  const first = lineOf(node.from);
  const close = node.getChildren("CodeMark")[1];
  const lines = src.slice(first, close ? lineOf(close.from) - 1 : node.to).split("\n");
  // Only marks and blanks stand in front of the fence.
  const before = lines[0].slice(0, node.from - first);
  let indentFrom = before.lastIndexOf(">") + 1;
  if (quotes > 0 && before[indentFrom] === " ") indentFrom++;
  const indent = column(before, before.length) - column(before, indentFrom);
  const tabs = before.includes("\t", indentFrom);
  return lines.slice(1).map((line) => {
    let pos = Math.max(0, afterQuotes(line, quotes));
    let col = column(line, pos);
    for (const end = col + indent; col < end && (line[pos] === " " || (tabs && line[pos] === "\t")); pos++) {
      const next = column(line, pos + 1, pos, col);
      if (next > end) break;
      col = next;
    }
    return line.slice(pos);
  });
}

const CJK = /^[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}\u3000-\u303f\uff00-\uffef]$/u;
const ASTERISK = 42;

// CommonMark tells an opening "**" from a closing one by the spaces and the punctuation beside it. Chinese, Japanese and
// Korean text has no spaces there, so "**注意：**请重启" would keep its asterisks. Beside such a character only a space
// counts. A single "*" follows the usual rule, because "删除*.log、*.txt" names files.
const cjkStrong: MarkdownConfig = {
  parseInline: [
    {
      name: "CjkStrong",
      before: "Emphasis",
      parse(cx, next, pos) {
        if (next !== ASTERISK || cx.char(pos + 1) !== ASTERISK) return -1;
        let end = pos + 2;
        while (cx.char(end) === ASTERISK) end++;
        const before = cx.slice(Math.max(cx.offset, pos - 2), pos);
        const after = cx.slice(end, end + 2);
        // Whole characters are tested: V8 14.6 does not find a character beyond U+FFFF with /[...]$/u.
        if (!CJK.test(Array.from(before).at(-1) ?? "") && !CJK.test(Array.from(after)[0] ?? "")) return -1;
        return cx.addDelimiter(InlineContext.emphasisAsterisk, pos, end, /^\S/.test(after), /\S$/.test(before));
      },
    },
  ],
};

const URL_START = /^(?:https?:\/\/|www\.)/;
// Full-width punctuation and "**" end a bare address: "见 https://example.com/a，然后" links the address alone.
const URL_END = /[\u2014\u2018\u2019\u201c\u201d\u2026\u3000-\u303f\uff00-\uffef]|\*\*/g;
const autolink = Autolink.parseInline![0];

const bareUrls: MarkdownConfig = {
  parseInline: [
    {
      name: "Autolink",
      parse(cx, next, pos) {
        if ((next !== 104 && next !== 119) || !URL_START.test(cx.slice(pos, pos + 8))) return autolink.parse(cx, next, pos);
        URL_END.lastIndex = pos - cx.offset;
        const cut = URL_END.exec(cx.text)?.index;
        if (cut === undefined) return autolink.parse(cx, next, pos);
        return autolink.parse(Object.create(cx, { text: { value: cx.text.slice(0, cut) } }) as InlineContext, next, pos);
      },
    },
  ],
};

export const markdownParser = parser.configure([Table, TaskList, Strikethrough, bareUrls, cjkStrong, fences, limits]);
