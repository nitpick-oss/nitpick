import { useMemo, useState } from 'react'
import type { CursorControls } from '@/components/data-table/pagination'
import { PAGE_SIZES } from '@/components/data-table/pagination'
import { useSearchState } from './use-search-state'

/** Where a list paged by a cursor is, and how to move it. */
export type CursorStore = {
  /** Opens the page on screen. Empty is the first page. */
  cursor: string
  /** One-based. A page with a cursor is never the first. */
  page: number
  pageSize: number
  go: (cursor: string, page: number) => void
  /** A cursor is a place in a list of one size, so changing the size starts over. */
  setPageSize: (n: number) => void
}

const sizeOf = (raw: unknown, fallback: number) => (PAGE_SIZES.includes(String(raw)) ? Number(raw) : fallback)

/** The position kept in the address, so it survives a reload and can be sent to a colleague. */
export function useUrlCursorStore(defaultSize: number): CursorStore {
  const defaults = useMemo(() => ({ page_size: String(defaultSize) }), [defaultSize])
  const { get, set } = useSearchState(defaults)
  const cursor = get('cursor')
  return {
    cursor,
    page: cursor ? Math.max(2, Math.floor(Number(get('page'))) || 2) : 1,
    pageSize: sizeOf(get('page_size'), defaultSize),
    go: (c, p) => set({ cursor: c, page: p > 1 ? String(p) : '' }, { keepPage: true }),
    setPageSize: (n) => set({ page_size: String(n), cursor: '' }),
  }
}

/** The position kept in the page, for a list whose filters are kept there too. */
export function useLocalCursorStore(defaultSize: number): CursorStore {
  const [at, setAt] = useState({ cursor: '', page: 1 })
  const [pageSize, setSize] = useState(defaultSize)
  return {
    ...at,
    pageSize,
    go: (cursor, page) => setAt({ cursor, page }),
    setPageSize: (n) => {
      setSize(n)
      setAt({ cursor: '', page: 1 })
    },
  }
}

/**
 * Turns a cursor list's position into the controls of a pager. The server gives a way
 * forward and nothing back, so the cursor that opened each page is remembered as the
 * reader goes, and Previous is offered only for a page whose cursor is known. A page
 * reached by a link has no such memory, so its own Previous is off while First still
 * works, until the reader goes forward from it and can come back.
 *
 * A cursor opens a page of one list at one size, so each is remembered under the list's
 * key and the size as well as the page. A filter or a new size then needs no clearing:
 * what was learned under the old ones is not found under the new, and is found again
 * when the reader comes back to them, as the browser's Back button does.
 */
export function useCursorPager(store: CursorStore, listKey = '') {
  const { cursor, page, pageSize, go, setPageSize } = store
  const [opened, setOpened] = useState<Record<string, string>>({})
  const at = (p: number) => `${listKey}\u0000${pageSize}\u0000${p}`

  const controls = (next: string | undefined, count: number): CursorControls => {
    const before = page === 2 ? '' : opened[at(page - 1)]
    return {
      page,
      pageSize,
      count,
      hasNext: Boolean(next),
      canFirst: page > 1,
      canPrevious: page > 1 && before !== undefined,
      onFirst: () => go('', 1),
      onPrevious: () => before !== undefined && go(before, page - 1),
      onNext: () => {
        if (!next) return
        // The page being left is remembered as well as the one reached. A page opened by a
        // link has no record of how it was reached, but its own cursor is in hand here, and
        // it is what Previous needs once the reader has gone forward from it.
        setOpened((o) => ({ ...o, [at(page)]: cursor, [at(page + 1)]: next }))
        go(next, page + 1)
      },
      onPageSize: setPageSize,
    }
  }

  return { cursor, page, pageSize, controls, reset: () => go('', 1) }
}
