import { useId } from 'react'
import { ChevronLeftIcon, ChevronRightIcon, ChevronsLeftIcon, ChevronsRightIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { formatNumber } from '@/lib/format'

export const PAGE_SIZES = ['10', '20', '50', '100']

/** Which end of the table a pager sits at. A table shows the same pager at both. */
export type PagerPosition = 'top' | 'bottom'

/** The bar every pager is drawn in, with its rule on the side that faces the table. */
export const pagerBar = (position: PagerPosition) => (position === 'top' ? 'border-b' : 'border-t')

const BAR = 'flex flex-wrap items-center justify-between gap-3 px-4 py-3'

/** Two pagers share a page, so each names itself, and neither reuses the other's ids. */
const landmark = (position: PagerPosition) => (position === 'top' ? 'Pages, above the table' : 'Pages, below the table')

function RowsPerPage({ value, onChange }: { value: number; onChange: (n: number) => void }) {
  const label = useId()
  return (
    <div className="flex items-center gap-2">
      <span className="text-muted-foreground text-sm" id={label}>
        Rows per page
      </span>
      <Select value={String(value)} onValueChange={(v) => v && onChange(Number(v))}>
        <SelectTrigger size="sm" className="w-[4.5rem]" aria-labelledby={label}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {PAGE_SIZES.map((s) => (
            <SelectItem key={s} value={s}>
              {s}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}

type Props = { page: number; pageSize: number; pages: number; total: number; onPage: (p: number) => void; onPageSize: (n: number) => void; position?: PagerPosition }

/**
 * Page controls for a table. "Showing 21 to 40 of 135" says where the reader is in the whole.
 * A table puts one at each end, so a long page does not have to be scrolled to turn it.
 */
export function Pagination({ page, pageSize, pages, total, onPage, onPageSize, position = 'bottom' }: Props) {
  const from = total === 0 ? 0 : (page - 1) * pageSize + 1
  const to = Math.min(page * pageSize, total)
  const last = Math.max(pages, 1)
  return (
    <div className={`${BAR} ${pagerBar(position)}`}>
      <p className="text-muted-foreground text-sm" aria-live={position === 'bottom' ? 'polite' : undefined}>
        {total === 0 ? 'No rows' : `Showing ${formatNumber(from)} to ${formatNumber(to)} of ${formatNumber(total)}`}
      </p>
      <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
        <RowsPerPage value={pageSize} onChange={onPageSize} />
        <nav className="flex items-center gap-1" aria-label={landmark(position)}>
          <span className="text-muted-foreground mr-2 text-sm tabular-nums">
            Page {formatNumber(Math.min(page, last))} of {formatNumber(last)}
          </span>
          <Button variant="outline" size="icon-sm" onClick={() => onPage(1)} disabled={page <= 1} aria-label="First page">
            <ChevronsLeftIcon />
          </Button>
          <Button variant="outline" size="icon-sm" onClick={() => onPage(page - 1)} disabled={page <= 1} aria-label="Previous page">
            <ChevronLeftIcon />
          </Button>
          <Button variant="outline" size="icon-sm" onClick={() => onPage(page + 1)} disabled={page >= pages} aria-label="Next page">
            <ChevronRightIcon />
          </Button>
          <Button variant="outline" size="icon-sm" onClick={() => onPage(pages)} disabled={page >= pages} aria-label="Last page">
            <ChevronsRightIcon />
          </Button>
        </nav>
      </div>
    </div>
  )
}

/** What a list paged by a cursor can offer: no total and no last page, because the server counts neither. */
export type CursorControls = {
  page: number
  pageSize: number
  /** Rows on this page. */
  count: number
  hasNext: boolean
  canFirst: boolean
  canPrevious: boolean
  onFirst: () => void
  onPrevious: () => void
  onNext: () => void
  onPageSize: (n: number) => void
}

/**
 * The same bar for a list the server pages by a cursor. It says which rows are on screen
 * and what page that is, and leaves out the total and the last page, which no answer
 * from the server gives.
 */
export function CursorPagination({ page, pageSize, count, hasNext, canFirst, canPrevious, onFirst, onPrevious, onNext, onPageSize, position = 'bottom' }: CursorControls & { position?: PagerPosition }) {
  const from = (page - 1) * pageSize + 1
  const to = from + count - 1
  return (
    <div className={`${BAR} ${pagerBar(position)}`}>
      <p className="text-muted-foreground text-sm" aria-live={position === 'bottom' ? 'polite' : undefined}>
        {count === 0 ? 'No rows' : `Showing ${formatNumber(from)} to ${formatNumber(to)}`}
      </p>
      <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
        <RowsPerPage value={pageSize} onChange={onPageSize} />
        <nav className="flex items-center gap-1" aria-label={landmark(position)}>
          <span className="text-muted-foreground mr-2 text-sm tabular-nums">Page {formatNumber(page)}</span>
          <Button variant="outline" size="icon-sm" onClick={onFirst} disabled={!canFirst} aria-label="First page">
            <ChevronsLeftIcon />
          </Button>
          <Button variant="outline" size="icon-sm" onClick={onPrevious} disabled={!canPrevious} aria-label="Previous page">
            <ChevronLeftIcon />
          </Button>
          <Button variant="outline" size="icon-sm" onClick={onNext} disabled={!hasNext} aria-label="Next page">
            <ChevronRightIcon />
          </Button>
        </nav>
      </div>
    </div>
  )
}
