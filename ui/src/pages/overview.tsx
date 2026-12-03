import { ArrowRightIcon, TerminalIcon } from 'lucide-react'
import { Link, useLocation } from 'react-router'
import { Bars } from '@/components/bars'
import { DailyChart } from '@/components/daily-chart'
import { DataTable } from '@/components/data-table/data-table'
import { hotspotColumns, reviewColumns, sparkScale } from '@/components/columns'
import { useScope } from '@/components/layout/insights-controls'
import { PageHeader } from '@/components/page-header'
import { StatCard } from '@/components/stat-card'
import { UsageCard } from '@/components/usage-card'
import { UsageChart } from '@/components/usage-chart'
import { EmptyState, ErrorState } from '@/components/state'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { LinkButton } from '@/components/ui/button'
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { Skeleton } from '@/components/ui/skeleton'
import { useApi } from '@/hooks/use-api'
import { useSearchState } from '@/hooks/use-search-state'
import type { Paged } from '@/lib/api'
import { formatCompact, formatDuration } from '@/lib/format'
import { carry } from '@/lib/scope'
import { SEVERITIES } from '@/lib/severity'
import type { Bucket, Hotspot, Overview as OverviewData, ReviewRow, Usage } from '@/lib/types'

const BUCKETS: Bucket[] = ['day', 'week', 'month']

/** What a server that predates the usage fields is read as saying: no review reported. */
const NO_USAGE: Usage = { token_reviews: 0, tokens: 0, duration_reviews: 0, duration_ms: 0, scope_reviews: 0, files: 0, lines: 0 }

const SEV_COLOR: Record<string, string> = { critical: 'text-sev-critical-solid', error: 'text-sev-error-solid', warning: 'text-sev-warning-solid', info: 'text-sev-info-solid', nit: 'text-sev-nit-solid' }

export default function Overview() {
  const { days, repo } = useScope()
  const { search } = useLocation()
  const scope = carry(search)
  // The bucket belongs to the chart and not to the period, so it is read here and does not follow the
  // reader to the other pages. The default is left out of the request and the address.
  const { get, set } = useSearchState({ bucket: 'day' })
  const asked = get('bucket')
  const bucket: Bucket = BUCKETS.includes(asked as Bucket) ? (asked as Bucket) : 'day'
  const ov = useApi<OverviewData>('/v1/insights/overview', { days, repo, bucket: bucket === 'day' ? undefined : bucket })
  const hot = useApi<Paged<Hotspot>>('/v1/insights/hotspots', { days, repo, page_size: 5 })
  const latest = useApi<Paged<ReviewRow>>('/v1/reviews', { days, repo, page_size: 5 })

  const now = ov.data?.overview
  const before = ov.data?.prior
  const baseline = before !== undefined && !before.empty
  const usage = now && (now.usage ?? NO_USAGE)

  if (ov.error && !ov.data) {
    return (
      <>
        <PageHeader title="Overview" />
        <Card>
          <ErrorState error={ov.error} onRetry={ov.reload} />
        </Card>
      </>
    )
  }

  if (now?.empty) {
    return (
      <>
        <PageHeader title="Overview" description="Findings that reviews reported, and where they concentrate." />
        <Card>
          <EmptyState title="No reviews in this period">
            A review shows up here once nitpick posts its report to this server, with a write token in <code className="text-xs">NITPICK_INSIGHTS_TOKEN</code>.
            <pre className="bg-muted mt-4 overflow-x-auto rounded-lg p-3 text-left text-xs">
              <TerminalIcon className="mr-2 inline size-3.5" aria-hidden />
              nitpick review -format json -insights https://HOST -insights-repo OWNER/NAME
            </pre>
          </EmptyState>
        </Card>
      </>
    )
  }

  const rows = hot.data?.items ?? []
  const stat = (key: 'reviews' | 'findings' | 'errors' | 'repos' | 'files') => ({ value: now?.[key], prior: baseline ? before?.[key] : undefined, days })

  return (
    <>
      <PageHeader title="Overview" description="Findings that reviews reported, and where they concentrate." />

      {now && now.incomplete > 0 && (
        <Alert variant="destructive">
          <AlertTitle>{now.incomplete === 1 ? '1 review did not finish' : `${now.incomplete} reviews did not finish`}</AlertTitle>
          <AlertDescription>
            Few or no findings from a review that stopped early is not a clean result.
            <Link
              to={{ pathname: '/insights/reviews', search: `${scope}${scope ? '&' : '?'}complete=false` }}
              aria-label={now.incomplete === 1 ? 'Show the review that did not finish' : `Show the ${now.incomplete} reviews that did not finish`}
              title="Show the reviews that did not finish"
              className="ml-1 inline-flex size-6 items-center justify-center rounded-md align-middle outline-none hover:bg-destructive/10 focus-visible:ring-3 focus-visible:ring-destructive/40"
            >
              <ArrowRightIcon className="size-4" aria-hidden />
            </Link>
          </AlertDescription>
        </Alert>
      )}

      <section aria-label="Totals" className="grid gap-4 sm:grid-cols-2 xl:grid-cols-5">
        <StatCard label="Reviews" {...stat('reviews')} />
        <StatCard label="Findings" worse {...stat('findings')} />
        <StatCard label="Error or critical" worse {...stat('errors')} />
        <StatCard label="Repositories" hint="Reviewed in the period" {...stat('repos')} />
        <StatCard label="Files with findings" hint="Distinct, per repository" {...stat('files')} />
      </section>
      <section aria-label="What the reviews cost and took in" className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <UsageCard
          label="Tokens used"
          value={usage && formatCompact(usage.tokens)}
          reporting={usage?.token_reviews}
          reviews={now?.reviews}
          hint="Prompt and completion, over every model call"
        />
        <UsageCard
          label="Average review time"
          value={usage && usage.duration_reviews > 0 ? formatDuration(usage.duration_ms / usage.duration_reviews) : ''}
          reporting={usage?.duration_reviews}
          reviews={now?.reviews}
          hint="Pipeline time, without queueing"
        />
        <UsageCard
          label="Lines reviewed"
          value={usage && formatCompact(usage.lines ?? 0)}
          reporting={usage && (usage.scope_reviews ?? 0)}
          reviews={now?.reviews}
          hint="Lines added in the diff each run took"
        />
        <UsageCard
          label="Files scanned"
          value={usage && formatCompact(usage.files ?? 0)}
          reporting={usage && (usage.scope_reviews ?? 0)}
          reviews={now?.reviews}
          hint="Files with text in the diff each run took, summed"
        />
      </section>
      {before?.empty && <p className="text-muted-foreground -mt-2 text-sm">No reviews came before this period, so there is nothing to compare these totals with.</p>}

      <Card>
        <CardHeader>
          <CardTitle>Findings per {bucket}</CardTitle>
          <CardDescription>One block per severity in each bar, most severe at the base. The table lists every count.</CardDescription>
          <CardAction>
            <ToggleGroup value={[bucket]} onValueChange={(v) => v[0] && set({ bucket: v[0] })} variant="outline" size="sm" spacing={0} aria-label="Group the chart by">
              {BUCKETS.map((b) => (
                <ToggleGroupItem key={b} value={b} className="px-3">
                  {b === 'day' ? 'Daily' : b === 'week' ? 'Weekly' : 'Monthly'}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
          </CardAction>
        </CardHeader>
        <CardContent>{ov.data ? <DailyChart series={ov.data.series} severities={ov.data.severities} bucket={ov.data.bucket ?? bucket} /> : <Skeleton className="h-64 w-full" />}</CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Reviews per {bucket}</CardTitle>
          <CardDescription>Every review in the period, including the ones that failed. A period with none is a zero.</CardDescription>
        </CardHeader>
        <CardContent>{ov.data ? <UsageChart measure="reviews" series={ov.data.series} bucket={ov.data.bucket ?? bucket} /> : <Skeleton className="h-56 w-full" />}</CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Tokens per {bucket}</CardTitle>
          <CardDescription>Only reviews that reported their tokens are counted, and the table says how many that was.</CardDescription>
        </CardHeader>
        <CardContent>
          {!ov.data ? (
            <Skeleton className="h-56 w-full" />
          ) : (ov.data.overview.usage ?? NO_USAGE).token_reviews === 0 ? (
            <p className="text-muted-foreground text-sm">No review in this period reported its tokens, so there is nothing to draw.</p>
          ) : (
            <UsageChart measure="tokens" series={ov.data.series} bucket={ov.data.bucket ?? bucket} />
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Lines reviewed per {bucket}</CardTitle>
          <CardDescription>Added lines in the diff each run took. Only reviews that reported a scope are counted.</CardDescription>
        </CardHeader>
        <CardContent>
          {!ov.data ? (
            <Skeleton className="h-56 w-full" />
          ) : !(ov.data.overview.usage?.scope_reviews ?? 0) ? (
            <p className="text-muted-foreground text-sm">No review in this period reported a scope, so there is nothing to draw.</p>
          ) : (
            <UsageChart measure="lines" series={ov.data.series} bucket={ov.data.bucket ?? bucket} />
          )}
        </CardContent>
      </Card>

      <div className="grid gap-4 lg:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle>By severity</CardTitle>
          </CardHeader>
          <CardContent>
            {now ? (
              <Bars rows={[...SEVERITIES].reverse().map((s) => ({ label: s, n: now.by_severity[s] ?? 0, className: SEV_COLOR[s] }))} />
            ) : (
              <Skeleton className="h-32 w-full" />
            )}
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>By class</CardTitle>
          </CardHeader>
          <CardContent>{now ? now.by_class.length ? <Bars rows={now.by_class.slice(0, 6).map((c) => ({ label: c.label || 'unclassified', n: c.n }))} /> : <p className="text-muted-foreground text-sm">No findings in this period.</p> : <Skeleton className="h-32 w-full" />}</CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>By category</CardTitle>
            <CardDescription>The model's own grouping, so the labels vary. A finding without one is listed as uncategorised.</CardDescription>
          </CardHeader>
          <CardContent>
            {!now ? (
              <Skeleton className="h-32 w-full" />
            ) : !now.by_category ? (
              <p className="text-muted-foreground text-sm">This server does not report categories.</p>
            ) : now.by_category.length ? (
              <Bars rows={now.by_category.slice(0, 6).map((c) => ({ label: c.label || 'uncategorised', n: c.n }))} />
            ) : (
              <p className="text-muted-foreground text-sm">No findings in this period.</p>
            )}
          </CardContent>
        </Card>
      </div>

      <Card>
        <CardHeader>
          <CardTitle>Where findings concentrate</CardTitle>
          <CardDescription>The files with the most, and the most recent, severe findings.</CardDescription>
          <CardAction>
            <LinkButton variant="ghost" size="sm" to={{ pathname: '/insights/hotspots', search: scope }}>
              All hotspots <ArrowRightIcon />
            </LinkButton>
          </CardAction>
        </CardHeader>
        <CardContent className="px-0">
          <DataTable
            bare
            columns={hotspotColumns(sparkScale(rows), (h) => `?path=${encodeURIComponent(h.path)}&repo=${encodeURIComponent(h.repo)}&days=${days}`).filter((c) => c.id !== 'last')}
            rows={rows}
            rowKey={(h) => `${h.repo}\u0000${h.path}`}
            loading={hot.loading}
            error={hot.error}
            onRetry={hot.reload}
            columnsMenu={false}
            placeholderRows={5}
            caption="The five files with the most findings"
            empty={<EmptyState title="No findings in this period" />}
          />
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Latest reviews</CardTitle>
          <CardAction>
            <LinkButton variant="ghost" size="sm" to={{ pathname: '/insights/reviews', search: scope }}>
              All reviews <ArrowRightIcon />
            </LinkButton>
          </CardAction>
        </CardHeader>
        <CardContent className="px-0">
          <DataTable
            bare
            columns={reviewColumns(scope).filter((c) => ['when', 'repo', 'ref', 'result', 'findings'].includes(c.id))}
            rows={latest.data?.items ?? []}
            rowKey={(r) => r.id}
            loading={latest.loading}
            error={latest.error}
            onRetry={latest.reload}
            columnsMenu={false}
            placeholderRows={5}
            caption="The five latest reviews"
            empty={<EmptyState title="No reviews in this period" />}
          />
        </CardContent>
      </Card>
    </>
  )
}
