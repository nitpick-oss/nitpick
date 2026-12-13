import { CheckIcon } from 'lucide-react'
import { useRef, useState } from 'react'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { useApi } from '@/hooks/use-api'
import { describe } from '@/lib/api'
import { listedPriceLabel, PICK_LIMIT, pickModels } from '@/lib/gateway'
import type { ListedModel, ModelListing } from '@/lib/types'

/**
 * Picks one of the models a provider offers, or takes a name typed by hand. The list is a suggestion: a name
 * that is not on it is still accepted, because a provider may offer a model its list does not show, and the
 * server checks the name as it would one typed anywhere else.
 */
export function ModelPicker({ providerId, value, onType, onPick }: { providerId: string; value: string; onType: (id: string) => void; onPick: (m: ListedModel) => void }) {
  const [search, setSearch] = useState('')
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLUListElement>(null)
  const list = useApi<ModelListing>(providerId ? `/v1/gateway/admin/providers/${providerId}/models` : null)
  const listing = providerId ? list.data : undefined
  const found = listing ? pickModels(listing.models, search) : undefined

  return (
    <div className="space-y-1.5">
      <Label htmlFor="gw-upstream">The provider&apos;s name for it</Label>
      <Input
        id="gw-upstream"
        ref={inputRef}
        onKeyDown={(e) => {
          if (e.key !== 'ArrowDown') return
          const first = listRef.current?.querySelector<HTMLButtonElement>('button:not(:disabled)')
          if (first) {
            e.preventDefault()
            first.focus()
          }
        }}
        value={value}
        onChange={(e) => {
          onType(e.target.value)
          setSearch(e.target.value)
        }}
        placeholder={listing && listing.models.length > 0 ? 'Search the list, or type a name' : 'gpt-4o'}
        autoComplete="off"
        spellCheck={false}
      />
      {providerId && list.loading && !listing && <p className="text-muted-foreground text-xs">Asking the provider for its models.</p>}
      {providerId && list.error !== undefined && !listing && <p className="text-muted-foreground text-xs">The list could not be loaded ({describe(list.error)}). Type the provider&apos;s name for the model.</p>}
      {listing && (
        <p className="text-muted-foreground text-xs" role="status">
          {listing.source === 'live' ? `The provider lists ${listing.models.length} models.` : listing.note ? `${listing.note[0].toUpperCase()}${listing.note.slice(1)}.` : 'This is the bundled list.'}
        </p>
      )}
      {found && found.shown.length > 0 && (
        <ul
          ref={listRef}
          className="max-h-72 divide-y overflow-y-auto rounded-md border"
          aria-label="Models the provider offers"
          onKeyDown={(e) => {
            if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return
            const rows = [...e.currentTarget.querySelectorAll<HTMLButtonElement>('button:not(:disabled)')]
            const at = rows.indexOf(document.activeElement as HTMLButtonElement)
            const next = e.key === 'ArrowDown' ? at + 1 : at - 1
            e.preventDefault()
            if (next < 0) return void inputRef.current?.focus()
            rows[Math.min(next, rows.length - 1)]?.focus()
          }}
        >
          {found.shown.map((m) => (
            <li key={m.id} className="min-w-0">
              <button
                type="button"
                className="hover:bg-accent focus-visible:bg-accent flex w-full min-w-0 flex-col gap-0.5 px-3 py-2 text-left text-sm outline-none disabled:cursor-default disabled:opacity-60"
                onClick={() => {
                  onPick(m)
                  setSearch('')
                }}
                disabled={m.added}
                aria-pressed={m.id === value}
              >
                <span className="flex min-w-0 items-center justify-between gap-3">
                  <span className="min-w-0 truncate font-medium" title={m.id}>
                    {m.id}
                  </span>
                  <span className="flex shrink-0 items-center gap-1.5 text-xs">
                    {m.id === value && <CheckIcon className="size-3.5" aria-label="Chosen" />}
                    {m.added ? <Badge variant="secondary">Added</Badge> : !m.price && <Badge variant="outline">No price</Badge>}
                  </span>
                </span>
                {(m.name || m.context_length) && (
                  <span className="text-muted-foreground block text-xs [overflow-wrap:anywhere]">
                    {[m.name, m.context_length ? `${m.context_length.toLocaleString()} tokens of context` : ''].filter(Boolean).join(', ')}
                  </span>
                )}
                {m.price && !m.added && <span className="block text-xs [overflow-wrap:anywhere]">{listedPriceLabel(m)}</span>}
              </button>
            </li>
          ))}
        </ul>
      )}
      {found && found.matched > PICK_LIMIT && <p className="text-muted-foreground text-xs">{found.matched - PICK_LIMIT} more match. Type more of the name to narrow the list.</p>}
      {found && found.matched === 0 && listing && listing.models.length > 0 && search.trim() !== '' && (
        <p className="text-muted-foreground text-xs">Nothing on the list matches. The name you typed will be used as it is.</p>
      )}
    </div>
  )
}
