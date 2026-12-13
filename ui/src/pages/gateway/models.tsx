import { AlertTriangleIcon, PencilIcon, PlusIcon, Trash2Icon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { useApi } from '@/hooks/use-api'
import { describe, sendJSON } from '@/lib/api'
import { aliasOf, emptyPrice, parseAmount, priceDraftOf, priceLabel, rate, readPrice, type PriceDraft } from '@/lib/gateway'
import type { GatewayModel, GatewayProvider, ListedModel } from '@/lib/types'
import { ModelPicker } from './picker'
import { Choice, Confirm, Failure, RowActions, useAction } from './parts'

type Models = { models: GatewayModel[]; catalog_version: string }

function Price({ m, version }: { m: GatewayModel; version: string }) {
  return m.effective.card ? (
    <div className="text-xs">
      <div>
        {rate(m.effective.card.input)} in, {rate(m.effective.card.output)} out
      </div>
      <div className="text-muted-foreground">{priceLabel(m, version)}</div>
    </div>
  ) : (
    <Badge variant="destructive" title="A dollar cap has nothing to count this model with, so it cannot be called.">
      <AlertTriangleIcon /> No price
    </Badge>
  )
}

export default function GatewayModels() {
  const list = useApi<Models>('/v1/gateway/admin/models')
  const providers = useApi<{ providers: GatewayProvider[] }>('/v1/gateway/admin/providers')
  const [adding, setAdding] = useState(false)
  const [editing, setEditing] = useState<GatewayModel | null>(null)
  const [removing, setRemoving] = useState<GatewayModel | null>(null)
  const [failed, setFailed] = useState<string>()
  const version = list.data?.catalog_version ?? ''
  const unpriced = (list.data?.models ?? []).filter((m) => m.effective.source === 'none').length

  async function toggle(m: GatewayModel) {
    setFailed(undefined)
    try {
      await sendJSON('PUT', `/v1/gateway/admin/models/${m.id}`, { enabled: !m.enabled })
      list.reload()
    } catch (err) {
      setFailed(describe(err))
    }
  }

  const columns: Column<GatewayModel>[] = [
    {
      id: 'alias',
      header: 'Model',
      required: true,
      cell: (m) => (
        <div className="min-w-0">
          <span className="font-medium break-all">{m.alias}</span>
          <div className="text-muted-foreground text-xs break-all">
            {m.provider}, as {m.upstream_model}
          </div>
          {/* The price column needs room a phone does not have, and the price is why this page exists. */}
          <div className="mt-1 sm:hidden">
            <Price m={m} version={version} />
          </div>
          <RowActions>
            <Button variant="outline" size="sm" aria-label={`Edit the model ${m.alias}`} onClick={() => setEditing(m)}>
              <PencilIcon /> Edit
            </Button>
            <Button variant="ghost" size="icon-sm" aria-label={`Remove the model ${m.alias}`} onClick={() => setRemoving(m)}>
              <Trash2Icon />
            </Button>
          </RowActions>
        </div>
      ),
    },
    {
      id: 'price',
      header: 'Price per million tokens',
      className: 'hidden sm:table-cell',
      cell: (m) => <Price m={m} version={version} />,
    },
    {
      id: 'state',
      header: 'Callable',
      className: 'hidden sm:table-cell',
      cell: (m) =>
        m.callable ? (
          <Badge variant="secondary">Yes</Badge>
        ) : (
          <span className="text-muted-foreground text-xs">{!m.provider_enabled ? 'Provider is off' : !m.enabled ? 'Off' : 'No price'}</span>
        ),
    },
    {
      id: 'enabled',
      header: 'On',
      required: true,
      cell: (m) => <Switch checked={m.enabled} onCheckedChange={() => toggle(m)} aria-label={`${m.enabled ? 'Turn off' : 'Turn on'} the model ${m.alias}`} />,
    },
  ]

  return (
    <>
      <PageHeader
        title="Models and prices"
        description={
          <>
            Which models may be called, and what each costs. A price you set wins over the catalog, which comes from SDK {version || 'an unknown release'} and carries no dates.
            A model with no price cannot be called.
          </>
        }
        actions={
          <Button onClick={() => setAdding(true)} disabled={!providers.data || providers.data.providers.length === 0}>
            <PlusIcon /> Add a model
          </Button>
        }
      />
      {unpriced > 0 && (
        <Failure message={`${unpriced} model${unpriced === 1 ? ' has' : 's have'} no price and cannot be called. Edit ${unpriced === 1 ? 'it' : 'each'} to set one.`} />
      )}
      <Failure message={failed} />
      <DataTable
        columns={columns}
        rows={list.data?.models ?? []}
        rowKey={(m) => String(m.id)}
        loading={list.loading}
        error={list.error}
        onRetry={list.reload}
        caption="Models"
        columnsMenu={false}
        empty={<EmptyState title="No models yet">{providers.data?.providers.length === 0 ? 'Add a provider first.' : 'Add the models your people may call.'}</EmptyState>}
      />
      {adding && providers.data && (
        <ModelDialog
          providers={providers.data.providers}
          onClose={() => setAdding(false)}
          onDone={() => {
            setAdding(false)
            list.reload()
          }}
        />
      )}
      {editing && (
        <ModelDialog
          model={editing}
          providers={providers.data?.providers ?? []}
          onClose={() => setEditing(null)}
          onDone={() => {
            setEditing(null)
            list.reload()
          }}
        />
      )}
      {removing && (
        <Confirm
          title="Remove this model?"
          action="Remove"
          danger
          onClose={() => setRemoving(null)}
          onDone={() => {
            setRemoving(null)
            list.reload()
          }}
          change={() => sendJSON('DELETE', `/v1/gateway/admin/models/${removing.id}`)}
        >
          Requests for <strong>{removing.alias}</strong> are refused from the next one. What was already spent stays in the ledger.
        </Confirm>
      )}
    </>
  )
}

function Rate({ id, label, value, onChange, hint }: { id: string; label: string; value: string; onChange: (v: string) => void; hint?: string }) {
  return (
    <div className="space-y-1.5">
      <Label htmlFor={id}>{label}</Label>
      <Input id={id} value={value} onChange={(e) => onChange(e.target.value)} inputMode="decimal" autoComplete="off" placeholder={hint} />
    </div>
  )
}

/** Adds a model, or with one given changes its price, its ceiling and its upstream name. */
function ModelDialog({ model, providers, onClose, onDone }: { model?: GatewayModel; providers: GatewayProvider[]; onClose: () => void; onDone: () => void }) {
  const [providerId, setProviderId] = useState(model ? String(model.provider_id) : providers.length === 1 ? String(providers[0].id) : '')
  const [upstream, setUpstream] = useState(model?.upstream_model ?? '')
  const [alias, setAlias] = useState('')
  const [price, setPrice] = useState<PriceDraft>(model ? priceDraftOf(model.price) : emptyPrice)
  // True while the price in the fields is one a pick put there and the administrator has not touched since.
  const [filled, setFilled] = useState(false)
  const [ceiling, setCeiling] = useState(model?.max_output_tokens ? String(model.max_output_tokens) : '')
  const { busy, error, run } = useAction(onDone)
  const provider = providers.find((p) => String(p.id) === providerId)
  const read = readPrice(price)
  const priceError = typeof read === 'string' ? read : ''
  const ceilingOK = ceiling.trim() === '' || (/^\d+$/.test(ceiling.trim()) && Number(ceiling) > 0 && Number(ceiling) <= 1_000_000)
  const ready = (model !== undefined || (providerId !== '' && upstream.trim() !== '')) && priceError === '' && ceilingOK
  const preview = provider && upstream.trim() ? aliasOf(provider.kind, upstream) : ''

  /** The administrator's own edit to the price, which is theirs from then on and is kept when the provider changes. */
  function edit(next: PriceDraft) {
    setPrice(next)
    setFilled(false)
  }

  /** Choosing a model fills its name and, where the list knows one, its price, which stays editable. A price the provider reported is filled in too, and saving it makes it the administrator's. */
  function pick(m: ListedModel) {
    setUpstream(m.id)
    if (m.price && m.price_source === 'provider') {
      setPrice(priceDraftOf(m.price))
      setFilled(true)
    } else if (filled) {
      setPrice(emptyPrice)
      setFilled(false)
    }
  }

  /** Typing a name makes it a different model from the one picked, so a price the pick filled goes. */
  function type(name: string) {
    setUpstream(name)
    if (filled) {
      setPrice(emptyPrice)
      setFilled(false)
    }
  }

  /** A price a pick filled was for a model of the old provider's list, so it goes with the old provider. A name is kept, since it may have been typed. */
  function chooseProvider(id: string) {
    setProviderId(id)
    if (filled) {
      setPrice(emptyPrice)
      setFilled(false)
    }
  }

  function submit(e: FormEvent) {
    e.preventDefault()
    if (!ready || busy) return
    const card = typeof read === 'string' ? null : read
    const max = ceiling.trim() === '' ? undefined : Number(ceiling)
    if (model) {
      void run(() =>
        sendJSON('PUT', `/v1/gateway/admin/models/${model.id}`, {
          upstream_model: upstream.trim(),
          ...(card ? { price: card } : { clear_price: model.price !== null }),
          ...(max !== undefined ? { max_output_tokens: max } : { clear_max_output_tokens: model.max_output_tokens !== null }),
        }),
      )
      return
    }
    void run(() =>
      sendJSON('POST', '/v1/gateway/admin/models', {
        provider_id: Number(providerId),
        upstream_model: upstream.trim(),
        ...(alias.trim() ? { alias: alias.trim() } : {}),
        ...(card ? { price: card } : {}),
        ...(max !== undefined ? { max_output_tokens: max } : {}),
      }),
    )
  }

  // Typing is kept when the page behind is clicked. Escape and the close button still leave, since they are asked for.
  const dirty = model
    ? upstream !== model.upstream_model || ceiling !== (model.max_output_tokens ? String(model.max_output_tokens) : '') || JSON.stringify(price) !== JSON.stringify(priceDraftOf(model.price))
    : providerId !== '' || upstream !== '' || alias !== '' || ceiling !== '' || JSON.stringify(price) !== JSON.stringify(emptyPrice)

  return (
    <Sheet
      open
      onOpenChange={(open, details) => {
        if (open || busy) return
        if (dirty && details.reason === 'outside-press') return details.cancel()
        onClose()
      }}
    >
      <SheetContent className="data-[side=right]:w-full data-[side=right]:sm:max-w-lg gap-0 p-0">
        <form onSubmit={submit} className="flex min-h-0 flex-1 flex-col">
          <SheetHeader className="gap-1 border-b p-5 pr-14">
            <SheetTitle className="text-lg">{model ? `Edit ${model.alias}` : 'Add a model'}</SheetTitle>
            <SheetDescription>{model ? 'Change what the provider calls it, what it costs, or the answer size a request reserves.' : 'Choose a model a provider offers, or type its name. People can then call it through the gateway.'}</SheetDescription>
          </SheetHeader>
          <div className="min-h-0 flex-1 space-y-7 overflow-y-auto p-5">
            <Section title="Which model">
              {!model && <Choice label="Provider" value={providerId} items={providers.map((p) => ({ value: String(p.id), label: p.name }))} onChange={chooseProvider} />}
              {model ? (
                <div className="space-y-1.5">
                  <Label htmlFor="gw-upstream">The provider&apos;s name for it</Label>
                  <Input id="gw-upstream" value={upstream} onChange={(e) => setUpstream(e.target.value)} placeholder="gpt-4o" autoComplete="off" spellCheck={false} />
                </div>
              ) : (
                <ModelPicker providerId={providerId} value={upstream} onType={type} onPick={pick} />
              )}
              {preview && !model && (
                <p className="text-muted-foreground text-xs">
                  People ask for it as <code className="text-foreground break-all">{alias.trim() || preview}</code>.
                </p>
              )}
              {!model && (
                <div className="space-y-1.5">
                  <Label htmlFor="gw-alias">Name for it here (optional)</Label>
                  <Input id="gw-alias" value={alias} onChange={(e) => setAlias(e.target.value)} placeholder={preview || 'provider:model'} autoComplete="off" spellCheck={false} />
                </div>
              )}
            </Section>
            <Section title="Price" hint="Dollars per million tokens. Leave it empty to use the catalog's, where it has one. A price of zero is a price.">
              <div className="grid grid-cols-2 gap-3">
                <Rate id="gw-in" label="Input" value={price.input} onChange={(v) => edit({ ...price, input: v })} />
                <Rate id="gw-out" label="Output" value={price.output} onChange={(v) => edit({ ...price, output: v })} />
                <Rate id="gw-cr" label="Cache read" value={price.cacheRead} onChange={(v) => edit({ ...price, cacheRead: v })} hint="optional" />
                <Rate id="gw-cw" label="Cache write" value={price.cacheWrite} onChange={(v) => edit({ ...price, cacheWrite: v })} hint="optional" />
              </div>
              {priceError && (
                <p className="text-destructive text-xs" role="alert">
                  {priceError}
                </p>
              )}
              {(price.input || price.output || price.cacheRead || price.cacheWrite) && (
                <Button type="button" variant="link" size="sm" className="h-auto justify-start p-0" onClick={() => edit(emptyPrice)}>
                  Clear the price, to use the catalog&apos;s where it has one
                </Button>
              )}
            </Section>
            <Section title="Spend cap">
              <div className="space-y-1.5">
                <Label htmlFor="gw-ceiling">Answer size to reserve, in tokens (optional)</Label>
                <Input id="gw-ceiling" value={ceiling} onChange={(e) => setCeiling(e.target.value)} inputMode="numeric" autoComplete="off" aria-describedby="gw-ceiling-hint" />
                <p id="gw-ceiling-hint" className="text-muted-foreground text-xs">
                  When a request sets no answer limit, the spend cap reserves room for an answer this long. Blank reserves 32,768. A lower number leaves more room under the cap; it does not shorten answers.
                  {!ceilingOK && parseAmount(ceiling) !== null ? ' It must be a whole number up to 1,000,000.' : ''}
                </p>
              </div>
            </Section>
            <Failure message={error} />
          </div>
          <SheetFooter className="bg-muted/40 flex-row justify-end gap-2 border-t p-4">
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" disabled={!ready || busy}>
              {busy ? 'Saving' : model ? 'Save' : 'Add the model'}
            </Button>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
  )
}

/** A titled group of fields in the drawer, so a long form reads as three short ones. */
function Section({ title, hint, children }: { title: string; hint?: string; children: React.ReactNode }) {
  return (
    <section className="min-w-0 space-y-3">
      <div>
        <h3 className="text-sm font-semibold">{title}</h3>
        {hint && <p className="text-muted-foreground text-xs">{hint}</p>}
      </div>
      {children}
    </section>
  )
}
