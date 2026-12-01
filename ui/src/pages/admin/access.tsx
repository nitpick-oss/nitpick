import { PlusIcon, SearchIcon, Trash2Icon } from 'lucide-react'
import { Fragment, useState, type FormEvent } from 'react'
import { When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { Pagination } from '@/components/data-table/pagination'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { useApi } from '@/hooks/use-api'
import { canSubmit, groupsFrom, summarize, toRequest, type Draft } from '@/lib/access'
import { describe, getJSON, sendJSON } from '@/lib/api'
import type { AdminOptions, Binding, Effective } from '@/lib/types'

export default function AdminAccess() {
  const list = useApi<{ bindings: Binding[] }>('/v1/admin/bindings')
  const options = useApi<AdminOptions>('/v1/admin/options')
  // The server answers with every binding, so the table pages them here. The page is
  // kept in range, since removing the last binding on a page leaves it past the end.
  const [pageNo, setPageNo] = useState(1)
  const [pageSize, setPageSize] = useState(20)
  const all = list.data?.bindings ?? []
  const pages = Math.max(1, Math.ceil(all.length / pageSize))
  const page = Math.min(pageNo, pages)
  const [adding, setAdding] = useState(false)
  const [removing, setRemoving] = useState<Binding | null>(null)

  const columns: Column<Binding>[] = [
    {
      id: 'who',
      header: 'Who',
      required: true,
      cell: (b) => (
        <div className="min-w-0">
          <span className="font-medium break-all">{b.selector}</span>
          <div className="text-muted-foreground text-xs">
            {b.kind} on {b.provider}
          </div>
        </div>
      ),
    },
    { id: 'role', header: 'Role', required: true, cell: (b) => <code className="bg-muted rounded px-1.5 py-0.5 text-xs">{b.role}</code> },
    { id: 'effect', header: 'Effect', required: true, cell: (b) => (b.deny ? <Badge variant="destructive">Deny</Badge> : <Badge variant="secondary">Grant</Badge>) },
    {
      id: 'added',
      header: 'Added',
      className: 'hidden sm:table-cell',
      cell: (b) => (
        <div className="text-xs">
          <div className="break-all">{b.created_by || 'the server'}</div>
          <When at={b.created_at} />
        </div>
      ),
    },
    {
      id: 'remove',
      header: '',
      required: true,
      align: 'right',
      cell: (b) => (
        <Button variant="ghost" size="icon-sm" aria-label={`Remove: ${summarize(b)}`} onClick={() => setRemoving(b)}>
          <Trash2Icon />
        </Button>
      ),
    },
  ]

  return (
    <>
      <PageHeader
        title="Access"
        description="Roles given to, or denied, a person or a group, on top of the rules in the configuration file. A change applies on the person's next request."
        actions={
          <Button onClick={() => setAdding(true)} disabled={!options.data}>
            <PlusIcon /> Add a binding
          </Button>
        }
      />
      <DataTable
        columns={columns}
        rows={all.slice((page - 1) * pageSize, page * pageSize)}
        rowKey={(b) => String(b.id)}
        loading={list.loading}
        error={list.error}
        onRetry={list.reload}
        caption="Role bindings"
        columnsMenu={false}
        pager={
          list.data &&
          ((position) => (
            <Pagination
              page={page}
              pageSize={pageSize}
              pages={pages}
              total={all.length}
              onPage={setPageNo}
              onPageSize={(n) => {
                setPageSize(n)
                setPageNo(1)
              }}
              position={position}
            />
          ))
        }
        empty={
          <EmptyState title="No bindings yet">Roles come from the configuration file until someone adds a binding here.</EmptyState>
        }
      />
      {options.data && <Lookup options={options.data} />}
      {adding && options.data && (
        <AddDialog
          options={options.data}
          onClose={() => setAdding(false)}
          onDone={() => {
            setAdding(false)
            list.reload()
          }}
        />
      )}
      {removing && (
        <RemoveDialog
          binding={removing}
          onClose={() => setRemoving(null)}
          onDone={() => {
            setRemoving(null)
            list.reload()
          }}
        />
      )}
    </>
  )
}

function Choice({ label, value, items, onChange }: { label: string; value: string; items: { value: string; label: string }[]; onChange: (v: string) => void }) {
  return (
    // A grid with a gap, not space-y: the select keeps a hidden input beside its trigger,
    // and space-y would put a margin above that too, making this column taller than its
    // neighbours.
    <div className="grid gap-1.5">
      <Label>{label}</Label>
      <Select items={items} value={value} onValueChange={(v) => onChange(v ?? '')}>
        <SelectTrigger className="w-full" aria-label={label}>
          <SelectValue placeholder={`Choose a ${label.toLowerCase()}`} />
        </SelectTrigger>
        <SelectContent>
          {items.map((i) => (
            <SelectItem key={i.value} value={i.value}>
              {i.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}

function AddDialog({ options, onClose, onDone }: { options: AdminOptions; onClose: () => void; onDone: () => void }) {
  const [draft, setDraft] = useState<Draft>({ provider: options.providers.length === 1 ? options.providers[0] : '', kind: 'group', selector: '', roles: [], deny: false })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const set = (patch: Partial<Draft>) => setDraft((d) => ({ ...d, ...patch }))

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (!canSubmit(draft) || busy) return
    setBusy(true)
    setError(undefined)
    try {
      await sendJSON('POST', '/v1/admin/bindings', toRequest(draft))
      onDone()
    } catch (err) {
      setError(describe(err))
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <form onSubmit={submit} className="space-y-4">
          <DialogHeader>
            <DialogTitle>Add a binding</DialogTitle>
            <DialogDescription>Give roles to a person or a group, or take them away. It applies on their next request.</DialogDescription>
          </DialogHeader>
          {options.providers.length === 0 ? (
            <Alert variant="destructive">
              <AlertDescription>No sign-in provider is configured, so there is no one a binding could name.</AlertDescription>
            </Alert>
          ) : (
            <>
              <div className="grid grid-cols-2 gap-3">
                <Choice label="Provider" value={draft.provider} items={options.providers.map((p) => ({ value: p, label: p }))} onChange={(provider) => set({ provider })} />
                <Choice
                  label="Applies to"
                  value={draft.kind}
                  items={[
                    { value: 'group', label: 'A group' },
                    { value: 'user', label: 'A person' },
                  ]}
                  onChange={(kind) => set({ kind: kind === 'user' ? 'user' : 'group' })}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="binding-selector">{draft.kind === 'group' ? 'Group name' : "The person's name at the provider"}</Label>
                <Input id="binding-selector" value={draft.selector} onChange={(e) => set({ selector: e.target.value })} autoComplete="off" spellCheck={false} />
                <p className="text-muted-foreground text-xs">
                  {draft.kind === 'group'
                    ? 'Matched against each group the person belongs to. * stands for any run of characters, as in eng-*, but not alone, and not for the oauth2 provider, where the name must be exact.'
                    : "Matched exactly. A person is known by the provider's own stable name for them, which for GitHub is github#id, not the login."}
                </p>
              </div>
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium">Roles</legend>
                <div className="grid gap-2 sm:grid-cols-2">
                  {options.roles.map((role) => (
                    <Label key={role} className="font-normal">
                      <Checkbox
                        checked={draft.roles.includes(role)}
                        onCheckedChange={(on) => set({ roles: on ? [...draft.roles, role] : draft.roles.filter((r) => r !== role) })}
                      />
                      {role}
                    </Label>
                  ))}
                </div>
              </fieldset>
              <Label className="items-start font-normal">
                <Switch checked={draft.deny} onCheckedChange={(deny) => set({ deny })} aria-label="Deny these roles instead of giving them" />
                <span className="space-y-0.5">
                  <span className="block font-medium">Deny these roles instead</span>
                  <span className="text-muted-foreground block text-xs">A deny takes the role away even where a rule grants it. It cannot take the admin role.</span>
                </span>
              </Label>
            </>
          )}
          {error && (
            <Alert variant="destructive" role="alert">
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" disabled={!canSubmit(draft) || busy}>
              {busy ? 'Saving' : 'Add'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function RemoveDialog({ binding, onClose, onDone }: { binding: Binding; onClose: () => void; onDone: () => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()

  async function remove() {
    setBusy(true)
    setError(undefined)
    try {
      await sendJSON('DELETE', `/v1/admin/bindings/${binding.id}`)
      onDone()
    } catch (err) {
      setError(describe(err))
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Remove this binding?</DialogTitle>
          <DialogDescription>{summarize(binding)}. It stops applying on their next request.</DialogDescription>
        </DialogHeader>
        {error && (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button variant="outline" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="destructive" onClick={remove} disabled={busy}>
            {busy ? 'Removing' : 'Remove'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** Asks what roles someone would hold now, from the rules and the bindings. */
function Lookup({ options }: { options: AdminOptions }) {
  const [provider, setProvider] = useState(options.providers.length === 1 ? options.providers[0] : '')
  const [subject, setSubject] = useState('')
  const [groups, setGroups] = useState('')
  const [result, setResult] = useState<Effective>()
  const [error, setError] = useState<string>()
  const [busy, setBusy] = useState(false)

  async function ask(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(undefined)
    setResult(undefined)
    try {
      const params = new URLSearchParams({ provider, subject: subject.trim() })
      for (const g of groupsFrom(groups)) params.append('group', g)
      setResult(await getJSON<Effective>(`/v1/admin/effective?${params}`))
    } catch (err) {
      setError(describe(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>Check someone's access</CardTitle>
        <CardDescription>The roles a person would hold now. The directory is not read, so give the groups they belong to.</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <form onSubmit={ask} className="grid gap-3 sm:grid-cols-[10rem_1fr_1fr_auto] sm:items-end">
          <Choice label="Provider" value={provider} items={options.providers.map((p) => ({ value: p, label: p }))} onChange={setProvider} />
          <div className="space-y-1.5">
            <Label htmlFor="lookup-subject">Name at the provider</Label>
            <Input id="lookup-subject" value={subject} onChange={(e) => setSubject(e.target.value)} autoComplete="off" spellCheck={false} />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="lookup-groups">Groups</Label>
            <Input id="lookup-groups" value={groups} onChange={(e) => setGroups(e.target.value)} placeholder="eng, ops" autoComplete="off" spellCheck={false} />
          </div>
          <Button type="submit" disabled={busy || provider === '' || subject.trim() === ''}>
            <SearchIcon /> Check
          </Button>
        </form>
        {error && (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        )}
        {result && (
          <p role="status" className="text-sm">
            {result.roles.length === 0 ? (
              <>
                <strong>{result.subject}</strong> on {result.provider} holds no role.
              </>
            ) : (
              <>
                <strong>{result.subject}</strong> on {result.provider} holds{' '}
                {result.roles.map((r) => (
                  <Fragment key={r}>
                    <Badge variant="secondary">{r}</Badge>{' '}
                  </Fragment>
                ))}
              </>
            )}
          </p>
        )}
      </CardContent>
    </Card>
  )
}
