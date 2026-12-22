// A list several devices edit at once, stored as an account preference. The backend merges it entry by entry on every
// write and every sync round (internal/mergeset), so an edit sends only what it knows and drops nothing.

export interface MergedItem<V = undefined> {
  id: string;
  /** When the entry was last changed, in Unix milliseconds. */
  at: number;
  removed?: true;
  value?: V;
}

export interface MergedList<V = undefined> {
  items: MergedItem<V>[];
}

function wins<V>(a: MergedItem<V>, b: MergedItem<V>): boolean {
  if (a.at !== b.at) return a.at > b.at;
  if (!!a.removed !== !!b.removed) return !a.removed;
  return (JSON.stringify(a.value) ?? "") > (JSON.stringify(b.value) ?? "");
}

export function mergeLists<V>(...lists: MergedList<V>[]): MergedList<V> {
  const byId = new Map<string, MergedItem<V>>();
  for (const list of lists) {
    for (const item of list.items) {
      const held = byId.get(item.id);
      if (!held || wins(item, held)) byId.set(item.id, item);
    }
  }
  return { items: [...byId.values()].sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)) };
}

/** Reads a stored list; legacy turns an entry of the plain array earlier versions kept on the device into an item. */
export function parseMergedList<V>(
  raw: unknown,
  value: (raw: unknown) => V | null,
  legacy: (entry: unknown) => { id: string; value?: V } | null,
): MergedList<V> | null {
  const items: MergedItem<V>[] = [];
  if (Array.isArray(raw)) {
    for (const entry of raw) {
      const item = legacy(entry);
      if (item) items.push({ id: item.id, at: 1, ...(item.value === undefined ? {} : { value: item.value }) });
    }
    return mergeLists({ items });
  }
  const list = (raw as { items?: unknown } | null)?.items;
  if (!Array.isArray(list)) return null;
  for (const entry of list as unknown[]) {
    const item = entry as { id?: unknown; at?: unknown; removed?: unknown; value?: unknown } | null;
    if (!item || typeof item.id !== "string" || item.id === "" || typeof item.at !== "number") continue;
    if (item.removed === true) {
      items.push({ id: item.id, at: item.at, removed: true });
      continue;
    }
    const parsed = value(item.value);
    if (parsed === null) continue;
    items.push({ id: item.id, at: item.at, ...(parsed === undefined ? {} : { value: parsed }) });
  }
  return mergeLists({ items });
}

/** Returns the list with one entry changed or removed now, always later than the entry it replaces. */
export function editList<V>(list: MergedList<V>, id: string, change: { removed: true } | { value?: V }): MergedList<V> {
  const held = list.items.find((item) => item.id === id);
  return mergeLists(list, { items: [{ id, at: Math.max(Date.now(), (held?.at ?? 0) + 1), ...change }] });
}

export function liveItems<V>(list: MergedList<V>): MergedItem<V>[] {
  return list.items.filter((item) => !item.removed);
}
