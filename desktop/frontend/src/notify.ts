// Which decisions are new since the last look, for notifications.

import type { PendingItem } from "./store";

export function pendingKey(p: PendingItem): string {
  return `${p.run}:${p.approval ? `a:${p.approval.id}` : `q:${p.question?.id ?? ""}`}`;
}

/** The items not in seen. */
export function newPending(items: PendingItem[], seen: Set<string>): PendingItem[] {
  return items.filter((p) => !seen.has(pendingKey(p)));
}
