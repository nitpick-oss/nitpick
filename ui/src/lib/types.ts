// The shapes the insights and notary routes answer with. They mirror the Go
// structs' JSON tags; the server is the source of truth.
import type { Paged } from './api'

export type Finding = {
  path: string
  line: number
  end_line?: number
  severity: string
  class: string
  category?: string
  title: string
  rationale?: string
  /** Why no check settled the finding. Empty for one that was settled. */
  unresolved?: string
}

/** A finding the reviewer raised and a later check dropped, with the check and its reason. */
export type WithheldFinding = Finding & {
  /** The check that dropped it. */
  by: string
  reason: string
  /** Set when the check agreed it was real and rated it below the minimum severity. */
  revised?: string
}

export type FindingRow = Finding & { repo: string; review_id: string; /** The review's pull request, pull/N. */ ref?: string; commit?: string; at: string }

export type ReviewRow = {
  id: string
  repo: string
  ref?: string
  commit?: string
  result: string
  at: string
  complete: boolean
  findings: number
  errors: number
  worst?: string
  withheld?: number
}

/** One cause of an incomplete review. kind is unread, stage, practices, result, unknown or other. */
export type IncompleteReason = { kind: string; name?: string; detail?: string }

export type Review = {
  id: string
  repo: string
  ref?: string
  commit?: string
  at: string
  result: string
  complete: boolean
  /** Why the review did not finish. Absent on a complete review and on one kept before causes were stored. */
  incomplete?: IncompleteReason[]
  /** How many findings the review has. They are read a page at a time, not carried here. */
  findings_total: number
  truncated?: number
  /** How many findings were dropped before posting. */
  withheld?: number
  /** How many of them have their details kept, read a page at a time. Fewer than withheld for a review kept before the details were, or one with an entry that could not be read. */
  withheld_listed?: number
  source?: string
}

/** One page of a review's findings. total is what matched and all is what the review has. */
export type FindingsPage = Paged<Finding> & {
  all: number
  /** The classes of the whole review, so choosing one does not empty the choices. */
  classes: string[]
}

export type RepoRow = { repo: string; reviews: number; findings: number; errors: number; last: string }

/** One learning as a run reported it. The body stays in the repository and is not here. */
export type LearningEntry = {
  id: string
  title: string
  classes?: string[]
  languages?: string[]
  paths?: string[]
  classification?: string
  /** An absolute http or https address, or absent: the server keeps no other. */
  source_url?: string
  /** What the poster wrote, not a record that anyone approved it. */
  approved_by?: string
  content_hash?: string
}

/**
 * The overlay the newest review of a repository held. entries is present only when one repository
 * is asked for, and listed says whether the report named its entries at all: a reviewer that
 * predates the list reports counts only.
 */
export type LearningsRow = {
  repo: string
  at: string
  commit?: string
  review: string
  state: string
  revision?: string
  digest?: string
  applicable: number
  retrieved: number
  total: number
  listed: boolean
  entries?: LearningEntry[]
}

export type AutoLearningProvenance = {
  signals?: number
  people?: number
  pull_requests?: number
  conforming?: number
  total?: number
  probe_id?: string
}

export type AutoLearning = {
  id: string
  repo: string
  kind: 'exception' | 'convention' | string
  path?: string
  class?: string
  title: string
  guidance: string
  provenance: AutoLearningProvenance
  created_at: string
  expires_at: string
  revoked_at?: string
  revoked_by?: string
  retract_reason?: string
  status: 'active' | 'expired' | 'revoked' | string
}

export type Hotspot = {
  repo: string
  path: string
  score: number
  findings: number
  recent: number
  prior: number
  worst: string
  trend: 'up' | 'down' | 'flat'
  baseline: boolean
  delta: number
  last: string
  spark: number[]
}

export type OverviewTotals = {
  reviews: number
  findings: number
  errors: number
  repos: number
  files: number
  incomplete: number
  empty: boolean
  by_severity: Record<string, number>
  by_class: { label: string; n: number }[]
  /** Absent from a server that predates it, which reads as no breakdown to show. */
  by_category?: { label: string; n: number }[]
  /**
   * What the period's reviews cost. Each total covers only the reviews that reported it. Absent from
   * a server that predates it, which the page reads as no review having reported.
   */
  usage?: Usage
}

/**
 * Tokens and time as the reviews of a period reported them. token_reviews and duration_reviews
 * are how many reviews each total covers, so a period where none reported is told apart from one
 * whose reviews used nothing.
 */
export type Usage = {
  token_reviews: number
  tokens: number
  duration_reviews: number
  duration_ms: number
  /** How many reviews reported what they read, and the files and added lines they read. Absent from an older server. */
  scope_reviews?: number
  files?: number
  lines?: number
}

export type Overview = {
  overview: OverviewTotals
  prior: OverviewTotals
  series: DayPoint[]
  /** What one point of the series covers. The server answers with the one that was asked for. */
  bucket: Bucket
  /** The severities the server reports, least severe first. The chart takes its series from this. */
  severities: string[]
}

export type Bucket = 'day' | 'week' | 'month'

/**
 * One point of the overview series: a day, or a week or month folded from days. day is the first
 * day it covers, through the last, and days how many it covers, so a bucket cut short by the edge
 * of the period can be told from a whole one. by_severity has every severity as a key, and sums to
 * findings.
 */
export type DayPoint = {
  day: string
  through: string
  days: number
  reviews: number
  findings: number
  errors: number
  by_severity: Record<string, number>
  /** Tokens over the token_reviews of this point's reviews that reported them: a lower bound when that is fewer than reviews. Both are absent from a server that predates them. */
  tokens?: number
  token_reviews?: number
  /** Added lines over the scope_reviews of this point's reviews that reported a scope, read the way tokens is. */
  lines?: number
  scope_reviews?: number
}

export type Facets = { repos: string[]; classes: string[]; severities: string[] }

export type RecordSummary = {
  hash: string
  created: string
  tool: string
  provider: string
  model: string
  source: string
  effort?: string
  complete: boolean
  batches: number
  answers: number
  clears: number
}

export type RecordView = {
  hash: string
  tool: string
  provider: string
  model: string
  source: string
  effort: string
  complete: boolean
  created: string
  clears: number
  cleared_by: string[]
  answers: { request: string; slot: string; text: string; unusable: boolean }[]
}

/** A role given to, or denied, a person or a group, kept by an administrator. */
export type Binding = {
  id: number
  provider: string
  kind: 'user' | 'group'
  selector: string
  role: string
  deny: boolean
  created_by: string
  created_at: string
}

/** What a binding may name: the providers that are configured and the roles some component declares. */
export type AdminOptions = {
  providers: string[]
  roles: string[]
  token_roles: Record<string, string[]>
  local_users_enabled?: boolean
  smtp_configured?: boolean
  public_url?: string
}

/** A local password account managed in the database or loaded from users_file. */
export type LocalUser = {
  id: number
  username: string
  email: string
  source: 'database' | 'file'
  active: boolean
  revocation_gen: number
  created_by: string
  created_at: string
  updated_at: string
  last_login_at: string | null
}

/** A single-use onboarding link as listed by /v1/admin/invites. */
export type UserInvite = {
  id: number
  hint: string
  username: string
  email: string
  roles: string[]
  note: string
  created_by: string
  created_at: string
  expires_at: string
  used_at: string | null
  used_by: string
  status: 'pending' | 'used' | 'expired'
}

/** Metadata returned when minting a one-time password reset link. */
export type PasswordResetInfo = {
  id: number
  user_id: number
  username: string
  hint: string
  created_by: string
  created_at: string
  expires_at: string
}

export type CreatedInvite = {
  invite: UserInvite
  path: string
  url: string
  email_sent: boolean
  email_error?: string
}

export type CreatedReset = {
  reset: PasswordResetInfo
  path: string
  url: string
  email_sent: boolean
  email_error?: string
}

/** One server setting as the administrator's page shows it. A secret reference carries no value, only that one is set. */
export type SettingRow = {
  key: string
  kind: 'string' | 'bool' | 'duration' | 'list' | 'url' | 'secret' | 'unknown'
  source: 'file' | 'database' | 'default' | ''
  set: boolean
  secret: boolean
  overridden: boolean
  value?: unknown
  updated_by?: string
}

/** What the server says about itself on the System page. It holds no secret and no connection string. */
export type SystemInfo = {
  version: string
  commit: string
  go_version: string
  platform: string
  /** False when the build was not given a version, so "dev" is told apart from a release. */
  stamped: boolean
  components: string[]
  providers: string[]
  database: string
  started: string
  uptime_seconds: number
  limits: Record<string, string>
}

/** One insights MCP tool as GET /v1/insights/mcp describes it. */
export type MCPToolInfo = {
  name: string
  title: string
  description: string
  read_only: boolean
  idempotent: boolean
  requires_write: boolean
}

/** One SEP-2640 agent skill served by the insights MCP endpoint. */
export type MCPSkillInfo = {
  name: string
  uri: string
  description: string
  requires_write: boolean
  resources: string[]
}

/** What GET /v1/insights/mcp returns for the MCP & Agents hub page. */
export type MCPInfo = {
  endpoint: string
  extension: string
  instructions: string
  tools: MCPToolInfo[]
  skills: MCPSkillInfo[]
}

/** A provisioned machine credential as the server lists it. It never carries the secret. */
export type MachineToken = {
  id: number
  /** The person the token's gateway spend is counted against: an approver, or "token:" and the name of one made by hand. */
  owner?: string
  component: string
  name: string
  role: string
  hint: string
  created_by: string
  created_at: string
  expires_at: string | null
  last_used_at: string | null
}

/** One line of the audit trail. */
export type AuditEvent = {
  id: number
  at: string
  actor: string
  action: string
  target: string
  outcome: string
  detail: string
}

/** The roles a person would hold now, from the rules and the bindings. */
export type Effective = { provider: string; subject: string; groups: string[]; roles: string[] }

/** What the gateway offers an administrator to fill a form from. */
export type GatewayOptions = {
  kinds: { kind: string; suggested_base_url: string; catalog: boolean; local: boolean }[]
  catalog_version: string
  current_key: string
}

/** A registered provider. The key is never in it: only whether one is set, and its end. */
export type GatewayProvider = {
  id: number
  name: string
  kind: string
  base_url: string
  enabled: boolean
  allow_private: boolean
  allow_all_models: boolean
  default_price: PriceCard | null
  ceiling_price: PriceCard | null
  key_set: boolean
  key_hint: string
  sealed_under: string
  needs_rotation: boolean
  models: number
  created_by: string
  created_at: string
  updated_at: string
}

/** A price in dollars per million tokens. */
export type PriceCard = { input: number; output: number; cache_read: number; cache_write: number }

/** The price a model is held to and where it came from: the administrator, the SDK catalog, or none. */
export type EffectivePrice = { source: 'admin' | 'catalog' | 'provider_listing' | 'provider_default' | 'ceiling' | 'sdk_estimate' | 'none'; card: PriceCard | null }

export type GatewayModel = {
  id: number
  provider_id: number
  provider: string
  kind: string
  alias: string
  upstream_model: string
  enabled: boolean
  provider_enabled: boolean
  price: PriceCard | null
  catalog: PriceCard | null
  effective: EffectivePrice
  max_output_tokens: number | null
  callable: boolean
  created_by: string
  created_at: string
  updated_at: string
}

/** A model a provider offers. A suggestion for the form to fill from: adding it is checked as if it were typed. */
export type ListedModel = {
  id: string
  name?: string
  context_length?: number
  /** What the catalog charges, or what the provider says it charges, or null when neither is known. */
  price: PriceCard | null
  price_source: 'catalog' | 'provider' | 'none'
  added: boolean
}

/** A provider's models, and whether they came from the provider ("live") or from the bundled prices ("catalog"). */
export type ModelListing = { source: 'live' | 'catalog'; note?: string; models: ListedModel[] }

export type BudgetWindow = 'hour' | 'day' | 'week' | 'month'
export type BudgetScope = 'server' | 'person' | 'default'

export type GatewayBudget = {
  id: number
  scope: BudgetScope
  subject: string
  window: BudgetWindow
  limit_usd: number
  raised_usd: number
  spent_usd: number
  held_usd: number
  resets_at: string
  created_by: string
  updated_at: string
}

export type GatewayRaise = {
  id: number
  scope: BudgetScope
  subject: string
  window: BudgetWindow
  add_usd: number
  expires_at: string
  active: boolean
  reason: string
  granted_by: string
  request_id: number | null
  revoked_at: string | null
  created_at: string
}

export type GatewayRequest = {
  id: number
  subject: string
  window: BudgetWindow
  wanted_usd: number
  note: string
  status: 'pending' | 'approved' | 'denied'
  decided_by: string
  decision_note: string
  raise_id: number | null
  created_at: string
  decided_at: string | null
}

export type UsageLine = { key: string; calls: number; input_tokens: number; output_tokens: number; cost_usd: number }

export type GatewayUsage = {
  from: string
  to: string
  total_usd: number
  calls: number
  estimated_calls: number
  by_person: UsageLine[]
  by_model: UsageLine[]
  by_day: UsageLine[]
}
