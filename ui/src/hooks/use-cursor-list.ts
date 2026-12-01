import { useCallback, useEffect, useRef, useState } from 'react'
import { getJSON, type Params } from '@/lib/api'

type State<T> = { items: T[]; next: number; loading: boolean; error?: unknown }

/**
 * Reads one answer. A list that is not a list, or a cursor that is not a number, is an
 * error: an answer with no cursor cannot be told from the last page, and reading it as
 * the last would show part of the list as if it were all.
 */
function read<T>(body: unknown, field: string): { items: T[]; next: number } {
  const b = (body ?? {}) as Record<string, unknown>
  const items = b[field]
  if (!Array.isArray(items) || typeof b.next !== 'number') {
    throw new Error(`the answer has no ${field} list and next cursor`)
  }
  return { items: items as T[], next: b.next }
}

/**
 * A list the server pages by a cursor: each answer holds the items under `field` and
 * `next`, the id to ask `before` for the page after it, zero at the end. Changing the
 * path or the parameters starts again from the top. A page that was asked for before
 * that, and arrives after, is dropped and not added to a list it does not belong to, and
 * its request is cancelled, as it is when the page goes away.
 */
export function useCursorList<T>(path: string, params: Params, field: string) {
  const [state, setState] = useState<State<T>>({ items: [], next: 0, loading: true })
  const [tick, setTick] = useState(0)
  const key = JSON.stringify([path, params, field, tick])
  const latest = useRef(key)
  // The request for the next page, if one is out. Set at once, before the state catches
  // up, so two presses in a row ask once.
  const pending = useRef<AbortController | null>(null)

  useEffect(() => {
    latest.current = key
    const ctl = new AbortController()
    // Starting a request is the external synchronization this effect exists for.
    // oxlint-disable-next-line react/set-state-in-effect
    setState({ items: [], next: 0, loading: true })
    getJSON<unknown>(path, params, ctl.signal)
      .then((body) => latest.current === key && setState({ ...read<T>(body, field), loading: false }))
      .catch((error) => {
        if (ctl.signal.aborted) return
        setState({ items: [], next: 0, loading: false, error })
      })
    return () => {
      ctl.abort()
      pending.current?.abort()
      pending.current = null
    }
    // The key holds everything the request depends on.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])

  const loadMore = useCallback(() => {
    if (state.next === 0 || state.loading || pending.current) return
    const ctl = new AbortController()
    pending.current = ctl
    // Whether this request still belongs to the list on screen is whether it was
    // cancelled, not whether the key matches: a filter that goes away and comes back is
    // the same key again. Any change of key cancels the request in the effect's cleanup.
    const stale = () => ctl.signal.aborted
    setState((s) => ({ ...s, loading: true, error: undefined }))
    getJSON<unknown>(path, { ...params, before: state.next }, ctl.signal)
      .then((body) => {
        if (stale()) return
        const got = read<T>(body, field)
        setState((s) => ({ items: [...s.items, ...got.items], next: got.next, loading: false }))
      })
      .catch((error) => {
        if (stale()) return
        setState((s) => ({ ...s, loading: false, error }))
      })
      .finally(() => {
        if (pending.current === ctl) pending.current = null
      })
    // The key holds the path, parameters and field the request depends on.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, state.next, state.loading])

  return { items: state.items, more: state.next !== 0, loading: state.loading, error: state.error, loadMore, reload: () => setTick((t) => t + 1) }
}
