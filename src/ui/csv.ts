/** A field in quotes (RFC 4180), which also tells an empty text from a missing value. */
export function csvQuoted(value: string): string {
  return `"${value.replace(/"/g, '""')}"`;
}

/** A field that is quoted only when its content needs it. */
export function csvField(value: string): string {
  return /[",\r\n]/.test(value) ? csvQuoted(value) : value;
}
