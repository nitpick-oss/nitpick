import { act, renderHook } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { useLocalPages } from './use-local-pages'

const rows = (n: number) => Array.from({ length: n }, (_, i) => i + 1)

describe('useLocalPages', () => {
  it('gives the rows of the page and the counts a pager needs', () => {
    const { result } = renderHook(() => useLocalPages(rows(47), 20))
    expect(result.current.rows).toEqual(rows(20))
    expect(result.current.controls).toMatchObject({ page: 1, pageSize: 20, pages: 3, total: 47 })
    act(() => result.current.controls.onPage(3))
    expect(result.current.rows).toEqual([41, 42, 43, 44, 45, 46, 47])
  })

  // Rule 10: no rows is still one page. A pager that said "page 1 of 0" would claim a page that is not there.
  it('is one empty page for no rows', () => {
    const { result } = renderHook(() => useLocalPages(rows(0)))
    expect(result.current.rows).toEqual([])
    expect(result.current.controls).toMatchObject({ page: 1, pages: 1, total: 0 })
  })

  it('moves back to the last page that exists when the list shrinks under the page it was on', () => {
    const { result, rerender } = renderHook(({ n }) => useLocalPages(rows(n), 20), { initialProps: { n: 21 } })
    act(() => result.current.controls.onPage(2))
    expect(result.current.rows).toEqual([21])
    rerender({ n: 20 }) // the one row on page 2 was removed
    expect(result.current.controls).toMatchObject({ page: 1, pages: 1 })
    expect(result.current.rows).toEqual(rows(20))
  })

  it('stays where the clamp put it when the list grows again, and does not return to the page it left', () => {
    const { result, rerender } = renderHook(({ n }) => useLocalPages(rows(n), 20), { initialProps: { n: 21 } })
    act(() => result.current.controls.onPage(2))
    rerender({ n: 20 }) // page 2 is gone, and the reader is on page 1
    rerender({ n: 45 }) // and the list grows past two pages again
    expect(result.current.controls.page).toBe(1)
    expect(result.current.rows).toEqual(rows(20))
  })

  it('starts again from the first page when the size changes', () => {
    const { result } = renderHook(() => useLocalPages(rows(47), 20))
    act(() => result.current.controls.onPage(3))
    act(() => result.current.controls.onPageSize(10))
    expect(result.current.controls).toMatchObject({ page: 1, pageSize: 10, pages: 5 })
    expect(result.current.rows).toEqual(rows(10))
  })
})
