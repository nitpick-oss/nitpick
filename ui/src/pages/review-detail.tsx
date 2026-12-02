import { ArrowLeftIcon } from 'lucide-react'
import { useLocation, useParams } from 'react-router'
import { RepoName, ResultBadge } from '@/components/columns'
import { PullRequestButton } from '@/components/forge-link'
import { usePageTitle } from '@/components/layout/page-title'
import { PageHeader } from '@/components/page-header'
import { SeverityBadge } from '@/components/severity-badge'
import { EmptyState, ErrorState } from '@/components/state'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { LinkButton } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { Pagination, PAGE_SIZES } from '@/components/data-table/pagination'
import { useApi } from '@/hooks/use-api'
import { useSearchState } from '@/hooks/use-search-state'
import { ApiError, type Paged } from '@/lib/api'
import { formatDateTime } from '@/lib/format'
import { carry } from '@/lib/scope'
import { severityRank } from '@/lib/severity'
import type { Review, WithheldFinding } from '@/lib/types'
import { notPostedSummary, whyNotPosted } from '@/lib/withheld'

export function reviewTitle(r: Review) {
  return `${r.repo}${r.ref ? ` · ${r.ref}` : r.commit ? ` · ${r.commit.slice(0, 8)}` : ''}`
}

export default function ReviewDetail() {
  const { id = '' } = useParams()
  const { search } = useLocation()
  const { data, error, loading, reload } = useApi<Review>(`/v1/reviews/${encodeURIComponent(id)}`)
  usePageTitle(data ? reviewTitle(data) : undefined)
  const back = (
    <LinkButton variant="ghost" size="sm" className="-ml-2 w-fit" to={{ pathname: '/insights/reviews', search: carry(search) }}>
      <ArrowLeftIcon /> All reviews
    </LinkButton>
  )

  if (error instanceof ApiError && error.status === 404) {
    return (
      <>
        {back}
        <Card>
          <EmptyState title="There is no such review">It may have been sent to a different server, or the link is wrong.</EmptyState>
        </Card>
      </>
    )
  }
  if (error && !data) {
    return (
      <>
        {back}
        <Card>
          <ErrorState error={error} onRetry={reload} />
        </Card>
      </>
    )
  }
  if (!data || loading) {
    return (
      <>
        {back}
        <Skeleton className="h-8 w-72" />
        <Skeleton className="h-40 w-full" />
      </>
    )
  }

  const findings = [...data.findings].sort((a, b) => severityRank(b.severity) - severityRank(a.severity))
  const listed = data.withheld_listed ?? 0
  return (
    <>
      {back}
      <PageHeader title={reviewTitle(data)} description={`Reported ${formatDateTime(data.at)}`} actions={
          <div className="flex flex-wrap items-center gap-2">
            <PullRequestButton repo={data.repo} reference={data.ref} />
            <ResultBadge complete={data.complete} result={data.result} />
          </div>
        } />
      {!data.complete && (
        <Alert variant="destructive">
          <AlertTitle>This review stopped early</AlertTitle>
          <AlertDescription>Its findings may be incomplete. {data.findings.length === 0 && 'No findings were reported before it stopped, which is not a clean result.'}</AlertDescription>
        </Alert>
      )}
      <Card size="sm">
        <CardContent>
          <dl className="grid gap-x-8 gap-y-3 text-sm sm:grid-cols-2 lg:grid-cols-4">
            <Fact label="Repository">
              <RepoName repo={data.repo} />
            </Fact>
            {data.ref && <Fact label="Ref">{data.ref}</Fact>}
            {data.commit && (
              <Fact label="Commit">
                <code className="text-xs break-all">{data.commit}</code>
              </Fact>
            )}
            <Fact label="Findings">
              {data.findings.length}
              {data.truncated ? <span className="text-muted-foreground"> (and {data.truncated} more that were not kept)</span> : null}
            </Fact>
            {data.source && <Fact label="Posted by">{data.source}</Fact>}
            {data.withheld ? (
              <div className="sm:col-span-2 lg:col-span-4">
                <Fact label="Not posted">{notPostedSummary(data.withheld, listed)}</Fact>
              </div>
            ) : null}
          </dl>
        </CardContent>
      </Card>

      <h2 className="text-lg font-semibold tracking-tight">Findings</h2>
      {findings.length === 0 ? (
        <Card>
          <EmptyState title={data.complete ? 'The review finished and reported no findings' : 'No findings were reported before the review stopped'} />
        </Card>
      ) : (
        <ul className="space-y-3">
          {findings.map((f, i) => (
            <li key={`${f.path}:${f.line}:${i}`}>
              <Card size="sm">
                <CardContent className="space-y-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <SeverityBadge severity={f.severity} />
                    {f.class && <Badge variant="outline" className="font-normal">{f.class}</Badge>}
                    <code className="text-muted-foreground text-xs break-all">
                      {f.path}
                      {f.line ? `:${f.line}` : ''}
                    </code>
                  </div>
                  <p className="font-medium">{f.title}</p>
                  {f.rationale && <p className="text-muted-foreground max-w-3xl text-sm leading-relaxed whitespace-pre-wrap">{f.rationale}</p>}
                </CardContent>
              </Card>
            </li>
          ))}
        </ul>
      )}

      {listed > 0 && <NotPosted id={data.id} />}
    </>
  )
}

function Fact({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="space-y-0.5">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd>{children}</dd>
    </div>
  )
}

type Dropped = WithheldFinding & { n: number }

// The page is kept in the address, so a reload and a link to page 3 land where they should.
const PAGING = { page_size: '20' }

/**
 * The findings the reviewer raised and a check dropped, a page at a time. There can be
 * many, so they are not part of the review the page loads, and each page is a request.
 */
function NotPosted({ id }: { id: string }) {
  const { get, set } = useSearchState(PAGING)
  const page = Math.max(1, Math.floor(Number(get('page'))) || 1)
  const size = PAGE_SIZES.includes(get('page_size')) ? Number(get('page_size')) : 20
  const { data, error, loading, reload } = useApi<Paged<WithheldFinding>>(`/v1/reviews/${encodeURIComponent(id)}/withheld`, { page, page_size: size })

  // A finding can be dropped twice and nothing in one says which is which, so a row is named
  // by its place on the page.
  const rows: Dropped[] = (data?.items ?? []).map((w, i) => ({ ...w, n: i }))
  const columns: Column<Dropped>[] = [
    { id: 'severity', header: 'Severity', required: true, cell: (w) => <SeverityBadge severity={w.severity} /> },
    {
      id: 'finding',
      header: 'Finding',
      required: true,
      className: 'whitespace-normal',
      cell: (w) => (
        <div className="min-w-0 space-y-1">
          <p className="font-medium">{w.title}</p>
          <div className="flex flex-wrap items-center gap-2">
            {w.class && (
              <Badge variant="outline" className="font-normal">
                {w.class}
              </Badge>
            )}
            <code className="text-muted-foreground text-xs break-all">
              {w.path}
              {w.line ? `:${w.line}` : ''}
            </code>
          </div>
        </div>
      ),
    },
    {
      id: 'why',
      header: 'Why it was not posted',
      required: true,
      className: 'max-w-md whitespace-normal',
      cell: (w) => (
        <div className="space-y-1">
          <p className="text-sm leading-relaxed">{whyNotPosted(w)}</p>
          {w.rationale && <p className="text-muted-foreground text-xs leading-relaxed whitespace-pre-wrap">{w.rationale}</p>}
        </div>
      ),
    },
  ]

  return (
    <section aria-labelledby="not-posted" className="space-y-3">
      <div>
        <h2 id="not-posted" className="text-lg font-semibold tracking-tight">
          Not posted
        </h2>
        <p className="text-muted-foreground max-w-3xl text-sm">The reviewer raised these and a check dropped them before the review was posted. Read why, and whether the check was right.</p>
      </div>
      <DataTable
        columns={columns}
        rows={rows}
        rowKey={(w) => String(w.n)}
        loading={loading}
        error={error}
        onRetry={reload}
        caption="Findings that were not posted"
        columnsMenu={false}
        empty={<EmptyState title="Nothing on this page">The page asked for is past the last one. Go back to an earlier page.</EmptyState>}
        pager={
          data &&
          ((position) => (
            <Pagination
              page={data.page}
              pageSize={data.page_size}
              pages={data.pages}
              total={data.total}
              onPage={(p) => set({ page: String(p) }, { keepPage: true })}
              onPageSize={(n) => set({ page_size: String(n) })}
              position={position}
            />
          ))
        }
      />
    </section>
  )
}
