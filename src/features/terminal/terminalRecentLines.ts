import type { Terminal } from "@xterm/xterm";

/** Reads up to rows physical rows ending at the cursor line of the active buffer, joining wrapped rows into lines. */
export function terminalRecentLines(term: Pick<Terminal, "buffer">, rows: number): string[] {
  const buffer = term.buffer.active;
  const end = buffer.baseY + buffer.cursorY;
  const start = Math.max(0, end - rows + 1);
  const lines: string[] = [];
  for (let y = start; y <= end; y += 1) {
    const line = buffer.getLine(y);
    if (!line) continue;
    const text = line.translateToString(true);
    if (line.isWrapped && lines.length > 0) lines[lines.length - 1] += text;
    else lines.push(text);
  }
  return lines;
}
