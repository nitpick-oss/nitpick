import { providerOriginChanged } from '../src/lib/provider-origin.ts'
// The mock hub's API: a pure function from a request to the answer the real server
// would give, over the sample data in fixtures.ts. Nothing here touches the network
// or the clock except through createMock's argument, so tests can run it directly.
import type { Paged } from '../src/lib/api.ts'
import type { AdminOptions, AuditEvent, Binding, Bucket, DayPoint, Effective, GatewayBudget, GatewayModel, GatewayProvider, GatewayRaise, LocalUser, MachineToken, UserInvite, WithheldFinding } from '../src/lib/types.ts'
import { adminOptions, build, buildGateway, gatewayListing, gatewayOptions, severities } from './fixtures.ts'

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

const GW_WINDOWS = ['hour', 'day', 'week', 'month']
const MAX_USD = 10_000_000

/**
 * The server's rule for the slot a budget or a raise belongs to: a scope, who it is for, and a window.
 * Written once and used by both routes, because a mock that is looser on one than on the other lets a page
 * pass here and be refused by the real server.
 */
function slotProblem(scope: string, subject: string, window: string): string | undefined {
  if (!GW_WINDOWS.includes(window)) return 'the window must be one of hour, day, week or month'
  if (scope === 'server' || scope === 'default') return subject ? `a ${scope} budget is not for one person` : undefined
  if (scope === 'person') {
    if (!subject || subject.length > 200 || subject.trim() !== subject || [...subject].some((c) => c < ' ')) return 'a person is named by 1 to 200 characters with no space at either end'
    return undefined
  }
  return 'the scope must be server, person or default'
}

/** The server's rule for any amount of money it is given, before the rule of what the amount is for. */
function amountProblem(v: number): string | undefined {
  if (!Number.isFinite(v) || v < 0) return 'an amount must be zero or more dollars'
  if (v > MAX_USD) return 'an amount over $' + MAX_USD + ' is a mistake'
  return undefined
}

/** The server's rule for the amount and the end of a raise, which a raise and the approval of a request share. */
function raiseTermsProblem(add: number | null, ends: number, now: number): string | undefined {
  if (add === null || add <= 0) return 'a raise must be more than $0 and at most $10000000'
  if (!Number.isFinite(ends) || ends <= now) return 'a raise must end in the future'
  if (ends > now + 366 * 86_400_000) return 'a raise may last at most 366 days; set the limit on the budget for longer'
  return undefined
}

/** The server's rule for the name a provider knows a model by, which a new model and an update share. */
function upstreamProblem(v: string): string | undefined {
  const t = v.trim()
  if (t.length < 1 || t.length > 200 || [...t].some((c) => c < ' ' || c === '\u007f')) return 'the upstream model must be 1 to 200 printable characters'
  return undefined
}

const GW_KINDS = ['openai', 'openrouter', 'deepseek', 'groq', 'togetherai', 'fireworks', 'mistral', 'cerebras', 'perplexity', 'zai', 'ollama', 'custom']
const BASE_URL_SENTENCE = 'the base URL must be an https address such as https://api.example.com/v1'
const INTERNAL_SUFFIXES = ['.localhost', '.local', '.internal', '.lan', '.home.arpa', '.svc', '.cluster.local']

/** True for an address a public provider never has: loopback, private, link-local, shared, unspecified or multicast. */
function privateAddress(host: string): boolean {
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host)
  if (v4) {
    const [a, b] = [Number(v4[1]), Number(v4[2])]
    return a === 0 || a === 10 || a === 127 || (a === 169 && b === 254) || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168) || (a === 100 && b >= 64 && b <= 127) || a >= 224
  }
  if (!host.includes(':')) return false
  const mapped = /^::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(host)
  if (mapped) {
    const [hi, lo] = [parseInt(mapped[1], 16), parseInt(mapped[2], 16)]
    return privateAddress([hi >> 8, hi & 255, lo >> 8, lo & 255].join('.'))
  }
  return host === '::' || host === '::1' || /^f[cd]/.test(host) || /^fe[89ab]/.test(host) || host.startsWith('ff')
}

/** The server's rule for a provider's base URL: https and a public host, unless the provider is marked private. */
function baseURLProblem(raw: string, allowPrivate: boolean): string | undefined {
  const text = raw.trim()
  let u: URL
  try {
    u = new URL(text)
  } catch {
    return BASE_URL_SENTENCE
  }
  if (!u.host || /\s/.test(text)) return BASE_URL_SENTENCE
  if (u.username || u.password) return 'the base URL must not carry a user name or password; the key is kept separately'
  if (u.search || u.hash) return 'the base URL must not have a query or a fragment'
  if (u.protocol !== 'https:' && u.protocol !== 'http:') return BASE_URL_SENTENCE
  if (allowPrivate) return undefined
  if (u.protocol !== 'https:') return 'a provider that is not marked private must use https'
  const host = u.hostname.toLowerCase().replace(/^\[|\]$/g, '')
  if (host === 'localhost') return host + ' is this machine: mark the provider private to use it'
  if (INTERNAL_SUFFIXES.some((suffix) => host.endsWith(suffix))) return host + ' is an internal name: mark the provider private to use it'
  if (privateAddress(host)) return host + ' is a private address: mark the provider private to use it'
  return undefined
}

/** The server's rule for the name, the kind and the address of a provider, in the order it judges them. */
function providerProblem(name: string, kind: string, baseURL: string, allowPrivate: boolean): string | undefined {
  if (!/^[a-z0-9][a-z0-9-]{0,62}$/.test(name)) return 'the name must be lower-case letters, digits and hyphens, and start with a letter or digit, up to 63 characters'
  if (!GW_KINDS.includes(kind)) return 'the kind must be one of [' + GW_KINDS.join(' ') + ']'
  return baseURLProblem(baseURL, allowPrivate)
}

/** The server's rule for the name callers use for a model. */
function aliasProblem(alias: string): string | undefined {
  return /^[a-z0-9][a-z0-9._:/@+-]{0,199}$/.test(alias) ? undefined : 'the alias must be lower-case letters, digits and . _ : / @ + -, up to 200 characters'
}

/** The server's rule for the longest answer a model may give, when one is given. */
function ceilingProblem(v: unknown): string | undefined {
  if (v === undefined || v === null) return undefined
  return typeof v === 'number' && Number.isInteger(v) && v >= 1 && v <= 10_000_000 ? undefined : 'max_output_tokens must be from 1 to 10000000'
}

/** The server's rule for an API key it is given, as the first sentence it would answer with, or undefined. */
function keyProblem(key: string): string | undefined {
  if (key.length < 8 || key.length > 2048) return 'the API key must be 8 to 2048 characters'
  if (key.toLowerCase().startsWith('bearer ')) return 'give the key itself, without the word Bearer'
  if ([...key].some((c) => c > '\u007f' || c <= ' ')) return 'the API key must be printable characters with no spaces'
  return undefined
}

export function createMock(now = Date.now()) {
  const f = build(now)
  const bindings = [...f.bindings]
  let nextBinding = Math.max(...bindings.map((b) => b.id)) + 1
  const tokens = [...f.tokens]
  let nextToken = Math.max(...tokens.map((t) => t.id)) + 1
  const localUsers: LocalUser[] = [
    { id: 0, username: 'root', email: '', source: 'file', active: true, revocation_gen: 0, created_by: '', created_at: new Date(now).toISOString(), updated_at: new Date(now).toISOString(), last_login_at: null },
    { id: 1, username: 'jordan', email: 'jordan@example.com', source: 'database', active: true, revocation_gen: 0, created_by: 'password:root', created_at: new Date(now - 86_400_000).toISOString(), updated_at: new Date(now - 86_400_000).toISOString(), last_login_at: new Date(now - 3600_000).toISOString() },
  ]
  const invites: UserInvite[] = [
    { id: 1, hint: 'a1b2', username: '', email: 'teammate@example.com', roles: ['insights'], note: 'platform', created_by: 'password:root', created_at: new Date(now - 3600_000).toISOString(), expires_at: new Date(now + 6 * 86_400_000).toISOString(), used_at: null, used_by: '', status: 'pending' },
  ]
  let nextInvite = 2
  let deviceDecided = false
  const gw = buildGateway(now)
  let nextGW = 100
  const bad = (error: string): Reply => ({ status: 400, body: { error } })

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
      if (p === '/v1/insights/auto-learnings') {
        return ok({ items: [] })
      }
      if (p === '/v1/insights/packages') {
        return ok({ items: [], total: 0, page: 1, page_size: 25, pages: 1, ecosystems: [], repos: [] })
      }
      if (p === '/v1/insights/vulnerabilities') {
        return ok({ items: [], total: 0, page: 1, page_size: 25, pages: 1, by_severity: {}, repos: [] })
      }
      if (p === '/v1/insights/rules') return ok({ items: [] })
      if (p === '/v1/insights/relationships') return ok({ nodes: [], edges: [] })
      if (p === '/v1/insights/mcp') {
        return ok({
          endpoint: '/mcp',
          extension: 'io.modelcontextprotocol/skills',
          instructions: 'Findings that nitpick reviews reported, by repository and file.',
          tools: [
            { name: 'get_overview', title: 'Overview of a window', description: 'Counts of reviews, findings and repositories in a window, how many reviews did not finish, and a per-day series.', read_only: true, idempotent: false, requires_write: false },
            { name: 'list_hotspots', title: 'Files where findings cluster', description: 'Files ranked by how many findings, how severe and how recent, with trend and cursor pagination.', read_only: true, idempotent: false, requires_write: false },
            { name: 'list_findings', title: 'Findings from reviews', description: 'Findings from reviews, newest first, filtered by path, class or min_severity with cursor pagination.', read_only: true, idempotent: false, requires_write: false },
            { name: 'get_review', title: 'One review', description: 'One review with all its findings, and why it did not finish if it did not.', read_only: true, idempotent: false, requires_write: false },
            { name: 'submit_review', title: 'Report a review that ran', description: 'Report a review that ran, as `nitpick review -format json` printed it. Idempotent per review.', read_only: false, idempotent: true, requires_write: true },
          ],
          skills: [
            { name: 'find-hotspots', uri: 'skill://find-hotspots/SKILL.md', description: 'Find where bugs keep appearing in a repository and read the findings behind them.', requires_write: false, resources: ['skill://find-hotspots/SKILL.md'] },
            { name: 'report-review', uri: 'skill://report-review/SKILL.md', description: 'Report a nitpick review that already ran to the insights hub with submit_review.', requires_write: true, resources: ['skill://report-review/SKILL.md'] },
          ],
        })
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
      if (p === '/v1/admin/users') return ok({ users: localUsers, local_enabled: true })
      if (p === '/v1/admin/invites') return ok({ invites })
      if (p === '/v1/admin/tokens') return ok({ tokens })
      if (p === '/v1/admin/settings') return ok({ settings: f.settings, unknown_stored: [] })
      if (p === '/v1/admin/notifications/targets') {
        return ok({
          targets: [],
          formats: ['webhook', 'slack', 'discord', 'teams'],
          events: ['review.high_risk', 'review.incomplete', 'review.critical_vulnerability', 'gateway.spend_cap'],
          has_sealer: true,
        })
      }
      if (p === '/v1/admin/notifications/deliveries') return ok({ deliveries: [] })
      if (p === '/v1/admin/system') {
        return ok({
          version: '3.7.0', commit: '9de9f72c1a4b8e7d6f5a4b3c2d1e0f9a8b7c6d5e', go_version: 'go1.27.0', platform: 'linux/amd64', stamped: true,
          components: ['access', 'device', 'gateway', 'insights', 'notary'], providers: ['github'], database: 'postgres',
          started: new Date(now - 3 * 3600_000).toISOString(), uptime_seconds: 3 * 3600,
          limits: { read_header: '10s', read: '2m0s', write: '2m0s', idle: '1m0s' },
        })
      }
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


    // The gateway's administrator routes. The mock answers a bad body with the sentence the server gives,
    // and never sends a key back, because a page that depended on either would otherwise pass here and fail there.
    if (p.startsWith('/v1/gateway/admin/')) {
      const rest = p.slice('/v1/gateway/admin/'.length)
      const [what, idText, action] = rest.split('/')
      const id = Number(idText)
      const b = (body ?? {}) as Record<string, unknown>
      const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : null)
      // What a model's price is and whether it can be called both follow from the model and its provider, so they
      // are worked out again whenever either changes.
      const priced = (m: GatewayModel) => {
        m.effective = m.price ? { source: 'admin', card: m.price } : m.catalog ? { source: 'catalog', card: m.catalog } : { source: 'none', card: null }
        m.callable = m.enabled && m.provider_enabled && m.effective.card !== null
      }

      if (method === 'GET') {
        if (what === 'options') return ok(gatewayOptions)
        if (what === 'providers' && action === 'models') {
          const prov = gw.providers.find((x) => x.id === id)
          if (!prov) return { status: 404, body: { error: 'there is no such provider' } }
          return ok(gatewayListing(prov.kind, new Set(gw.models.filter((m) => m.provider_id === prov.id).map((m) => m.upstream_model))))
        }
        if (what === 'providers') return ok({ providers: gw.providers })
        if (what === 'models') return ok({ models: gw.models, catalog_version: gatewayOptions.catalog_version })
        if (what === 'budgets') return ok({ budgets: gw.budgets, windows: GW_WINDOWS })
        if (what === 'raises') return ok({ raises: q.get('all') === '1' ? gw.raises : gw.raises.filter((r) => r.active) })
        if (what === 'requests') return ok({ requests: q.get('status') ? gw.requests.filter((r) => r.status === q.get('status')) : gw.requests })
        if (what === 'usage') return ok({ ...gw.usage, by_day: gw.usage.by_day.slice(-Math.min(gw.usage.by_day.length, Number(q.get('days')) || 30)) })
      }
      if (method === 'POST' && what === 'providers') {
        const name = String(b.name ?? '').trim()
        const problem = providerProblem(name, String(b.kind ?? ''), String(b.base_url ?? ''), Boolean(b.allow_private))
        if (problem) return bad(problem)
        if (gw.providers.some((x) => x.name === name)) return { status: 409, body: { error: `already exists: a provider named "${name}"` } }
        const key = String(b.api_key ?? '')
        // As the server's rule has it: a key that is given must be a good one, private provider or not, and a
        // provider that is not private must be given one.
        if (key !== '' && keyProblem(key)) return bad(keyProblem(key) as string)
        if (key === '' && !b.allow_private) return bad('an API key is required unless the provider is marked private')
        const row: GatewayProvider = {
          id: nextGW++, name, kind: String(b.kind), base_url: String(b.base_url), enabled: true, allow_private: Boolean(b.allow_private), allow_all_models: Boolean(b.allow_all_models), default_price: null, ceiling_price: null, key_set: key !== '',
          key_hint: key.length >= 16 ? key.slice(-4) : '', sealed_under: gatewayOptions.current_key, needs_rotation: false, models: 0, created_by: 'Jordan', created_at: new Date(now).toISOString(), updated_at: new Date(now).toISOString(),
        }
        gw.providers.push(row)
        return { status: 201, body: row }
      }
      if (method === 'PUT' && what === 'providers') {
        const row = gw.providers.find((x) => x.id === id)
        if (!row) return { status: 404, body: { error: 'there is no such provider' } }
        // Everything is judged before anything is changed, as the server does it in one transaction: a refused
        // update leaves the provider as it was.
        const key = typeof b.api_key === 'string' ? b.api_key.trim() : undefined
        const baseURL = typeof b.base_url === 'string' ? b.base_url.trim() : row.base_url
        const allowPrivate = typeof b.allow_private === 'boolean' ? b.allow_private : row.allow_private
        if (row.key_set && providerOriginChanged(row.base_url, baseURL) && !key) return bad('a new API key is required when the provider origin changes')
        if (key !== undefined) {
          if (key !== '' && keyProblem(key)) return bad(keyProblem(key) as string)
          if (key === '' && !allowPrivate) return bad('an API key is required unless the provider is marked private')
        }
        row.base_url = baseURL
        row.allow_private = allowPrivate
        if (typeof b.enabled === 'boolean') row.enabled = b.enabled
        if (key !== undefined) {
          row.key_set = key !== ''
          row.key_hint = key.length >= 16 ? key.slice(-4) : ''
          if (key !== '') {
            row.sealed_under = gatewayOptions.current_key
            row.needs_rotation = false
          }
        }
        for (const m of gw.models) {
          if (m.provider_id !== row.id) continue
          m.provider_enabled = row.enabled
          priced(m)
        }
        return ok(row)
      }
      if (method === 'DELETE' && what === 'providers') {
        const i = gw.providers.findIndex((x) => x.id === id)
        if (i < 0) return { status: 404, body: { error: 'there is no such provider' } }
        gw.providers.splice(i, 1)
        gw.models = gw.models.filter((m) => m.provider_id !== id)
        return { status: 204, body: undefined }
      }
      const cardOf = (v: unknown): { card: GatewayModel['price']; error?: string } => {
        const c = (v ?? {}) as Record<string, unknown>
        const i = num(c.input)
        const o = num(c.output)
        if (i === null || o === null) return { card: null, error: 'a price needs both an input and an output rate, in dollars per million tokens' }
        if (i < 0 || o < 0) return { card: null, error: 'the input rate must be zero or more' }
        return { card: { input: i, output: o, cache_read: num(c.cache_read) ?? 0, cache_write: num(c.cache_write) ?? 0 } }
      }
      if (method === 'POST' && what === 'models') {
        const prov = gw.providers.find((x) => x.id === Number(b.provider_id))
        if (!prov) return bad('there is no provider ' + String(b.provider_id))
        const upstream = String(b.upstream_model ?? '').trim()
        const alias = String(b.alias ?? `${prov.kind}:${upstream}`).trim().toLowerCase()
        const named = upstreamProblem(upstream) ?? aliasProblem(alias) ?? ceilingProblem(b.max_output_tokens)
        if (named) return bad(named)
        if (gw.models.some((x) => x.alias === alias)) return { status: 409, body: { error: `already exists: a model with the alias "${alias}"` } }
        let price: GatewayModel['price'] = null
        if (b.price !== undefined) {
          const r = cardOf(b.price)
          if (r.error) return bad(r.error)
          price = r.card
        }
        const row: GatewayModel = {
          id: nextGW++, provider_id: prov.id, provider: prov.name, kind: prov.kind, alias, upstream_model: upstream, enabled: true, provider_enabled: prov.enabled, price, catalog: null,
          effective: { source: 'none', card: null }, max_output_tokens: num(b.max_output_tokens), callable: false, created_by: 'Jordan', created_at: new Date(now).toISOString(), updated_at: new Date(now).toISOString(),
        }
        priced(row)
        gw.models.push(row)
        prov.models++
        return { status: 201, body: row }
      }
      if (method === 'PUT' && what === 'models') {
        const row = gw.models.find((x) => x.id === id)
        if (!row) return { status: 404, body: { error: 'there is no such model' } }
        // Judged before anything is changed, so a refused update leaves the model as it was.
        const refused = (typeof b.upstream_model === 'string' ? upstreamProblem(b.upstream_model) : undefined) ?? ceilingProblem(b.max_output_tokens)
        if (refused) return bad(refused)
        let card: GatewayModel['price'] | undefined
        if (b.price !== undefined) {
          const r = cardOf(b.price)
          if (r.error) return bad(r.error)
          card = r.card
        }
        if (typeof b.enabled === 'boolean') row.enabled = b.enabled
        if (typeof b.upstream_model === 'string') row.upstream_model = b.upstream_model.trim()
        if (b.clear_price) row.price = null
        if (card !== undefined) row.price = card
        if (b.clear_max_output_tokens) row.max_output_tokens = null
        if (b.max_output_tokens !== undefined) row.max_output_tokens = num(b.max_output_tokens)
        priced(row)
        return ok(row)
      }
      if (method === 'DELETE' && what === 'models') {
        const i = gw.models.findIndex((x) => x.id === id)
        if (i < 0) return { status: 404, body: { error: 'there is no such model' } }
        const gone = gw.models.splice(i, 1)[0]
        const prov = gw.providers.find((x) => x.id === gone.provider_id)
        if (prov) prov.models--
        return { status: 204, body: undefined }
      }
      if (method === 'PUT' && what === 'budgets') {
        const scope = String(b.scope)
        const window = String(b.window)
        const subject = String(b.subject ?? '')
        const limit = num(b.limit_usd)
        const slot = slotProblem(scope, subject, window)
        if (slot) return bad(slot)
        if (limit === null) return bad('a budget needs a limit_usd, which may be 0')
        const amount = amountProblem(limit)
        if (amount) return bad(amount)
        const have = gw.budgets.find((x) => x.scope === scope && x.subject === subject && x.window === window)
        if (have) {
          have.limit_usd = limit
          return ok(have)
        }
        const row: GatewayBudget = { id: nextGW++, scope: scope as GatewayBudget['scope'], subject, window: window as GatewayBudget['window'], limit_usd: limit, raised_usd: 0, spent_usd: 0, held_usd: 0, resets_at: new Date(now + 86_400_000).toISOString(), created_by: 'Jordan', updated_at: new Date(now).toISOString() }
        gw.budgets.push(row)
        return ok(row)
      }
      if (method === 'DELETE' && what === 'budgets') {
        const i = gw.budgets.findIndex((x) => x.id === id)
        if (i < 0) return { status: 404, body: { error: 'there is no such budget' } }
        gw.budgets.splice(i, 1)
        return { status: 204, body: undefined }
      }
      const raiseFrom = (scope: string, subject: string, window: string, add: number, expires: string, reason: string, requestId: number | null): GatewayRaise => {
        const row: GatewayRaise = { id: nextGW++, scope: scope as GatewayRaise['scope'], subject, window: window as GatewayRaise['window'], add_usd: add, expires_at: expires, active: true, reason, granted_by: 'Jordan', request_id: requestId, revoked_at: null, created_at: new Date(now).toISOString() }
        gw.raises.unshift(row)
        const cap = gw.budgets.find((x) => x.scope === scope && x.subject === subject && x.window === window)
        if (cap) cap.raised_usd += add
        return row
      }
      if (method === 'POST' && what === 'raises') {
        const add = num(b.add_usd)
        const ends = Date.parse(String(b.expires_at))
        if (b.scope === 'default') return bad('a raise is for the server or for one person: raise a person\'s own slot, or change the default')
        const slot = slotProblem(String(b.scope), String(b.subject ?? ''), String(b.window))
        if (slot) return bad(slot)
        if (add !== null && amountProblem(add)) return bad(amountProblem(add) as string)
        const terms = raiseTermsProblem(add, ends, now)
        if (terms) return bad(terms)
        return { status: 201, body: raiseFrom(String(b.scope), String(b.subject ?? ''), String(b.window), add as number, new Date(ends).toISOString(), String(b.reason ?? ''), null) }
      }
      if (method === 'DELETE' && what === 'raises') {
        const row = gw.raises.find((x) => x.id === id)
        if (!row) return { status: 404, body: { error: 'there is no such raise' } }
        if (row.active) {
          row.active = false
          row.revoked_at = new Date(now).toISOString()
          const cap = gw.budgets.find((x) => x.scope === row.scope && x.subject === row.subject && x.window === row.window)
          if (cap) cap.raised_usd = Math.max(0, cap.raised_usd - row.add_usd)
        }
        return { status: 204, body: undefined }
      }
      if (method === 'POST' && what === 'requests' && (action === 'approve' || action === 'deny')) {
        const row = gw.requests.find((x) => x.id === id)
        if (!row) return { status: 404, body: { error: 'there is no such request' } }
        if (row.status !== 'pending') return { status: 409, body: { error: `already exists: the request was already ${row.status}` } }
        if (action === 'approve') {
          const add = num(b.add_usd)
          const ends = Date.parse(String(b.expires_at))
          if (add !== null && amountProblem(add)) return bad(amountProblem(add) as string)
          const terms = raiseTermsProblem(add, ends, now)
          if (terms) return bad(terms)
          row.raise_id = raiseFrom('person', row.subject, row.window, add as number, new Date(ends).toISOString(), `request ${row.id}`, row.id).id
          row.status = 'approved'
        } else {
          row.status = 'denied'
        }
        row.decided_by = 'Jordan'
        row.decision_note = String(b.note ?? '')
        row.decided_at = new Date(now).toISOString()
        return ok(row)
      }
    }

    if (method === 'POST' && /^\/v1\/insights\/auto-learnings\/[^/]+\/revoke$/.test(p)) {
      return ok({ status: 'revoked' })
    }
    if (method === 'POST' && p === '/v1/me/password') {
      const b = (body ?? {}) as { current_password?: string; new_password?: string }
      if (!b.current_password || !b.new_password || b.new_password.length < 12) {
        return bad('current password and a new password of at least 12 characters are required')
      }
      return ok({ status: 'ok', csrf: 'mock-csrf-rotated' })
    }
    if (method === 'POST' && p === '/v1/device/decision') {
      const b = (body ?? {}) as { user_code?: string; approve?: boolean }
      if ((b.user_code ?? '').toUpperCase() !== MOCK_DEVICE_CODE) return { status: 404, body: { error: 'unknown_code' } }
      if (deviceDecided) return { status: 409, body: { error: 'already_decided' } }
      deviceDecided = true
      return ok({ status: b.approve ? 'approved' : 'denied' })
    }

    // One binding for each role the request names, as the real route makes them.
    if (method === 'POST' && p === '/v1/admin/notifications/targets') {
      return { status: 201, body: { target: { id: 1, name: 'mock', format: 'webhook', url: 'https://hooks.example.com', events: ['review.high_risk'], repo_filter: '', enabled: true, secret_set: false, created_by: 'Jordan', created_at: new Date(now).toISOString(), updated_at: new Date(now).toISOString() } } }
    }
    if (method === 'PUT' && /^\/v1\/admin\/notifications\/targets\/[^/]+$/.test(p)) {
      return ok({ target: { id: 1, enabled: true } })
    }
    if (method === 'DELETE' && /^\/v1\/admin\/notifications\/targets\/[^/]+$/.test(p)) {
      return { status: 204, body: undefined }
    }
    if (method === 'POST' && /^\/v1\/admin\/notifications\/targets\/[^/]+\/test$/.test(p)) {
      return ok({ delivery: { id: 1, target_id: 1, target_name: 'mock', event: 'notification.test', status_code: 200, ok: true, duration_ms: 12, delivered_at: new Date(now).toISOString() } })
    }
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
    if (method === 'PATCH' && p.startsWith('/v1/admin/users/')) {
      const id = Number(p.slice('/v1/admin/users/'.length))
      const u = localUsers.find((x) => x.source === 'database' && x.id === id)
      if (!u) return { status: 404, body: { error: 'no such local user' } }
      const b = (body ?? {}) as { active?: boolean; email?: string }
      if (typeof b.active === 'boolean') u.active = b.active
      if (typeof b.email === 'string') u.email = b.email
      u.updated_at = new Date(now).toISOString()
      return ok({ user: u })
    }
    if (method === 'DELETE' && p.startsWith('/v1/admin/users/')) {
      const id = Number(p.slice('/v1/admin/users/'.length))
      const i = localUsers.findIndex((x) => x.source === 'database' && x.id === id)
      if (i < 0) return { status: 404, body: { error: 'no such local user' } }
      localUsers.splice(i, 1)
      return { status: 204, body: undefined }
    }
    if (method === 'POST' && /^\/v1\/admin\/users\/[^/]+\/revoke-sessions$/.test(p)) {
      const id = Number(p.split('/')[4])
      const u = localUsers.find((x) => x.source === 'database' && x.id === id)
      if (!u) return { status: 404, body: { error: 'no such local user' } }
      u.revocation_gen += 1
      return ok({ user: u })
    }
    if (method === 'POST' && /^\/v1\/admin\/users\/[^/]+\/reset$/.test(p)) {
      const id = Number(p.split('/')[4])
      const u = localUsers.find((x) => x.source === 'database' && x.id === id)
      if (!u) return { status: 404, body: { error: 'no such local user' } }
      const token = `npr_mock-reset-${u.id}`
      return {
        status: 201,
        body: {
          reset: { id: 1, user_id: u.id, username: u.username, hint: token.slice(-4), created_by: 'Jordan', created_at: new Date(now).toISOString(), expires_at: new Date(now + 86_400_000).toISOString() },
          path: `/auth/reset/${token}`,
          url: '',
          email_sent: false,
        },
      }
    }
    if (method === 'POST' && p === '/v1/admin/invites') {
      const b = (body ?? {}) as { username?: string; email?: string; roles?: string[]; note?: string; expires_in_days?: number; send_email?: boolean }
      const token = `npi_mock-invite-${nextInvite}`
      const days = Number(b.expires_in_days) || 7
      const inv: UserInvite = {
        id: nextInvite++,
        hint: token.slice(-4),
        username: b.username ?? '',
        email: b.email ?? '',
        roles: b.roles ?? ['insights'],
        note: b.note ?? '',
        created_by: 'Jordan',
        created_at: new Date(now).toISOString(),
        expires_at: new Date(now + days * 86_400_000).toISOString(),
        used_at: null,
        used_by: '',
        status: 'pending',
      }
      invites.unshift(inv)
      return { status: 201, body: { invite: inv, path: `/auth/invite/${token}`, url: '', email_sent: Boolean(b.send_email) } }
    }
    if (method === 'DELETE' && p.startsWith('/v1/admin/invites/')) {
      const id = Number(p.slice('/v1/admin/invites/'.length))
      const i = invites.findIndex((x) => x.id === id)
      if (i < 0) return { status: 404, body: { error: 'no such invite' } }
      invites.splice(i, 1)
      return { status: 204, body: undefined }
    }
    return undefined
  }

  return { answer, fixtures: f }
}
