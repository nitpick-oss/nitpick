import { useState } from 'react'

/**
 * Pages a list the server answered whole. The page is kept in range, since removing
 * the last row on the last page leaves the page the reader was on past the end, and a
 * new size starts again from the first page.
 */
export function useLocalPages<T>(all: T[], defaultSize = 20) {
  const [pageNo, setPageNo] = useState(1)
  const [pageSize, setPageSize] = useState(defaultSize)
  const pages = Math.max(1, Math.ceil(all.length / pageSize))
  const page = Math.min(pageNo, pages)
  // Commit the clamp. Held in state as the out-of-range number, the reader would see page 1
  // after the list shrank and be sent back to the old page the next time it grew.
  if (pageNo !== page) setPageNo(page)
  return {
    rows: all.slice((page - 1) * pageSize, page * pageSize),
    // Everything a Pagination takes, so a page spreads it on and keeps no paging state of its own.
    controls: {
      page,
      pageSize,
      pages,
      total: all.length,
      onPage: setPageNo,
      onPageSize: (n: number) => {
        setPageSize(n)
        setPageNo(1)
      },
    },
  }
}
