import { PlusIcon, Trash2Icon, TrendingUpIcon, Undo2Icon } from 'lucide-react'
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
import { formatDateTime } from '@/lib/format'
import { budgetBody, budgetProblem, MAX_RAISE_DAYS, raiseBody, raiseProblem, scopeLabel, usd, used, WINDOWS, type BudgetDraft, type RaiseDraft } from '@/lib/gateway'
import type { BudgetScope, BudgetWindow, GatewayBudget, GatewayRaise } from '@/lib/types'
import { Choice, Confirm, Failure, RowActions, useAction } from './parts'

const SCOPES: { value: BudgetScope; label: string }[] = [
  { value: 'server', label: 'Whole server' },
  { value: 'person', label: 'One person' },
  { value: 'default', label: 'Default for people with none' },
]
const WINDOW_ITEMS = WINDOWS.map((w) => ({ value: w, label: w }))

function Meter({ budget }: { budget: GatewayBudget }) {
  const share = used(budget)
  return (
    <div className="min-w-24 space-y-1 sm:min-w-32">
      <div className="bg-muted h-1.5 overflow-hidden rounded-full" role="img" aria-label={`${Math.round(share * 100)} percent used`}>
        <div className={share >= 1 ? 'bg-destructive h-full' : share >= 0.8 ? 'bg-amber-500 h-full' : 'bg-primary h-full'} style={{ width: `${share * 100}%` }} />
      </div>
      <div className="text-muted-foreground text-xs">
        {usd(budget.spent_usd + budget.held_usd)} of {usd(budget.limit_usd + budget.raised_usd)}
      </div>
    </div>
  )
}

export default function GatewayBudgets() {
  const budgets = useApi<{ budgets: GatewayBudget[] }>('/v1/gateway/admin/budgets')
  const raises = useApi<{ raises: GatewayRaise[] }>('/v1/gateway/admin/raises')
  const [editing, setEditing] = useState<{ budget?: GatewayBudget } | null>(null)
  const [raising, setRaising] = useState<GatewayBudget | 'new' | null>(null)
  const [removing, setRemoving] = useState<GatewayBudget | null>(null)
  const [revoking, setRevoking] = useState<GatewayRaise | null>(null)
  const reload = () => {
    budgets.reload()
    raises.reload()
  }

  const columns: Column<GatewayBudget>[] = [
    {
      id: 'who',
      header: 'Whose',
      required: true,
      cell: (b) => (
        <div className="min-w-0">
          <span className="font-medium break-all">{scopeLabel(b.scope, b.subject)}</span>
          <div className="text-muted-foreground text-xs">per {b.window}</div>
          <RowActions>
            <Button variant="outline" size="sm" onClick={() => setEditing({ budget: b })} aria-label={`Change the limit of ${scopeLabel(b.scope, b.subject)} per ${b.window}`}>
              Change limit
            </Button>
            {b.scope !== 'default' && (
              <Button variant="outline" size="sm" onClick={() => setRaising(b)} aria-label={`Raise ${scopeLabel(b.scope, b.subject)} per ${b.window} for a while`}>
                <TrendingUpIcon /> Raise
              </Button>
            )}
            <Button variant="ghost" size="icon-sm" aria-label={`Remove the budget of ${scopeLabel(b.scope, b.subject)} per ${b.window}`} onClick={() => setRemoving(b)}>
              <Trash2Icon />
            </Button>
          </RowActions>
        </div>
      ),
    },
    { id: 'used', header: 'Spent against it', required: true, cell: (b) => <Meter budget={b} /> },
    {
      id: 'limit',
      header: 'Limit',
      className: 'hidden md:table-cell',
      cell: (b) => (
        <div className="text-xs">
          <div className="font-medium">{usd(b.limit_usd)}</div>
          {b.raised_usd > 0 && <div className="text-muted-foreground">+ {usd(b.raised_usd)} raised</div>}
        </div>
      ),
    },
    { id: 'resets', header: 'Resets', className: 'hidden md:table-cell', cell: (b) => <When at={b.resets_at} /> },
  ]

  const raiseColumns: Column<GatewayRaise>[] = [
    {
      id: 'who',
      header: 'Raised',
      required: true,
      cell: (r) => (
        <div className="min-w-0">
          <span className="font-medium break-all">{scopeLabel(r.scope, r.subject)}</span>
          <div className="text-muted-foreground text-xs">
            +{usd(r.add_usd)} per {r.window}
          </div>
        </div>
      ),
    },
    {
      id: 'ends',
      header: 'Ends',
      required: true,
      cell: (r) =>
        r.revoked_at ? (
          <Badge variant="outline" title={formatDateTime(r.revoked_at)}>
            Revoked
          </Badge>
        ) : r.active ? (
          <When at={r.expires_at} />
        ) : (
          <Badge variant="secondary">Ended</Badge>
        ),
    },
    { id: 'why', header: 'Why', className: 'hidden md:table-cell', cell: (r) => <span className="text-xs break-words">{r.reason || (r.request_id ? `Request ${r.request_id}` : '')}</span> },
    { id: 'by', header: 'Given by', className: 'hidden lg:table-cell', cell: (r) => <span className="text-xs break-all">{r.granted_by}</span> },
    {
      id: 'revoke',
      header: '',
      required: true,
      align: 'right',
      cell: (r) =>
        r.active ? (
          <Button variant="ghost" size="icon-sm" aria-label={`End the raise of ${usd(r.add_usd)} for ${scopeLabel(r.scope, r.subject)} now`} onClick={() => setRevoking(r)}>
            <Undo2Icon />
          </Button>
        ) : null,
    },
  ]

  return (
    <>
      <PageHeader
        title="Budgets"
        description="Caps on spend over an hour, a day, a week or a month, counted in UTC. Every cap that applies to a request must have room. A person with none of their own is held to the default."
        actions={
          <div className="flex gap-2">
            <Button variant="outline" onClick={() => setRaising('new')}>
              <TrendingUpIcon /> Raise for a while
            </Button>
            <Button onClick={() => setEditing({})}>
              <PlusIcon /> Set a budget
            </Button>
          </div>
        }
      />
      <DataTable
        columns={columns}
        rows={budgets.data?.budgets ?? []}
        rowKey={(b) => String(b.id)}
        loading={budgets.loading}
        error={budgets.error}
        onRetry={budgets.reload}
        caption="Budgets"
        columnsMenu={false}
        empty={<EmptyState title="No budgets, so no limit">Requests are allowed and recorded, and nothing caps them. Set one to cap spend.</EmptyState>}
      />
      <h2 className="text-lg font-semibold tracking-tight">Raises</h2>
      <p className="text-muted-foreground -mt-3 max-w-2xl text-sm">A raise adds to a cap until it ends, and then falls away by itself. One given from a person&apos;s request names the request.</p>
      <DataTable
        columns={raiseColumns}
        rows={raises.data?.raises ?? []}
        rowKey={(r) => String(r.id)}
        loading={raises.loading}
        error={raises.error}
        onRetry={raises.reload}
        caption="Raises"
        columnsMenu={false}
        empty={<EmptyState title="No raises in force">Raise a cap here, or approve a person&apos;s request.</EmptyState>}
      />
      {editing && (
        <BudgetDialog
          budget={editing.budget}
          onClose={() => setEditing(null)}
          onDone={() => {
            setEditing(null)
            reload()
          }}
        />
      )}
      {raising && (
        <RaiseDialog
          budget={raising === 'new' ? undefined : raising}
          onClose={() => setRaising(null)}
          onDone={() => {
            setRaising(null)
            reload()
          }}
        />
      )}
      {removing && (
        <Confirm
          title="Remove this budget?"
          action="Remove"
          danger
          onClose={() => setRemoving(null)}
          onDone={() => {
            setRemoving(null)
            reload()
          }}
          change={() => sendJSON('DELETE', `/v1/gateway/admin/budgets/${removing.id}`)}
        >
          {scopeLabel(removing.scope, removing.subject)} will have no {removing.window} cap
          {removing.scope === 'person' ? ', unless a default applies' : ''}. Whatever is spent is still counted for the other caps.
        </Confirm>
      )}
      {revoking && (
        <Confirm
          title="End this raise now?"
          action="End the raise"
          onClose={() => setRevoking(null)}
          onDone={() => {
            setRevoking(null)
            reload()
          }}
          change={() => sendJSON('DELETE', `/v1/gateway/admin/raises/${revoking.id}`)}
        >
          The cap of {scopeLabel(revoking.scope, revoking.subject)} per {revoking.window} drops by {usd(revoking.add_usd)} from the next request.
        </Confirm>
      )}
    </>
  )
}

function BudgetDialog({ budget, onClose, onDone }: { budget?: GatewayBudget; onClose: () => void; onDone: () => void }) {
  const [draft, setDraft] = useState<BudgetDraft>({
    scope: budget?.scope ?? 'person',
    subject: budget?.subject ?? '',
    window: budget?.window ?? 'day',
    limit: budget ? String(budget.limit_usd) : '',
  })
  const { busy, error, run } = useAction(onDone)
  const problem = budgetProblem(draft)
  const fixed = budget !== undefined

  function submit(e: FormEvent) {
    e.preventDefault()
    if (problem || busy) return
    void run(() => sendJSON('PUT', '/v1/gateway/admin/budgets', budgetBody(draft)))
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <form onSubmit={submit} className="space-y-4">
          <DialogHeader>
            <DialogTitle>{fixed ? 'Change the limit' : 'Set a budget'}</DialogTitle>
            <DialogDescription>
              {fixed ? 'The new limit applies to the next request.' : 'Setting one that exists changes its limit.'} A limit of zero blocks every request that costs anything.
            </DialogDescription>
          </DialogHeader>
          <div className="grid grid-cols-2 gap-3">
            <Choice label="Applies to" value={draft.scope} items={SCOPES} disabled={fixed} onChange={(scope) => setDraft({ ...draft, scope: scope as BudgetScope, subject: scope === 'person' ? draft.subject : '' })} />
            <Choice label="Window" value={draft.window} items={WINDOW_ITEMS} disabled={fixed} onChange={(window) => setDraft({ ...draft, window: window as BudgetWindow })} />
          </div>
          {draft.scope === 'person' && (
            <div className="space-y-1.5">
              <Label htmlFor="gw-subject">Person</Label>
              <Input id="gw-subject" value={draft.subject} onChange={(e) => setDraft({ ...draft, subject: e.target.value })} placeholder="oidc:ana" disabled={fixed} autoComplete="off" spellCheck={false} />
              <p className="text-muted-foreground text-xs">As the server knows them: the sign-in provider, a colon, and who. It is who approved their sign-in.</p>
            </div>
          )}
          <div className="space-y-1.5">
            <Label htmlFor="gw-limit">Limit, in dollars</Label>
            <Input id="gw-limit" value={draft.limit} onChange={(e) => setDraft({ ...draft, limit: e.target.value })} inputMode="decimal" autoComplete="off" />
          </div>
          {problem && draft.limit !== '' && <p className="text-destructive text-xs" role="alert">{problem}</p>}
          <Failure message={error} />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" disabled={problem !== '' || busy}>
              {busy ? 'Saving' : 'Save'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RaiseDialog({ budget, onClose, onDone }: { budget?: GatewayBudget; onClose: () => void; onDone: () => void }) {
  const [draft, setDraft] = useState<RaiseDraft>({
    scope: budget && budget.scope !== 'default' ? budget.scope : 'person',
    subject: budget?.subject ?? '',
    window: budget?.window ?? 'day',
    amount: '',
    days: '7',
    reason: '',
  })
  const { busy, error, run } = useAction(onDone)
  const problem = raiseProblem(draft)
  const fixed = budget !== undefined

  function submit(e: FormEvent) {
    e.preventDefault()
    if (problem || busy) return
    void run(() => sendJSON('POST', '/v1/gateway/admin/raises', raiseBody(draft)))
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <form onSubmit={submit} className="space-y-4">
          <DialogHeader>
            <DialogTitle>Raise a cap for a while</DialogTitle>
            <DialogDescription>It adds to the limit and ends by itself. For a lasting change, change the limit instead.</DialogDescription>
          </DialogHeader>
          <div className="grid grid-cols-2 gap-3">
            <Choice label="Applies to" value={draft.scope} items={SCOPES.filter((s) => s.value !== 'default')} disabled={fixed} onChange={(scope) => setDraft({ ...draft, scope: scope as BudgetScope, subject: scope === 'person' ? draft.subject : '' })} />
            <Choice label="Window" value={draft.window} items={WINDOW_ITEMS} disabled={fixed} onChange={(window) => setDraft({ ...draft, window: window as BudgetWindow })} />
          </div>
          {draft.scope === 'person' && (
            <div className="space-y-1.5">
              <Label htmlFor="gw-raise-subject">Person</Label>
              <Input id="gw-raise-subject" value={draft.subject} onChange={(e) => setDraft({ ...draft, subject: e.target.value })} placeholder="oidc:ana" disabled={fixed} autoComplete="off" spellCheck={false} />
            </div>
          )}
          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1.5">
              <Label htmlFor="gw-add">Add, in dollars</Label>
              <Input id="gw-add" value={draft.amount} onChange={(e) => setDraft({ ...draft, amount: e.target.value })} inputMode="decimal" autoComplete="off" />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="gw-days">For how many days</Label>
              <Input id="gw-days" value={draft.days} onChange={(e) => setDraft({ ...draft, days: e.target.value })} inputMode="numeric" autoComplete="off" />
              <p className="text-muted-foreground text-xs">1 to {MAX_RAISE_DAYS}.</p>
            </div>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="gw-reason">Why (optional)</Label>
            <Textarea id="gw-reason" value={draft.reason} onChange={(e) => setDraft({ ...draft, reason: e.target.value })} maxLength={500} rows={2} />
          </div>
          {problem && draft.amount !== '' && <p className="text-destructive text-xs" role="alert">{problem}</p>}
          <Failure message={error} />
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" disabled={problem !== '' || busy}>
              {busy ? 'Raising' : 'Raise it'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
