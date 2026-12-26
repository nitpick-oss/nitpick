import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { SidebarProvider } from '@/components/ui/sidebar'
import { signOut } from '@/lib/session'
import { json, stubFetch } from '@/test/fetch'
import { UserMenu } from './user-menu'

const mockSession = vi.hoisted(() => ({
  csrf: 'tok-1',
  name: 'alice',
  provider: 'password',
  roles: ['insights'] as string[],
  components: ['insights'] as string[],
  can_change_password: true,
  links: [] as { name: string; url: string }[],
}))

vi.mock('@/lib/session', () => ({
  session: mockSession,
  setSessionCSRF: (tok: string) => {
    if (tok) mockSession.csrf = tok
  },
  signOut: vi.fn(),
}))

afterEach(() => {
  mockSession.csrf = 'tok-1'
  mockSession.can_change_password = true
  vi.unstubAllGlobals()
})

function renderMenu() {
  render(
    <SidebarProvider>
      <UserMenu />
    </SidebarProvider>,
  )
}

describe('UserMenu self-service password change', () => {
  it('submits a valid password change and rotates the in-memory CSRF token', async () => {
    const net = stubFetch({
      'POST /v1/me/password': () => json({ status: 'ok', csrf: 'tok-2' }),
    })
    renderMenu()
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: /alice/i }))
    await user.click(await screen.findByText('Change password'))

    await user.type(screen.getByLabelText('Current password'), 'old-secret-password')
    await user.type(screen.getByLabelText('New password'), 'brand-new-password-123')
    await user.type(screen.getByLabelText('Confirm new password'), 'brand-new-password-123')
    await user.click(screen.getByRole('button', { name: 'Update password' }))

    expect(await screen.findByText(/Password updated/)).toBeInTheDocument()
    expect(net.of('POST', '/v1/me/password')).toHaveLength(1)
    expect(mockSession.csrf).toBe('tok-2')
  })

  it('hides Change password for SSO or static accounts', async () => {
    mockSession.can_change_password = false
    renderMenu()
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: /alice/i }))
    expect(await screen.findByText('Sign out')).toBeInTheDocument()
    expect(screen.queryByText('Change password')).not.toBeInTheDocument()
  })

  it('shows server error when current password is rejected', async () => {
    stubFetch({
      'POST /v1/me/password': () => json({ error: 'current password is incorrect' }, 403),
    })
    renderMenu()
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: /alice/i }))
    await user.click(await screen.findByText('Change password'))

    await user.type(screen.getByLabelText('Current password'), 'wrong-password-123')
    await user.type(screen.getByLabelText('New password'), 'brand-new-password-123')
    await user.type(screen.getByLabelText('Confirm new password'), 'brand-new-password-123')
    await user.click(screen.getByRole('button', { name: 'Update password' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(/current password is incorrect/i)
  })
})

it('shows a persistent error when sign-out leaves the session active', async () => {
  vi.mocked(signOut).mockResolvedValueOnce(false)
  renderMenu()
  const user = userEvent.setup()
  await user.click(screen.getByRole('button', { name: /alice/i }))
  await user.click(await screen.findByRole('menuitem', { name: 'Sign out' }))
  expect(await screen.findByRole('alert')).toHaveTextContent(/You are still signed in.+retry or reload/)
})
