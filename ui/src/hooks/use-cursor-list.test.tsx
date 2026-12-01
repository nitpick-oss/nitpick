import { act, renderHook, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useCursorList } from './use-cursor-list'

afterEach(() => vi.unstubAllGlobals())

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200 })
const page = (ids: number[], next: number) => json({ events: ids.map((id) => ({ id })), next })

describe('useCursorList', () => {
  it('loads the first page and says there is more while the server gives a cursor', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(page([3, 2], 2)))
    const { result } = renderHook(() => useCursorList<{ id: number }>('/v1/x', {}, 'events'))
    expect(result.current.loading).toBe(true)
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(result.current.items).toEqual([{ id: 3 }, { id: 2 }])
    expect(result.current.more).toBe(true)
  })

  it('asks for what comes before the last one seen, appends it, and stops at the end', async () => {
    const f = vi.fn().mockResolvedValueOnce(page([3, 2], 2)).mockResolvedValueOnce(page([1], 0))
    vi.stubGlobal('fetch', f)
    const { result } = renderHook(() => useCursorList<{ id: number }>('/v1/x', { actor: 'a' }, 'events'))
    await waitFor(() => expect(result.current.more).toBe(true))
    act(() => result.current.loadMore())
    await waitFor(() => expect(result.current.items).toHaveLength(3))
    expect(result.current.items.map((e) => e.id)).toEqual([3, 2, 1])
    expect(f.mock.calls[1][0]).toBe('/v1/x?actor=a&before=2')
    expect(result.current.more).toBe(false)
    // Rule 10: at the end, loadMore asks for nothing.
    act(() => result.current.loadMore())
    expect(f).toHaveBeenCalledTimes(2)
  })

  it('starts again from the top when the filter changes, and drops what it had', async () => {
    const f = vi.fn().mockResolvedValueOnce(page([3, 2], 2)).mockResolvedValueOnce(page([9], 0))
    vi.stubGlobal('fetch', f)
    const { result, rerender } = renderHook(({ actor }) => useCursorList<{ id: number }>('/v1/x', { actor }, 'events'), { initialProps: { actor: 'a' } })
    await waitFor(() => expect(result.current.items).toHaveLength(2))
    rerender({ actor: 'b' })
    await waitFor(() => expect(result.current.items).toEqual([{ id: 9 }]))
    expect(f.mock.calls[1][0]).toBe('/v1/x?actor=b')
  })

  it('does not append an older page that arrives after the filter changed', async () => {
    let late: (r: Response) => void = () => {}
    const f = vi
      .fn()
      .mockResolvedValueOnce(page([3, 2], 2))
      .mockImplementationOnce(() => new Promise<Response>((r) => (late = r)))
      .mockResolvedValueOnce(page([9], 0))
    vi.stubGlobal('fetch', f)
    const { result, rerender } = renderHook(({ actor }) => useCursorList<{ id: number }>('/v1/x', { actor }, 'events'), { initialProps: { actor: 'a' } })
    await waitFor(() => expect(result.current.more).toBe(true))
    act(() => result.current.loadMore())
    rerender({ actor: 'b' })
    await waitFor(() => expect(result.current.items).toEqual([{ id: 9 }]))
    await act(async () => late(page([1], 0)))
    expect(result.current.items).toEqual([{ id: 9 }])
  })

  it('keeps what it has and reports the error when a later page fails', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(page([3, 2], 2)).mockResolvedValueOnce(new Response('boom', { status: 500 })))
    const { result } = renderHook(() => useCursorList<{ id: number }>('/v1/x', {}, 'events'))
    await waitFor(() => expect(result.current.more).toBe(true))
    act(() => result.current.loadMore())
    await waitFor(() => expect(result.current.error).toBeDefined())
    expect(result.current.items).toHaveLength(2)
    expect(result.current.loading).toBe(false)
  })

  it('reloads from the top on request', async () => {
    const f = vi.fn().mockResolvedValueOnce(page([3], 0)).mockResolvedValueOnce(page([4, 3], 0))
    vi.stubGlobal('fetch', f)
    const { result } = renderHook(() => useCursorList<{ id: number }>('/v1/x', {}, 'events'))
    await waitFor(() => expect(result.current.items).toHaveLength(1))
    act(() => result.current.reload())
    await waitFor(() => expect(result.current.items).toHaveLength(2))
  })

  // A page that fails after the filter changed is about a list that is gone. It must
  // not put an error on the new one.
  it('does not show the error of a page that was asked for before the filter changed', async () => {
    let fail: (r: Response) => void = () => {}
    const f = vi
      .fn()
      .mockResolvedValueOnce(page([3, 2], 2))
      .mockImplementationOnce(() => new Promise<Response>((r) => (fail = r)))
      .mockResolvedValueOnce(page([9], 0))
    vi.stubGlobal('fetch', f)
    const { result, rerender } = renderHook(({ actor }) => useCursorList<{ id: number }>('/v1/x', { actor }, 'events'), { initialProps: { actor: 'a' } })
    await waitFor(() => expect(result.current.more).toBe(true))
    act(() => result.current.loadMore())
    rerender({ actor: 'b' })
    await waitFor(() => expect(result.current.items).toEqual([{ id: 9 }]))
    await act(async () => fail(new Response('boom', { status: 500 })))
    expect(result.current.error).toBeUndefined()
    expect(result.current.items).toEqual([{ id: 9 }])
  })

  // While the new filter's first page is awaited, the old rows must not stay on screen
  // as if they matched it.
  it('shows no rows from the old filter while the new one loads', async () => {
    let release: (r: Response) => void = () => {}
    const f = vi.fn().mockResolvedValueOnce(page([3, 2], 0)).mockImplementationOnce(() => new Promise<Response>((r) => (release = r)))
    vi.stubGlobal('fetch', f)
    const { result, rerender } = renderHook(({ actor }) => useCursorList<{ id: number }>('/v1/x', { actor }, 'events'), { initialProps: { actor: 'a' } })
    await waitFor(() => expect(result.current.items).toHaveLength(2))
    rerender({ actor: 'b' })
    await waitFor(() => expect(result.current.loading).toBe(true))
    expect(result.current.items).toEqual([])
    await act(async () => release(page([9], 0)))
    expect(result.current.items).toEqual([{ id: 9 }])
  })

  // An answer with no cursor cannot be told from the end of the list, and reading it as the
  // end would show part of the list as if it were all. It is an error instead.
  it('treats an answer with no cursor as a failure and not as the end of the list', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(json({ events: [{ id: 3 }] })))
    const { result } = renderHook(() => useCursorList<{ id: number }>('/v1/x', {}, 'events'))
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(result.current.error).toBeDefined()
    expect(result.current.items).toEqual([])
    expect(result.current.more).toBe(false)
  })

  it('treats a cursor that is not a number, and a list that is not a list, as failures', async () => {
    for (const body of [{ events: [{ id: 3 }], next: '2' }, { events: 'nope', next: 0 }, null]) {
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue(json(body)))
      const { result, unmount } = renderHook(() => useCursorList<{ id: number }>('/v1/x', {}, 'events'))
      await waitFor(() => expect(result.current.loading).toBe(false))
      expect(result.current.error, JSON.stringify(body)).toBeDefined()
      unmount()
    }
  })

  // Rule 10: a final page with a cursor of zero, and an empty list, are not failures.
  it('accepts an empty final page', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(page([], 0)))
    const { result } = renderHook(() => useCursorList<{ id: number }>('/v1/x', {}, 'events'))
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(result.current.error).toBeUndefined()
    expect(result.current.items).toEqual([])
  })

  // The second press lands before React has rendered the first one's loading state.
  it('asks for the next page once when loadMore is called twice before it renders', async () => {
    let release: (r: Response) => void = () => {}
    const f = vi.fn().mockResolvedValueOnce(page([3, 2], 2)).mockImplementationOnce(() => new Promise<Response>((r) => (release = r)))
    vi.stubGlobal('fetch', f)
    const { result } = renderHook(() => useCursorList<{ id: number }>('/v1/x', {}, 'events'))
    await waitFor(() => expect(result.current.more).toBe(true))
    act(() => {
      result.current.loadMore()
      result.current.loadMore()
    })
    expect(f).toHaveBeenCalledTimes(2) // the first page and one more, not two more
    await act(async () => release(page([1], 0)))
    expect(result.current.items.map((e) => e.id)).toEqual([3, 2, 1])
  })

  // A page asked for and not yet answered is cancelled when the list changes under it or
  // the page goes away, so it does not run on for nothing.
  it('cancels the request for the next page when the filter changes and when the page unmounts', async () => {
    const signals: (AbortSignal | undefined)[] = []
    const f = vi
      .fn()
      .mockResolvedValueOnce(page([3, 2], 2))
      .mockImplementationOnce((_: string, init: RequestInit) => {
        signals.push(init.signal ?? undefined)
        return new Promise<Response>(() => {})
      })
      .mockResolvedValueOnce(page([9], 2))
      .mockImplementationOnce((_: string, init: RequestInit) => {
        signals.push(init.signal ?? undefined)
        return new Promise<Response>(() => {})
      })
    vi.stubGlobal('fetch', f)
    const { result, rerender, unmount } = renderHook(({ actor }) => useCursorList<{ id: number }>('/v1/x', { actor }, 'events'), { initialProps: { actor: 'a' } })
    await waitFor(() => expect(result.current.more).toBe(true))
    act(() => result.current.loadMore())
    expect(signals[0]).toBeDefined()
    expect(signals[0]?.aborted).toBe(false)
    rerender({ actor: 'b' })
    expect(signals[0]?.aborted).toBe(true)
    await waitFor(() => expect(result.current.items).toEqual([{ id: 9 }]))
    act(() => result.current.loadMore())
    expect(signals[1]?.aborted).toBe(false)
    unmount()
    expect(signals[1]?.aborted).toBe(true)
  })

  // Once a page has arrived the next one may be asked for. A request that is never marked
  // finished would leave the list stuck after its second page.
  it('can load page after page, one at a time, until the end', async () => {
    const f = vi.fn().mockResolvedValueOnce(page([4, 3], 3)).mockResolvedValueOnce(page([2], 2)).mockResolvedValueOnce(page([1], 0))
    vi.stubGlobal('fetch', f)
    const { result } = renderHook(() => useCursorList<{ id: number }>('/v1/x', {}, 'events'))
    await waitFor(() => expect(result.current.more).toBe(true))
    act(() => result.current.loadMore())
    await waitFor(() => expect(result.current.items).toHaveLength(3))
    act(() => result.current.loadMore())
    await waitFor(() => expect(result.current.items).toHaveLength(4))
    expect(result.current.items.map((e) => e.id)).toEqual([4, 3, 2, 1])
    expect(result.current.more).toBe(false)
    expect(f.mock.calls.map((c) => c[0])).toEqual(['/v1/x', '/v1/x?before=3', '/v1/x?before=2'])
  })

  // The key goes a, b, a, so it is the same string again when the cancelled request's
  // rejection arrives. Comparing keys alone would take that rejection for one about the
  // current list and show an error while that list is still loading, for a list that
  // never failed.
  it('does not show the cancellation of a request as an error when the filter returns to the same value', async () => {
    let release: (r: Response) => void = () => {}
    const f = vi
      .fn()
      .mockResolvedValueOnce(page([3, 2], 2))
      .mockImplementationOnce(
        (_: string, init: RequestInit) =>
          new Promise<Response>((_resolve, reject) => {
            init.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
          }),
      )
      .mockResolvedValueOnce(page([9], 0))
      .mockImplementationOnce(() => new Promise<Response>((r) => (release = r)))
    vi.stubGlobal('fetch', f)
    const { result, rerender } = renderHook(({ actor }) => useCursorList<{ id: number }>('/v1/x', { actor }, 'events'), { initialProps: { actor: 'a' } })
    await waitFor(() => expect(result.current.more).toBe(true))
    act(() => result.current.loadMore())
    // Away and back before the cancelled request's rejection has been delivered. Each
    // rerender flushes its effects, and nothing yields between them, so the rejection is
    // still on its way when the key is the same again.
    rerender({ actor: 'b' })
    rerender({ actor: 'a' })
    await act(async () => {}) // let the cancelled request's rejection land
    expect(result.current.error).toBeUndefined()
    expect(result.current.loading).toBe(true) // the fresh list is still on its way
    await act(async () => release(page([3, 2], 0)))
    expect(result.current.items).toEqual([{ id: 3 }, { id: 2 }])
    expect(result.current.error).toBeUndefined()
  })

  // The same away-and-back, with a request that answers after all: the page it brings is
  // for a list that was thrown away, though the key now matches again.
  it('does not add a page to the list when the filter went away and came back before it arrived', async () => {
    let late: (r: Response) => void = () => {}
    const f = vi
      .fn()
      .mockResolvedValueOnce(page([3, 2], 2))
      .mockImplementationOnce(() => new Promise<Response>((r) => (late = r))) // ignores the cancel
      .mockResolvedValueOnce(page([9], 0))
      .mockResolvedValueOnce(page([3, 2], 0))
    vi.stubGlobal('fetch', f)
    const { result, rerender } = renderHook(({ actor }) => useCursorList<{ id: number }>('/v1/x', { actor }, 'events'), { initialProps: { actor: 'a' } })
    await waitFor(() => expect(result.current.more).toBe(true))
    act(() => result.current.loadMore())
    rerender({ actor: 'b' })
    rerender({ actor: 'a' })
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(result.current.items).toEqual([{ id: 3 }, { id: 2 }])
    await act(async () => late(page([1], 0)))
    expect(result.current.items).toEqual([{ id: 3 }, { id: 2 }])
  })
})
