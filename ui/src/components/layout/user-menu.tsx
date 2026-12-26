import { CheckIcon, ChevronsUpDownIcon, KeyRoundIcon, LogOutIcon, MonitorIcon, MoonIcon, SunIcon } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { SidebarMenu, SidebarMenuButton, SidebarMenuItem } from '@/components/ui/sidebar'
import { useTheme, type Theme } from '@/hooks/use-theme'
import { sendJSON } from '@/lib/api'
import { session, setSessionCSRF, signOut } from '@/lib/session'

const themes: { value: Theme; label: string; icon: typeof SunIcon }[] = [
  { value: 'light', label: 'Light', icon: SunIcon },
  { value: 'dark', label: 'Dark', icon: MoonIcon },
  { value: 'system', label: 'System', icon: MonitorIcon },
]

const initials = (name: string) => name.trim().slice(0, 2).toUpperCase() || '?'

export function UserMenu() {
  const { theme, setTheme } = useTheme()
  const [logoutFailed, setLogoutFailed] = useState(false)

  async function logOut() {
    setLogoutFailed(!(await signOut()))
  }

  const [pwOpen, setPwOpen] = useState(false)
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [done, setDone] = useState(false)

  function openPasswordDialog() {
    setCurrentPassword('')
    setNewPassword('')
    setConfirmPassword('')
    setError(null)
    setDone(false)
    setPwOpen(true)
  }

  async function submitPasswordChange(e: FormEvent) {
    e.preventDefault()
    setError(null)
    if (newPassword.length < 12) {
      setError('New password must be at least 12 characters.')
      return
    }
    if (newPassword !== confirmPassword) {
      setError('New passwords do not match.')
      return
    }
    setSaving(true)
    try {
      const res = await sendJSON<{ status: string; csrf?: string }>('POST', '/v1/me/password', {
        current_password: currentPassword,
        new_password: newPassword,
      })
      if (res?.csrf) setSessionCSRF(res.csrf)
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      setDone(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not update password')
    } finally {
      setSaving(false)
    }
  }

  return (
    <>
      <SidebarMenu>
        <SidebarMenuItem>
          <DropdownMenu>
            <DropdownMenuTrigger render={<SidebarMenuButton size="lg" tooltip={session.name} />}>
              <span className="bg-muted text-muted-foreground grid size-8 shrink-0 place-items-center rounded-lg text-xs font-medium">{initials(session.name)}</span>
              <span className="grid flex-1 text-left leading-tight">
                <span className="truncate text-sm font-medium">{session.name}</span>
                <span className="text-muted-foreground truncate text-xs">{session.roles.join(', ') || 'no role'}</span>
              </span>
              <ChevronsUpDownIcon className="ml-auto size-4" />
            </DropdownMenuTrigger>
            <DropdownMenuContent side="top" align="start" className="min-w-56">
              <DropdownMenuGroup>
                <DropdownMenuLabel className="grid leading-tight">
                  <span className="text-foreground truncate text-sm font-medium">{session.name}</span>
                  <span className="text-muted-foreground truncate text-xs font-normal">Signed in with {session.provider}</span>
                </DropdownMenuLabel>
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                <DropdownMenuLabel>Theme</DropdownMenuLabel>
                {themes.map((t) => (
                  <DropdownMenuItem key={t.value} onClick={() => setTheme(t.value)}>
                    <t.icon />
                    {t.label}
                    {theme === t.value && <CheckIcon className="ml-auto" />}
                  </DropdownMenuItem>
                ))}
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              {session.can_change_password && (
                <DropdownMenuItem onClick={openPasswordDialog}>
                  <KeyRoundIcon />
                  Change password
                </DropdownMenuItem>
              )}
              <DropdownMenuItem onClick={() => void logOut()}>
                <LogOutIcon />
                Sign out
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </SidebarMenuItem>
      </SidebarMenu>

      {logoutFailed && (
        <Alert variant="destructive">
          <AlertDescription>You are still signed in — retry or reload</AlertDescription>
        </Alert>
      )}

      <Dialog open={pwOpen} onOpenChange={setPwOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Change password</DialogTitle>
            <DialogDescription>Choose a new password of at least 12 characters. Other active sessions for your account will be signed out.</DialogDescription>
          </DialogHeader>
          {done ? (
            <div className="space-y-4">
              <Alert>
                <AlertDescription>Password updated. Other active sessions have been signed out.</AlertDescription>
              </Alert>
              <DialogFooter>
                <Button type="button" onClick={() => setPwOpen(false)}>
                  Done
                </Button>
              </DialogFooter>
            </div>
          ) : (
            <form onSubmit={(e) => void submitPasswordChange(e)} className="space-y-4">
              {error && (
                <Alert variant="destructive">
                  <AlertDescription>{error}</AlertDescription>
                </Alert>
              )}
              <div className="space-y-2">
                <Label htmlFor="me-current-password">Current password</Label>
                <Input
                  id="me-current-password"
                  type="password"
                  autoComplete="current-password"
                  required
                  value={currentPassword}
                  onChange={(e) => setCurrentPassword(e.target.value)}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor="me-new-password">New password</Label>
                <Input
                  id="me-new-password"
                  type="password"
                  autoComplete="new-password"
                  required
                  minLength={12}
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor="me-confirm-password">Confirm new password</Label>
                <Input
                  id="me-confirm-password"
                  type="password"
                  autoComplete="new-password"
                  required
                  minLength={12}
                  value={confirmPassword}
                  onChange={(e) => setConfirmPassword(e.target.value)}
                />
              </div>
              <DialogFooter>
                <Button type="button" variant="outline" onClick={() => setPwOpen(false)}>
                  Cancel
                </Button>
                <Button type="submit" disabled={saving}>
                  {saving ? 'Updating…' : 'Update password'}
                </Button>
              </DialogFooter>
            </form>
          )}
        </DialogContent>
      </Dialog>
    </>
  )
}
