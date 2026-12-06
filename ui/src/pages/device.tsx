import { CheckCircle2Icon, XCircleIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { useSearchParams } from 'react-router'
import { PageHeader } from '@/components/page-header'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { getJSON, sendJSON } from '@/lib/api'
import { describeGrant, deviceMessage, readCode, type DevicePending } from '@/lib/device'

type Outcome = 'approved' | 'denied'

/**
 * Where a person approves the sign-in a command line asked for. The command line shows a
 * code and this address; the page shows what the code is for before anything is granted,
 * because a code is only worth approving by someone who recognises the request behind it.
 */
export default function Device() {
  const [params] = useSearchParams()
  const [typed, setTyped] = useState(params.get('code') ?? '')
  const [pending, setPending] = useState<DevicePending | null>(null)
  const [outcome, setOutcome] = useState<Outcome | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const code = readCode(typed)

  async function look(e: FormEvent) {
    e.preventDefault()
    // Narrows the type. The disabled button is what keeps a bad code from getting here:
    // a browser does not submit by Enter while the submit button is disabled.
    if (!code) return
    setBusy(true)
    setError(null)
    try {
      setPending(await getJSON<DevicePending>('/v1/device/pending', { user_code: code }))
    } catch (err) {
      setPending(null)
      setError(deviceMessage(err))
    } finally {
      setBusy(false)
    }
  }

  async function decide(approve: boolean) {
    if (!pending) return
    setBusy(true)
    setError(null)
    try {
      await sendJSON('POST', '/v1/device/decision', { user_code: pending.user_code, approve })
      setOutcome(approve ? 'approved' : 'denied')
      setPending(null)
    } catch (err) {
      setError(deviceMessage(err))
    } finally {
      setBusy(false)
    }
  }

  if (outcome) {
    return (
      <div className="flex flex-col gap-6">
        <PageHeader title="Sign in a command line" />
        <Alert>
          {outcome === 'approved' ? <CheckCircle2Icon /> : <XCircleIcon />}
          <AlertTitle>{outcome === 'approved' ? 'Approved' : 'Denied'}</AlertTitle>
          <AlertDescription>
            {outcome === 'approved'
              ? 'Go back to the terminal. It signs in within a few seconds. You can close this page.'
              : 'Nothing was granted. The command line is told, and its code no longer works.'}
          </AlertDescription>
        </Alert>
      </div>
    )
  }

  return (
    <div className="flex flex-col gap-6">
      <PageHeader title="Sign in a command line" description="Approve the request that nitpick login is waiting on. Only approve a request you just made yourself." />

      {error && (
        <Alert variant="destructive" role="alert">
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      )}

      {!pending && (
        <Card className="max-w-lg">
          <form onSubmit={look}>
            <CardHeader>
              <CardTitle>Enter the code</CardTitle>
              <CardDescription>It is shown in your terminal, as eight letters in two groups of four.</CardDescription>
            </CardHeader>
            <CardContent className="space-y-2">
              <Label htmlFor="device-code">Code</Label>
              <Input id="device-code" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" autoCapitalize="characters" spellCheck={false} placeholder="XXXX-XXXX" className="font-mono tracking-widest" />
              {typed.trim() !== '' && !code && <p className="text-muted-foreground text-xs">A code is eight letters from B to Z, with no vowels.</p>}
            </CardContent>
            <CardFooter>
              <Button type="submit" disabled={!code || busy}>
                Continue
              </Button>
            </CardFooter>
          </form>
        </Card>
      )}

      {pending && (
        <Card className="max-w-lg">
          <CardHeader>
            <CardTitle>
              {pending.client_name}
              {pending.hostname && <> on {pending.hostname}</>} is asking to sign in
            </CardTitle>
            <CardDescription>
              Code <code>{pending.user_code}</code>. If you did not just run the login command, deny this.
            </CardDescription>
          </CardHeader>
          <CardContent className="space-y-3 text-sm">
            <p>Approving gives that machine its own tokens, which let it:</p>
            <ul className="list-disc space-y-1 pl-5">
              {pending.grants.map((g) => (
                <li key={`${g.component}:${g.role}`}>{describeGrant(g)}</li>
              ))}
            </ul>
            <p className="text-muted-foreground">
              They last {pending.token_days} days, are listed on the Tokens page under your name, and can be revoked there.
            </p>
          </CardContent>
          <CardFooter className="gap-2">
            <Button onClick={() => decide(true)} disabled={busy}>
              Approve
            </Button>
            <Button variant="outline" onClick={() => decide(false)} disabled={busy}>
              Deny
            </Button>
          </CardFooter>
        </Card>
      )}
    </div>
  )
}
