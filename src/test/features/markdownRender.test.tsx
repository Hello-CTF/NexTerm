/** @vitest-environment jsdom */

import { afterEach, describe, expect, it } from "vitest";
import { act, createElement } from "react";
import { GFM, parser } from "@lezer/markdown";
import { mount, type MountedView } from "./reactTestUtils";
import { Markdown } from "../../features/ai/Markdown";
import { MAX_DEPTH, markdownParser } from "../../features/ai/markdownParser";

let view: MountedView | null = null;

function render(text: string, streaming = false): HTMLElement {
  view?.unmount();
  view = mount(createElement(Markdown, { text, streaming }));
  return view.container.querySelector<HTMLElement>(".nx-md")!;
}

// html is what was drawn, without the attributes that only style it.
function html(text: string): string {
  return render(text).innerHTML.replace(/ (?:class|target|rel)="[^"]*"/g, "");
}

const codes = (root: Element) => [...root.querySelectorAll(".nx-md-pre-body")].map((code) => code.textContent);
const langs = (root: Element) => [...root.querySelectorAll(".nx-md-pre-lang")].map((lang) => lang.textContent);

afterEach(() => {
  view?.unmount();
  view = null;
});

describe("Markdown blocks", () => {
  it("counts numbered steps on around code blocks", () => {
    const flat = render("1. First\n\n```bash\nls\n```\n\n2. Second\n");
    expect([...flat.querySelectorAll("ol")].map((list) => list.start)).toEqual([1, 2]);
    const inside = render("1. First\n\n   ```bash\n   if a; then\n     b\n   fi\n   ```\n\n2. Second\n");
    expect(inside.querySelectorAll("ol > li")).toHaveLength(2);
    expect(codes(inside)).toEqual(["if a; then\n  b\nfi"]);
  });

  it("nests lists and keeps continuation lines in their item", () => {
    expect(html("- a\n  more\n  - b\n    1. c\n- d")).toBe(
      "<ul><li><p>a\nmore</p><ul><li><p>b</p><ol start=\"1\"><li><p>c</p></li></ol></li></ul></li><li><p>d</p></li></ul>",
    );
  });

  it("draws tight and loose lists alike, so a late blank line moves nothing", () => {
    expect(html("- a\n- b\n")).toBe(html("- a\n\n- b\n"));
  });

  it("reads every kind of fence", () => {
    const root = render("```bash title=x\na\n```\n\ntext\n\n~~~\n# no heading\n~~~\n\n````md\n```js\nb\n```\n````\n\n```c++ {1}\nc\n```");
    expect(codes(root)).toEqual(["a", "# no heading", "```js\nb\n```", "c"]);
    expect(langs(root)).toEqual(["bash title=x", "text", "md", "c++ {1}"]);
    expect(root.querySelector(".nx-md-p")!.textContent).toBe("text");
  });

  it("copies code without the indent of its fence, its list or its quote", () => {
    expect(codes(render("  ```\n  a\n    b\n\n  c\n  ```"))).toEqual(["a\n  b\n\nc"]);
    expect(codes(render("> ```\n> a\n>   b\n>\n> c\n> ```"))).toEqual(["a\n  b\n\nc"]);
    expect(codes(render("- x\n\n   ```\n\n   a\n   ```"))).toEqual(["\na"]);
    expect(codes(render("    indented\n      more"))).toEqual(["indented\n  more"]);
  });

  it("keeps the columns of a table with escaped pipes and empty cells", () => {
    const root = render("| a | b | c |\n|---|:-:|---|\n| x \\| y | `p \\| q` | |\n| | 2 | 3 | 4 |\nplain | **b**");
    const rows = [...root.querySelectorAll("tr")].map((row) => [...row.children].map((cell) => cell.textContent));
    expect(rows).toEqual([
      ["a", "b", "c", ""],
      ["x | y", "p | q", "", ""],
      ["", "2", "3", "4"],
      ["plain", "b", ""],
    ]);
    expect(root.querySelector("tr:last-child td:last-child")!.getAttribute("colspan")).toBe("2");
    expect(root.querySelector("td strong")?.textContent).toBe("b");
  });

  it("shows task lists with their state", () => {
    const root = render("- [x] done\n- [ ] open\n- plain");
    expect([...root.querySelectorAll("li")].map((item) => item.textContent)).toEqual(["\u2611 done", "\u2610 open", "plain"]);
    expect(root.querySelectorAll(".nx-md-task")).toHaveLength(2);
  });

  it("reads headings and quotes", () => {
    expect(html("# A `b` #\n\nC\n===\n\n#")).toBe("<div>A <code>b</code></div><div>C</div><div></div>");
    expect(html("> a\n> **b**\n>\n> - c\n> lazy")).toBe("<blockquote><p>a\n<strong>b</strong></p><ul><li><p>c\nlazy</p></li></ul></blockquote>");
  });

  it("keeps line breaks and the indent of plain lines", () => {
    expect(render("project\n  src\n  docs").textContent).toBe("project\n  src\n  docs");
    expect(render("a  \nb\\\nc").textContent).toBe("a\nb\nc");
  });
});

describe("Markdown code is what was written", () => {
  const cases: [string, string, string[]][] = [
    [
      "a heredoc in a step",
      "1. Create the file:\n   ```bash\n   cat > a.conf <<EOF\nport=1\nEOF\n   systemctl restart x\n   ```\n2. Then check it:\n   ```bash\n   ls\n   ```\nDone.",
      ["cat > a.conf <<EOF\nport=1\nEOF\nsystemctl restart x", "ls"],
    ],
    ["a list and a blank line in a heredoc", "- x\n  ```\n  cat <<EOF\n\n- a\n# b\n> c\nEOF\n  ```\n- y", ["cat <<EOF\n\n- a\n# b\n> c\nEOF"]],
    ["an end that is indented less", "1. x\n   ```\n   ls\n```\n2. y", ["ls"]],
    ["a fence that is not closed", "1. x\n   ```\n   cat <<EOF\na\n\nb", ["cat <<EOF\na\n\nb"]],
    ["a deep fence after text", "- Clean:\n      ```bash\n      cd /tmp/x\n      rm -rf *\n      ```\n- next", ["cd /tmp/x\nrm -rf *"]],
    ["a deep fence after a blank line in a list", "- Clean:\n\n      ```bash\n      rm -rf *\n      ```", ["rm -rf *"]],
    ["a deep fence after a task", "- [ ] Clean:\n      ```\n      a\n      b\n      ```", ["a\nb"]],
    ["a deep fence after a paragraph", "Clean:\n    ```\n    a\n    b\n    ```\nend", ["a\nb"]],
    ["a deep fence that ends the list", "-    Clean:\n    ```\n    a\n    b\n    ```", ["a\nb"]],
    ["a deep fence after a blank line", "Run:\n\n      ```bash\n      a\n        b\n      ```\nend", ["a\n  b"]],
    ["a fence inside of indented code", "text\n\n    a\n    ```\n    b", ["a\n```\nb"]],
    ["an end that is indented too deep in a list", "- x\n      ```\n      a\n        ```\n- c\n\n1. y\n   ```\n   b\n          ```\n2. z", ["a", "b"]],
    ["a deep fence that the code shows", "- x\n  ```\n  cat <<EOF\n        ```sh\n        a\n        ```\n  EOF\n  ```", ["cat <<EOF\n      ```sh\n      a\n      ```\nEOF"]],
    ["a deep fence in code outside of a list", "```\na\n    ```\nb\n```", ["a\n    ```\nb"]],
    ["tabs in a list", "- x\n  ```\n  cat <<-E\n\ta\n\tE\n  ```", ["cat <<-E\n\ta\n\tE"]],
    ["a fence that is indented by a tab", "1. x\n\t```\n\tif a\n\t\tb\n    fi\n\t```", ["if a\n\tb\nfi"]],
    ["a tab in a quote", "> ```\n>\tcmd\n> \tb\n> ```", ["\tcmd\n\tb"]],
    ["a tab in a list in a quote", "> - t\n>    ```\n>\ta\n>    b\n>    ```", ["\ta\nb"]],
    ["a quoted fence with an indent", "> ```\n>  a\n>   b\n> ```\n\n>   ```\n>    a\n>   b\n>   ```", [" a\n  b", " a\nb"]],
    ["a quote whose marks have a blank on some lines only", "> ```\n>a\n>  b\n> ```", ["a\n b"]],
    ["a quote that ends an open fence", "> ```\n> a\nb", ["a"]],
    ["a quote in a list", "- > ```\n  > a\n  >   b\n  > ```\n- c", ["a\n  b"]],
    ["the blank at the end of a command", "```\nprintf a\\ \n```", ["printf a\\ "]],
    ["Windows line ends", "- x\r\n  ```\r\n  a\r\n  b\r\n  ```\r\n", ["a\nb"]],
  ];
  it.each(cases)("%s", (_, text, expected) => {
    expect(codes(render(text))).toEqual(expected);
  });

  it("goes on after a fence in a step", () => {
    const root = render(cases[0][1]);
    expect(root.querySelectorAll("ol > li")).toHaveLength(2);
    expect(root.lastElementChild!.textContent).toBe("Done.");
    expect(render("- [ ] Clean:\n      ```\n      a\n      ```").querySelector("p")!.textContent).toBe("\u2610 Clean:");
  });

  it("shows a command on the line of the fence", () => {
    expect(langs(render("```ls -la /tmp\n```\n\n```bash cd /tmp/x\nrm -rf *\n```"))).toEqual(["ls -la /tmp", "bash cd /tmp/x"]);
  });

  it("reads tables with Windows line ends", () => {
    expect(render("|a|b|\r\n|-|-|\r\n|1|2|\r\n").querySelectorAll("td")).toHaveLength(2);
  });
});

describe("Markdown text", () => {
  it.each([
    ["**bold `code` x** *em* _em_ __b__ ~~old~~", "<strong>bold <code>code</code> x</strong> <em>em</em> <em>em</em> <strong>b</strong> <del>old</del>"],
    ["\\*a\\* &amp; &lt;b&gt; &#65; &unknown;", "*a* &amp; &lt;b&gt; A &amp;unknown;"],
    ["snake_case_name 2 * 3 * 4 C:\\Users", "snake_case_name 2 * 3 * 4 C:\\Users"],
    ["``a ` b`` ` c `", "<code>a ` b</code> <code>c</code>"],
    ["a[i] [x][y] [ ] [**b**]", "a[i] [x][y] [ ] [<strong>b</strong>]"],
    ["[ref]: https://example.com/a", "[ref]: https://example.com/a"],
  ])("%s", (text, expected) => {
    expect(html(text)).toBe(`<p>${expected}</p>`);
  });

  it("shows raw HTML as text and goes on with the Markdown in it", () => {
    const text = "<img src=x onerror=alert(1)>\n<details>\n**b** <br> <!-- c --> <?php ?>\n</details>\n\n<script>\nalert(1)\n</script>";
    const root = render(text);
    expect(root.querySelector("img, details, script, br")).toBeNull();
    expect(root.querySelector("strong")?.textContent).toBe("b");
    expect(root.textContent!.replaceAll("\n", "")).toBe(text.replaceAll("**", "").replaceAll("\n", ""));
  });

  it("links only to web addresses", () => {
    const links = (text: string) => [...render(text).querySelectorAll("a")].map((link) => [link.getAttribute("href"), link.textContent]);
    expect(links("[a **b**](https://example.com/x_(y)?a=1&amp;b=2 \"t\") [c](<https://example.com/a\\_b>)")).toEqual([
      ["https://example.com/x_(y)?a=1&b=2", "a b"],
      ["https://example.com/a_b", "c"],
    ]);
    expect(links("https://example.com/a. (www.example.com) <https://example.com/b> [https://example.com/c](https://example.com/d)")).toEqual([
      ["https://example.com/a", "https://example.com/a"],
      ["http://www.example.com/", "www.example.com"],
      ["https://example.com/b", "https://example.com/b"],
      ["https://example.com/d", "https://example.com/c"],
    ]);
    for (const text of ["[x](javascript:alert(1))", "[x](java&#115;cript:alert(1))", "[x](/etc/passwd)", "<javascript:alert(1)>", "me@example.com", "![x](data:image/png;base64,AA)"]) {
      expect(links(text)).toEqual([]);
      expect(view!.container.textContent).toBe(text);
    }
  });

  it("offers an image as a link and never loads it", () => {
    expect(html("![logo](https://example.com/a.png)")).toBe('<p>!<a href="https://example.com/a.png">logo</a></p>');
    expect(html("[![logo](https://example.com/a.png)](https://example.com/)")).toBe('<p><a href="https://example.com/">logo</a></p>');
  });

  it("ends a bare address before Chinese punctuation", () => {
    const root = render("**见 https://example.com/a**，或者 https://example.com/文档。然后");
    expect([...root.querySelectorAll("a")].map((link) => link.textContent)).toEqual(["https://example.com/a", "https://example.com/文档"]);
    expect(root.querySelector("strong")?.textContent).toBe("见 https://example.com/a");
    expect(root.textContent).toBe("见 https://example.com/a，或者 https://example.com/文档。然后");
  });
});

describe("bold beside Chinese, Japanese and Korean text", () => {
  // "[" and "]" stand for the marks that become bold.
  it.each([
    "[注意：]请重启服务",
    "[“稳定版”]是默认通道",
    "路径[/etc/nginx/]下",
    "请运行[`df -h`]查看",
    "使用[nginx]服务",
    "先[甲]再[乙：]后",
    "[注意：]nginx 已停止",
    "设置[（可选）]，然后[重启]。",
    "[1. 备份：]先备份",
    "执行[systemctl restart nginx.service]即可",
    "[注意：]これを実行します",
    "[「設定」]を開く",
    "[カタカナ！]テスト",
    "[주의:]다시 시작하세요",
    "파일[(선택)]을 여세요",
    "- [端口：]默认 22\n- [用户：]root",
    "| 项 | 值 |\n|---|---|\n| [端口：]默认 | 22 |",
    "𠮷[(a)]𠮷",
  ])("%s", (marked) => {
    const bold = [...marked.matchAll(/\[(.*?)\]/g)].map((match) => match[1].replaceAll("`", ""));
    const root = render(marked.replace(/[[\]]/g, "**"));
    expect([...root.querySelectorAll("strong")].map((strong) => strong.textContent)).toEqual(bold);
    expect(root.textContent).not.toContain("**");
  });

  it("combines with emphasis", () => {
    expect(html("请***注意：***重启")).toBe("<p>请<em><strong>注意：</strong></em>重启</p>");
  });

  it.each(["注意 ** 空格 ** 后", "删除*.log、*.txt文件", "价格 2 * 3，4 * 5", "没有**结束", "**没有结束：", "用`**：**`表示"])("leaves %s", (text) => {
    expect(render(text).querySelector("strong, em")).toBeNull();
    expect(view!.container.textContent).toBe(text.replaceAll("`", ""));
  });

  // Every short text, with the parser as it comes and with ours.
  it.each([["ordinary text", "*_a ."], ["Chinese letters without punctuation", "*中 "]])("changes nothing in %s", (_, alphabet) => {
    const plain = parser.configure(GFM);
    const different: string[] = [];
    let texts = [""];
    for (let length = 1; length <= 7; length++) {
      texts = texts.flatMap((text) => [...alphabet].map((char) => text + char));
      if (length > 6 && alphabet.length > 3) break;
      for (const text of texts) {
        if (plain.parse(text).toString() !== markdownParser.parse(text).toString()) different.push(text);
      }
    }
    expect(different).toEqual([]);
  });
});

describe("Markdown while it streams", () => {
  const pieces = [
    "Intro\n\n1. **One:**\n\n   ```sh\n   a\n\n   b\n   ```\n\n2. Two\n   - x\n     y\n\n   - z\n\nEnd\n",
    "a | b\n--|--\n1 | 2\n3 | 4\nafter\n\n| c |\n|---|\n",
    "Text\n---\nText\n===\n***\n> q\nlazy\n\n> r\n",
    "- a\n\n\n  b\n- c\n* d\n1) e\n2. f\n",
    "    code\n\n\n    more\ntext\n    lazy\n",
    "[a]: https://example.com\n\"title\"\n[b]: x\ntext\n",
    "```js\nx\n~~~\n```\n~~~\n```\n~~~\n<div>\n\n**b**\n</div>\n",
    "para\n# h\npara\n- l\npara\n\n## h2\n\n\n\n",
    "- ```\n  a\n b\n\n> ```\n> c\nd\n",
    "1. x\n   ```\n   a <<E\nb\nE\n   ```\n2. y\n      ```\n      c\n      ```\n",
    "Run:\n      ```bash\n      cd /tmp/x\n      ls\n      ```\nEnd\n\n      ```\n      a\n",
  ];

  // Neighbours in every order, because the start of one continues or ends the other.
  it.each(pieces)("draws the same as the whole text at once, after every piece that follows %j", (first) => {
    // Every pair starts with the lines of the first piece, whose whole text is the same each time.
    const whole = new Map<string, string>();
    for (const second of pieces) {
      const text = first + second;
      const grown = mount(createElement(Markdown, { text: "", streaming: true }));
      for (let end = text.indexOf("\n") + 1; end > 0; end = text.indexOf("\n", end) + 1) {
        const now = text.slice(0, end);
        if (!whole.has(now)) whole.set(now, render(now, true).outerHTML);
        act(() => grown.root.render(createElement(Markdown, { text: now, streaming: true })));
        expect(grown.container.innerHTML, JSON.stringify(now)).toBe(whole.get(now));
      }
      grown.unmount();
    }
  });

  it("draws finished blocks once", () => {
    const text = "# Title\n\nFirst\n\n";
    const grown = mount(createElement(Markdown, { text, streaming: true }));
    const paragraph = grown.container.querySelector(".nx-md-p")!;
    paragraph.setAttribute("data-kept", "");
    act(() => grown.root.render(createElement(Markdown, { text: `${text}Second\n\nThird`, streaming: true })));
    expect(grown.container.querySelector("[data-kept]")).toBe(paragraph);
    act(() => grown.root.render(createElement(Markdown, { text: "Another answer" })));
    expect(grown.container.textContent).toBe("Another answer");
    grown.unmount();
  });
});

describe("Markdown limits", () => {
  it("shows a long text plainly, says so and loses nothing", () => {
    const text = `# Title\n${"line **x**\n".repeat(20_000)}${"y".repeat(50_000)}`;
    const root = render(text);
    expect(root.querySelector("[role='note']")?.textContent).toBe("This text is too long to format, so it is shown as plain text.");
    expect(root.querySelector("strong")).toBeNull();
    const shown = [...root.querySelectorAll(".nx-md-plain")].map((piece) => piece.textContent).join("");
    expect(shown.replaceAll("\n", "")).toBe(text.replaceAll("\n", ""));
  });

  it("reads code with many blanks in time that grows with its length", () => {
    const code = `a${" ".repeat(190_000)}b`;
    const start = performance.now();
    expect(codes(render("```\n" + code + "\n```"))).toEqual([code]);
    // Quadratic reading takes more than ten seconds.
    expect(performance.now() - start).toBeLessThan(3000);
  });

  it("does not fill up the rows of a hostile table cell by cell", () => {
    const root = render(`${"|a".repeat(300)}|\n${"|-".repeat(300)}|\n${"|\n".repeat(1000)}`);
    expect(root.querySelectorAll("tbody tr")).toHaveLength(1000);
    expect(root.querySelectorAll("*").length).toBeLessThan(5000);
  });

  it.each([
    ["quotes", "> ".repeat(20_000) + "end"],
    ["lists", "- ".repeat(20_000) + "end"],
    ["emphasis", "*a **b ".repeat(700) + "end" + "** *".repeat(700)],
    ["links", "[".repeat(20_000) + "end" + "](https://example.com)".repeat(1000)],
  ])("draws hostile %s to a limited depth", (_, text) => {
    const root = render(text);
    let depth = 0;
    for (let level: Element[] = [root]; level.length > 0; level = level.flatMap((element) => [...element.children])) depth++;
    expect(depth).toBeLessThan(3 * MAX_DEPTH);
    expect(root.textContent).toContain("end");
  });
});
