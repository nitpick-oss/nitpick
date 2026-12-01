import { type FormEvent, useState } from 'react'
import { When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { CursorPagination } from '@/components/data-table/pagination'
import { useApi } from '@/hooks/use-api'
import { useCursorPager, useLocalCursorStore } from '@/hooks/use-cursor-pager'
import { cursorPage } from '@/lib/cursor-page'
import { outcomeVariant } from '@/lib/access'
import type { AuditEvent } from '@/lib/types'

export default function AdminAudit() {
  // What is typed is not asked for until it is submitted: the server matches an
  // actor or an action exactly, so a search per keystroke would find nothing.
  const [actor, setActor] = useState('')
  const [action, setAction] = useState('')
  const [applied, setApplied] = useState({ actor: '', action: '' })
  const filtered = applied.actor !== '' || applied.action !== ''
  // No list key: the position lives in the page, and every filter change returns to the
  // first page, so a remembered cursor is rewritten on the way forward before it is read.
  const pager = useCursorPager(useLocalCursorStore(50))
  const { data, loading, error, reload } = useApi('/v1/admin/audit', { ...applied, limit: pager.pageSize, before: pager.cursor }, cursorPage<AuditEvent>('events'))
  const items = data?.items ?? []

  const columns: Column<AuditEvent>[] = [
    { id: 'when', header: 'When', required: true, cell: (e) => <When at={e.at} /> },
    { id: 'actor', header: 'Who', required: true, cell: (e) => <span className="break-all">{e.actor || 'the server'}</span> },
    { id: 'action', header: 'Action', required: true, cell: (e) => <code className="bg-muted rounded px-1.5 py-0.5 text-xs">{e.action}</code> },
    { id: 'target', header: 'Target', className: 'hidden md:table-cell', cell: (e) => <span className="break-words">{e.target}</span> },
    { id: 'outcome', header: 'Outcome', required: true, cell: (e) => <Badge variant={outcomeVariant(e.outcome)}>{e.outcome}</Badge> },
    { id: 'detail', header: 'Detail', className: 'hidden lg:table-cell', cell: (e) => <span className="text-muted-foreground text-xs break-words">{e.detail}</span> },
  ]

  function apply(e: FormEvent) {
    e.preventDefault()
    setApplied({ actor: actor.trim(), action: action.trim() })
    pager.reset()
  }

  function clear() {
    setActor('')
    setAction('')
    setApplied({ actor: '', action: '' })
    pager.reset()
  }

  return (
    <>
      <PageHeader title="Audit log" description="Who signed in and who changed access, newest first. Events older than the retention period are removed." />
      <DataTable
        columns={columns}
        rows={items}
        rowKey={(e) => String(e.id)}
        loading={loading}
        error={error}
        onRetry={reload}
        caption="Audit events"
        columnsMenu={false}
        toolbar={
          <form onSubmit={apply} className="flex flex-wrap items-end gap-2">
            <div className="space-y-1">
              <Label htmlFor="audit-actor">Who</Label>
              <Input id="audit-actor" value={actor} onChange={(e) => setActor(e.target.value)} placeholder="oidc:alice" className="w-48" autoComplete="off" spellCheck={false} />
            </div>
            <div className="space-y-1">
              <Label htmlFor="audit-action">Action</Label>
              <Input id="audit-action" value={action} onChange={(e) => setAction(e.target.value)} placeholder="binding.create" className="w-48" autoComplete="off" spellCheck={false} />
            </div>
            <Button type="submit" variant="outline" size="sm">
              Filter
            </Button>
            {(filtered || actor !== '' || action !== '') && (
              <Button type="button" variant="ghost" size="sm" onClick={clear}>
                Clear
              </Button>
            )}
          </form>
        }
        empty={
          filtered ? (
            <EmptyState title="No events match">Who and Action are matched exactly, so check the spelling.</EmptyState>
          ) : (
            <EmptyState title="No events yet">Sign-ins and changes to access appear here.</EmptyState>
          )
        }
        pager={(position) => <CursorPagination {...pager.controls(data?.next ? String(data.next) : undefined, items.length)} position={position} />}
      />
    </>
  )
}
