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
import { ClearFilters, FilterSelect, SearchInput } from '@/components/data-table/toolbar'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { Pagination, PAGE_SIZES } from '@/components/data-table/pagination'
import { useApi } from '@/hooks/use-api'
import { useListState } from '@/hooks/use-list-state'
import { useSearchState } from '@/hooks/use-search-state'
import { ApiError, type Paged } from '@/lib/api'
import { formatDateTime } from '@/lib/format'
import { incompleteLines } from '@/lib/incomplete'
import { carry } from '@/lib/scope'
import { SEVERITIES } from '@/lib/severity'
import type { Finding, FindingsPage, Review, WithheldFinding } from '@/lib/types'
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
          <AlertDescription>
            <p>Its findings may be incomplete. {data.findings_total === 0 && 'No findings were reported before it stopped, which is not a clean result.'}</p>
            <ul className="mt-2 list-disc pl-5" aria-label="Why it stopped">
              {incompleteLines(data.incomplete).map((line, i) => (
                <li key={i} className="break-words">{line}</li>
              ))}
            </ul>
          </AlertDescription>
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
              {data.findings_total}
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

      <RaisedFindings review={data} />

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

// The page is kept in the address, so a reload and a link to page 3 land where they should. It has
// its own keys because the findings above it have the page and page_size of every other list.
const PAGING = { np_page_size: '20' }

/**
 * The findings the reviewer raised and a check dropped, a page at a time. There can be
 * many, so they are not part of the review the page loads, and each page is a request.
 */
function NotPosted({ id }: { id: string }) {
  const { get, set } = useSearchState(PAGING, 'np_page')
  const page = Math.max(1, Math.floor(Number(get('np_page'))) || 1)
  const size = PAGE_SIZES.includes(get('np_page_size')) ? Number(get('np_page_size')) : 20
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
              onPage={(p) => set({ np_page: String(p) }, { keepPage: true })}
              onPageSize={(n) => set({ np_page_size: String(n) })}
              position={position}
            />
          ))
        }
      />
    </section>
  )
}

const SORTS = ['severity', 'path', 'class']
const ASC = ['path', 'class']
const SETTLED = [
  { value: 'true', label: 'Settled' },
  { value: 'false', label: 'Not settled' },
]

/**
 * The findings the review posted, a page at a time, narrowed and ordered by the address. A
 * review can hold hundreds, so the page asks for twenty and says how many matched and how
 * many exist, and each way of showing none says which one it is.
 */
function RaisedFindings({ review }: { review: Review }) {
  const list = useListState('severity', 'desc', ASC, SORTS)
  const severity = list.get('severity')
  const cls = list.get('class')
  const settled = list.get('settled')
  const path = list.get('path')
  const filtered = Boolean(list.q || severity || cls || settled || path)
  // A review that reported nothing has nothing to ask for. The page says so from the count it
  // already has, and does not draw a table over an answer it knows.
  const none = review.findings_total === 0
  const { data, error, loading, reload } = useApi<FindingsPage>(none ? null : `/v1/reviews/${encodeURIComponent(review.id)}/findings`, {
    page: list.page,
    page_size: list.pageSize,
    sort: list.sort,
    order: list.order,
    q: list.q,
    severity,
    class: cls,
    settled,
    path,
  })

  const columns: Column<Finding & { n: number }>[] = [
    { id: 'severity', header: 'Severity', sort: 'severity', required: true, cell: (f) => <SeverityBadge severity={f.severity} /> },
    {
      id: 'finding',
      header: 'Finding',
      required: true,
      className: 'min-w-64 whitespace-normal',
      cell: (f) => (
        <div className="min-w-0 space-y-1">
          <p className="font-medium">{f.title}</p>
          {f.rationale && <p className="text-muted-foreground max-w-3xl text-sm leading-relaxed whitespace-pre-wrap">{f.rationale}</p>}
          {f.unresolved && (
            <p className="text-xs">
              <Badge variant="outline" className="mr-1.5 font-normal">
                Not settled
              </Badge>
              <span className="text-muted-foreground">{f.unresolved}</span>
            </p>
          )}
        </div>
      ),
    },
    {
      id: 'path',
      header: 'File',
      sort: 'path',
      className: 'max-w-64',
      cell: (f) => (
        <code className="text-muted-foreground text-xs break-all whitespace-normal">
          {f.path}
          {f.line ? `:${f.line}` : ''}
        </code>
      ),
    },
    {
      id: 'class',
      header: 'Class',
      sort: 'class',
      cell: (f) =>
        f.class ? (
          <Badge variant="outline" className="font-normal">
            {f.class}
          </Badge>
        ) : null,
    },
  ]
  const rows = (data?.items ?? []).map((f, n) => ({ ...f, n }))

  return (
    <section aria-labelledby="raised" className="space-y-3">
      <div>
        <h2 id="raised" className="text-lg font-semibold tracking-tight">
          Findings
        </h2>
        {data && !none && (
          <p className="text-muted-foreground text-sm">{filtered ? `${data.total} of ${data.all} findings match these filters.` : `${data.all} ${data.all === 1 ? 'finding' : 'findings'}.`}</p>
        )}
      </div>
      {none ? (
        <Card>
          <EmptyState title={review.complete ? 'The review finished and reported no findings' : 'No findings were reported before the review stopped'}>
            {review.complete ? 'Nothing was raised, so there is nothing to filter.' : 'That is not a clean result. The review did not finish, so the code may still have problems it did not get to.'}
          </EmptyState>
        </Card>
      ) : (
        <DataTable
          columns={columns}
          rows={rows}
          rowKey={(f) => `${list.page}:${f.n}`}
          loading={loading}
          error={error}
          onRetry={reload}
          sort={list.sort}
          order={list.order}
          onSort={list.onSort}
          caption="Findings of this review"
          columnsMenu={false}
          toolbar={
            <>
              <SearchInput value={list.q} onChange={list.onSearch} placeholder="Search title, reason and file" label="Search findings" />
              <FilterSelect label="Severity" any="Any severity" value={severity} onChange={(v) => list.set({ severity: v })} options={[...SEVERITIES].reverse().map((s) => ({ value: s, label: `${s[0].toUpperCase()}${s.slice(1)}` }))} className="w-36" />
              <FilterSelect label="Class" any="Any class" value={cls} onChange={(v) => list.set({ class: v })} options={(data?.classes ?? []).map((c) => ({ value: c, label: c }))} className="w-36" />
              <FilterSelect label="Settled" any="Settled or not" value={settled} onChange={(v) => list.set({ settled: v })} options={SETTLED} className="w-40" />
              <SearchInput value={path} onChange={(v) => list.set({ path: v })} placeholder="File path" label="Filter by file" />
              <ClearFilters show={filtered} onClear={() => list.set({ q: '', severity: '', class: '', settled: '', path: '' })} />
            </>
          }
          empty={
            data && data.total > 0 ? (
              <EmptyState title="Nothing on this page">The page asked for is past the last one. Go back to an earlier page.</EmptyState>
            ) : (
              <EmptyState title="No finding matches these filters">
                The review has {data?.all ?? 'some'} findings, so this is a result and not a gap. Reset the filters to see them.
              </EmptyState>
            )
          }
          pager={
            data &&
            ((position) => (
              <Pagination page={data.page} pageSize={data.page_size} pages={data.pages} total={data.total} onPage={list.onPage} onPageSize={list.onPageSize} position={position} />
            ))
          }
        />
      )}
    </section>
  )
}
