import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { describe, expect, it } from 'vitest'
import type { Paged } from '../src/lib/api.ts'
import type { AuditEvent, Binding, Finding, FindingRow, LearningsRow, MachineToken, RecordSummary, ReviewRow, WithheldFinding } from '../src/lib/types.ts'
import { forge, session } from './fixtures.ts'
import { createMock, fold, forgeMeta, parseBody, sessionMeta } from './routes.ts'

const NOW = Date.UTC(2026, 11, 1)
const get = (mock: ReturnType<typeof createMock>, target: string) => {
  const reply = mock.answer('GET', new URL(target, 'http://mock'), undefined)
  if (!reply) throw new Error(`the mock does not answer GET ${target}`)
  return reply.body
}

/**
 * True when there is at least one row and every row satisfies the test. A bare `every` is true
 * of an empty list, so a filter that matched nothing would pass it. Every assertion that rows
 * were narrowed to something goes through this, so the narrowing cannot be an empty answer.
 */
const allOf = <T>(rows: T[], test: (row: T) => boolean) => rows.length > 0 && rows.every(test)

/** The source files of the app, tests aside: what the pages ask for. */
function sources(dir = path.resolve(import.meta.dirname, '../src')): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const full = path.join(dir, e.name)
    if (e.isDirectory()) return sources(full)
    return /\.(ts|tsx)$/.test(e.name) && !/\.test\./.test(e.name) ? [readFileSync(full, 'utf8')] : []
  })
}
const code = sources().join('\n')

describe('what the app asks for', () => {
  // The mock is a copy of an API. A page that starts calling a route the mock has never
  // heard of must fail here, and not show an empty table that looks like data.
  it('is answered for every API path the pages use', () => {
    const paths = [...new Set([...code.matchAll(/['"`](\/v1\/[^'"`?\s]*)/g)].map((m) => m[1].replace(/\$\{[^}]*\}/g, 'x')))]
    // Rule 10: a scan that found nothing would pass and say nothing.
    expect(paths.length).toBeGreaterThanOrEqual(12)

    const mock = createMock(NOW)
    const unanswered = paths.filter((p) => !['GET', 'POST', 'DELETE'].some((m) => mock.answer(m, new URL(p, 'http://mock'), {}) !== undefined))
    expect(unanswered).toEqual([])
  })

  // The sidebar hides a page from an account without its component and role, so a mock
  // session that lacks one would hide a page with no error anywhere.
  it('is given every role and component the pages check', () => {
    const components = [...new Set([...code.matchAll(/hasComponent\('([\w-]+)'\)/g)].map((m) => m[1]))]
    const roles = [...new Set([...code.matchAll(/hasRole\('([\w-]+)'\)/g)].map((m) => m[1]))]
    expect(components.length).toBeGreaterThan(0)
    expect(roles.length).toBeGreaterThan(0)
    expect(components.filter((c) => !session.components.includes(c))).toEqual([])
    expect(roles.filter((r) => !session.roles.includes(r))).toEqual([])
  })

  it('says nothing for a route it has no data for, and for the right route with the wrong method', () => {
    const mock = createMock(NOW)
    expect(mock.answer('GET', new URL('/v1/nope', 'http://mock'), undefined)).toBeUndefined()
    expect(mock.answer('POST', new URL('/v1/insights/overview', 'http://mock'), {})).toBeUndefined()
    expect(mock.answer('GET', new URL('/ui/insights', 'http://mock'), undefined)).toBeUndefined()
  })
})

describe('the numbered lists', () => {
  const mock = createMock(NOW)

  it('page the rows and say how many there are', () => {
    const total = (get(mock, '/v1/insights/findings?page_size=100') as Paged<FindingRow>).total
    const pages = Math.ceil(total / 10)
    expect(pages).toBeGreaterThan(2) // more than two pages, so the last is a real page
    const last = get(mock, `/v1/insights/findings?page=${pages}&page_size=10`) as Paged<FindingRow>
    expect(last).toMatchObject({ total, page: pages, page_size: 10, pages })
    expect(last.items).toHaveLength(total - (pages - 1) * 10)
    const all = Array.from({ length: pages }, (_, k) => (get(mock, `/v1/insights/findings?page=${k + 1}&page_size=10`) as Paged<FindingRow>).items).flat()
    expect(all).toHaveLength(total)
    expect(new Set(all.map((r) => `${r.path}:${r.line}:${r.at}`)).size).toBe(total) // each row once
  })

  it('order by the field named, worst first for severity, and leave a field it does not know alone', () => {
    const first = (q: string) => (get(mock, `/v1/insights/findings?page_size=100&${q}`) as Paged<FindingRow>).items
    expect(first('sort=severity&order=desc')[0].severity).toBe('critical')
    expect(first('sort=severity&order=asc')[0].severity).toBe('nit')
    expect(first('sort=at&order=asc')[0].at < first('sort=at&order=desc')[0].at).toBe(true)
    expect(first('sort=no-such-field&order=asc')).toEqual(first(''))
  })

  it('narrow by the filters the pages send', () => {
    const rows = (q: string) => (get(mock, `/v1/insights/findings?page_size=100&${q}`) as Paged<FindingRow>).items
    expect(allOf(rows('min_severity=error'), (r) => ['critical', 'error'].includes(r.severity))).toBe(true)
    expect(allOf(rows('class=race'), (r) => r.class === 'race')).toBe(true)
    expect(allOf(rows('repo=acme/web'), (r) => r.repo === 'acme/web')).toBe(true)
    expect(allOf(rows('path=pkg/a.go'), (r) => r.path === 'pkg/a.go')).toBe(true)
    expect(allOf(rows('q=nil%20dereference'), (r) => r.title.toLowerCase().includes('nil dereference'))).toBe(true)
    expect(rows('q=nothing-matches-this')).toEqual([]) // Rule 10: an empty answer, for the right reason
  })

  // The real route leaves the entries out of a list of every repository, so the mock does too: a page
  // that read entries from the list would work here and show nothing against a server.
  it('send learnings entries only when one repository is asked for', () => {
    const rows = (q: string) => (get(mock, `/v1/insights/learnings?page_size=100${q}`) as Paged<LearningsRow>).items
    expect(allOf(rows(''), (r) => r.entries === undefined)).toBe(true)
    const one = rows('&repo=acme/api')
    expect(one).toHaveLength(1)
    expect((one[0].entries ?? []).length).toBeGreaterThan(0)
    expect(rows('&q=nothing-matches-this')).toEqual([]) // Rule 10: an empty answer, for the right reason
  })

  it('split reviews by whether they finished, and hotspots by trend', () => {
    const reviews = (c: string) => (get(mock, `/v1/reviews?page_size=100&complete=${c}`) as Paged<ReviewRow>).items
    expect(reviews('true').length + reviews('false').length).toBe(12)
    expect(allOf(reviews('false'), (r) => !r.complete)).toBe(true)
    const up = get(mock, '/v1/insights/hotspots?page_size=100&trend=up') as Paged<{ trend: string }>
    expect(allOf(up.items, (h) => h.trend === 'up')).toBe(true)
  })
})

describe('the notary', () => {
  const mock = createMock(NOW)
  /** Every record the cursor reaches, and how many requests it took. */
  const walkPages = (q: string) => {
    const seen: RecordSummary[] = []
    let cursor = ''
    for (let pages = 1; pages <= 50; pages++) {
      const page = get(mock, `/v1/records/view?${q}${cursor ? `&cursor=${cursor}` : ''}`) as { records: RecordSummary[]; next_cursor: string }
      seen.push(...page.records)
      if (!page.next_cursor) return { seen, pages }
      cursor = page.next_cursor
    }
    throw new Error('the cursor never ended')
  }
  const walk = (q: string) => walkPages(q).seen

  // The cursor must reach every record once and then end, or Records pages are decorative.
  it('hands out a cursor that visits every record exactly once, newest first, and ends', () => {
    const all = walk('limit=20')
    expect(all).toHaveLength(64)
    expect(new Set(all.map((r) => r.hash)).size).toBe(64)
    expect(all.map((r) => r.created)).toEqual(all.map((r) => r.created).sort().reverse())
    expect((get(mock, '/v1/records/view?limit=20&cursor=60') as { next_cursor: string }).next_cursor).toBe('')
  })

  // The last page must say it is the last. A walk that ends on an extra empty page would
  // pass the test above, and the pager would offer a Next that opens nothing.
  it('says the last page is the last, including when the records fill it exactly', () => {
    expect(walkPages('limit=20').pages).toBe(4) // 20, 20, 20, 4
    expect(walkPages('limit=16').pages).toBe(4) // 16 x 4 with nothing left over
    expect(walkPages('limit=64').pages).toBe(1)
  })

  it('applies the filters before it pages, so the pages of a filter are that filter all through', () => {
    const one = walk('limit=5&model=google/gemini-3.8-flash')
    expect(one.length).toBeGreaterThan(5) // more than one page of it, so the cursor was needed
    expect(allOf(one, (r) => r.model === 'google/gemini-3.8-flash')).toBe(true)
    expect(allOf(walk('limit=5&version=2.9.1'), (r) => r.tool === '2.9.1')).toBe(true)
  })

  it('answers one record by its hash, and says so for one that is not there', () => {
    const [first] = walk('limit=5')
    expect(get(mock, `/v1/records/view/${first.hash}`)).toMatchObject({ hash: first.hash, model: first.model })
    expect(mock.answer('GET', new URL('/v1/records/view/zzz', 'http://mock'), undefined)?.status).toBe(404)
  })
})

describe('the audit log', () => {
  const mock = createMock(NOW)
  /** Every event the cursor reaches, and how many requests it took. */
  const walkPages = (q: string) => {
    const seen: AuditEvent[] = []
    let before = 0
    for (let pages = 1; pages <= 50; pages++) {
      const page = get(mock, `/v1/admin/audit?${q}${before ? `&before=${before}` : ''}`) as { events: AuditEvent[]; next: number }
      expect(typeof page.next).toBe('number') // the page reads a missing or textual cursor as a failure
      seen.push(...page.events)
      if (page.next === 0) return { seen, pages }
      before = page.next
    }
    throw new Error('the cursor never ended')
  }
  const walk = (q: string) => walkPages(q).seen

  it('hands out ids that walk back through every event once, newest first, and end at zero', () => {
    const all = walk('limit=25')
    expect(all).toHaveLength(60)
    expect(all.map((e) => e.id)).toEqual(all.map((e) => e.id).sort((a, b) => b - a))
    expect(new Set(all.map((e) => e.id)).size).toBe(60)
  })

  it('says the last page is the last, including when the events fill it exactly', () => {
    expect(walkPages('limit=25').pages).toBe(3) // 25, 25, 10
    expect(walkPages('limit=20').pages).toBe(3) // 20 x 3 with nothing left over
    expect(walkPages('limit=60').pages).toBe(1)
  })

  it('filters by who and by what, exactly', () => {
    const who = walk('limit=7&actor=jdziat')
    expect(who.length).toBeGreaterThan(7)
    expect(allOf(who, (e) => e.actor === 'jdziat')).toBe(true)
    expect(allOf(walk('limit=50&action=sign_out'), (e) => e.action === 'sign_out')).toBe(true)
    expect(walk('limit=50&actor=nobody')).toEqual([]) // Rule 10: no events, for the right reason
  })
})

describe('the access page', () => {
  const post = (mock: ReturnType<typeof createMock>, body: object) => mock.answer('POST', new URL('/v1/admin/bindings', 'http://mock'), body)
  const list = (mock: ReturnType<typeof createMock>) => (get(mock, '/v1/admin/bindings') as { bindings: Binding[] }).bindings

  it('makes one binding for each role a request names, as the real route does', () => {
    const mock = createMock(NOW)
    const before = list(mock).length
    expect(post(mock, { provider: 'github', kind: 'group', selector: 'eng', roles: ['insights', 'admin'], deny: true })?.status).toBe(204)
    const added = list(mock).slice(before)
    expect(added.map((b) => b.role)).toEqual(['insights', 'admin'])
    expect(added.every((b) => b.selector === 'eng' && b.kind === 'group' && b.deny)).toBe(true)
    expect(new Set(list(mock).map((b) => b.id)).size).toBe(list(mock).length) // no id twice
  })

  it('removes the binding named, says so for one that is not there, and keeps each server its own', () => {
    const mock = createMock(NOW)
    const other = createMock(NOW)
    const count = list(mock).length
    expect(mock.answer('DELETE', new URL('/v1/admin/bindings/1', 'http://mock'), undefined)?.status).toBe(204)
    expect(list(mock)).toHaveLength(count - 1)
    expect(list(mock).some((b) => b.id === 1)).toBe(false)
    expect(mock.answer('DELETE', new URL('/v1/admin/bindings/1', 'http://mock'), undefined)?.status).toBe(404)
    expect(list(other)).toHaveLength(count) // a change to one is not a change to the other
  })

  it('answers a lookup with the groups it was given', () => {
    const answer = get(createMock(NOW), '/v1/admin/effective?provider=github&subject=octocat&group=eng&group=ops')
    expect(answer).toMatchObject({ provider: 'github', subject: 'octocat', groups: ['eng', 'ops'] })
  })
})

describe('the tokens page', () => {
  const make = (mock: ReturnType<typeof createMock>, body: object) => mock.answer('POST', new URL('/v1/admin/tokens', 'http://mock'), body)
  const list = (mock: ReturnType<typeof createMock>) => (get(mock, '/v1/admin/tokens') as { tokens: MachineToken[] }).tokens

  it('offers the roles each component may give a token, so the form has something to choose', () => {
    const options = get(createMock(NOW), '/v1/admin/options') as { token_roles: Record<string, string[]> }
    expect(Object.keys(options.token_roles).length).toBeGreaterThan(0)
    expect(Object.values(options.token_roles).every((roles) => roles.length > 0)).toBe(true)
  })

  it('makes a token, shows its secret once, and lists it with only the end of that secret', () => {
    const mock = createMock(NOW)
    const before = list(mock).length
    const reply = make(mock, { component: 'insights', name: 'deploy bot', role: 'write', expires_in_days: 30 })
    const made = reply?.body as { token: MachineToken; secret: string }
    expect(reply?.status).toBe(201)
    expect(made.token).toMatchObject({ component: 'insights', name: 'deploy bot', role: 'write', last_used_at: null })
    expect(made.token.expires_at).toBe(new Date(NOW + 30 * 86_400_000).toISOString())
    expect(made.secret.endsWith(made.token.hint)).toBe(true)
    expect(JSON.stringify(list(mock))).not.toContain(made.secret) // the list never carries the secret
    expect(list(mock)).toHaveLength(before + 1)
    expect(new Set(list(mock).map((t) => t.id)).size).toBe(list(mock).length)
  })

  it('makes a token that never expires when no days are given', () => {
    const made = make(createMock(NOW), { component: 'notary', name: 'x', role: 'read', expires_in_days: 0 })?.body as { token: MachineToken }
    expect(made.token.expires_at).toBeNull()
  })

  it('revokes the token named, says so for one that is not there, and keeps each server its own', () => {
    const mock = createMock(NOW)
    const other = createMock(NOW)
    const count = list(mock).length
    expect(mock.answer('DELETE', new URL('/v1/admin/tokens/1', 'http://mock'), undefined)?.status).toBe(204)
    expect(list(mock).some((t) => t.id === 1)).toBe(false)
    expect(mock.answer('DELETE', new URL('/v1/admin/tokens/1', 'http://mock'), undefined)?.status).toBe(404)
    expect(list(other)).toHaveLength(count)
  })

  // The page shows an expired token, a never-expiring one and a used one differently.
  it('has tokens in each of those states, so every state of the table can be seen', () => {
    const tokens = list(createMock(NOW))
    expect(tokens.some((t) => t.expires_at === null)).toBe(true)
    expect(tokens.some((t) => t.expires_at !== null && Date.parse(t.expires_at) < NOW)).toBe(true)
    expect(tokens.some((t) => t.expires_at !== null && Date.parse(t.expires_at) > NOW)).toBe(true)
    expect(tokens.some((t) => t.last_used_at === null)).toBe(true)
    expect(tokens.some((t) => t.last_used_at !== null)).toBe(true)
  })
})

describe('a request body', () => {
  it('is read as JSON, and an empty one is null', () => {
    expect(parseBody('{"roles":["read"],"deny":true}')).toEqual({ body: { roles: ['read'], deny: true } })
    expect(parseBody('')).toEqual({ body: null })
    expect(parseBody('  \n')).toEqual({ body: null })
  })

  // Rule 10: a body that is not JSON is a refusal, and not an empty request that happens to succeed.
  it('is refused when it is not JSON, so a broken request does not look like a working one', () => {
    for (const bad of ['{"roles":', 'roles=read', '{', 'undefined']) expect(parseBody(bad)).toBeUndefined()
  })
})

describe('the session in the page', () => {
  /** Reads the tag the way the app does: from the parsed page, not from the text. */
  const readBack = (tag: string) => JSON.parse(new DOMParser().parseFromString(`<head>${tag}</head>`, 'text/html').head.querySelector<HTMLMetaElement>('meta[name="nitpick-session"]')!.content)

  it('reaches the app whole, including the characters that end an attribute', () => {
    const awkward = { name: `D'Arcy "Q" <b>&amp;</b>`, provider: 'github', roles: ['admin'], components: ['access'], csrf: "it's" }
    expect(readBack(sessionMeta(awkward))).toEqual(awkward)
    expect(readBack(sessionMeta(session))).toEqual(session)
  })

  it('is a single tag, whatever the session holds', () => {
    const tag = sessionMeta({ name: `x'"><script>alert(1)</script>` })
    expect(new DOMParser().parseFromString(`<head>${tag}</head>`, 'text/html').head.children).toHaveLength(1)
    expect(tag).not.toContain('<script>')
  })
})

describe('the forge in the page', () => {
  const read = (tag: string) => new DOMParser().parseFromString(`<head>${tag}</head>`, 'text/html').head.querySelector<HTMLMetaElement>('meta[name="nitpick-forge"]')?.content

  it('reaches the app whole, as the tag the server writes', () => {
    expect(read(forgeMeta(forge))).toBe(forge)
    expect(read(forgeMeta('https://ghe.example.com/a&b'))).toBe('https://ghe.example.com/a&b')
  })

  it('cannot end its attribute and add markup', () => {
    const tag = forgeMeta('https://x.example/"><script>alert(1)</script>')
    expect(new DOMParser().parseFromString(`<head>${tag}</head>`, 'text/html').head.children).toHaveLength(1)
    expect(tag).not.toContain('<script>')
  })
})

describe('a finding and the review it came from', () => {
  // The links on a finding are built from its repository, pull request and commit. If those
  // disagreed with the review's, every link on a page built on the mock would go somewhere else.
  it('agree on the repository, the pull request and the commit', () => {
    const mock = createMock(NOW)
    const reviews = new Map((get(mock, '/v1/reviews?page_size=100') as Paged<ReviewRow>).items.map((r) => [r.id, r]))
    const rows = (get(mock, '/v1/insights/findings?page_size=100') as Paged<FindingRow>).items
    expect(rows.length).toBeGreaterThan(0)
    for (const f of rows) {
      const r = reviews.get(f.review_id)
      expect(r, f.review_id).toBeDefined()
      expect([f.repo, f.ref, f.commit], f.review_id).toEqual([r!.repo, r!.ref, r!.commit])
    }
  })

  // A finding is drawn from every review, so a page built on the mock can open the drawer of
  // any review's finding and not only the first few.
  it('come from every review that has findings, and not a subset of them', () => {
    const mock = createMock(NOW)
    const rows = (get(mock, '/v1/insights/findings?page_size=100') as Paged<FindingRow>).items
    const reviews = (get(mock, '/v1/reviews?page_size=100') as Paged<ReviewRow>).items
    const withFindings = reviews.filter((r) => r.findings > 0)
    expect(withFindings.length).toBeGreaterThan(5)
    expect(withFindings.length).toBeLessThan(reviews.length) // a review with none is in the set, and must not be named by one
    expect(new Set(rows.map((f) => f.review_id))).toEqual(new Set(withFindings.map((r) => r.id)))
  })

  it('name a pull request the way the client posts it, for the links built from it', () => {
    const rows = (get(createMock(NOW), '/v1/insights/findings?page_size=100') as Paged<FindingRow>).items
    expect(allOf(rows, (f) => /^pull\/\d+$/.test(f.ref ?? ''))).toBe(true)
  })
})

describe('reviews that dropped findings', () => {
  const mock = createMock(NOW)
  const rows = (get(mock, '/v1/reviews?page_size=100') as Paged<ReviewRow>).items.filter((r) => (r.withheld ?? 0) > 0)
  const detail = (id: string) => get(mock, `/v1/reviews/${id}`) as { withheld?: number; withheld_listed?: number }
  const withheld = (id: string, q = '') => get(mock, `/v1/reviews/${id}/withheld${q}`) as Paged<WithheldFinding>

  // The review page draws four states, and the mock has to hold each, or a change to one
  // can only be looked at by guessing.
  it('has one review for each way the page can show what was not posted', () => {
    expect(rows.length).toBeGreaterThanOrEqual(3)
    const [all, countOnly, partial] = rows.map((r) => r.id)

    expect(detail(all).withheld).toBe(detail(all).withheld_listed)
    expect(withheld(all).items.some((w) => w.revised)).toBe(true) // one the check agreed was real
    expect(withheld(all).items.some((w) => !w.revised)).toBe(true) // and one it dropped

    expect(detail(countOnly).withheld).toBeGreaterThan(0)
    expect(detail(countOnly).withheld_listed).toBeUndefined() // a review kept before the details were
    expect(withheld(countOnly).total).toBe(0)

    // More than a page, and fewer listed than counted.
    expect(withheld(partial).pages).toBeGreaterThan(1)
    expect(detail(partial).withheld_listed).toBe(withheld(partial).total)
    expect(detail(partial).withheld_listed!).toBeLessThan(detail(partial).withheld!)
  })

  // A table row and the page of the same review must say how many were dropped. A list that
  // said 1 where the page said 60 would make every screen built on the mock look wrong.
  it('says the same number of dropped findings in the list as on the review page', () => {
    const all = (get(mock, '/v1/reviews?page_size=100') as Paged<ReviewRow>).items
    expect(all.length).toBeGreaterThan(0)
    for (const r of all) expect(detail(r.id).withheld ?? 0, r.id).toBe(r.withheld ?? 0)
    expect(rows.map((r) => r.withheld)).toEqual(expect.arrayContaining([3, 60])) // the counts the review page shows for the larger two
  })

  it('has a review with nothing dropped, which shows nothing about it', () => {
    const none = (get(mock, '/v1/reviews?page_size=100') as Paged<ReviewRow>).items.find((r) => !r.withheld)
    expect(none).toBeDefined()
    expect(detail(none!.id).withheld_listed).toBeUndefined()
    expect(withheld(none!.id)).toMatchObject({ total: 0, items: [] }) // an empty page, and not a 404
  })

  it('pages what a review dropped, and reaches every finding once, most severe first', () => {
    const id = rows[2].id
    const total = withheld(id).total
    const seen: WithheldFinding[] = []
    for (let page = 1; page <= withheld(id, '?page_size=10').pages; page++) seen.push(...withheld(id, `?page_size=10&page=${page}`).items)
    expect(seen).toHaveLength(total)
    expect(new Set(seen.map((w) => `${w.path}:${w.line}`)).size).toBe(total)
    const rank = ['nit', 'info', 'warning', 'error', 'critical']
    expect(seen.map((w) => rank.indexOf(w.severity))).toEqual(seen.map((w) => rank.indexOf(w.severity)).sort((a, b) => b - a))
    expect(withheld(id, '?page=99')).toMatchObject({ items: [], total }) // past the end: empty, with the true total
  })

  it('orders and searches as the real route does', () => {
    const id = rows[2].id
    expect(withheld(id, '?sort=severity&order=asc').items[0].severity).toBe('nit')
    const byPath = withheld(id, '?sort=path&order=asc&page_size=100').items.map((w) => w.path)
    expect(byPath).toEqual([...byPath].sort())
    // The path, the title and the check's name are searched, and the reason is not.
    const byCheck = withheld(id, '?q=security%20reviewer&page_size=100')
    expect(allOf(byCheck.items, (w) => w.by === 'Security reviewer')).toBe(true)
    expect(allOf(withheld(id, '?q=PART07').items, (w) => w.path.toLowerCase().includes('part07'))).toBe(true)
    expect(withheld(id, '?q=hardening%20note').total).toBe(0) // that text is in a reason only
    expect(withheld(id, '?q=nothing-matches-this')).toMatchObject({ total: 0, items: [] })
  })

  it('says a review that is not there is not there', () => {
    expect(createMock(NOW).answer('GET', new URL('/v1/reviews/nope/withheld', 'http://mock'), undefined)?.status).toBe(404)
  })

  // A review page builds its title from the ref, so a fixture ref the client would never post
  // makes every title look different from a real one.
  it('names a pull request the way the client posts it', () => {
    const refs = (get(mock, '/v1/reviews?page_size=100') as Paged<ReviewRow>).items.map((r) => r.ref)
    expect(allOf(refs, (r) => /^pull\/\d+$/.test(r ?? ''))).toBe(true)
  })
})

describe('a review row and its detail', () => {
  // The list says how many findings a review has, and its page must hold that many. A "clean"
  // review that lists six findings would make every page built on the mock look wrong.
  it('agree on how many findings the review has', () => {
    const mock = createMock(NOW)
    const rows = (get(mock, '/v1/reviews?page_size=100') as Paged<ReviewRow>).items
    expect(rows.length).toBeGreaterThan(0)
    for (const r of rows) {
      const view = get(mock, `/v1/reviews/${r.id}`) as { findings_total: number; result: string }
      const page = get(mock, `/v1/reviews/${r.id}/findings?page_size=100`) as Paged<unknown> & { all: number }
      expect(view.findings_total, r.id).toBe(r.findings)
      expect(page.items, r.id).toHaveLength(r.findings)
      expect(page.all, r.id).toBe(r.findings)
      if (view.result === 'clean') expect(page.items, `${r.id} is clean`).toHaveLength(0)
    }
  })

  // The count is not enough. A review whose page holds the right number of another review's
  // findings would show links to the wrong pull request on every row.
  it('hold only findings that belong to the review, with its repository, pull request and commit', () => {
    const mock = createMock(NOW)
    const rows = (get(mock, '/v1/reviews?page_size=100') as Paged<ReviewRow>).items
    let checked = 0
    for (const r of rows) {
      const page = get(mock, `/v1/reviews/${r.id}/findings?page_size=100`) as Paged<FindingRow>
      for (const f of page.items) {
        checked++
        expect([f.review_id, f.repo, f.ref, f.commit], `${r.id}: ${f.path}`).toEqual([r.id, r.repo, r.ref, r.commit])
      }
    }
    expect(checked).toBeGreaterThan(0) // Rule 10: a loop over nothing proves nothing
  })
})

describe('what a review published', () => {
  const mock = createMock(NOW)
  const reviews = (get(mock, '/v1/reviews?page_size=100') as Paged<ReviewRow>).items
  const big = reviews.find((r) => r.findings > 40)!
  const findings = (id: string, q = '') => get(mock, `/v1/reviews/${id}/findings${q}`) as Paged<Finding> & { all: number; classes: string[] }

  it('has a review of more than a page, one with none that finished and one with none that stopped', () => {
    expect(big).toBeDefined()
    expect(reviews.some((r) => r.findings === 0 && r.complete)).toBe(true)
    expect(reviews.some((r) => r.findings === 0 && !r.complete)).toBe(true)
  })

  it('leaves the findings out of the review and says how many it has, as the real one does', () => {
    const detail = get(mock, `/v1/reviews/${big.id}`) as { findings?: unknown; findings_total: number }
    expect(detail.findings).toBeUndefined()
    expect(detail.findings_total).toBe(big.findings)
    expect(findings(big.id).all).toBe(big.findings)
  })

  it('reaches every finding once across pages, and the total is what the pages hold', () => {
    const first = findings(big.id, '?page_size=10')
    const seen: Finding[] = []
    for (let page = 1; page <= first.pages; page++) seen.push(...findings(big.id, `?page_size=10&page=${page}`).items)
    expect(seen).toHaveLength(first.total)
    // Fixture titles cycle, so a finding is told from another by the object the route returned.
    expect(new Set(seen).size).toBe(first.total)
    expect(findings(big.id, '?page=99')).toMatchObject({ items: [], total: first.total })
  })

  it('narrows by each filter, and all stays what the review has', () => {
    const settled = findings(big.id, '?settled=true&page_size=100')
    const unsettled = findings(big.id, '?settled=false&page_size=100')
    expect(settled.total + unsettled.total).toBe(big.findings)
    expect(allOf(unsettled.items, (f) => !!f.unresolved)).toBe(true)
    expect(allOf(settled.items, (f) => !f.unresolved)).toBe(true)
    expect(settled.all).toBe(big.findings)
    const cls = findings(big.id).classes[0]
    expect(allOf(findings(big.id, `?class=${cls}&page_size=100`).items, (f) => f.class === cls)).toBe(true)
    expect(allOf(findings(big.id, '?severity=error,critical&page_size=100').items, (f) => ['error', 'critical'].includes(f.severity))).toBe(true)
    expect(findings(big.id, '?q=nothing-matches-this')).toMatchObject({ total: 0, items: [], all: big.findings })
    expect(findings(big.id, '?severity=error').classes).toEqual(findings(big.id).classes)
  })

  it('orders most severe first by default and by file when asked', () => {
    const rank = ['nit', 'info', 'warning', 'error', 'critical']
    const items = findings(big.id, '?page_size=100').items
    expect(items.map((f) => rank.indexOf(f.severity))).toEqual(items.map((f) => rank.indexOf(f.severity)).sort((a, b) => b - a))
    const paths = findings(big.id, '?sort=path&order=asc&page_size=100').items.map((f) => f.path)
    expect(paths).toEqual([...paths].sort())
  })

  it('says a review that is not there is not there', () => {
    expect(createMock(NOW).answer('GET', new URL('/v1/reviews/nope/findings', 'http://mock'), undefined)?.status).toBe(404)
  })
})

describe('the mock overview grouped by week or month', () => {
  const overview = (target: string) => get(createMock(NOW), target) as { bucket: string; series: { day: string; days: number; findings: number; reviews: number; tokens: number; token_reviews: number; lines: number; scope_reviews: number; by_severity: Record<string, number> }[] }
  const sum = (rows: { findings: number }[]) => rows.reduce((n, r) => n + r.findings, 0)

  it('answers daily by default and says so', () => {
    const daily = overview('/v1/insights/overview?days=14')
    expect(daily.bucket).toBe('day')
    expect(daily.series).toHaveLength(14)
  })

  it('folds into fewer points that hold the same findings and cover every day once', () => {
    const daily = overview('/v1/insights/overview?days=14')
    for (const bucket of ['week', 'month']) {
      const folded = overview(`/v1/insights/overview?days=14&bucket=${bucket}`)
      expect(folded.bucket).toBe(bucket)
      expect(folded.series.length).toBeLessThan(daily.series.length)
      expect(sum(folded.series)).toBe(sum(daily.series))
      expect(folded.series.reduce((n, p) => n + p.days, 0)).toBe(14)
    }
  })

  // The chart reads these, and a fold that lost them would draw a quieter week than the days held.
  it('folds the tokens and the reviews that reported them without losing either', () => {
    const total = (rows: { tokens: number; token_reviews: number }[]) => [rows.reduce((n, r) => n + r.tokens, 0), rows.reduce((n, r) => n + r.token_reviews, 0)]
    const daily = overview('/v1/insights/overview?days=14')
    expect(total(daily.series)[0]).toBeGreaterThan(0)
    for (const bucket of ['week', 'month']) {
      expect(total(overview(`/v1/insights/overview?days=14&bucket=${bucket}`).series)).toEqual(total(daily.series))
    }
  })

  it('folds the lines and the reviews that reported a scope without losing either', () => {
    const total = (rows: { lines: number; scope_reviews: number }[]) => [rows.reduce((n, r) => n + r.lines, 0), rows.reduce((n, r) => n + r.scope_reviews, 0)]
    const daily = overview('/v1/insights/overview?days=14')
    expect(total(daily.series)[0]).toBeGreaterThan(0)
    expect(total(daily.series)[1]).toBeGreaterThan(0)
    for (const bucket of ['week', 'month']) {
      expect(total(overview(`/v1/insights/overview?days=14&bucket=${bucket}`).series)).toEqual(total(daily.series))
    }
  })

  it('starts a week on a Monday, as the server does, and keeps the first bucket at the period start', () => {
    const point = (day: string) => ({ day, through: day, days: 1, reviews: 1, findings: 1, errors: 0, by_severity: { error: 1 }, tokens: 10, token_reviews: 1, lines: 5, scope_reviews: 1 })
    // 2026-11-01 is a Sunday: it closes the week of 26 October, and 2 November opens the next.
    const rows = fold([point('2026-10-29'), point('2026-11-01'), point('2026-11-02')], 'week')
    expect(rows.map((r) => [r.day, r.days])).toEqual([['2026-10-29', 2], ['2026-11-02', 1]])
  })

  it('does not write into the points it was given', () => {
    const original = { day: '2026-10-29', through: '2026-10-29', days: 1, reviews: 1, findings: 1, errors: 0, by_severity: { error: 1 }, tokens: 10, token_reviews: 1, lines: 5, scope_reviews: 1 }
    const second = { ...original, day: '2026-10-30', through: '2026-10-30', by_severity: { error: 2 } }
    fold([original, second], 'week')
    expect(original.by_severity).toEqual({ error: 1 })
    expect(original.days).toBe(1)
  })

  it('refuses a bucket it does not know, as the server does', () => {
    const reply = createMock(NOW).answer('GET', new URL('/v1/insights/overview?bucket=year', 'http://mock'), undefined)
    expect(reply?.status).toBe(400)
  })
})

describe('the device sign-in', () => {
  const ask = (mock: ReturnType<typeof createMock>, method: string, target: string, body?: object) => mock.answer(method, new URL(target, 'http://mock'), body)

  it('holds one request to try the approval page on, and refuses any other code as the server does', () => {
    const mock = createMock(NOW)
    const held = ask(mock, 'GET', '/v1/device/pending?user_code=bcdf-ghjk')
    if (!held) throw new Error('the mock does not answer the device lookup')
    expect(held.status).toBe(200)
    expect((held.body as { grants: unknown[] }).grants).toHaveLength(2)
    expect(ask(mock, 'GET', '/v1/device/pending?user_code=BBBB-BBBB')).toMatchObject({ status: 404, body: { error: 'unknown_code' } })
    expect(ask(mock, 'POST', '/v1/device/decision', { user_code: 'BBBB-BBBB', approve: true })).toMatchObject({ status: 404 })
  })

  it('takes one decision, then says the request is answered', () => {
    const mock = createMock(NOW)
    expect(ask(mock, 'POST', '/v1/device/decision', { user_code: 'BCDF-GHJK', approve: true })).toMatchObject({ status: 200, body: { status: 'approved' } })
    expect(ask(mock, 'POST', '/v1/device/decision', { user_code: 'BCDF-GHJK', approve: false })).toMatchObject({ status: 409, body: { error: 'already_decided' } })
    expect(ask(mock, 'GET', '/v1/device/pending?user_code=BCDF-GHJK')).toMatchObject({ status: 404 })
  })
})

// The server's tests are held to the same file. A sentence a page shows while it is tried on sample data is the
// one an administrator is shown by the server, because both answer these requests with these words.
describe('the mock against the contract the server is tested with', () => {
  type Case = { name: string; method: string; path: string; body: Record<string, unknown>; status: number; error: string }
  const doc = JSON.parse(readFileSync(path.resolve(import.meta.dirname, '../../internal/server/gateway/testdata/admin_contract.json'), 'utf8')) as { cases: Case[] }
  const WAITING = 2 // the sample request that is waiting for a decision
  const MODEL = 1 // a sample model that exists, and a sample provider with id 1 exists too

  it('has the whole table', () => {
    expect(doc.cases.length).toBeGreaterThanOrEqual(48)
  })

  for (const c of doc.cases) {
    it(`answers ${c.name} with the server's sentence`, () => {
      const body: Record<string, unknown> = { ...c.body }
      if (typeof body.expires_in_days === 'number') {
        body.expires_at = new Date(NOW + body.expires_in_days * 86_400_000).toISOString()
        delete body.expires_in_days
      }
      const url = new URL(`/v1/gateway/admin${c.path.replace('{pending}', String(WAITING)).replace('{model}', String(MODEL))}`, 'http://mock')
      const reply = createMock(NOW).answer(c.method, url, body)
      if (!reply) throw new Error(`the mock does not answer ${c.method} ${url.pathname}`)
      expect(reply.status).toBe(c.status)
      expect((reply.body as { error: string }).error).toBe(c.error)
    })
  }
})

describe('what the mock lets through, as the server does', () => {
  const add = (body: Record<string, unknown>) => {
    const reply = createMock(NOW).answer('POST', new URL('/v1/gateway/admin/providers', 'http://mock'), body)
    if (!reply) throw new Error('the mock does not answer POST providers')
    return reply
  }
  it('accepts a private provider on plain http, at a private address or on this machine, with no key', () => {
    expect(add({ name: 'lan-ollama', kind: 'ollama', base_url: 'http://10.0.4.7:11434/v1', allow_private: true }).status).toBe(201)
    expect(add({ name: 'here', kind: 'ollama', base_url: 'http://localhost:11434/v1', allow_private: true }).status).toBe(201)
    expect(add({ name: 'inside', kind: 'custom', base_url: 'https://models.internal/v1', allow_private: true }).status).toBe(201)
  })
  it('accepts a public provider on https with a key, and refuses the same address once it is plain http', () => {
    expect(add({ name: 'openai2', kind: 'openai', base_url: 'https://api.openai.com/v1', api_key: 'sk-0123456789ab' }).status).toBe(201)
    expect(add({ name: 'openai3', kind: 'openai', base_url: 'http://api.openai.com/v1', api_key: 'sk-0123456789ab' }).status).toBe(400)
  })
  it('accepts a model whose ceiling is the most, and an alias with the characters the server allows', () => {
    const reply = createMock(NOW).answer('POST', new URL('/v1/gateway/admin/models', 'http://mock'), { provider_id: 1, upstream_model: 'a/b:c@d+e.f_g-h', max_output_tokens: 10_000_000 })
    expect(reply?.status).toBe(201)
  })
})

describe('a refused update to the mock changes nothing, as on the server', () => {
  const ask = (mock: ReturnType<typeof createMock>, method: string, path: string, body?: unknown) => {
    const reply = mock.answer(method, new URL(path, 'http://mock'), body)
    if (!reply) throw new Error(`the mock does not answer ${method} ${path}`)
    return reply
  }
  const first = (mock: ReturnType<typeof createMock>, path: string, key: string) => JSON.stringify((ask(mock, 'GET', path).body as Record<string, unknown[]>)[key][0])

  it('leaves a provider as it was when its key is refused', () => {
    const mock = createMock(NOW)
    const before = first(mock, '/v1/gateway/admin/providers', 'providers')
    expect(ask(mock, 'PUT', '/v1/gateway/admin/providers/1', { enabled: false, api_key: 'abc' }).status).toBe(400)
    expect(first(mock, '/v1/gateway/admin/providers', 'providers')).toBe(before)
  })

  it('leaves a model as it was when its price is refused', () => {
    const mock = createMock(NOW)
    const before = first(mock, '/v1/gateway/admin/models', 'models')
    const refused = ask(mock, 'PUT', '/v1/gateway/admin/models/1', { enabled: false, upstream_model: 'changed', price: { input: -1, output: 1 } })
    expect(refused.status).toBe(400)
    expect(first(mock, '/v1/gateway/admin/models', 'models')).toBe(before)
  })

  it('says a provider\'s models can no longer be called when it is turned off, and can again when it is turned on', () => {
    const mock = createMock(NOW)
    const callable = () =>
      (ask(mock, 'GET', '/v1/gateway/admin/models').body as { models: { provider_id: number; callable: boolean; provider_enabled: boolean }[] }).models.filter((m) => m.provider_id === 1)
    expect(callable().length).toBeGreaterThan(0)
    expect(callable().every((m) => m.callable && m.provider_enabled)).toBe(true)
    ask(mock, 'PUT', '/v1/gateway/admin/providers/1', { enabled: false })
    expect(callable().every((m) => !m.callable && !m.provider_enabled)).toBe(true)
    ask(mock, 'PUT', '/v1/gateway/admin/providers/1', { enabled: true })
    expect(callable().every((m) => m.callable && m.provider_enabled)).toBe(true)
    // A model with no price is not callable, and a provider coming back does not make it so.
    type Listed = { id: number; provider_id: number; callable: boolean; effective: { source: string } }
    const listed = () => (ask(mock, 'GET', '/v1/gateway/admin/models').body as { models: Listed[] }).models
    const unpriced = listed().find((m) => m.effective.source === 'none')
    if (!unpriced) throw new Error('the sample data has no model without a price')
    expect(unpriced.callable).toBe(false)
    ask(mock, 'PUT', `/v1/gateway/admin/providers/${unpriced.provider_id}`, { enabled: false })
    ask(mock, 'PUT', `/v1/gateway/admin/providers/${unpriced.provider_id}`, { enabled: true })
    expect(listed().find((m) => m.id === unpriced.id)?.callable).toBe(false)
  })

  it('still applies an update that is fine', () => {
    const mock = createMock(NOW)
    expect(ask(mock, 'PUT', '/v1/gateway/admin/providers/1', { enabled: false, api_key: 'sk-0123456789ab' }).status).toBe(200)
    expect((JSON.parse(first(mock, '/v1/gateway/admin/providers', 'providers')) as { enabled: boolean }).enabled).toBe(false)
  })
})

describe('the gateway routes of the mock', () => {
  const send = (method: string, path: string, body: unknown) => {
    const reply = createMock(NOW).answer(method, new URL(path, 'http://mock'), body)
    if (!reply) throw new Error(`the mock does not answer ${method} ${path}`)
    return reply
  }
  const soon = new Date(NOW + 86_400_000).toISOString()

  // The mock exists so a page cannot pass against it and be refused by the server, which means a rule it
  // has for one route it must have for the other.
  it('refuses a raise for a slot a budget would refuse, with the same sentences', () => {
    const sentence = (r: { body: unknown }) => (r.body as { error: string }).error
    const slots: Record<string, { scope: string; subject: string; window?: string }> = {
      'an unknown scope': { scope: 'banana', subject: '', window: 'day' },
      'a person with no name': { scope: 'person', subject: '', window: 'day' },
      'a person with a padded name': { scope: 'person', subject: ' ana', window: 'day' },
      'a server slot that names a person': { scope: 'server', subject: 'ana', window: 'day' },
      'an unknown window': { scope: 'server', subject: '', window: 'year' },
      'no window': { scope: 'server', subject: '' },
    }
    for (const [name, slot] of Object.entries(slots)) {
      const raise = send('POST', '/v1/gateway/admin/raises', { ...slot, add_usd: 1, expires_at: soon })
      const budget = send('PUT', '/v1/gateway/admin/budgets', { ...slot, limit_usd: 1 })
      expect(raise.status, name).toBe(400)
      expect(budget.status, name).toBe(400)
      expect(sentence(raise), name).toBe(sentence(budget))
      expect(sentence(raise), name).not.toBe('')
    }
    const raise = (over: object) => send('POST', '/v1/gateway/admin/raises', { scope: 'server', subject: '', window: 'day', add_usd: 1, expires_at: soon, ...over })
    expect(raise({ add_usd: 10_000_001 }).status).toBe(400)
    expect(raise({}).status).toBe(201)
    expect(send('PUT', '/v1/gateway/admin/budgets', { scope: 'server', subject: '', window: 'day', limit_usd: 10_000_001 }).status).toBe(400)
  })

  // An approval makes a raise, so it is held to the terms a raise is, and answers with the same sentences.
  it('holds the approval of a request to the terms of a raise', () => {
    const sentence = (r: { body: unknown }) => (r.body as { error: string }).error
    const raise = (over: object) => send('POST', '/v1/gateway/admin/raises', { scope: 'person', subject: 'github:carol', window: 'day', add_usd: 1, expires_at: soon, ...over })
    const approve = (over: object) => send('POST', '/v1/gateway/admin/requests/2/approve', { add_usd: 1, expires_at: soon, ...over })
    const past = new Date(NOW - 1000).toISOString()
    const farAway = new Date(NOW + 400 * 86_400_000).toISOString()
    for (const [name, over] of Object.entries({
      'too much': { add_usd: 10_000_001 },
      'nothing': { add_usd: 0 },
      'no amount': { add_usd: undefined },
      'an end in the past': { expires_at: past },
      'an end past a year': { expires_at: farAway },
      'an end that is not a date': { expires_at: 'someday' },
    })) {
      const a = approve(over)
      expect(a.status, name).toBe(400)
      expect(sentence(a), name).toBe(sentence(raise(over)))
    }
    expect(approve({}).status).toBe(200)
  })

  it('holds a provider key to the server rule on both routes, private or not', () => {
    const add = (over: object) => send('POST', '/v1/gateway/admin/providers', { name: 'p', kind: 'openai', base_url: 'https://api.openai.com/v1', ...over })
    expect(add({ api_key: 'abc', allow_private: true }).status).toBe(400)
    expect(add({ api_key: 'Bearer sk-0123456789', allow_private: false }).status).toBe(400)
    expect(add({ api_key: 'has a space in it', allow_private: false }).status).toBe(400)
    expect(add({ api_key: '', allow_private: false }).status).toBe(400)
    expect(add({ api_key: '', allow_private: true }).status).toBe(201)
    expect(add({ api_key: 'sk-0123456789ab', allow_private: false }).status).toBe(201)
    // The rule for a key given on an update is the same one, and a private provider may have its key removed.
    const put = (id: number, api_key: string) => send('PUT', `/v1/gateway/admin/providers/${id}`, { api_key })
    expect(put(1, 'abc').status).toBe(400)
    expect(put(1, '').status).toBe(400)
    expect(put(1, 'sk-0123456789ab').status).toBe(200)
    expect(put(3, '').status).toBe(200)
    expect((put(3, '').body as { key_set: boolean }).key_set).toBe(false)
  })
})

describe('the mock lists a provider\'s models as the server does', () => {
  const ask = (mock: ReturnType<typeof createMock>, method: string, path: string, body?: unknown) => {
    const reply = mock.answer(method, new URL(path, 'http://mock'), body)
    if (!reply) throw new Error(`the mock does not answer ${method} ${path}`)
    return reply
  }
  type Listing = { source: string; note?: string; models: { id: string; added: boolean; price: unknown; price_source: string }[] }

  it('answers a live list, with the models the provider already serves marked added and sorted last', () => {
    const l = ask(createMock(NOW), 'GET', '/v1/gateway/admin/providers/1/models').body as Listing
    expect(l.source).toBe('live')
    const added = l.models.filter((m) => m.added).map((m) => m.id)
    expect(added).toEqual(expect.arrayContaining(['gpt-4o', 'gpt-4o-mini']))
    expect(l.models.slice(-added.length).every((m) => m.added)).toBe(true)
    expect(l.models.slice(0, l.models.length - added.length).every((m) => !m.added)).toBe(true)
  })

  it('marks a model added once it is added, and not before', () => {
    const mock = createMock(NOW)
    const had = (ask(mock, 'GET', '/v1/gateway/admin/providers/1/models').body as Listing).models.find((m) => m.id === 'o3')
    expect(had?.added).toBe(false)
    expect(ask(mock, 'POST', '/v1/gateway/admin/models', { provider_id: 1, upstream_model: 'o3' }).status).toBe(201)
    expect((ask(mock, 'GET', '/v1/gateway/admin/providers/1/models').body as Listing).models.find((m) => m.id === 'o3')?.added).toBe(true)
  })

  it('tells the price of a model a provider reports from one the catalog has and from one nobody has', () => {
    const l = ask(createMock(NOW), 'GET', '/v1/gateway/admin/providers/2/models').body as Listing
    const by = Object.fromEntries(l.models.map((m) => [m.id, m]))
    expect(by['anthropic/claude-sonnet-4'].price_source).toBe('provider')
    expect(by['deepseek/deepseek-v4.1-flash']).toMatchObject({ price: null, price_source: 'none' })
  })

  it('gives a catalog kind its bundled models, as the server does, with the reason and the catalog price', () => {
    const mock = createMock(NOW)
    const made = ask(mock, 'POST', '/v1/gateway/admin/providers', { name: 'fast', kind: 'groq', base_url: 'https://api.groq.com/openai/v1', api_key: 'gsk-0123456789ab' })
    const l = ask(mock, 'GET', `/v1/gateway/admin/providers/${(made.body as { id: number }).id}/models`).body as Listing
    expect(made.status).toBe(201)
    expect(l.source).toBe('catalog')
    expect(l.note).toMatch(/bundled list/)
    expect(l.models.length).toBeGreaterThan(0)
    expect(l.models.every((m) => m.price_source === 'catalog' && m.price !== null)).toBe(true)
  })

  it('gives a custom kind an empty list with a reason, and an unknown provider a 404', () => {
    const mock = createMock(NOW)
    const made = ask(mock, 'POST', '/v1/gateway/admin/providers', { name: 'mine', kind: 'custom', base_url: 'https://llm.example.com/v1', api_key: 'sk-0123456789ab' })
    expect(made.status).toBe(201)
    const l = ask(mock, 'GET', `/v1/gateway/admin/providers/${(made.body as { id: number }).id}/models`).body as Listing
    expect(l).toMatchObject({ source: 'catalog', models: [] })
    expect(l.note).toMatch(/bundled list/)
    expect(ask(mock, 'GET', '/v1/gateway/admin/providers/99/models')).toMatchObject({ status: 404, body: { error: 'there is no such provider' } })
  })
})
