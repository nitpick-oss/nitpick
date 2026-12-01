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
})
