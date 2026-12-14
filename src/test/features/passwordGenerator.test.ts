import { describe, expect, it } from "vitest";
import {
  AMBIGUOUS_CHARS,
  CHAR_CLASSES,
  CLASS_CHARS,
  DEFAULT_PASSWORD_OPTIONS,
  MAX_PASSWORD_LENGTH,
  MIN_PASSWORD_LENGTH,
  classAlphabets,
  generatePassword,
  passwordEntropyBits,
  passwordStrength,
  rejectionLimit,
  uniformInt,
  type RandomUint32,
} from "../../features/credentials/passwordGenerator";

/** Replays the given values, then a deterministic xorshift stream. */
function scriptedRandom(values: number[] = [], seed = 0x9e3779b9): RandomUint32 & { calls: () => number } {
  let index = 0;
  let state = seed >>> 0;
  const next = (() => {
    index += 1;
    if (index <= values.length) return values[index - 1]!;
    state ^= state << 13;
    state >>>= 0;
    state ^= state >>> 17;
    state ^= state << 5;
    state >>>= 0;
    return state;
  }) as RandomUint32 & { calls: () => number };
  next.calls = () => index;
  return next;
}

describe("uniformInt rejection sampling", () => {
  it("rejects draws at or above the largest multiple of n and accepts the value just below", () => {
    const n = 94;
    const limit = rejectionLimit(n);
    expect(limit % n).toBe(0);
    expect(2 ** 32 - limit).toBeLessThan(n);

    const random = scriptedRandom([0xffffffff, limit, limit - 1]);
    expect(uniformInt(n, random)).toBe((limit - 1) % n);
    expect(random.calls()).toBe(3);
  });

  it("accepts the first in-range draw without consuming more", () => {
    const random = scriptedRandom([7]);
    expect(uniformInt(5, random)).toBe(2);
    expect(random.calls()).toBe(1);
  });

  it("maps every accepted residue evenly for a small range", () => {
    const n = 3;
    const limit = rejectionLimit(n);
    const counts = [0, 0, 0];
    // One full period of residues just below the limit hits each value exactly once.
    for (let value = limit - 3 * n; value < limit; value += 1) {
      counts[uniformInt(n, scriptedRandom([value]))]! += 1;
    }
    expect(counts).toEqual([3, 3, 3]);
  });

  it("throws instead of hanging when the source never yields an acceptable value", () => {
    expect(() => uniformInt(94, () => 0xffffffff)).toThrow();
  });

  it("rejects invalid ranges", () => {
    expect(() => uniformInt(0, scriptedRandom())).toThrow(RangeError);
    expect(() => uniformInt(1.5, scriptedRandom())).toThrow(RangeError);
  });
});

describe("generatePassword", () => {
  it("produces the requested length and includes every selected class", () => {
    for (let seed = 1; seed <= 200; seed += 1) {
      const password = generatePassword(DEFAULT_PASSWORD_OPTIONS, scriptedRandom([], seed));
      expect(password).toHaveLength(20);
      for (const cls of CHAR_CLASSES) {
        expect([...password].some((ch) => CLASS_CHARS[cls].includes(ch))).toBe(true);
      }
    }
  });

  it("uses only characters from the selected classes", () => {
    const options = { length: 64, classes: ["lower", "digits"] as const, excludeAmbiguous: false };
    const allowed = CLASS_CHARS.lower + CLASS_CHARS.digits;
    for (let seed = 1; seed <= 50; seed += 1) {
      const password = generatePassword(options, scriptedRandom([], seed));
      expect([...password].every((ch) => allowed.includes(ch))).toBe(true);
      expect(/[a-z]/.test(password) && /[0-9]/.test(password)).toBe(true);
    }
  });

  it("never emits ambiguous characters when they are excluded", () => {
    const options = { ...DEFAULT_PASSWORD_OPTIONS, length: MAX_PASSWORD_LENGTH, excludeAmbiguous: true };
    for (let seed = 1; seed <= 50; seed += 1) {
      const password = generatePassword(options, scriptedRandom([], seed));
      expect([...password].some((ch) => AMBIGUOUS_CHARS.includes(ch))).toBe(false);
    }
  });

  it("never emits quotes, backslash, backtick, pipe or whitespace", () => {
    const password = generatePassword(
      { ...DEFAULT_PASSWORD_OPTIONS, length: MAX_PASSWORD_LENGTH },
      scriptedRandom([], 42),
    );
    expect(password).not.toMatch(/["'`\\|\s]/);
  });

  it("clamps the length to the supported range", () => {
    expect(generatePassword({ ...DEFAULT_PASSWORD_OPTIONS, length: 1 }, scriptedRandom())).toHaveLength(
      MIN_PASSWORD_LENGTH,
    );
    expect(generatePassword({ ...DEFAULT_PASSWORD_OPTIONS, length: 1000 }, scriptedRandom())).toHaveLength(
      MAX_PASSWORD_LENGTH,
    );
  });

  it("redraws the whole candidate when a selected class is missing", () => {
    const options = { length: 8, classes: ["upper", "digits"] as const, excludeAmbiguous: false };
    // Pool is A-Z then 0-9 (36 characters); index 0 is "A" and index 26 is "0".
    const allUpper = Array<number>(8).fill(0);
    const mixed = [26, ...Array<number>(7).fill(1)];
    const random = scriptedRandom([...allUpper, ...mixed]);
    expect(generatePassword(options, random)).toBe("0BBBBBBB");
    expect(random.calls()).toBe(16);
  });

  it("throws when no class is selected", () => {
    expect(() => generatePassword({ length: 20, classes: [], excludeAmbiguous: false }, scriptedRandom())).toThrow();
  });

  it("throws instead of hanging when the source cannot satisfy every class", () => {
    expect(() => generatePassword(DEFAULT_PASSWORD_OPTIONS, () => 0)).toThrow();
  });

  it("defaults to the platform CSPRNG", () => {
    const first = generatePassword(DEFAULT_PASSWORD_OPTIONS);
    expect(first).toHaveLength(20);
  });
});

describe("password entropy", () => {
  it("equals length times log2(pool) for a single class", () => {
    const bits = passwordEntropyBits({ length: 16, classes: ["digits"], excludeAmbiguous: false });
    expect(bits).toBeCloseTo(16 * Math.log2(10), 9);
  });

  it("matches an exact count of valid passwords for a small case", () => {
    // Length 8 over {A-Z, 0-9} containing both: 36^8 - 26^8 - 10^8 passwords.
    const bits = passwordEntropyBits({ length: 8, classes: ["upper", "digits"], excludeAmbiguous: false });
    expect(bits).toBeCloseTo(Math.log2(36 ** 8 - 26 ** 8 - 10 ** 8), 9);
  });

  it("stays below the unconstrained bound and accounts for excluded characters", () => {
    const pool = classAlphabets(DEFAULT_PASSWORD_OPTIONS).join("").length;
    const bits = passwordEntropyBits(DEFAULT_PASSWORD_OPTIONS);
    expect(bits).toBeLessThan(20 * Math.log2(pool));
    expect(bits).toBeGreaterThan(20 * Math.log2(pool) - 1);
    expect(passwordEntropyBits({ ...DEFAULT_PASSWORD_OPTIONS, excludeAmbiguous: true })).toBeLessThan(bits);
  });

  it("labels strength by entropy", () => {
    expect(passwordStrength(40)).toBe("weak");
    expect(passwordStrength(60)).toBe("fair");
    expect(passwordStrength(100)).toBe("strong");
    expect(passwordStrength(130)).toBe("very_strong");
  });
});
