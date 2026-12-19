import { CheckIcon, CopyIcon, KeyRoundIcon, LogOutIcon, MailIcon, PlusIcon, Trash2Icon, UserCheckIcon, UserXIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { When } from '@/components/columns'
import { DataTable, type Column } from '@/components/data-table/data-table'
import { Pagination } from '@/components/data-table/pagination'
import { PageHeader } from '@/components/page-header'
import { EmptyState } from '@/components/state'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { useApi } from '@/hooks/use-api'
import { useLocalPages } from '@/hooks/use-local-pages'
import { describe, sendJSON } from '@/lib/api'
import { canCreateInvite, canInviteAny, DEFAULT_INVITE_DAYS, resolveShareURL, toInviteRequest, type InviteDraft } from '@/lib/users'
import type { AdminOptions, CreatedInvite, CreatedReset, LocalUser, UserInvite } from '@/lib/types'

type ShownLink = {
  title: string
  description: string
  url: string
  detail: string
  emailSent: boolean
  emailTo?: string
  emailError?: string
}

export default function AdminUsers() {
  const usersRes = useApi<{ users: LocalUser[]; local_enabled: boolean }>('/v1/admin/users')
  const invitesRes = useApi<{ invites: UserInvite[] }>('/v1/admin/invites')
  const optionsRes = useApi<AdminOptions>('/v1/admin/options')

  const userPages = useLocalPages(usersRes.data?.users ?? [])
  const invitePages = useLocalPages(invitesRes.data?.invites ?? [])

  const [inviting, setInviting] = useState(false)
  const [shownLink, setShownLink] = useState<ShownLink | null>(null)
  const [resetting, setResetting] = useState<LocalUser | null>(null)
  const [deleting, setDeleting] = useState<LocalUser | null>(null)
  const [revokingInvite, setRevokingInvite] = useState<UserInvite | null>(null)
  const [actionError, setActionError] = useState<string>()
  const [busyUserID, setBusyUserID] = useState<number | null>(null)

  const canInvite = optionsRes.data ? canInviteAny(optionsRes.data) : false
  const localEnabled = usersRes.data?.local_enabled ?? optionsRes.data?.local_users_enabled ?? false
  const pendingCount = (invitesRes.data?.invites ?? []).filter((i) => i.status === 'pending').length

  async function toggleActive(u: LocalUser) {
    setBusyUserID(u.id)
    setActionError(undefined)
    try {
      await sendJSON('PATCH', `/v1/admin/users/${u.id}`, { active: !u.active })
      usersRes.reload()
    } catch (err) {
      setActionError(describe(err))
    } finally {
      setBusyUserID(null)
    }
  }

  async function revokeSessions(u: LocalUser) {
    setBusyUserID(u.id)
    setActionError(undefined)
    try {
      await sendJSON('POST', `/v1/admin/users/${u.id}/revoke-sessions`, {})
      usersRes.reload()
    } catch (err) {
      setActionError(describe(err))
    } finally {
      setBusyUserID(null)
    }
  }

  const userColumns: Column<LocalUser>[] = [
    {
      id: 'username',
      header: 'Username',
      required: true,
      cell: (u) => (
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-medium break-all">{u.username}</span>
            <Badge variant="outline">{u.source === 'file' ? 'Config file' : 'Database'}</Badge>
          </div>
          {u.email && <div className="text-muted-foreground text-xs break-all">{u.email}</div>}
        </div>
      ),
    },
    {
      id: 'status',
      header: 'Status',
      required: true,
      cell: (u) => (u.active ? <Badge variant="secondary">Active</Badge> : <Badge variant="destructive">Disabled</Badge>),
    },
    {
      id: 'last_login',
      header: 'Last sign-in',
      className: 'hidden sm:table-cell',
      cell: (u) =>
        u.source === 'file' ? (
          <span className="text-muted-foreground text-xs">Not tracked</span>
        ) : u.last_login_at === null ? (
          <span className="text-muted-foreground text-xs">Never</span>
        ) : (
          <When at={u.last_login_at} />
        ),
    },
    {
      id: 'created',
      header: 'Created',
      className: 'hidden md:table-cell',
      cell: (u) =>
        u.source === 'file' ? (
          <span className="text-muted-foreground text-xs">users_file</span>
        ) : (
          <div className="text-xs">
            <div className="break-all">{u.created_by || 'the server'}</div>
            <When at={u.created_at} />
          </div>
        ),
    },
    {
      id: 'actions',
      header: '',
      required: true,
      align: 'right',
      cell: (u) => {
        if (u.source !== 'database') {
          return <span className="text-muted-foreground text-xs">Read only</span>
        }
        const busy = busyUserID === u.id
        return (
          <div className="flex items-center justify-end gap-1">
            {localEnabled && (
              <Button variant="ghost" size="icon-sm" disabled={busy} aria-label={`Reset password for ${u.username}`} title="Reset password" onClick={() => setResetting(u)}>
                <KeyRoundIcon />
              </Button>
            )}
            <Button variant="ghost" size="icon-sm" disabled={busy} aria-label={`Revoke sessions for ${u.username}`} title="Revoke sessions" onClick={() => void revokeSessions(u)}>
              <LogOutIcon />
            </Button>
            <Button
              variant="ghost"
              size="icon-sm"
              disabled={busy}
              aria-label={`${u.active ? 'Disable' : 'Enable'} ${u.username}`}
              title={u.active ? 'Disable account' : 'Enable account'}
              onClick={() => void toggleActive(u)}
            >
              {u.active ? <UserXIcon /> : <UserCheckIcon />}
            </Button>
            <Button variant="ghost" size="icon-sm" disabled={busy} aria-label={`Delete ${u.username}`} title="Delete account" onClick={() => setDeleting(u)}>
              <Trash2Icon />
            </Button>
          </div>
        )
      },
    },
  ]

  const inviteColumns: Column<UserInvite>[] = [
    {
      id: 'target',
      header: 'Recipient',
      required: true,
      cell: (inv) => (
        <div className="min-w-0">
          <div className="font-medium break-all">
            {inv.username || inv.email || <span className="text-muted-foreground font-normal">Invitee chooses</span>}
          </div>
          <div className="text-muted-foreground text-xs">
            {inv.username && inv.email && <span>{inv.email} · </span>}
            ends in <code>{inv.hint}</code>
            {inv.note && <span> · {inv.note}</span>}
          </div>
        </div>
      ),
    },
    {
      id: 'roles',
      header: 'Roles',
      required: true,
      cell: (inv) => (
        <div className="flex flex-wrap gap-1">
          {inv.roles.map((r) => (
            <code key={r} className="bg-muted rounded px-1.5 py-0.5 text-xs">
              {r}
            </code>
          ))}
        </div>
      ),
    },
    {
      id: 'status',
      header: 'Status',
      required: true,
      cell: (inv) => {
        if (inv.status === 'used') {
          return (
            <div className="space-y-0.5">
              <Badge variant="secondary">Accepted</Badge>
              {inv.used_by && <div className="text-muted-foreground text-xs break-all">{inv.used_by}</div>}
            </div>
          )
        }
        if (inv.status === 'expired') {
          return <Badge variant="destructive">Expired</Badge>
        }
        return <Badge variant="outline">Pending</Badge>
      },
    },
    {
      id: 'expires',
      header: 'Expires',
      className: 'hidden sm:table-cell',
      cell: (inv) => <When at={inv.expires_at} />,
    },
    {
      id: 'revoke',
      header: '',
      required: true,
      align: 'right',
      cell: (inv) => (
        <Button variant="ghost" size="icon-sm" aria-label={`Revoke invite ending in ${inv.hint}`} onClick={() => setRevokingInvite(inv)}>
          <Trash2Icon />
        </Button>
      ),
    },
  ]

  return (
    <>
      <PageHeader
        title="Users"
        description="Manage local password accounts and single-use invite links with pre-assigned roles. Break-glass accounts in users_file remain read only."
        actions={
          <Button onClick={() => setInviting(true)} disabled={!canInvite}>
            <PlusIcon /> Invite user
          </Button>
        }
      />

      {optionsRes.data && !localEnabled && (
        <Alert>
          <AlertDescription>
            Local database password accounts are off. Enable <code>auth.password.database: true</code> in <code>server.yaml</code> to let invited users create local passwords.
            {canInvite ? ' Single-use invites still work for SSO sign-in providers.' : ''}
          </AlertDescription>
        </Alert>
      )}

      {actionError && (
        <Alert variant="destructive" role="alert">
          <AlertDescription>{actionError}</AlertDescription>
        </Alert>
      )}

      <Tabs defaultValue="users" className="space-y-4">
        <TabsList>
          <TabsTrigger value="users">Accounts ({usersRes.data?.users.length ?? 0})</TabsTrigger>
          <TabsTrigger value="invites">Invites ({pendingCount} pending)</TabsTrigger>
        </TabsList>

        <TabsContent value="users">
          <DataTable
            columns={userColumns}
            rows={userPages.rows}
            rowKey={(u) => (u.source === 'file' ? `file:${u.username}` : `db:${u.id}`)}
            loading={usersRes.loading}
            error={usersRes.error}
            onRetry={usersRes.reload}
            caption="Local accounts"
            columnsMenu={false}
            pager={usersRes.data && ((position) => <Pagination {...userPages.controls} position={position} />)}
            empty={<EmptyState title="No local accounts yet">Invite someone to create the first database-backed account.</EmptyState>}
          />
        </TabsContent>

        <TabsContent value="invites">
          <DataTable
            columns={inviteColumns}
            rows={invitePages.rows}
            rowKey={(inv) => String(inv.id)}
            loading={invitesRes.loading}
            error={invitesRes.error}
            onRetry={invitesRes.reload}
            caption="User invites"
            columnsMenu={false}
            pager={invitesRes.data && ((position) => <Pagination {...invitePages.controls} position={position} />)}
            empty={<EmptyState title="No invites yet">Create a single-use invite link to onboard teammates with pre-assigned roles.</EmptyState>}
          />
        </TabsContent>
      </Tabs>

      {inviting && optionsRes.data && (
        <InviteDialog
          options={optionsRes.data}
          onClose={() => setInviting(false)}
          onDone={(created) => {
            setInviting(false)
            invitesRes.reload()
            setShownLink({
              title: 'Copy the invite link now',
              description: 'This single-use link is shown once and kept only as a hash.',
              url: resolveShareURL(created.url, created.path),
              detail: `Grants ${created.invite.roles.join(', ')}${created.invite.username ? ` for ${created.invite.username}` : ''}.`,
              emailSent: created.email_sent,
              emailTo: created.invite.email || undefined,
              emailError: created.email_error,
            })
          }}
        />
      )}

      {resetting && optionsRes.data && (
        <ResetDialog
          user={resetting}
          smtpConfigured={Boolean(optionsRes.data.smtp_configured)}
          onClose={() => setResetting(null)}
          onDone={(created) => {
            const target = resetting
            setResetting(null)
            setShownLink({
              title: 'Copy the password reset link now',
              description: 'This single-use link is shown once. Completing it signs out existing sessions.',
              url: resolveShareURL(created.url, created.path),
              detail: `For ${target.username}.`,
              emailSent: created.email_sent,
              emailTo: target.email || undefined,
              emailError: created.email_error,
            })
          }}
        />
      )}

      {shownLink && <OneTimeLinkDialog link={shownLink} onClose={() => setShownLink(null)} />}

      {deleting && (
        <DeleteUserDialog
          user={deleting}
          onClose={() => setDeleting(null)}
          onDone={() => {
            setDeleting(null)
            usersRes.reload()
          }}
        />
      )}

      {revokingInvite && (
        <RevokeInviteDialog
          invite={revokingInvite}
          onClose={() => setRevokingInvite(null)}
          onDone={() => {
            setRevokingInvite(null)
            invitesRes.reload()
          }}
        />
      )}
    </>
  )
}

function InviteDialog({ options, onClose, onDone }: { options: AdminOptions; onClose: () => void; onDone: (created: CreatedInvite) => void }) {
  const defaultRole = options.roles.includes('insights') ? ['insights'] : options.roles.slice(0, 1)
  const [draft, setDraft] = useState<InviteDraft>({
    username: '',
    email: '',
    roles: defaultRole,
    note: '',
    days: String(DEFAULT_INVITE_DAYS),
    sendEmail: false,
  })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()

  const set = (patch: Partial<InviteDraft>) => setDraft((prev) => ({ ...prev, ...patch }))
  const canSendMail = Boolean(options.smtp_configured) && draft.email.trim() !== ''
  const valid = canCreateInvite(draft, options)

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (!valid || busy) return
    setBusy(true)
    setError(undefined)
    try {
      const created = await sendJSON<CreatedInvite>('POST', '/v1/admin/invites', toInviteRequest(draft))
      onDone(created)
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
            <DialogTitle>Invite a user</DialogTitle>
            <DialogDescription>Generate a single-use onboarding link with pre-assigned roles.</DialogDescription>
          </DialogHeader>

          <div className="space-y-1.5">
            <Label htmlFor="invite-username">Username (optional)</Label>
            <Input
              id="invite-username"
              value={draft.username}
              disabled={!options.local_users_enabled}
              onChange={(e) => set({ username: e.target.value })}
              placeholder={options.local_users_enabled ? 'Leave blank for invitee to choose or use SSO' : 'Local password accounts disabled'}
              autoComplete="off"
              spellCheck={false}
              maxLength={100}
            />
            <p className="text-muted-foreground text-xs">
              {options.local_users_enabled
                ? 'Setting a username locks the invite to a local password account. Leave blank to let the invitee pick a username or sign in with SSO.'
                : 'Invitee will sign in with a configured SSO provider and receive the roles below.'}
            </p>
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="invite-email">Email (optional)</Label>
            <Input
              id="invite-email"
              type="email"
              value={draft.email}
              onChange={(e) => set({ email: e.target.value, sendEmail: e.target.value.trim() === '' ? false : draft.sendEmail })}
              placeholder="teammate@example.com"
              autoComplete="off"
            />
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

          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1.5">
              <Label htmlFor="invite-days">Expires after, in days</Label>
              <Input id="invite-days" value={draft.days} onChange={(e) => set({ days: e.target.value })} inputMode="numeric" autoComplete="off" />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="invite-note">Note (optional)</Label>
              <Input id="invite-note" value={draft.note} onChange={(e) => set({ note: e.target.value })} placeholder="Team or context" maxLength={200} />
            </div>
          </div>

          {options.smtp_configured && (
            <Label className="items-start font-normal">
              <Switch checked={draft.sendEmail && canSendMail} disabled={!canSendMail} onCheckedChange={(sendEmail) => set({ sendEmail })} aria-label="Send invite email" />
              <span className="space-y-0.5">
                <span className="block font-medium">Send invite email</span>
                <span className="text-muted-foreground block text-xs">
                  {canSendMail ? `Deliver the link to ${draft.email.trim()} via SMTP.` : 'Enter an email address above to send via SMTP.'}
                </span>
              </span>
            </Label>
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
            <Button type="submit" disabled={!valid || busy}>
              {busy ? 'Creating' : 'Create invite'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ResetDialog({ user, smtpConfigured, onClose, onDone }: { user: LocalUser; smtpConfigured: boolean; onClose: () => void; onDone: (created: CreatedReset) => void }) {
  const [sendEmail, setSendEmail] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const canSendMail = smtpConfigured && Boolean(user.email)

  async function submit() {
    setBusy(true)
    setError(undefined)
    try {
      const created = await sendJSON<CreatedReset>('POST', `/v1/admin/users/${user.id}/reset`, { send_email: sendEmail && canSendMail })
      onDone(created)
    } catch (err) {
      setError(describe(err))
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(open) => !open && !busy && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Reset password for {user.username}?</DialogTitle>
          <DialogDescription>
            Creates a single-use password reset link valid for 24 hours. Any previous unused reset link for this user is invalidated.
          </DialogDescription>
        </DialogHeader>
        {smtpConfigured && (
          <Label className="items-start font-normal">
            <Switch checked={sendEmail && canSendMail} disabled={!canSendMail} onCheckedChange={setSendEmail} aria-label="Send reset email" />
            <span className="space-y-0.5">
              <span className="block font-medium">Send reset email</span>
              <span className="text-muted-foreground block text-xs">
                {canSendMail ? `Deliver to ${user.email}.` : 'This user has no email address on file.'}
              </span>
            </span>
          </Label>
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
          <Button onClick={() => void submit()} disabled={busy}>
            {busy ? 'Creating' : 'Create reset link'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function OneTimeLinkDialog({ link, onClose }: { link: ShownLink; onClose: () => void }) {
  const [copied, setCopied] = useState(false)

  async function copy() {
    try {
      await navigator.clipboard.writeText(link.url)
      setCopied(true)
    } catch {
      setCopied(false)
    }
  }

  return (
    <Dialog open onOpenChange={() => undefined}>
      <DialogContent showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>{link.title}</DialogTitle>
          <DialogDescription>{link.description}</DialogDescription>
        </DialogHeader>
        <div className="space-y-3">
          <div className="bg-muted rounded-md p-3">
            <code className="block text-sm break-all select-all" data-testid="one-time-link">
              {link.url}
            </code>
          </div>
          <p className="text-muted-foreground text-xs">{link.detail}</p>
          {link.emailSent && link.emailTo && (
            <Alert>
              <MailIcon className="size-4" />
              <AlertDescription>Email sent to {link.emailTo}.</AlertDescription>
            </Alert>
          )}
          {link.emailError && (
            <Alert variant="destructive" role="alert">
              <AlertDescription>Email delivery failed ({link.emailError}). The link above is still active and ready to copy.</AlertDescription>
            </Alert>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => void copy()}>
            {copied ? <CheckIcon /> : <CopyIcon />} {copied ? 'Copied' : 'Copy link'}
          </Button>
          <Button onClick={onClose}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function DeleteUserDialog({ user, onClose, onDone }: { user: LocalUser; onClose: () => void; onDone: () => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()

  async function confirm() {
    setBusy(true)
    setError(undefined)
    try {
      await sendJSON('DELETE', `/v1/admin/users/${user.id}`)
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
          <DialogTitle>Delete {user.username}?</DialogTitle>
          <DialogDescription>
            Deletes this database account, removes its local role bindings, and immediately ends any open sessions.
          </DialogDescription>
        </DialogHeader>
        {error && (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="destructive" onClick={() => void confirm()} disabled={busy}>
            {busy ? 'Deleting' : 'Delete account'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function RevokeInviteDialog({ invite, onClose, onDone }: { invite: UserInvite; onClose: () => void; onDone: () => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()

  async function confirm() {
    setBusy(true)
    setError(undefined)
    try {
      await sendJSON('DELETE', `/v1/admin/invites/${invite.id}`)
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
          <DialogTitle>Revoke this invite?</DialogTitle>
          <DialogDescription>
            Invite ending in <code>{invite.hint}</code> will be removed and can no longer be redeemed.
          </DialogDescription>
        </DialogHeader>
        {error && (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="destructive" onClick={() => void confirm()} disabled={busy}>
            {busy ? 'Revoking' : 'Revoke'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
