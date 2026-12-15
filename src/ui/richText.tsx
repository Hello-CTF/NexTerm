import { Fragment, type ReactNode } from "react";

// rich fills {name} placeholders of translated text with elements, so a sentence that contains markup such as a
// <code> span stays one catalog entry and each language can put the markup where its word order needs it.
export function rich(text: string, nodes: Record<string, ReactNode>): ReactNode[] {
  return text.split(/\{(\w+)\}/).map((part, i) =>
    i % 2 === 1 ? <Fragment key={i}>{part in nodes ? nodes[part] : `{${part}}`}</Fragment> : part,
  );
}
