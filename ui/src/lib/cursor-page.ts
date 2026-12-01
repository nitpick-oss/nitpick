export type CursorPage<T> = { items: T[]; next: number }

/**
 * Reads one answer of a list the server pages by a cursor: the items under `field`
 * and `next`, the id to ask `before` for the page after this one, zero at the end.
 *
 * A list that is not a list, or a cursor that is not a number, is an error. An answer
 * with no cursor cannot be told from the last page, and reading it as the last would
 * show part of the list as if it were all.
 */
export function cursorPage<T>(field: string): (body: unknown) => CursorPage<T> {
  return (body) => {
    const b = (body ?? {}) as Record<string, unknown>
    const items = b[field]
    if (!Array.isArray(items) || typeof b.next !== 'number') {
      throw new Error(`the answer has no ${field} list and next cursor`)
    }
    return { items: items as T[], next: b.next }
  }
}
