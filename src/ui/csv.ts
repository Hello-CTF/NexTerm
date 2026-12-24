// Spreadsheet apps evaluate cells that start with these characters as formulas.
const withoutFormula = (value: string) => (/^[=+\-@\t\r]/.test(value) ? `'${value}` : value);

const quote = (value: string) => `"${value.replace(/"/g, '""')}"`;

/** A field that is quoted only when its content needs it (RFC 4180). */
export function csvField(value: string): string {
  const safe = withoutFormula(value);
  return /[",\r\n]/.test(safe) ? quote(safe) : safe;
}

/**
 * A value of a table, always in quotes, which tells an empty text from a missing value. A plain signed number is no
 * formula and stays as it is.
 */
export function csvValue(value: string): string {
  return quote(/^[+-]?\d+(\.\d+)?(e[+-]?\d+)?$/i.test(value) ? value : withoutFormula(value));
}
