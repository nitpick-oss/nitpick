import { useEffect, useRef, useState } from 'react'
import { getJSON, type Params } from '@/lib/api'

type State<T> = { data?: T; error?: unknown; loading: boolean }

/**
 * Fetches JSON for a path and parameters, and again when they change. The request
 * for parameters that are no longer current is cancelled, and the last answer stays
 * on screen while the next one loads so a table does not flash empty between pages.
 * A parse that throws makes the answer an error, so a body of the wrong shape is
 * reported and not read as if it were the one that was asked for.
 */
export function useApi<T>(path: string | null, params: Params = {}, parse?: (body: unknown) => T): State<T> & { reload: () => void } {
  const [state, setState] = useState<State<T>>({ loading: path !== null })
  const [tick, setTick] = useState(0)
  const key = JSON.stringify([path, params, tick])
  const latest = useRef(key)

  useEffect(() => {
    if (path === null) return
    latest.current = key
    const ctl = new AbortController()
    // Starting a request is the external synchronization this effect exists for.
    // oxlint-disable-next-line react/set-state-in-effect
    setState((s) => ({ ...s, loading: true, error: undefined }))
    getJSON<unknown>(path, params, ctl.signal)
      .then((body) => {
        const data = parse ? parse(body) : (body as T)
        return latest.current === key && setState({ data, loading: false })
      })
      .catch((error) => {
        if (ctl.signal.aborted) return
        setState((s) => ({ data: s.data, error, loading: false }))
      })
    return () => ctl.abort()
    // The key holds everything the request depends on.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])

  return { ...state, reload: () => setTick((t) => t + 1) }
}
