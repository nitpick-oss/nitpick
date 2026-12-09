import { useState, type ReactNode } from 'react'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { describe } from '@/lib/api'

/** A labelled choice from a short list. */
export function Choice({ label, value, items, onChange, disabled }: { label: string; value: string; items: { value: string; label: string }[]; onChange: (v: string) => void; disabled?: boolean }) {
  return (
    <div className="grid gap-1.5">
      <Label>{label}</Label>
      <Select items={items} value={value} onValueChange={(v) => onChange(v ?? '')} disabled={disabled}>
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

export function Failure({ message }: { message?: string }) {
  if (!message) return null
  return (
    <Alert variant="destructive" role="alert">
      <AlertDescription>{message}</AlertDescription>
    </Alert>
  )
}

/**
 * A change the server may refuse, run behind a button. It keeps the sentence the server gave
 * and shows it where the person is looking, and does not close until the change was made.
 */
export function useAction(onDone: () => void) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  async function run(change: () => Promise<unknown>) {
    setBusy(true)
    setError(undefined)
    try {
      await change()
      onDone()
    } catch (err) {
      setError(describe(err))
      setBusy(false)
    }
  }
  return { busy, error, run }
}

export function Confirm({ title, children, action, danger, onClose, onDone, change }: {
  title: string
  children: ReactNode
  action: string
  danger?: boolean
  onClose: () => void
  onDone: () => void
  change: () => Promise<unknown>
}) {
  const { busy, error, run } = useAction(onDone)
  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{children}</DialogDescription>
        </DialogHeader>
        <Failure message={error} />
        <DialogFooter>
          <Button variant="outline" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant={danger ? 'destructive' : 'default'} onClick={() => run(change)} disabled={busy}>
            {busy ? 'Working' : action}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/**
 * The buttons of a table row, drawn under the row's name and not in a column of their own. A column
 * of buttons is the first thing a phone's width cuts off, and a row that cannot be acted on from a
 * phone is a row an administrator cannot act on away from a desk.
 */
export function RowActions({ children }: { children: ReactNode }) {
  return <div className="mt-1.5 flex flex-wrap items-center gap-1">{children}</div>
}
