import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { MemoryRouter, useLocation, useNavigate } from 'react-router'
import { describe, expect, it } from 'vitest'
import { useCursorPager, useLocalCursorStore, useUrlCursorStore } from './use-cursor-pager'

const at = (path: string) => ({ children }: { children: ReactNode }) => <MemoryRouter initialEntries={[path]}>{children}</MemoryRouter>

function url(path = '/notary') {
  return renderHook(
    () => {
      const pager = useCursorPager(useUrlCursorStore(20))
      return { pager, search: useLocation().search }
    },
    { wrapper: at(path) },
  )
}

describe('useCursorPager, with its position in the address', () => {
  it('starts on the first page, with nothing before it', () => {
    const { result } = url()
    const c = result.current.pager.controls('abc', 20)
    expect(result.current.pager.page).toBe(1)
    expect(c).toMatchObject({ hasNext: true, canFirst: false, canPrevious: false, pageSize: 20 })
  })

  it('goes forward by the cursor it is given, and writes the page and cursor to the address', () => {
    const { result } = url()
    act(() => result.current.pager.controls('c2', 20).onNext())
    expect(result.current.search).toBe('?cursor=c2&page=2')
    expect(result.current.pager.page).toBe(2)
    expect(result.current.pager.controls('c3', 20)).toMatchObject({ canFirst: true, canPrevious: true })
  })

  it('goes back through the cursors it came by, to the first page last', () => {
    const { result } = url()
    act(() => result.current.pager.controls('c2', 20).onNext())
    act(() => result.current.pager.controls('c3', 20).onNext())
    expect(result.current.search).toBe('?cursor=c3&page=3')
    act(() => result.current.pager.controls('c4', 20).onPrevious())
    expect(result.current.search).toBe('?cursor=c2&page=2')
    act(() => result.current.pager.controls('c3', 20).onPrevious())
    expect(result.current.search).toBe('')
    expect(result.current.pager.page).toBe(1)
  })

  it('jumps to the first page from any page', () => {
    const { result } = url()
    act(() => result.current.pager.controls('c2', 20).onNext())
    act(() => result.current.pager.controls('c3', 20).onNext())
    act(() => result.current.pager.controls('c4', 20).onFirst())
    expect(result.current.search).toBe('')
  })

  // Rule 10: a page reached by a link has no remembered way back. Offering Previous
  // would send the reader to a page it cannot name.
  it('has no Previous for a page opened by a link, but still has First, and the page number the link carried', () => {
    const { result } = url('/notary?cursor=zzz&page=5')
    expect(result.current.pager.page).toBe(5)
    const c = result.current.pager.controls('next', 20)
    expect(c).toMatchObject({ canFirst: true, canPrevious: false })
    act(() => c.onPrevious())
    expect(result.current.search).toBe('?cursor=zzz&page=5') // it did nothing
  })

  // The page opened by a link has no record of how it was reached, but once the reader
  // goes forward from it, the way back to it is known: it is the cursor in the address.
  it('can go back to a page opened by a link after going forward from it', () => {
    const { result } = url('/notary?cursor=zzz&page=5')
    act(() => result.current.pager.controls('c6', 20).onNext())
    expect(result.current.search).toBe('?cursor=c6&page=6')
    expect(result.current.pager.controls(undefined, 20).canPrevious).toBe(true)
    act(() => result.current.pager.controls(undefined, 20).onPrevious())
    expect(result.current.search).toBe('?cursor=zzz&page=5') // the page the link opened
    expect(result.current.pager.controls('c6', 20).canPrevious).toBe(false) // and still no way back from it
  })

  it('has a Previous for page 2 of a link, since the page before it is the first', () => {
    const { result } = url('/notary?cursor=zzz&page=2')
    expect(result.current.pager.controls(undefined, 20).canPrevious).toBe(true)
    act(() => result.current.pager.controls(undefined, 20).onPrevious())
    expect(result.current.search).toBe('')
  })

  it('takes a cursor with no page as the second page, and a page with no cursor as the first', () => {
    expect(url('/notary?cursor=zzz').result.current.pager.page).toBe(2)
    expect(url('/notary?page=9').result.current.pager.page).toBe(1)
    expect(url('/notary?cursor=zzz&page=nonsense').result.current.pager.page).toBe(2)
  })

  it('cannot go forward at the end', () => {
    const { result } = url()
    const c = result.current.pager.controls(undefined, 3)
    expect(c.hasNext).toBe(false)
    act(() => c.onNext())
    expect(result.current.search).toBe('')
  })

  it('starts over when the size changes, since a cursor belongs to one size', () => {
    const { result } = url()
    act(() => result.current.pager.controls('c2', 20).onNext())
    act(() => result.current.pager.controls('c3', 20).onPageSize(50))
    expect(result.current.search).toBe('?page_size=50')
    expect(result.current.pager.page).toBe(1)
    expect(result.current.pager.pageSize).toBe(50)
  })

  it('falls back to the default for a size the selector does not offer, such as one typed into a link', () => {
    expect(url('/notary?page_size=37').result.current.pager.pageSize).toBe(20)
    expect(url('/notary?page_size=100').result.current.pager.pageSize).toBe(100)
  })

  // A cursor opens a page of one list. Under another filter the same page number opens
  // other rows, so what was learned under the first must not be offered under the second.
  it('has no way back that was learned under a different list, and finds it again on return', () => {
    const { result, rerender } = renderHook(({ key }) => ({ pager: useCursorPager(useUrlCursorStore(20), key), search: useLocation().search }), { wrapper: at('/notary'), initialProps: { key: 'a' } })
    act(() => result.current.pager.controls('a2', 20).onNext())
    act(() => result.current.pager.controls('a3', 20).onNext())
    expect(result.current.pager.controls(undefined, 20).canPrevious).toBe(true)

    rerender({ key: 'b' }) // the filter changed, and the address still names page 3
    expect(result.current.pager.controls(undefined, 20)).toMatchObject({ canPrevious: false, canFirst: true })

    rerender({ key: 'a' }) // back to the first list, as the browser's Back button does
    expect(result.current.pager.controls(undefined, 20).canPrevious).toBe(true)
    act(() => result.current.pager.controls(undefined, 20).onPrevious())
    expect(result.current.search).toBe('?cursor=a2&page=2')
  })

  // The size is part of what a cursor opens, so the browser going back across a size
  // change must use the cursors handed out at the size it returns to.
  it('uses the way back learned at the size it returns to, after the browser goes back across a size change', () => {
    const { result } = renderHook(() => ({ pager: useCursorPager(useUrlCursorStore(20)), search: useLocation().search, go: useNavigate() }), { wrapper: at('/notary?page_size=50') })
    act(() => result.current.pager.controls('c2', 50).onNext())
    act(() => result.current.pager.controls('c3', 50).onNext())
    act(() => result.current.pager.controls(undefined, 50).onPageSize(10))
    act(() => result.current.pager.controls('d2', 10).onNext())
    act(() => result.current.go(-2)) // past the size change, to page 3 at size 50
    expect(new URLSearchParams(result.current.search).get('page')).toBe('3')
    act(() => result.current.pager.controls(undefined, 50).onPrevious())
    const got = new URLSearchParams(result.current.search)
    expect([got.get('cursor'), got.get('page'), got.get('page_size')]).toEqual(['c2', '2', '50']) // c2, not the d2 of size 10
  })
})

describe('useCursorPager, with its position in the page', () => {
  it('moves the same way and writes nothing to the address', () => {
    const { result } = renderHook(() => ({ pager: useCursorPager(useLocalCursorStore(50)), search: useLocation().search }), { wrapper: at('/admin/audit') })
    expect(result.current.pager.pageSize).toBe(50)
    act(() => result.current.pager.controls('7', 50).onNext())
    expect(result.current.pager).toMatchObject({ cursor: '7', page: 2 })
    act(() => result.current.pager.controls('3', 50).onPrevious())
    expect(result.current.pager).toMatchObject({ cursor: '', page: 1 })
    expect(result.current.search).toBe('')
  })

  it('resets to the first page', () => {
    const { result } = renderHook(() => useCursorPager(useLocalCursorStore(50)))
    act(() => result.current.controls('7', 50).onNext())
    act(() => result.current.controls('3', 50).onNext())
    act(() => result.current.reset())
    expect(result.current).toMatchObject({ cursor: '', page: 1 })
  })
})
