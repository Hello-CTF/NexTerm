// A QR code encoder (ISO/IEC 18004) for short texts: error correction level M, versions 1 to 20, one segment in
// alphanumeric mode where the text allows it, else in byte mode (UTF-8). The text may be a secret, so no error of this
// file repeats it.

const MAX_VERSION = 20;
const ALPHANUMERIC = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ $%*+-./:";
// Level M, versions 1 to 20.
const ECC_PER_BLOCK = [10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26];
const BLOCKS = [1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16];
const FORMAT_LEVEL_M = 0;

const MASKS: ((x: number, y: number) => boolean)[] = [
  (x, y) => (x + y) % 2 === 0,
  (_x, y) => y % 2 === 0,
  (x) => x % 3 === 0,
  (x, y) => (x + y) % 3 === 0,
  (x, y) => (Math.floor(x / 3) + Math.floor(y / 2)) % 2 === 0,
  (x, y) => ((x * y) % 2) + ((x * y) % 3) === 0,
  (x, y) => (((x * y) % 2) + ((x * y) % 3)) % 2 === 0,
  (x, y) => (((x + y) % 2) + ((x * y) % 3)) % 2 === 0,
];

/** Rows of modules, true being dark; the quiet zone is not part of it. */
export type QrMatrix = boolean[][];

function alignmentPositions(version: number): number[] {
  if (version === 1) return [];
  const count = Math.floor(version / 7) + 2;
  const size = version * 4 + 17;
  const step = Math.ceil((size - 13) / (count * 2 - 2)) * 2;
  const positions = [6];
  for (let position = size - 7; positions.length < count; position -= step) positions.splice(1, 0, position);
  return positions;
}

/** Codewords of a version, data and error correction together. */
function totalCodewords(version: number): number {
  let modules = (16 * version + 128) * version + 64;
  if (version >= 2) {
    const count = Math.floor(version / 7) + 2;
    modules -= (25 * count - 10) * count - 55;
    if (version >= 7) modules -= 36;
  }
  return Math.floor(modules / 8);
}

function dataCodewords(version: number): number {
  return totalCodewords(version) - ECC_PER_BLOCK[version - 1] * BLOCKS[version - 1];
}

function pushBits(bits: number[], value: number, length: number): void {
  for (let i = length - 1; i >= 0; i -= 1) bits.push((value >>> i) & 1);
}

function encodeData(text: string): { version: number; codewords: number[] } {
  const alphanumeric = [...text].every((char) => ALPHANUMERIC.includes(char));
  const bytes = alphanumeric ? null : new TextEncoder().encode(text);
  const count = bytes ? bytes.length : text.length;
  const body: number[] = [];
  if (bytes) {
    for (const byte of bytes) pushBits(body, byte, 8);
  } else {
    for (let i = 0; i + 1 < text.length; i += 2) pushBits(body, ALPHANUMERIC.indexOf(text[i]) * 45 + ALPHANUMERIC.indexOf(text[i + 1]), 11);
    if (text.length % 2 === 1) pushBits(body, ALPHANUMERIC.indexOf(text[text.length - 1]), 6);
  }
  for (let version = 1; version <= MAX_VERSION; version += 1) {
    const countBits = version < 10 ? (bytes ? 8 : 9) : bytes ? 16 : 11;
    const capacity = dataCodewords(version) * 8;
    if (count >= 2 ** countBits || 4 + countBits + body.length > capacity) continue;
    const bits: number[] = [];
    pushBits(bits, bytes ? 4 : 2, 4);
    pushBits(bits, count, countBits);
    for (const bit of body) bits.push(bit);
    pushBits(bits, 0, Math.min(4, capacity - bits.length));
    while (bits.length % 8 !== 0) bits.push(0);
    const codewords: number[] = [];
    for (let i = 0; i < bits.length; i += 8) codewords.push(bits.slice(i, i + 8).reduce((byte, bit) => (byte << 1) | bit, 0));
    for (let pad = 0xec; codewords.length < capacity / 8; pad ^= 0xec ^ 0x11) codewords.push(pad);
    return { version, codewords };
  }
  throw new RangeError("the text is too long for a QR code");
}

function multiply(a: number, b: number): number {
  let product = 0;
  for (let i = 7; i >= 0; i -= 1) product = (product << 1) ^ ((product >>> 7) * 0x11d) ^ (((b >>> i) & 1) * a);
  return product;
}

function generator(degree: number): number[] {
  const result = [...new Array<number>(degree - 1).fill(0), 1];
  let root = 1;
  for (let i = 0; i < degree; i += 1) {
    for (let j = 0; j < degree; j += 1) result[j] = multiply(result[j], root) ^ (result[j + 1] ?? 0);
    root = multiply(root, 2);
  }
  return result;
}

function remainder(data: number[], divisor: number[]): number[] {
  const result = divisor.map(() => 0);
  for (const byte of data) {
    const factor = byte ^ (result.shift() ?? 0);
    result.push(0);
    divisor.forEach((coefficient, i) => (result[i] ^= multiply(coefficient, factor)));
  }
  return result;
}

/** Splits the data into blocks, adds the error correction and interleaves both. */
function interleave(version: number, data: number[]): number[] {
  const blockCount = BLOCKS[version - 1];
  const eccLength = ECC_PER_BLOCK[version - 1];
  const longBlocks = data.length % blockCount;
  const shortLength = Math.floor(data.length / blockCount);
  const divisor = generator(eccLength);
  const blocks: number[][] = [];
  for (let i = 0, offset = 0; i < blockCount; i += 1) {
    const length = shortLength + (i >= blockCount - longBlocks ? 1 : 0);
    blocks.push(data.slice(offset, offset + length));
    offset += length;
  }
  const corrections = blocks.map((block) => remainder(block, divisor));
  const result: number[] = [];
  for (let i = 0; i <= shortLength; i += 1) for (const block of blocks) if (i < block.length) result.push(block[i]);
  for (let i = 0; i < eccLength; i += 1) for (const correction of corrections) result.push(correction[i]);
  return result;
}

function penalty(modules: QrMatrix): number {
  const size = modules.length;
  let score = 0;
  let dark = 0;
  const line = (at: (i: number) => boolean) => {
    let run = 0;
    let bits = 0;
    for (let i = 0; i < size; i += 1) {
      const module = at(i);
      run = i > 0 && module === at(i - 1) ? run + 1 : 1;
      if (run === 5) score += 3;
      else if (run > 5) score += 1;
      // A finder-like pattern: 1:1:3:1:1 with four light modules on one side.
      bits = ((bits << 1) & 0x7ff) | (module ? 1 : 0);
      if (i >= 10 && (bits === 0x05d || bits === 0x5d0)) score += 40;
    }
  };
  for (let i = 0; i < size; i += 1) {
    line((x) => modules[i][x]);
    line((y) => modules[y][i]);
  }
  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      const module = modules[y][x];
      if (module) dark += 1;
      if (x > 0 && y > 0 && module === modules[y - 1][x] && module === modules[y][x - 1] && module === modules[y - 1][x - 1]) score += 3;
    }
  }
  return score + Math.floor(Math.abs(dark * 20 - size * size * 10) / (size * size)) * 10;
}

/** The QR code of the text. Throws a RangeError when it does not fit. */
export function encodeQr(text: string): QrMatrix {
  const { version, codewords } = encodeData(text);
  const size = version * 4 + 17;
  const modules: QrMatrix = Array.from({ length: size }, () => new Array<boolean>(size).fill(false));
  const reserved: QrMatrix = modules.map((row) => [...row]);
  const set = (x: number, y: number, dark: boolean) => {
    modules[y][x] = dark;
    reserved[y][x] = true;
  };
  const square = (centerX: number, centerY: number, radius: number, isDark: (distance: number) => boolean) => {
    for (let dy = -radius; dy <= radius; dy += 1) {
      for (let dx = -radius; dx <= radius; dx += 1) {
        const x = centerX + dx;
        const y = centerY + dy;
        if (x >= 0 && x < size && y >= 0 && y < size) set(x, y, isDark(Math.max(Math.abs(dx), Math.abs(dy))));
      }
    }
  };

  for (let i = 0; i < size; i += 1) {
    set(6, i, i % 2 === 0);
    set(i, 6, i % 2 === 0);
  }
  for (const [x, y] of [[3, 3], [size - 4, 3], [3, size - 4]]) square(x, y, 4, (distance) => distance !== 2 && distance !== 4);
  const positions = alignmentPositions(version);
  const last = positions.length - 1;
  positions.forEach((x, i) => positions.forEach((y, j) => {
    const finder = (i === 0 && j === 0) || (i === 0 && j === last) || (i === last && j === 0);
    if (!finder) square(x, y, 2, (distance) => distance !== 1);
  }));
  if (version >= 7) {
    let rest = version;
    for (let i = 0; i < 12; i += 1) rest = (rest << 1) ^ ((rest >>> 11) * 0x1f25);
    const bits = (version << 12) | rest;
    for (let i = 0; i < 18; i += 1) {
      const dark = ((bits >>> i) & 1) === 1;
      const a = size - 11 + (i % 3);
      const b = Math.floor(i / 3);
      set(a, b, dark);
      set(b, a, dark);
    }
  }
  const setFormat = (mask: number) => {
    const data = (FORMAT_LEVEL_M << 3) | mask;
    let rest = data;
    for (let i = 0; i < 10; i += 1) rest = (rest << 1) ^ ((rest >>> 9) * 0x537);
    const bits = ((data << 10) | rest) ^ 0x5412;
    const bit = (i: number) => ((bits >>> i) & 1) === 1;
    for (let i = 0; i <= 5; i += 1) set(8, i, bit(i));
    set(8, 7, bit(6));
    set(8, 8, bit(7));
    set(7, 8, bit(8));
    for (let i = 9; i < 15; i += 1) set(14 - i, 8, bit(i));
    for (let i = 0; i < 8; i += 1) set(size - 1 - i, 8, bit(i));
    for (let i = 8; i < 15; i += 1) set(8, size - 15 + i, bit(i));
    set(8, size - 8, true);
  };
  setFormat(0);

  const stream = interleave(version, codewords);
  let index = 0;
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5;
    const upward = ((right + 1) & 2) === 0;
    for (let step = 0; step < size; step += 1) {
      const y = upward ? size - 1 - step : step;
      for (const x of [right, right - 1]) {
        if (reserved[y][x] || index >= stream.length * 8) continue;
        modules[y][x] = ((stream[index >>> 3] >>> (7 - (index & 7))) & 1) === 1;
        index += 1;
      }
    }
  }

  const applyMask = (mask: number) => {
    for (let y = 0; y < size; y += 1) for (let x = 0; x < size; x += 1) if (!reserved[y][x] && MASKS[mask](x, y)) modules[y][x] = !modules[y][x];
  };
  let best = 0;
  let lowest = Infinity;
  for (let mask = 0; mask < MASKS.length; mask += 1) {
    applyMask(mask);
    setFormat(mask);
    const score = penalty(modules);
    if (score < lowest) {
      lowest = score;
      best = mask;
    }
    applyMask(mask);
  }
  applyMask(best);
  setFormat(best);
  return modules;
}
