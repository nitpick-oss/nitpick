// The mock hub's API: a pure function from a request to the answer the real server
// would give, over the sample data in fixtures.ts. Nothing here touches the network
// or the clock except through createMock's argument, so tests can run it directly.
import type { Paged } from '../src/lib/api.ts'
import type { AdminOptions, AuditEvent, Binding, Bucket, DayPoint, Effective, MachineToken, WithheldFinding } from '../src/lib/types.ts'
import { adminOptions, build, severities } from './fixtures.ts'

export type Reply = { status: number; body: unknown }

const ok = (body: unknown): Reply => ({ status: 200, body })

/** Higher is worse, so a descending sort by severity puts the worst first. */
const weight = (severity: string) => severities.length - (severities.indexOf(severity) === -1 ? severities.length : severities.indexOf(severity))

const textOf = (row: object) =>
  Object.values(row)
    .filter((v) => typeof v === 'string')
    .join(' ')
    .toLowerCase()

/**
 * Folds daily points into weeks from Monday or into months, as the server does. A bucket that the
 * period cuts keeps the period's first day and counts only the days it holds.
 */
export function fold(days: DayPoint[], bucket: Bucket): DayPoint[] {
  if (bucket === 'day' || days.length === 0) return days
  const out: DayPoint[] = []
  const first = new Date(days[0].day).getTime()
  for (const d of days) {
    const at = new Date(d.day)
    const start = bucket === 'week' ? at.getTime() - ((at.getUTCDay() + 6) % 7) * 86_400_000 : Date.UTC(at.getUTCFullYear(), at.getUTCMonth(), 1)
    const key = new Date(Math.max(start, first)).toISOString().slice(0, 10)
    const last = out[out.length - 1]
    if (last && last.day === key) {
      last.through = d.through
      last.days += 1
      last.reviews += d.reviews
      last.tokens = (last.tokens ?? 0) + (d.tokens ?? 0)
      last.token_reviews = (last.token_reviews ?? 0) + (d.token_reviews ?? 0)
      last.lines = (last.lines ?? 0) + (d.lines ?? 0)
      last.scope_reviews = (last.scope_reviews ?? 0) + (d.scope_reviews ?? 0)
      last.findings += d.findings
      last.errors += d.errors
      for (const [k, v] of Object.entries(d.by_severity)) last.by_severity[k] = (last.by_severity[k] ?? 0) + v
    } else {
      out.push({ ...d, day: key, by_severity: { ...d.by_severity } })
    }
  }
  return out
}

/** The page the request names, with the counts the real list routes answer with. */
function paged<T>(rows: T[], q: URLSearchParams): Paged<T> {
  const size = Math.max(1, Number(q.get('page_size')) || 20)
  const pages = Math.max(1, Math.ceil(rows.length / size))
  const page = Math.max(1, Number(q.get('page')) || 1)
  return { items: rows.slice((page - 1) * size, page * size), total: rows.length, page, page_size: size, pages }
}

/**
 * Orders rows by the field the request names. A name that is not a field of the row
 * leaves the order alone, as the real server would reject it and the UI never sends one.
 */
function ordered<T extends object>(rows: T[], q: URLSearchParams): T[] {
  const key = q.get('sort')
  if (!key || !rows.length || !(key in rows[0])) return rows
  const value = (r: T) => {
    const v = (r as Record<string, unknown>)[key]
    return key === 'severity' || key === 'worst' ? weight(String(v)) : (v as string | number)
  }
  const dir = q.get('order') === 'asc' ? 1 : -1
  return [...rows].sort((a, b) => (value(a) < value(b) ? -1 : value(a) > value(b) ? 1 : 0) * dir)
}

const hasText = <T extends object>(rows: T[], q: URLSearchParams) => {
  const needle = (q.get('q') ?? '').trim().toLowerCase()
  return needle ? rows.filter((r) => textOf(r).includes(needle)) : rows
}
const inRepo = <T extends { repo: string }>(rows: T[], q: URLSearchParams) => (q.get('repo') ? rows.filter((r) => r.repo === q.get('repo')) : rows)

/** Rows at least as severe as the floor the request names. */
const atLeast = <T>(rows: T[], q: URLSearchParams, of: (r: T) => string) => {
  const floor = q.get('min_severity')
  return floor ? rows.filter((r) => weight(of(r)) >= weight(floor)) : rows
}

/**
 * Reads a request body as JSON. An empty body is null, as it is for a DELETE, and a body
 * that is not JSON is undefined, so the caller can refuse it as the real server would and
 * not hand a route an empty object that makes a broken request look like a valid one.
 */
export function parseBody(text: string): { body: unknown } | undefined {
  try {
    return { body: JSON.parse(text.trim() || 'null') }
  } catch {
    return undefined
  }
}

/**
 * The tag the server renders the session into, for the app to read from the page. The
 * value is escaped for a double-quoted attribute, so a name with an apostrophe, a quote
 * or an ampersand reaches the app whole, and does not end the attribute and leave a page
 * with no session that hides its own menu.
 */
export function sessionMeta(session: unknown): string {
  return metaTag('nitpick-session', JSON.stringify(session))
}

/** The tag that tells the app which forge to link to. The server renders it into the page beside the session. */
export function forgeMeta(forge: string): string {
  return metaTag('nitpick-forge', forge)
}

function metaTag(name: string, value: string): string {
  const escaped = value.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
  return `<meta name="${name}" content="${escaped}">`
}

/** The one sign-in the mock holds, so the approval page has something to show. */
const MOCK_DEVICE_CODE = 'BCDF-GHJK'

export function createMock(now = Date.now()) {
  const f = build(now)
  const bindings = [...f.bindings]
  let nextBinding = Math.max(...bindings.map((b) => b.id)) + 1
  const tokens = [...f.tokens]
  let nextToken = Math.max(...tokens.map((t) => t.id)) + 1
  let deviceDecided = false

  function answer(method: string, url: URL, body: unknown): Reply | undefined {
    const p = url.pathname
    const q = url.searchParams

    if (method === 'GET') {
      if (p === '/v1/insights/overview') {
        const asked = q.get('bucket') ?? 'day'
        if (asked !== 'day' && asked !== 'week' && asked !== 'month') return { status: 400, body: { error: 'bucket must be day, week or month' } }
        return ok({ ...f.overview, bucket: asked, series: fold(f.overview.series, asked) })
      }
      if (p === '/v1/insights/facets') return ok({ repos: f.repos, classes: f.classes, severities })
      if (p === '/v1/insights/hotspots') {
        const rows = atLeast(inRepo(hasText(f.hotspots, q), q), q, (r) => r.worst).filter((r) => !q.get('trend') || r.trend === q.get('trend'))
        return ok(paged(ordered(rows, q), q))
      }
      if (p === '/v1/insights/findings') {
        let rows = atLeast(inRepo(hasText(f.findings, q), q), q, (r) => r.severity)
        if (q.get('path')) rows = rows.filter((r) => r.path === q.get('path'))
        if (q.get('class')) rows = rows.filter((r) => r.class === q.get('class'))
        return ok(paged(ordered(rows, q), q))
      }
      if (p === '/v1/insights/repos') return ok(paged(ordered(hasText(f.repoRows, q), q), q))
      // Entries come only with one repository asked for, as the real route answers.
      if (p === '/v1/insights/learnings') {
        const one = !!q.get('repo')
        const rows = inRepo(hasText(f.learningRows, q), q).map((r) => (one ? r : { ...r, entries: undefined }))
        return ok(paged(ordered(rows, q), q))
      }
      if (p === '/v1/reviews') {
        const complete = q.get('complete')
        const rows = inRepo(hasText(f.reviews, q), q).filter((r) => !complete || String(r.complete) === complete)
        return ok(paged(ordered(rows, q), q))
      }
      // What a review dropped, a page at a time, as the real route answers: most severe first
      // unless asked otherwise, and what the client sent breaks a tie. A review that dropped
      // nothing is an empty page, and one that is not there is a 404.
      // What a review published, a page at a time, as the real route answers: most severe first
      // unless asked otherwise, with the position a finding arrived in breaking a tie. The count
      // of what matched and of what the review has are separate, so a filter that matches
      // nothing is not mistaken for a review with nothing.
      if (p.startsWith('/v1/reviews/') && p.endsWith('/findings')) {
        const id = decodeURIComponent(p.slice('/v1/reviews/'.length, -'/findings'.length))
        if (!f.reviews.some((r) => r.id === id)) return { status: 404, body: { error: `no review ${id}` } }
        const all = f.findingsOf(id)
        const severities = (q.get('severity') ?? '').split(',').filter(Boolean)
        const settled = q.get('settled')
        const needle = (q.get('q') ?? '').trim().toLowerCase()
        const path = (q.get('path') ?? '').toLowerCase()
        const rows = all.filter(
          (x) =>
            (!severities.length || severities.includes(x.severity)) &&
            (!q.get('class') || x.class === q.get('class')) &&
            (!path || x.path.toLowerCase().includes(path)) &&
            (!settled || (settled === 'true') === !x.unresolved) &&
            // The real route finds text in the path, the title and the rationale, and in no other field.
            (!needle || [x.path, x.title, x.rationale ?? ''].some((v) => v.toLowerCase().includes(needle))),
        )
        const sort = q.get('sort') ?? 'severity'
        const order = new URLSearchParams(q)
        order.set('sort', sort)
        if (!order.get('order')) order.set('order', sort === 'severity' ? 'desc' : 'asc')
        const classes = [...new Set(all.map((x) => x.class).filter(Boolean))].sort()
        return ok({ ...paged(ordered(rows, order), q), all: all.length, classes })
      }
      if (p.startsWith('/v1/reviews/') && p.endsWith('/withheld')) {
        const id = decodeURIComponent(p.slice('/v1/reviews/'.length, -'/withheld'.length))
        if (!f.reviews.some((r) => r.id === id)) return { status: 404, body: { error: `no review ${id}` } }
        const sort = q.get('sort') ?? 'severity'
        // The real route finds text in the path, the title and the check's name, and in no other field.
        const needle = (q.get('q') ?? '').trim().toLowerCase()
        const rows: WithheldFinding[] = f.withheldOf(id).filter((w) => !needle || [w.path, w.title, w.by].some((v) => v.toLowerCase().includes(needle)))
        const order = new URLSearchParams(q)
        order.set('sort', sort)
        if (!order.get('order')) order.set('order', sort === 'severity' ? 'desc' : 'asc')
        return ok(paged(ordered(rows, order), q))
      }
      if (p.startsWith('/v1/reviews/')) {
        const id = decodeURIComponent(p.slice('/v1/reviews/'.length))
        const row = f.reviews.find((r) => r.id === id)
        return row ? ok(f.reviewView(row)) : { status: 404, body: { error: `no review ${id}` } }
      }

      // Newest first. The cursor is the index of the first record of the next page, as the real one is opaque.
      if (p === '/v1/records/view') {
        const limit = Number(q.get('limit')) || 50
        const from = Number(q.get('cursor')) || 0
        const rows = f.records.filter((r) => (!q.get('model') || r.model === q.get('model')) && (!q.get('version') || r.tool === q.get('version')))
        return ok({ records: rows.slice(from, from + limit), next_cursor: from + limit < rows.length ? String(from + limit) : '' })
      }
      if (p.startsWith('/v1/records/view/')) {
        const hash = decodeURIComponent(p.slice('/v1/records/view/'.length))
        const row = f.records.find((r) => r.hash === hash)
        return row ? ok(f.recordView(row)) : { status: 404, body: { error: `no record ${hash}` } }
      }

      // One request waits, so the approval page can be tried by opening /ui/device?code=BCDF-GHJK.
      // Any other code is not one, as the real route answers.
      if (p === '/v1/device/pending') {
        const code = (q.get('user_code') ?? '').toUpperCase()
        if (code !== MOCK_DEVICE_CODE || deviceDecided) return { status: 404, body: { error: 'unknown_code' } }
        return ok({
          user_code: MOCK_DEVICE_CODE, client_name: 'nitpick login', hostname: 'laptop-01', token_days: 90,
          grants: [{ component: 'insights', role: 'write' }, { component: 'notary', role: 'provisional' }],
        })
      }

      if (p === '/v1/admin/bindings') return ok({ bindings })
      if (p === '/v1/admin/tokens') return ok({ tokens })
      if (p === '/v1/admin/settings') return ok({ settings: f.settings, unknown_stored: [] })
      if (p === '/v1/admin/options') return ok(adminOptions satisfies AdminOptions)
      if (p === '/v1/admin/effective') {
        const effective: Effective = { provider: q.get('provider') ?? '', subject: q.get('subject') ?? '', groups: q.getAll('group'), roles: ['insights'] }
        return ok(effective)
      }
      // Newest first. `before` is an id, and `next` is the id to ask `before` for the page after this one, zero at the end.
      if (p === '/v1/admin/audit') {
        const before = Number(q.get('before')) || Infinity
        const limit = Number(q.get('limit')) || 50
        const rows = f.audit.filter((e: AuditEvent) => e.id < before && (!q.get('actor') || e.actor === q.get('actor')) && (!q.get('action') || e.action === q.get('action')))
        const events = rows.slice(0, limit)
        return ok({ events, next: rows.length > limit ? events[events.length - 1].id : 0 })
      }
    }

    if (method === 'POST' && p === '/v1/device/decision') {
      const b = (body ?? {}) as { user_code?: string; approve?: boolean }
      if ((b.user_code ?? '').toUpperCase() !== MOCK_DEVICE_CODE) return { status: 404, body: { error: 'unknown_code' } }
      if (deviceDecided) return { status: 409, body: { error: 'already_decided' } }
      deviceDecided = true
      return ok({ status: b.approve ? 'approved' : 'denied' })
    }

    // One binding for each role the request names, as the real route makes them.
    if (method === 'POST' && p === '/v1/admin/bindings') {
      const b = (body ?? {}) as { provider?: string; kind?: Binding['kind']; selector?: string; roles?: string[]; deny?: boolean }
      for (const role of b.roles ?? []) {
        bindings.push({ id: nextBinding++, provider: b.provider ?? 'github', kind: b.kind ?? 'user', selector: b.selector ?? '', role, deny: Boolean(b.deny), created_by: 'Jordan', created_at: new Date(now).toISOString() })
      }
      return { status: 204, body: undefined }
    }
    // The secret is shown once, when the token is made, and the list keeps only the end of it.
    if (method === 'POST' && p === '/v1/admin/tokens') {
      const b = (body ?? {}) as { component?: string; name?: string; role?: string; expires_in_days?: number }
      const secret = `mock-secret-${nextToken}-${(b.name ?? 'token').replace(/\W+/g, '-')}`
      const days = Number(b.expires_in_days) || 0
      const token: MachineToken = {
        id: nextToken++, component: b.component ?? '', name: b.name ?? '', role: b.role ?? '', hint: secret.slice(-4), created_by: 'Jordan',
        created_at: new Date(now).toISOString(), expires_at: days > 0 ? new Date(now + days * 86_400_000).toISOString() : null, last_used_at: null,
      }
      tokens.push(token)
      return { status: 201, body: { token, secret } }
    }
    if (method === 'DELETE' && p.startsWith('/v1/admin/tokens/')) {
      const i = tokens.findIndex((x) => x.id === Number(p.slice('/v1/admin/tokens/'.length)))
      if (i < 0) return { status: 404, body: { error: 'no such token' } }
      tokens.splice(i, 1)
      return { status: 204, body: undefined }
    }
    if (method === 'DELETE' && p.startsWith('/v1/admin/bindings/')) {
      const i = bindings.findIndex((x) => x.id === Number(p.slice('/v1/admin/bindings/'.length)))
      if (i < 0) return { status: 404, body: { error: 'no such binding' } }
      bindings.splice(i, 1)
      return { status: 204, body: undefined }
    }
    return undefined
  }

  return { answer, fixtures: f }
}
