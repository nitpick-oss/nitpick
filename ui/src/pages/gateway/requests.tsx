import { useState, type FormEvent } from 'react'
import { When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { useApi } from '@/hooks/use-api'
import { sendJSON } from '@/lib/api'
import { endOf, MAX_RAISE_DAYS, parseAmount, parseRaiseDays, usd, MAX_USD } from '@/lib/gateway'
import type { GatewayRequest } from '@/lib/types'
import { Failure, RowActions, useAction } from './parts'

const STATUS: Record<GatewayRequest['status'], 'default' | 'secondary' | 'outline'> = { pending: 'default', approved: 'secondary', denied: 'outline' }

export default function GatewayRequests() {
  const list = useApi<{ requests: GatewayRequest[] }>('/v1/gateway/admin/requests')
  const [deciding, setDeciding] = useState<{ request: GatewayRequest; approve: boolean } | null>(null)
  const open = (list.data?.requests ?? []).filter((r) => r.status === 'pending').length

  const columns: Column<GatewayRequest>[] = [
    {
      id: 'who',
      header: 'Person',
      required: true,
      cell: (r) => (
        <div className="min-w-0">
          <span className="font-medium break-all">{r.subject}</span>
          <div className="text-muted-foreground text-xs">
            asks for {usd(r.wanted_usd)} more per {r.window}
          </div>
          {r.status === 'pending' ? (
            <RowActions>
              <Button size="sm" onClick={() => setDeciding({ request: r, approve: true })} aria-label={`Approve the request of ${r.subject}`}>
                Approve
              </Button>
              <Button variant="outline" size="sm" onClick={() => setDeciding({ request: r, approve: false })} aria-label={`Deny the request of ${r.subject}`}>
                Deny
              </Button>
            </RowActions>
          ) : (
            r.decision_note && <div className="text-muted-foreground mt-1 text-xs break-words">“{r.decision_note}”</div>
          )}
        </div>
      ),
    },
    { id: 'note', header: 'Note', className: 'hidden md:table-cell', cell: (r) => <span className="text-xs break-words">{r.note}</span> },
    { id: 'when', header: 'Asked', className: 'hidden sm:table-cell', cell: (r) => <When at={r.created_at} /> },
    {
      id: 'status',
      header: 'Status',
      required: true,
      cell: (r) => (
        <div className="text-xs">
          <Badge variant={STATUS[r.status]} className="capitalize">
            {r.status}
          </Badge>
          {r.status !== 'pending' && <div className="text-muted-foreground mt-1 break-all">by {r.decided_by}</div>}
        </div>
      ),
    },
  ]

  return (
    <>
      <PageHeader
        title="Requests"
        description={`People ask for more room here, from nitpick gateway request. Approving makes a raise for the amount and time you choose, which need not be what was asked. ${open} waiting.`}
      />
      <DataTable
        columns={columns}
        rows={list.data?.requests ?? []}
        rowKey={(r) => String(r.id)}
        loading={list.loading}
        error={list.error}
        onRetry={list.reload}
        caption="Requests for more"
        columnsMenu={false}
        empty={<EmptyState title="No requests">When someone asks for more room it appears here.</EmptyState>}
      />
      {deciding && (
        <DecideDialog
          {...deciding}
          onClose={() => setDeciding(null)}
          onDone={() => {
            setDeciding(null)
            list.reload()
          }}
        />
      )}
    </>
  )
}

function DecideDialog({ request, approve, onClose, onDone }: { request: GatewayRequest; approve: boolean; onClose: () => void; onDone: () => void }) {
  const [amount, setAmount] = useState(String(request.wanted_usd))
  const [days, setDays] = useState('7')
  const [note, setNote] = useState('')
  const { busy, error, run } = useAction(onDone)
  const a = parseAmount(amount)
  const d = parseRaiseDays(days)
  const problem = !approve ? '' : a === null || a <= 0 ? 'The amount is more than $0.' : a > MAX_USD ? 'That amount is a mistake.' : d === null ? `A raise lasts from 1 to ${MAX_RAISE_DAYS} days.` : ''

  function submit(e: FormEvent) {
    e.preventDefault()
    if (problem || busy) return
    const path = `/v1/gateway/admin/requests/${request.id}/${approve ? 'approve' : 'deny'}`
    void run(() => sendJSON('POST', path, approve ? { add_usd: a ?? 0, expires_at: endOf(d ?? 1), note: note.trim() } : { note: note.trim() }))
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <form onSubmit={submit} className="space-y-4">
          <DialogHeader>
            <DialogTitle>{approve ? 'Approve the request' : 'Deny the request'}</DialogTitle>
            <DialogDescription>
              {request.subject} asked for {usd(request.wanted_usd)} more per {request.window}
              {request.note ? `: “${request.note}”` : ''}.
            </DialogDescription>
          </DialogHeader>
          {approve && (
            <div className="grid grid-cols-2 gap-3">
              <div className="space-y-1.5">
                <Label htmlFor="gw-grant">Give, in dollars</Label>
                <Input id="gw-grant" value={amount} onChange={(e) => setAmount(e.target.value)} inputMode="decimal" autoComplete="off" />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="gw-grant-days">For how many days</Label>
                <Input id="gw-grant-days" value={days} onChange={(e) => setDays(e.target.value)} inputMode="numeric" autoComplete="off" />
              </div>
            </div>
          )}
          <div className="space-y-1.5">
            <Label htmlFor="gw-note">Note to them (optional)</Label>
            <Textarea id="gw-note" value={note} onChange={(e) => setNote(e.target.value)} maxLength={500} rows={2} />
          </div>
          {problem && <p className="text-destructive text-xs" role="alert">{problem}</p>}
          <Failure message={error} />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" variant={approve ? 'default' : 'destructive'} disabled={problem !== '' || busy}>
              {busy ? 'Saving' : approve ? 'Approve' : 'Deny'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
