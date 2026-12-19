import { ExternalLinkIcon } from 'lucide-react'
import { useState } from 'react'
import { Link } from 'react-router'
import { RepoName, When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { Pagination } from '@/components/data-table/pagination'
import { SearchInput } from '@/components/data-table/toolbar'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { useApi } from '@/hooks/use-api'
import { useListState } from '@/hooks/use-list-state'
import { sendJSON, type Paged } from '@/lib/api'
import { formatNumber } from '@/lib/format'
import { session } from '@/lib/session'
import type { AutoLearning, LearningEntry, LearningsRow } from '@/lib/types'

const SORTS = ['repo', 'at', 'entries']
const ASC = ['repo']

/**
 * What the entries of one overlay say, in words. A reviewer that predates the list reports counts
 * only, which is not an overlay of no entries, and the page says which it is.
 */
export function entriesNote(r: LearningsRow): string {
  if (!r.listed) return 'This run did not name its entries'
  if (r.total === 0) return 'The repository holds no learnings'
  const learnings = r.total === 1 ? 'learning' : 'learnings'
  return r.entries && r.entries.length < r.total ? `${formatNumber(r.entries.length)} of ${formatNumber(r.total)} ${learnings}` : `${formatNumber(r.total)} ${learnings}`
}

/** An address the server kept is an absolute http or https one, and only such an address is linked. */
function Source({ url }: { url?: string }) {
  if (!url || !/^https?:\/\//i.test(url)) return <span className="text-muted-foreground">–</span>
  return (
    <a href={url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 hover:underline">
      Source
      <ExternalLinkIcon className="text-muted-foreground size-3" aria-hidden />
      <span className="sr-only"> (opens in a new tab)</span>
    </a>
  )
}

function Scope({ e }: { e: LearningEntry }) {
  const parts = [...(e.languages ?? []), ...(e.paths ?? [])]
  return parts.length ? <span className="font-mono text-[0.75rem]">{parts.join(', ')}</span> : <span className="text-muted-foreground">–</span>
}

function EntriesTable({ row }: { row: LearningsRow }) {
  const entries = row.entries ?? []
  const columns: Column<LearningEntry>[] = [
    { id: 'title', header: 'Learning', required: true, cell: (e) => e.title },
    {
      id: 'classes',
      header: 'Classes',
      cell: (e) => (e.classes?.length ? <span className="flex flex-wrap gap-1">{e.classes.map((c) => <Badge key={c} variant="secondary" className="font-normal">{c}</Badge>)}</span> : <span className="text-muted-foreground">–</span>),
    },
    { id: 'scope', header: 'Applies to', className: 'hidden md:table-cell', cell: (e) => <Scope e={e} /> },
    { id: 'classification', header: 'Kind', className: 'hidden lg:table-cell', cell: (e) => e.classification?.replaceAll('_', ' ') || '–' },
    { id: 'by', header: 'Reported approver', className: 'hidden lg:table-cell', cell: (e) => e.approved_by || '–' },
    { id: 'source', header: 'Source', cell: (e) => <Source url={e.source_url} /> },
  ]
  return (
    <Card>
      <CardHeader>
        <CardTitle>
          <RepoName repo={row.repo} />
        </CardTitle>
        <CardDescription>
          {entriesNote(row)}. As the newest review reported them, <When at={row.at} />
          {row.revision ? <> from revision <span className="font-mono">{row.revision}</span></> : null}. The approver is what the run wrote, not a check that anyone approved it. The text of each learning stays in the repository.
        </CardDescription>
      </CardHeader>
      <CardContent className="px-0">
        {row.listed ? (
          <DataTable columns={columns} rows={entries} rowKey={(e) => e.id} loading={false} caption={`Learnings of ${row.repo}`} bare empty={<EmptyState title="The repository holds no learnings" />} />
        ) : (
          <p className="text-muted-foreground px-4 text-sm">The reviewer that reported this run predates the list, so there are counts and no entries.</p>
        )}
      </CardContent>
    </Card>
  )
}

function provenanceText(a: AutoLearning): string {
  const p = a.provenance
  if (p?.probe_id || (p?.total ?? 0) > 0) {
    return `${formatNumber(p.conforming ?? 0)}/${formatNumber(p.total ?? 0)} sites`
  }
  if ((p?.signals ?? 0) > 0) {
    return `${formatNumber(p.signals ?? 0)} signals · ${formatNumber(p.people ?? 0)} people · ${formatNumber(p.pull_requests ?? 0)} PRs`
  }
  return '–'
}

export default function Learnings() {
  const list = useListState('repo', 'asc', ASC, SORTS)
  const { data, error, loading, reload } = useApi<Paged<LearningsRow>>('/v1/insights/learnings', list.api)
  const days = list.get('days')
  const repo = list.get('repo')
  const auto = useApi<{ items: AutoLearning[] }>('/v1/insights/auto-learnings', { repo: repo || undefined, include_inactive: 1 })
  const [revoking, setRevoking] = useState<string | null>(null)
  const [revokeError, setRevokeError] = useState<string | null>(null)
  const canRevoke = session.roles.includes('admin')
  const autoItems = (auto.data?.items ?? []).filter((a) => typeof a.status === 'string')
  const one = repo && data ? data.items.find((r) => r.repo === repo) : undefined

  async function revoke(id: string) {
    setRevoking(id)
    setRevokeError(null)
    try {
      await sendJSON('POST', `/v1/insights/auto-learnings/${encodeURIComponent(id)}/revoke`, { reason: 'revoked in hub UI' })
      auto.reload()
    } catch (err) {
      setRevokeError(err instanceof Error ? err.message : 'Could not revoke automatic learning')
    } finally {
      setRevoking(null)
    }
  }

  const autoColumns: Column<AutoLearning>[] = [
    { id: 'repo', header: 'Repository', required: true, cell: (a) => <RepoName repo={a.repo} /> },
    { id: 'title', header: 'Automatic learning', required: true, cell: (a) => a.title },
    { id: 'kind', header: 'Kind', className: 'hidden md:table-cell', cell: (a) => <Badge variant="secondary" className="font-normal">{a.kind}</Badge> },
    { id: 'scope', header: 'Scope', className: 'hidden lg:table-cell', cell: (a) => <span className="font-mono text-[0.75rem]">{[a.path, a.class].filter(Boolean).join(' · ') || '–'}</span> },
    { id: 'provenance', header: 'Provenance', className: 'hidden md:table-cell', cell: (a) => <span className="text-muted-foreground text-xs">{provenanceText(a)}</span> },
    {
      id: 'status',
      header: 'Status',
      cell: (a) => (
        <Badge variant={a.status === 'active' ? 'default' : 'outline'} className="font-normal">
          {a.status}
        </Badge>
      ),
    },
    ...(canRevoke
      ? [
          {
            id: 'actions',
            header: '',
            align: 'right' as const,
            cell: (a: AutoLearning) =>
              a.status === 'active' ? (
                <Button size="xs" variant="outline" disabled={revoking === a.id} onClick={() => void revoke(a.id)}>
                  {revoking === a.id ? 'Revoking…' : 'Revoke'}
                </Button>
              ) : null,
          },
        ]
      : []),
  ]

  const columns: Column<LearningsRow>[] = [
    {
      id: 'repo',
      header: 'Repository',
      sort: 'repo',
      required: true,
      cell: (r) => (
        <Link to={{ pathname: '/insights/learnings', search: `?days=${days}&repo=${encodeURIComponent(r.repo)}` }} className="hover:underline">
          <RepoName repo={r.repo} />
        </Link>
      ),
    },
    { id: 'entries', header: 'Learnings', sort: 'entries', align: 'right', cell: (r) => (r.listed ? formatNumber(r.total) : <span className="text-muted-foreground">Not named</span>) },
    { id: 'applied', header: 'Applied in the run', align: 'right', className: 'hidden sm:table-cell', cell: (r) => `${formatNumber(r.retrieved)} of ${formatNumber(r.applicable)}` },
    { id: 'state', header: 'State', className: 'hidden md:table-cell', cell: (r) => <span className="text-muted-foreground">{r.state}</span> },
    { id: 'at', header: 'Newest review', sort: 'at', className: 'hidden sm:table-cell', cell: (r) => <When at={r.at} /> },
  ]

  return (
    <>
      <PageHeader
        title="Learnings"
        description="What each repository's learnings were in the newest review that reported them. The repository's own file is the source: this shows what a run used."
      />
      {one && <EntriesTable row={one} />}
      {repo && data && !one && (
        <p className="text-muted-foreground text-sm">
          No review in this period reported the learnings of <span className="font-mono">{repo}</span>, so there is nothing to list. Clear the repository filter to see the others.
        </p>
      )}
      <DataTable
        columns={columns}
        rows={data?.items ?? []}
        rowKey={(r) => r.repo}
        loading={loading}
        error={error}
        onRetry={reload}
        sort={list.sort}
        order={list.order}
        onSort={list.onSort}
        caption="Learnings by repository"
        toolbar={<SearchInput value={list.q} onChange={list.onSearch} placeholder="Search repositories" label="Search repositories" />}
        empty={<EmptyState title={list.q ? 'No repository matches' : 'No review in this period reported its learnings'} />}
        pager={data && ((position) => <Pagination page={data.page} pageSize={data.page_size} pages={data.pages} total={data.total} onPage={list.onPage} onPageSize={list.onPageSize} position={position} />)}
      />
      {(autoItems.length > 0 || auto.error) && (
        <Card>
          <CardHeader>
            <CardTitle>Automatic learnings</CardTitle>
            <CardDescription>
              Operator-managed conventions and single-file exceptions stored on this server, with measured provenance and expiry. Security and data-loss classes are never suppressed.
            </CardDescription>
          </CardHeader>
          <CardContent className="px-0">
            {revokeError && (
              <div className="px-4 pb-3">
                <Alert variant="destructive">
                  <AlertDescription>{revokeError}</AlertDescription>
                </Alert>
              </div>
            )}
            <DataTable
              columns={autoColumns}
              rows={autoItems}
              rowKey={(a) => a.id}
              loading={false}
              error={auto.error}
              onRetry={auto.reload}
              caption="Automatic learnings"
              bare
              empty={<EmptyState title="No automatic learnings" />}
            />
          </CardContent>
        </Card>
      )}
    </>
  )
}
