import { Autolink, InlineContext, Strikethrough, Table, TaskList, parser, type MarkdownConfig } from "@lezer/markdown";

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

const CJK = "[\\p{Script=Han}\\p{Script=Hiragana}\\p{Script=Katakana}\\p{Script=Hangul}\\u3000-\\u303f\\uff00-\\uffef]";
const CJK_BEFORE = new RegExp(`${CJK}$`, "u");
const CJK_AFTER = new RegExp(`^${CJK}`, "u");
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
        if (!CJK_BEFORE.test(before) && !CJK_AFTER.test(after)) return -1;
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

export const markdownParser = parser.configure([Table, TaskList, Strikethrough, bareUrls, cjkStrong, limits]);
