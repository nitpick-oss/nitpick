// Sample data for the mock hub. Every value is typed against the shapes the real
// routes answer with (src/lib/types.ts), so a renamed or removed field is a compile
// error here and not a page that quietly shows nothing.
import type { Paged } from '../src/lib/api.ts'
import type { AdminOptions, AuditEvent, GatewayBudget, GatewayModel, GatewayOptions, GatewayProvider, GatewayRaise, GatewayRequest, GatewayUsage, ListedModel, ModelListing, Binding, Finding, FindingRow, Hotspot, LearningEntry, LearningsRow, MachineToken, Overview, OverviewTotals, RecordSummary, RecordView, RepoRow, Review, ReviewRow, SettingRow, WithheldFinding } from '../src/lib/types.ts'

export const HOUR = 3_600_000
export const DAY = 24 * HOUR

/** What the server renders into the page for a signed-in administrator, with every component on. */
export const session = {
  name: 'Jordan',
  provider: 'github',
  roles: ['insights', 'authoritative', 'admin'],
  components: ['insights', 'notary', 'access', 'device', 'gateway'],
  csrf: 'mock',
}

/** The forge the pages link to, which the server names in the page. */
export const forge = 'https://github.com'

export const adminOptions: AdminOptions = {
  providers: ['github', 'gitlab'],
  roles: ['insights', 'authoritative', 'admin'],
  // The roles a token of each component may hold.
  token_roles: { insights: ['write', 'read'], notary: ['read'] },
}

export const severities = ['critical', 'error', 'warning', 'info', 'nit']
const classes = ['overflow', 'race', 'nil-deref', 'sql-injection', 'doc']
const repos = ['acme/api', 'acme/web', 'acme/infra']
const files = ['pkg/a.go', 'pkg/b.go', 'internal/store/db.go', 'cmd/server/main.go', 'web/src/app.tsx', 'deploy/chart/values.yaml']
const titles = ['Unsynchronised write to a shared map', 'Mul overflows silently', 'Possible nil dereference', 'Query built from a string', 'Missing doc comment']

/** Built from the clock when the server starts, so "3 minutes ago" is true when it is read. */
export function build(now: number) {
  const ago = (ms: number) => new Date(now - ms).toISOString()

  const models = ['anthropic/claude-sonnet-5-5', 'deepseek/deepseek-v4.1-flash', 'z-ai/glm-5.3-flash', 'google/gemini-3.8-flash']
  const records: RecordSummary[] = Array.from({ length: 64 }, (_, i) => ({
    hash: (i + 1).toString(16).padStart(2, 'a').repeat(32).slice(0, 64),
    created: ago(i * 1.5 * HOUR),
    tool: i < 40 ? '3.0.0' : '2.9.1',
    provider: 'openrouter',
    model: models[i % models.length],
    source: i % 3 === 0 ? 'github-action' : 'cli',
    complete: i % 4 !== 3,
    batches: 6 + i,
    answers: i % 4 !== 3 ? 6 + i : 3,
    clears: 0,
  }))
  const recordView = (r: RecordSummary): RecordView => ({
    hash: r.hash, tool: r.tool, provider: r.provider, model: r.model, source: r.source, effort: 'low', complete: r.complete, created: r.created, clears: r.clears, cleared_by: [],
    answers: [
      { request: 'batch 1 of 3', slot: 'review', text: '{"findings":[{"path":"pkg/a.go","line":8,"title":"Sub can overflow"}]}', unusable: false },
      { request: 'batch 2 of 3', slot: 'review', text: '{"findings":[]}', unusable: false },
      { request: 'batch 3 of 3', slot: 'triage', text: 'not json', unusable: true },
    ],
  })

  const reviews: ReviewRow[] = Array.from({ length: 12 }, (_, i) => ({
    id: `rev-${100 + i}`,
    repo: repos[i % repos.length],
    ref: `pull/${40 + i}`,
    commit: ['a1b2c3d', 'b2c3d4e', 'c3d4e5f'][i % 3],
    result: i % 5 === 4 ? 'incomplete' : i % 3 === 0 ? 'clean' : 'findings',
    at: ago(i * 7 * HOUR),
    complete: i % 5 !== 4,
    findings: i === 2 ? 47 : (i * 3) % 9, // one review holds more than a page
    errors: i % 3,
    worst: severities[i % severities.length],
    withheld: i % 4 === 0 ? 1 : 0, // only says which reviews dropped something; the count is set below
  }))
  // A review's findings are generated from its own count, so each belongs to the review it names and
  // the count in the list is the number the review's page holds. A finding takes its repository, pull
  // request and commit from that review, which is what the links built from it need.
  let n = 0
  const findings: FindingRow[] = reviews.flatMap((review) =>
    Array.from({ length: review.findings }, () => {
      const i = n++
      return {
        path: files[i % files.length],
        line: 5 + ((i * 7) % 90),
        severity: severities[i % severities.length],
        class: classes[i % classes.length],
        category: ['correctness', 'security', 'design', 'style'][i % 4],
        title: titles[i % titles.length],
        rationale: 'The value is written without a lock, so two goroutines can corrupt it.',
        // Some are not settled, as a review with a check that did not run has.
        ...(i % 4 === 0 ? { unresolved: 'The expert could not decide: the evidence did not fit its prompt.' } : {}),
        repo: review.repo,
        review_id: review.id,
        ref: review.ref,
        commit: review.commit,
        at: ago(i * 5 * HOUR),
      }
    }),
  )

  // Findings a later check dropped, and the three ways a review can have them. The first that
  // dropped any lists a few, with one the check agreed was real and re-rated. The second has a
  // count and no details, as a review kept before the details were stored does. The third dropped
  // more than a page holds, and some of its entries could not be read, so it lists fewer than it
  // counts.
  const templates: WithheldFinding[] = [
    { path: 'internal/indent/indent.go', line: 80, severity: 'critical', class: 'correctness', category: 'correctness', title: 'shared[:n+1] panics or over-restores indentation', rationale: 'When the shared prefix is a strict prefix of a later lead, n equals len(shared) and the slice runs past the end.', by: 'Correctness and control flow reviewer', reason: 'n is bounded by len(shared) two lines above, so the slice cannot run past the end' },
    { path: 'pkg/store.go', line: 41, severity: 'error', class: 'race', title: 'Unsynchronised write to a shared map', rationale: 'Table is written without a lock.', by: 'Security reviewer', reason: 'only one goroutine ever writes it, so this is a hardening note', revised: 'info' },
    { path: 'cmd/server/main.go', line: 12, severity: 'warning', class: 'doc', title: 'Exported function has no comment', by: 'Confidence filter', reason: 'scored 0.31, under the 0.5 floor' },
  ]
  const many: WithheldFinding[] = Array.from({ length: 53 }, (_, i) => ({
    ...templates[i % templates.length],
    severity: severities[i % severities.length],
    path: `pkg/part${String(i).padStart(2, '0')}/${templates[i % templates.length].path.split('/').pop()}`,
    line: 10 + i,
    title: `${templates[i % templates.length].title} (${i + 1})`,
  }))
  const withheldReviews = reviews.filter((r) => (r.withheld ?? 0) > 0).map((r) => r.id)
  /** What a review dropped, in the order the client sent it. Empty for a review that dropped nothing and for one kept before the details were. */
  const withheldOf = (id: string): WithheldFinding[] => {
    const nth = withheldReviews.indexOf(id)
    return nth === 0 ? templates : nth === 2 ? many : []
  }
  /** How many a review dropped. The list and the page of one review must say the same number. */
  const withheldCount = (id: string): number => {
    const nth = withheldReviews.indexOf(id)
    return nth === 2 ? withheldOf(id).length + 7 : nth === 1 ? 3 : withheldOf(id).length
  }
  for (const r of reviews) r.withheld = withheldCount(r.id)
  /** What a review published, in the order the client sent it. */
  const findingsOf = (id: string): Finding[] => findings.filter((x) => x.review_id === id)
  const reviewView = (r: ReviewRow): Review => {
    const listed = withheldOf(r.id).length
    return { id: r.id, repo: r.repo, ref: r.ref, commit: r.commit, at: r.at, result: r.result, complete: r.complete, findings_total: findingsOf(r.id).length, truncated: 0, withheld: r.withheld, withheld_listed: listed || undefined, source: 'github-action' }
  }

  const hotspots: Hotspot[] = files.map((path, i) => ({
    repo: repos[i % repos.length], path, score: 90 - i * 11, findings: 14 - i * 2, recent: 6 - i, prior: 4,
    worst: severities[i % severities.length], trend: (['up', 'down', 'flat'] as const)[i % 3], baseline: i === 5, delta: 3 - i, last: ago(i * 9 * HOUR),
    spark: Array.from({ length: 14 }, (_, j) => ((i + 2) * (j + 1) * 7) % 9),
  }))
  const learningEntries: LearningEntry[] = [
    { id: 'context', title: 'Handlers propagate the request context', classes: ['correctness'], languages: ['go'], paths: ['internal/http/**'], classification: 'convention', source_url: 'https://github.com/acme/api/pull/12#discussion_r1', approved_by: 'maintainer', content_hash: '3f9a1c0d5e7b' },
    { id: 'no-fmt-errorf', title: 'Wrap errors with %w, not %v', classes: ['maintainability'], languages: ['go'], paths: ['**'], classification: 'convention', approved_by: 'maintainer', content_hash: '81be22c9d4a0' },
    { id: 'fixture-secret', title: 'The test fixture key is not a secret', classes: ['security'], languages: ['any'], paths: ['testdata/**'], classification: 'accepted_risk', source_url: 'https://github.com/acme/api/pull/31#issuecomment-9', content_hash: 'c04d77e18a3f' },
  ]
  const learningRows: LearningsRow[] = [
    { repo: repos[0], at: ago(2 * HOUR), commit: 'a1b2c3d', review: 'r1', state: 'retrieved', revision: 'base-7f3e', applicable: 3, retrieved: 2, total: 3, listed: true, entries: learningEntries },
    { repo: repos[1], at: ago(9 * HOUR), commit: 'e4f5a6b', review: 'r2', state: 'no applicable entries', applicable: 0, retrieved: 0, total: 0, listed: true, entries: [] },
    // A reviewer that predates the list reports counts and no entries.
    { repo: repos[2], at: ago(30 * HOUR), commit: '9c8d7e6', review: 'r3', state: 'retrieved', applicable: 2, retrieved: 2, total: 0, listed: false },
  ]
  const repoRows: RepoRow[] = repos.map((repo, i) => ({ repo, reviews: 14 - i * 3, findings: 41 - i * 12, errors: 7 - i * 2, last: ago(i * 6 * HOUR) }))

  const totals = (n: number): OverviewTotals => ({
    reviews: 12 * n, findings: 40 * n, errors: 6 * n, repos: 3, files: 30 * n, incomplete: 1, empty: false,
    by_severity: { critical: n, error: 5 * n, warning: 14 * n, info: 12 * n, nit: 8 * n },
    by_class: classes.slice(0, 4).map((label, i) => ({ label, n: 9 - i * 2 })),
    by_category: [{ label: 'correctness', n: 14 }, { label: 'security', n: 9 }, { label: '', n: 4 }].map((c) => ({ ...c, n: c.n * n })),
    // Two thirds of the reviews report their tokens and all but one their time, so the cards show the partial wording.
    usage: { token_reviews: 8 * n, tokens: 310_000 * n, duration_reviews: 11 * n, duration_ms: 11 * n * 48_000, scope_reviews: 10 * n, files: 90 * n, lines: 4_200 * n },
  })
  const overview: Overview = {
    overview: totals(2),
    prior: totals(1),
    // Every day splits its findings over all five severities, so the counts sum to the day's total.
    // Day 3 holds none of one severity and day 6 holds one severity only, which the chart must draw.
    series: Array.from({ length: 14 }, (_, i) => {
      const findings = i === 6 ? 4 : 3 + ((i * 5) % 11)
      const by: Record<string, number> = { critical: 0, error: 0, warning: 0, info: 0, nit: 0 }
      const order = i === 6 ? ['warning'] : [...severities].reverse().filter((_, k) => i !== 3 || k !== 1)
      for (let n = 0; n < findings; n++) by[order[(n + i) % order.length]]++
      const day = new Date(now - (13 - i) * DAY).toISOString().slice(0, 10)
      const reviews = 2 + (i % 4)
      // Days 2 and 9 report no tokens, which the chart leaves without a bar and the table says is not recorded.
      const reporting = i === 2 || i === 9 ? 0 : reviews
      return { day, through: day, days: 1, reviews, findings, errors: by.critical + by.error, by_severity: by, tokens: reporting * (20_000 + i * 1_500), token_reviews: reporting, lines: reporting * (180 + i * 12), scope_reviews: reporting }
    }),
    bucket: 'day',
    severities: [...severities].reverse(), // least severe first, as the server lists them
  }

  const bindings: Binding[] = [
    { id: 1, provider: 'github', kind: 'user', selector: 'jdziat', role: 'admin', deny: false, created_by: 'jdziat', created_at: ago(9 * DAY) },
    { id: 2, provider: 'github', kind: 'group', selector: 'nitpick-oss/maintainers', role: 'insights', deny: false, created_by: 'jdziat', created_at: ago(6 * DAY) },
    { id: 3, provider: 'github', kind: 'user', selector: 'contractor-7', role: 'authoritative', deny: true, created_by: '', created_at: ago(2 * DAY) },
    ...Array.from({ length: 44 }, (_, i): Binding => ({
      id: 10 + i, provider: 'github', kind: i % 5 === 0 ? 'group' : 'user',
      selector: i % 5 === 0 ? `nitpick-oss/team-${i}` : `contributor-${String(i).padStart(2, '0')}`,
      role: adminOptions.roles[i % 3], deny: i % 11 === 0, created_by: 'jdziat', created_at: ago((10 + i) * DAY),
    })),
  ]

  const tokens: MachineToken[] = [
    { id: 1, component: 'insights', name: 'github-ci', role: 'write', hint: 'aB3x', created_by: 'github:jdziat', created_at: ago(20 * DAY), expires_at: null, last_used_at: ago(2 * HOUR) },
    { id: 2, component: 'notary', name: 'nightly-replay', role: 'read', hint: 'Zq81', created_by: 'github:jdziat', created_at: ago(12 * DAY), expires_at: new Date(now + 18 * DAY).toISOString(), last_used_at: ago(DAY) },
    { id: 3, component: 'insights', name: 'old-runner', role: 'read', hint: 'k0Pw', created_by: 'github:octocat', created_at: ago(120 * DAY), expires_at: ago(30 * DAY), last_used_at: ago(45 * DAY) },
    ...Array.from({ length: 21 }, (_, i): MachineToken => ({
      id: 10 + i, component: i % 3 === 0 ? 'notary' : 'insights', name: `runner-${String(i).padStart(2, '0')}`, role: i % 3 === 0 ? 'read' : 'write',
      hint: `x${String(i).padStart(3, '0')}`, created_by: 'github:jdziat', created_at: ago((10 + i) * DAY), expires_at: i % 4 === 0 ? new Date(now + (5 + i) * DAY).toISOString() : null, last_used_at: i % 2 === 0 ? ago(i * HOUR) : null,
    })),
  ]

  const audit: AuditEvent[] = Array.from({ length: 60 }, (_, i) => ({
    id: 1000 - i, at: ago(i * 3 * HOUR), actor: i % 4 === 0 ? 'jdziat' : 'octocat', action: ['sign_in', 'binding.create', 'binding.delete', 'sign_out'][i % 4],
    target: i % 4 === 0 ? 'github:jdziat' : 'github:user:octocat', outcome: i % 7 === 0 ? 'denied' : 'ok', detail: i % 7 === 0 ? 'no matching rule' : '',
  }))

  const settings: SettingRow[] = [
    { key: 'auth.oidc.client_id', kind: 'string', source: 'file', set: true, secret: false, overridden: false, value: 'nitpick-hub' },
    { key: 'auth.oidc.client_secret', kind: 'secret', source: 'file', set: true, secret: true, overridden: false },
    { key: 'auth.oidc.issuer', kind: 'url', source: '', set: false, secret: false, overridden: false },
    { key: 'auth.oidc.scopes', kind: 'list', source: 'database', set: true, secret: false, overridden: true, value: ['openid', 'profile', 'email'], updated_by: 'oidc:alice' },
    { key: 'auth.trust_forwarded_for', kind: 'bool', source: 'default', set: true, secret: false, overridden: false, value: false },
    { key: 'session.idle', kind: 'duration', source: 'default', set: true, secret: false, overridden: false, value: '30m' },
  ]
  return { records, recordView, settings, findings, reviews, reviewView, findingsOf, withheldOf, hotspots, repoRows, learningRows, overview, bindings, tokens, audit, repos, classes }
}

export type Fixtures = ReturnType<typeof build>
export type { Paged }

/** What the gateway offers an administrator to fill a form from. */
export const gatewayOptions: GatewayOptions = {
  kinds: [
    { kind: 'openai', suggested_base_url: 'https://api.openai.com/v1', catalog: true, local: false },
    { kind: 'openrouter', suggested_base_url: 'https://openrouter.ai/api/v1', catalog: false, local: false },
    { kind: 'groq', suggested_base_url: 'https://api.groq.com/openai/v1', catalog: true, local: false },
    { kind: 'ollama', suggested_base_url: 'http://localhost:11434/v1', catalog: false, local: true },
    { kind: 'custom', suggested_base_url: '', catalog: false, local: false },
  ],
  catalog_version: 'v6.16.1',
  current_key: 'aaaa0000bbbb1111',
}

/** The gateway's sample data, from the clock when the mock starts. */
export function buildGateway(now: number) {
  const ago = (ms: number) => new Date(now - ms).toISOString()
  const ahead = (ms: number) => new Date(now + ms).toISOString()
  const providers: GatewayProvider[] = [
    { id: 1, name: 'openai', kind: 'openai', base_url: 'https://api.openai.com/v1', enabled: true, allow_private: false, allow_all_models: false, default_price: null, ceiling_price: null, key_set: true, key_hint: '7f3a', sealed_under: 'aaaa0000bbbb1111', needs_rotation: false, models: 2, created_by: 'github:jdziat', created_at: ago(30 * DAY), updated_at: ago(2 * DAY) },
    { id: 2, name: 'openrouter', kind: 'openrouter', base_url: 'https://openrouter.ai/api/v1', enabled: true, allow_private: false, allow_all_models: false, default_price: null, ceiling_price: null, key_set: true, key_hint: 'c0de', sealed_under: '91ab22c0e17d4f03', needs_rotation: true, models: 2, created_by: 'github:jdziat', created_at: ago(20 * DAY), updated_at: ago(20 * DAY) },
    { id: 3, name: 'local', kind: 'ollama', base_url: 'http://10.0.4.7:11434/v1', enabled: false, allow_private: true, allow_all_models: false, default_price: null, ceiling_price: null, key_set: false, key_hint: '', sealed_under: '', needs_rotation: false, models: 1, created_by: 'github:jdziat', created_at: ago(3 * DAY), updated_at: ago(3 * DAY) },
  ]
  const model = (id: number, p: GatewayProvider, upstream: string, price: GatewayModel['price'], catalog: GatewayModel['catalog'], over: Partial<GatewayModel> = {}): GatewayModel => {
    const card = price ?? catalog
    const source = price ? 'admin' : catalog ? 'catalog' : 'none'
    const enabled = over.enabled ?? true
    return {
      id, provider_id: p.id, provider: p.name, kind: p.kind, alias: `${p.kind}:${upstream}`, upstream_model: upstream, enabled, provider_enabled: p.enabled,
      price, catalog, effective: { source, card }, max_output_tokens: null, callable: enabled && p.enabled && card !== null, created_by: 'github:jdziat', created_at: ago(10 * DAY), updated_at: ago(DAY), ...over,
    }
  }
  const gpt = { input: 2.5, output: 10, cache_read: 1.25, cache_write: 0 }
  const mini = { input: 0.15, output: 0.6, cache_read: 0.075, cache_write: 0 }
  const models: GatewayModel[] = [
    model(1, providers[0], 'gpt-4o', null, gpt),
    model(2, providers[0], 'gpt-4o-mini', null, mini),
    model(3, providers[1], 'anthropic/claude-sonnet-4', { input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 }, null),
    model(4, providers[1], 'deepseek/deepseek-v4.1-flash', null, null),
    model(5, providers[2], 'llama3.1', { input: 0, output: 0, cache_read: 0, cache_write: 0 }, null),
  ]
  const reset = (days: number) => new Date(Date.UTC(new Date(now).getUTCFullYear(), new Date(now).getUTCMonth(), new Date(now).getUTCDate() + days)).toISOString()
  const budgets: GatewayBudget[] = [
    { id: 1, scope: 'server', subject: '', window: 'month', limit_usd: 500, raised_usd: 0, spent_usd: 312.4, held_usd: 1.2, resets_at: reset(18), created_by: 'github:jdziat', updated_at: ago(9 * DAY) },
    { id: 2, scope: 'default', subject: '', window: 'day', limit_usd: 10, raised_usd: 0, spent_usd: 0, held_usd: 0, resets_at: reset(1), created_by: 'github:jdziat', updated_at: ago(9 * DAY) },
    { id: 3, scope: 'person', subject: 'github:ana', window: 'day', limit_usd: 5, raised_usd: 10, spent_usd: 11.8, held_usd: 0.5, resets_at: reset(1), created_by: 'github:jdziat', updated_at: ago(DAY) },
    { id: 4, scope: 'person', subject: 'github:bob', window: 'hour', limit_usd: 0, raised_usd: 0, spent_usd: 0, held_usd: 0, resets_at: new Date(Math.ceil(now / HOUR) * HOUR).toISOString(), created_by: 'github:jdziat', updated_at: ago(DAY) },
  ]
  const raises: GatewayRaise[] = [
    { id: 1, scope: 'person', subject: 'github:ana', window: 'day', add_usd: 10, expires_at: ahead(2 * DAY), active: true, reason: 'release week', granted_by: 'github:jdziat', request_id: 1, revoked_at: null, created_at: ago(DAY) },
    { id: 2, scope: 'server', subject: '', window: 'month', add_usd: 100, expires_at: ago(3 * DAY), active: false, reason: 'migration', granted_by: 'github:jdziat', request_id: null, revoked_at: null, created_at: ago(20 * DAY) },
  ]
  const requests: GatewayRequest[] = [
    { id: 1, subject: 'github:ana', window: 'day', wanted_usd: 25, note: 'release week', status: 'approved', decided_by: 'github:jdziat', decision_note: 'for the week', raise_id: 1, created_at: ago(DAY + HOUR), decided_at: ago(DAY) },
    { id: 2, subject: 'github:carol', window: 'day', wanted_usd: 15, note: 'Reviewing the big migration PR', status: 'pending', decided_by: '', decision_note: '', raise_id: null, created_at: ago(2 * HOUR), decided_at: null },
    { id: 3, subject: 'github:dan', window: 'month', wanted_usd: 200, note: '', status: 'denied', decided_by: 'github:jdziat', decision_note: 'Use the cheaper model', raise_id: null, created_at: ago(5 * DAY), decided_at: ago(4 * DAY) },
  ]
  const usage: GatewayUsage = {
    from: ago(30 * DAY), to: new Date(now).toISOString(), total_usd: 314.7, calls: 4120, estimated_calls: 12,
    by_person: [
      { key: 'github:ana', cost_usd: 142.2, calls: 1800, input_tokens: 21_400_000, output_tokens: 2_900_000 },
      { key: 'github:bob', cost_usd: 98.1, calls: 1500, input_tokens: 15_000_000, output_tokens: 1_700_000 },
      { key: 'github:carol', cost_usd: 74.4, calls: 820, input_tokens: 9_800_000, output_tokens: 1_100_000 },
    ],
    by_model: [
      { key: 'openai:gpt-4o', cost_usd: 210.5, calls: 2400, input_tokens: 30_000_000, output_tokens: 3_200_000 },
      { key: 'openrouter:anthropic/claude-sonnet-4', cost_usd: 104.2, calls: 1720, input_tokens: 16_200_000, output_tokens: 2_500_000 },
    ],
    by_day: Array.from({ length: 7 }, (_, i) => ({ key: new Date(now - (6 - i) * DAY).toISOString().slice(0, 10), cost_usd: 30 + i * 4.5, calls: 500 + i * 20, input_tokens: 4_000_000 + i * 100_000, output_tokens: 500_000 })),
  }
  return { providers, models, budgets, raises, requests, usage }
}

/** What the mock answers when asked for a provider's models: a live list for most kinds, and the bundled one for the rest. */
export function gatewayListing(kind: string, added: Set<string>): ModelListing {
  const card = (input: number, output: number) => ({ input, output, cache_read: 0, cache_write: 0 })
  const entry = (id: string, price: ListedModel['price'], source: ListedModel['price_source'], over: Partial<ListedModel> = {}): ListedModel => ({ id, price, price_source: source, added: added.has(id), ...over })
  const models: Record<string, ListedModel[]> = {
    openai: [entry('gpt-4o', card(2.5, 10), 'catalog'), entry('gpt-4o-mini', card(0.15, 0.6), 'catalog'), entry('o3', card(2, 8), 'catalog'), entry('gpt-5', card(1.25, 10), 'catalog'), entry('text-embedding-3-small', card(0.02, 0), 'catalog')],
    openrouter: [
      entry('anthropic/claude-sonnet-4', card(3, 15), 'provider', { name: 'Anthropic: Claude Sonnet 4', context_length: 200000 }),
      entry('deepseek/deepseek-v4.1-flash', null, 'none', { name: 'DeepSeek: V4.1 Flash', context_length: 128000 }),
      entry('meta-llama/llama-3.3-70b-instruct', card(0.12, 0.3), 'provider', { name: 'Meta: Llama 3.3 70B Instruct', context_length: 131072 }),
    ],
    ollama: [entry('llama3.1', null, 'none'), entry('qwen2.5-coder', null, 'none')],
  }
  const order = (list: ListedModel[]) => list.sort((a, b) => Number(a.added) - Number(b.added) || a.id.localeCompare(b.id))
  const live = models[kind]
  if (live) return { source: 'live', models: order(live) }
  // What the SDK's price catalog holds for a kind, as the server falls back to it when the provider cannot be asked. A custom kind has none.
  const bundled: Record<string, ListedModel[]> = {
    groq: [entry('llama-3.3-70b-versatile', card(0.59, 0.79), 'catalog'), entry('llama-3.1-8b-instant', card(0.05, 0.08), 'catalog')],
    deepseek: [entry('deepseek-chat', card(0.27, 1.1), 'catalog'), entry('deepseek-reasoner', card(0.55, 2.19), 'catalog')],
    mistral: [entry('mistral-large-latest', card(2, 6), 'catalog'), entry('codestral-latest', card(0.3, 0.9), 'catalog')],
  }
  const note = 'the provider could not be reached, so this is the bundled list'
  return { source: 'catalog', note, models: order(bundled[kind] ?? []) }
}
