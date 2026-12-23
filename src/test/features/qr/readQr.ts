// Reads an undamaged QR code of level M, so tests can check what the interface draws. It shares nothing with the
// encoder: the block layout comes from the tables of ISO/IEC 18004, and the error correction is checked by its
// syndromes. ZXing read codes of every supported version when the encoder was written.

// version: [error correction codewords per block, [blocks, data codewords], ...]
const LAYOUT: Record<number, [number, ...[number, number][]]> = {
  1: [10, [1, 16]],
  2: [16, [1, 28]],
  5: [24, [2, 43]],
  6: [16, [4, 27]],
  7: [18, [4, 31]],
  8: [22, [2, 38], [2, 39]],
  10: [26, [4, 43], [1, 44]],
};
const ALIGNMENT: Record<number, number[]> = { 1: [], 2: [6, 18], 5: [6, 30], 6: [6, 34], 7: [6, 22, 38], 8: [6, 24, 42], 10: [6, 28, 50] };
const ALPHANUMERIC = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ $%*+-./:";

function isFunction(x: number, y: number, size: number, version: number): boolean {
  if (x === 6 || y === 6) return true;
  if ((x < 9 && y < 9) || (x >= size - 8 && y < 9) || (x < 9 && y >= size - 8)) return true;
  if (version >= 7 && ((x >= size - 11 && y < 6) || (y >= size - 11 && x < 6))) return true;
  const centers = ALIGNMENT[version];
  const last = centers.length - 1;
  return centers.some((cx, i) => centers.some((cy, j) => {
    if ((i === 0 && j === 0) || (i === 0 && j === last) || (i === last && j === 0)) return false;
    return Math.abs(cx - x) <= 2 && Math.abs(cy - y) <= 2;
  }));
}

function masked(mask: number, x: number, y: number): boolean {
  const p = x * y;
  return [
    (x + y) % 2, y % 2, x % 3, (x + y) % 3, ((x / 3 | 0) + (y / 2 | 0)) % 2, (p % 2) + (p % 3), ((p % 2) + (p % 3)) % 2, (((x + y) % 2) + (p % 3)) % 2,
  ][mask] === 0;
}

const EXP: number[] = [];
const LOG: number[] = [];
for (let i = 0, value = 1; i < 255; i += 1) {
  EXP[i] = value;
  LOG[value] = i;
  value = value < 128 ? value * 2 : (value * 2) ^ 0x11d;
}

function intact(block: number[], corrections: number): boolean {
  for (let power = 0; power < corrections; power += 1) {
    let sum = 0;
    for (const byte of block) sum = (sum === 0 ? 0 : EXP[(LOG[sum] + power) % 255]) ^ byte;
    if (sum !== 0) return false;
  }
  return true;
}

export function readQr(modules: boolean[][]): string {
  const size = modules.length;
  const version = (size - 17) / 4;
  const layout = LAYOUT[version];
  if (!layout) throw new Error(`no layout for version ${version}`);
  let format = 0;
  for (const [x, y] of [[0, 8], [1, 8], [2, 8], [3, 8], [4, 8]]) format = format * 2 + (modules[y][x] ? 1 : 0);
  format ^= 0b10101;
  if (format >> 3 !== 0) throw new Error("not level M");
  const mask = format & 7;

  const bits: number[] = [];
  let up = true;
  for (let right = size - 1; right > 0; right -= 2, up = !up) {
    if (right === 6) right -= 1;
    for (let i = 0; i < size; i += 1) {
      const y = up ? size - 1 - i : i;
      for (const x of [right, right - 1]) {
        if (!isFunction(x, y, size, version)) bits.push(modules[y][x] !== masked(mask, x, y) ? 1 : 0);
      }
    }
  }
  const [corrections, ...groups] = layout;
  const lengths = groups.flatMap(([count, length]) => new Array<number>(count).fill(length));
  const blocks: number[][] = lengths.map(() => []);
  const total = lengths.reduce((sum, length) => sum + length + corrections, 0);
  const stream = Array.from({ length: total }, (_, i) => parseInt(bits.slice(i * 8, i * 8 + 8).join(""), 2));
  let next = 0;
  for (let i = 0; i < Math.max(...lengths); i += 1) blocks.forEach((block, b) => i < lengths[b] && block.push(stream[next++]));
  for (let i = 0; i < corrections; i += 1) for (const block of blocks) block.push(stream[next++]);
  if (!blocks.every((block) => intact(block, corrections))) throw new Error("damaged");

  const data = blocks.flatMap((block, b) => block.slice(0, lengths[b])).map((byte) => byte.toString(2).padStart(8, "0")).join("");
  let at = 0;
  const take = (count: number) => parseInt(data.slice(at, (at += count)), 2);
  const mode = take(4);
  if (mode === 4) {
    const bytes = Array.from({ length: take(version < 10 ? 8 : 16) }, () => take(8));
    return new TextDecoder().decode(new Uint8Array(bytes));
  }
  if (mode !== 2) throw new Error(`mode ${mode}`);
  let left = take(version < 10 ? 9 : 11);
  let text = "";
  for (; left >= 2; left -= 2) {
    const pair = take(11);
    text += ALPHANUMERIC[Math.floor(pair / 45)] + ALPHANUMERIC[pair % 45];
  }
  return left === 1 ? text + ALPHANUMERIC[take(6)] : text;
}
