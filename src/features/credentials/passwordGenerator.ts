export type CharClass = "upper" | "lower" | "digits" | "symbols";

export const CHAR_CLASSES: readonly CharClass[] = ["upper", "lower", "digits", "symbols"];

// Symbols leave out quotes, backslash, backtick, space and "|", the characters
// most likely to break quoting when a password is pasted into a shell or config file.
export const CLASS_CHARS: Record<CharClass, string> = {
  upper: "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
  lower: "abcdefghijklmnopqrstuvwxyz",
  digits: "0123456789",
  symbols: "!#$%&()*+,-./:;<=>?@[]^_{}~",
};

export const AMBIGUOUS_CHARS = "Il1O0o";

export const MIN_PASSWORD_LENGTH = 8;
export const MAX_PASSWORD_LENGTH = 128;
export const DEFAULT_PASSWORD_LENGTH = 20;

const UINT32_RANGE = 2 ** 32;
// Bounds both rejection loops so a broken random source fails loudly instead of hanging.
const MAX_DRAWS = 10_000;

export interface PasswordOptions {
  length: number;
  classes: readonly CharClass[];
  excludeAmbiguous: boolean;
}

export const DEFAULT_PASSWORD_OPTIONS: PasswordOptions = {
  length: DEFAULT_PASSWORD_LENGTH,
  classes: CHAR_CLASSES,
  excludeAmbiguous: false,
};

/** Returns a uniformly distributed integer in [0, 2^32). */
export type RandomUint32 = () => number;

export const cryptoRandomUint32: RandomUint32 = () => {
  const buffer = new Uint32Array(1);
  crypto.getRandomValues(buffer);
  return buffer[0]!;
};

/** Largest exclusive bound below 2^32 that is a multiple of n; draws at or above it are rejected. */
export function rejectionLimit(n: number): number {
  return UINT32_RANGE - (UINT32_RANGE % n);
}

/** Unbiased integer in [0, n) by rejection sampling, never by a bare modulo. */
export function uniformInt(n: number, random: RandomUint32): number {
  if (!Number.isInteger(n) || n < 1 || n > UINT32_RANGE) throw new RangeError(`invalid range ${n}`);
  const limit = rejectionLimit(n);
  for (let draw = 0; draw < MAX_DRAWS; draw += 1) {
    const value = random();
    if (value < limit) return value % n;
  }
  throw new Error("random source did not produce an acceptable value");
}

export function clampPasswordLength(length: number): number {
  if (!Number.isFinite(length)) return DEFAULT_PASSWORD_LENGTH;
  return Math.min(MAX_PASSWORD_LENGTH, Math.max(MIN_PASSWORD_LENGTH, Math.round(length)));
}

/** The character set of every selected class, in class order, after the ambiguity filter. */
export function classAlphabets(options: Pick<PasswordOptions, "classes" | "excludeAmbiguous">): string[] {
  return CHAR_CLASSES.filter((cls) => options.classes.includes(cls)).map((cls) =>
    options.excludeAmbiguous
      ? [...CLASS_CHARS[cls]].filter((ch) => !AMBIGUOUS_CHARS.includes(ch)).join("")
      : CLASS_CHARS[cls],
  );
}

/**
 * Draws every character uniformly from the union of the selected classes and
 * redraws the whole candidate when a class is missing. The result is uniform
 * over all passwords that contain each selected class; seeding one character
 * per class and shuffling would not be.
 */
export function generatePassword(options: PasswordOptions, random: RandomUint32 = cryptoRandomUint32): string {
  const alphabets = classAlphabets(options).filter((set) => set.length > 0);
  if (alphabets.length === 0) throw new Error("no character class selected");
  const length = clampPasswordLength(options.length);
  const pool = alphabets.join("");
  for (let attempt = 0; attempt < MAX_DRAWS; attempt += 1) {
    let candidate = "";
    for (let i = 0; i < length; i += 1) candidate += pool[uniformInt(pool.length, random)];
    if (alphabets.every((set) => [...candidate].some((ch) => set.includes(ch)))) return candidate;
  }
  throw new Error("random source did not produce a password containing every class");
}

/**
 * Exact entropy in bits of the generator output: log2 of the number of
 * passwords of this length over the pool that contain every selected class,
 * counted by inclusion-exclusion over the classes.
 */
export function passwordEntropyBits(options: PasswordOptions): number {
  const sizes = classAlphabets(options)
    .map((set) => set.length)
    .filter((size) => size > 0);
  if (sizes.length === 0) return 0;
  const length = clampPasswordLength(options.length);
  const pool = sizes.reduce((sum, size) => sum + size, 0);
  let fraction = 0;
  for (let mask = 0; mask < 1 << sizes.length; mask += 1) {
    let missing = 0;
    let bits = 0;
    sizes.forEach((size, index) => {
      if (mask & (1 << index)) {
        missing += size;
        bits += 1;
      }
    });
    const term = ((pool - missing) / pool) ** length;
    fraction += bits % 2 === 0 ? term : -term;
  }
  return length * Math.log2(pool) + Math.log2(fraction);
}

export type PasswordStrength = "weak" | "fair" | "strong" | "very_strong";

export function passwordStrength(bits: number): PasswordStrength {
  if (bits < 50) return "weak";
  if (bits < 80) return "fair";
  if (bits < 112) return "strong";
  return "very_strong";
}
