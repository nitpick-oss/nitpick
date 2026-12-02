import { useMemo, useState } from 'react'
import { Link } from 'react-router'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { CursorPagination } from '@/components/data-table/pagination'
import { ClearFilters, SearchInput } from '@/components/data-table/toolbar'
import { When } from '@/components/columns'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { ExternalLinkButton } from '@/components/ui/button'
import { useApi } from '@/hooks/use-api'
import { useCursorPager, useUrlCursorStore } from '@/hooks/use-cursor-pager'
import { useSearchState } from '@/hooks/use-search-state'
import { formatNumber } from '@/lib/format'
import type { RecordSummary } from '@/lib/types'

type Listing = { records: RecordSummary[]; next_cursor: string }

const keys: Record<string, (r: RecordSummary) => string | number> = {
  created: (r) => r.created,
  model: (r) => r.model,
  tool: (r) => r.tool,
  status: (r) => Number(r.complete),
  answers: (r) => r.answers,
  source: (r) => r.source,
}

/** A model name with a break allowed after each slash, so a phone wraps it where a person would. */
function breakable(name: string) {
  return name.split(/(?<=[/])/).flatMap((part, i) => (i === 0 ? [part] : [<wbr key={i} />, part]))
}

// The notary lists records newest first by cursor, so a page of them is all it can
// order. Pressing a header orders the page that is on screen, and says so.
export default function Records() {
  const { get, set } = useSearchState()
  const model = get('model')
  const version = get('version')
  const [sort, setSort] = useState('created')
  const [order, setOrder] = useState<'asc' | 'desc'>('desc')
  const pager = useCursorPager(useUrlCursorStore(20), `${model}\u0000${version}`)
  const { data, error, loading, reload } = useApi<Listing>('/v1/records/view', { limit: pager.pageSize, cursor: pager.cursor, model, version })
  const filtered = Boolean(model || version)

  const rows = useMemo(() => {
    const key = keys[sort]
    const list = [...(data?.records ?? [])]
    if (key) list.sort((a, b) => (key(a) < key(b) ? -1 : key(a) > key(b) ? 1 : 0) * (order === 'asc' ? 1 : -1))
    return list
  }, [data, sort, order])

  const columns: Column<RecordSummary>[] = [
    {
      id: 'created',
      header: 'Created',
      sort: 'created',
      required: true,
      cell: (r) => (
        <Link to={`/notary/records/${r.hash}`} className="hover:underline">
          <When at={r.created} />
        </Link>
      ),
    },
    { id: 'model', header: 'Model', sort: 'model', className: 'whitespace-normal max-sm:max-w-32', cell: (r) => <span className="font-mono text-[0.8rem]">{breakable(r.model)}</span> },
    { id: 'tool', header: 'Version', sort: 'tool', className: 'hidden md:table-cell', cell: (r) => <code className="text-xs">{r.tool}</code> },
    {
      id: 'status',
      header: 'Status',
      sort: 'status',
      cell: (r) => (r.complete ? <Badge variant="secondary" className="font-normal">Replays</Badge> : <Badge variant="outline" className="bg-sev-warning-bg text-sev-warning border-transparent font-normal">Resumes</Badge>),
    },
    { id: 'answers', header: 'Answers', sort: 'answers', align: 'right', cell: (r) => `${formatNumber(r.answers)} of ${formatNumber(r.batches)}` },
    { id: 'source', header: 'Written by', sort: 'source', className: 'hidden lg:table-cell', cell: (r) => r.source },
    {
      id: 'record',
      header: 'Record',
      className: 'hidden sm:table-cell',
      cell: (r) => (
        <Link to={`/notary/records/${r.hash}`} className="hover:underline">
          <code className="text-xs">{r.hash.slice(0, 12)}</code>
        </Link>
      ),
    },
  ]

  const reset = () => {
    set({ model: '', version: '', cursor: '' })
  }

  return (
    <>
      <PageHeader title="Records" description="Model answers kept from past reviews, so a repeat review replays them and an interrupted one asks only for what is missing. Newest first; sorting reorders only this page." />
      <DataTable
        columns={columns}
        rows={rows}
        rowKey={(r) => r.hash}
        loading={loading}
        error={error}
        onRetry={reload}
        sort={sort}
        order={order}
        onSort={(k) => (k === sort ? setOrder((o) => (o === 'asc' ? 'desc' : 'asc')) : (setSort(k), setOrder(k === 'model' || k === 'tool' || k === 'source' ? 'asc' : 'desc')))}
        caption="Notary records"
        toolbar={
          <>
            <SearchInput value={model} onChange={(v) => set({ model: v, cursor: '' })} placeholder="Model (exact)" label="Filter by model, exactly" />
            <SearchInput value={version} onChange={(v) => set({ version: v, cursor: '' })} placeholder="Version (exact)" label="Filter by version, exactly" />
            <ClearFilters show={filtered} onClear={reset} />
          </>
        }
        empty={filtered ? <FilteredEmpty /> : <NoRecordsYet />}
        pager={(position) => <CursorPagination {...pager.controls(data?.next_cursor, rows.length)} position={position} />}
      />
    </>
  )
}

// The two empty states say different things and must not stand in for each other: a filter that
// matches nothing is fixed by resetting it, and an empty store is fixed by running a review.
function FilteredEmpty() {
  return <EmptyState title="No record matches this filter">Reset the filter to see every record.</EmptyState>
}

const notaryDocs = 'https://github.com/nitpick-oss/nitpick/blob/main/docs/notary.md#using-one'

function NoRecordsYet() {
  return (
    <EmptyState
      title="No records yet"
      action={
        <ExternalLinkButton variant="outline" size="sm" href={notaryDocs}>
          How a review saves a record
        </ExternalLinkButton>
      }
    >
      A record is the model answers from one review, kept so the same review can run again without calling the model. A review saves one here when it runs with{' '}
      <code className="text-xs">-notary</code> set to this server&apos;s address.
    </EmptyState>
  )
}
