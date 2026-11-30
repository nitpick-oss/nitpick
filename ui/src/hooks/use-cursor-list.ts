import { useCallback, useEffect, useRef, useState } from 'react'
import { getJSON, type Params } from '@/lib/api'

type State<T> = { items: T[]; next: number; loading: boolean; error?: unknown }

/**
 * A list the server pages by a cursor: each answer holds the items under `field` and
 * `next`, the id to ask `before` for the page after it, zero at the end. Changing the
 * path or the parameters starts again from the top. A page that was asked for before
 * that, and arrives after, is dropped and not added to a list it does not belong to.
 */
export function useCursorList<T>(path: string, params: Params, field: string) {
  const [state, setState] = useState<State<T>>({ items: [], next: 0, loading: true })
  const [tick, setTick] = useState(0)
  const key = JSON.stringify([path, params, field, tick])
  const latest = useRef(key)

  const read = (body: unknown) => {
    const b = body as Record<string, unknown>
    return { items: (b[field] as T[] | undefined) ?? [], next: typeof b.next === 'number' ? b.next : 0 }
  }

  useEffect(() => {
    latest.current = key
    const ctl = new AbortController()
    // Starting a request is the external synchronization this effect exists for.
    // oxlint-disable-next-line react/set-state-in-effect
    setState({ items: [], next: 0, loading: true })
    getJSON<unknown>(path, params, ctl.signal)
      .then((body) => latest.current === key && setState({ ...read(body), loading: false }))
      .catch((error) => {
        if (ctl.signal.aborted) return
        setState({ items: [], next: 0, loading: false, error })
      })
    return () => ctl.abort()
    // The key holds everything the request depends on.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])

  const loadMore = useCallback(() => {
    if (state.next === 0 || state.loading) return
    const mine = latest.current
    setState((s) => ({ ...s, loading: true, error: undefined }))
    getJSON<unknown>(path, { ...params, before: state.next })
      .then((body) => {
        if (latest.current !== mine) return
        const got = read(body)
        setState((s) => ({ items: [...s.items, ...got.items], next: got.next, loading: false }))
      })
      .catch((error) => {
        if (latest.current !== mine) return
        setState((s) => ({ ...s, loading: false, error }))
      })
    // read depends only on field, which is in the key.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [path, key, state.next, state.loading])

  return { items: state.items, more: state.next !== 0, loading: state.loading, error: state.error, loadMore, reload: () => setTick((t) => t + 1) }
}
