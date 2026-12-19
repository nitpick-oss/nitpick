import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { LocalUser, UserInvite } from '@/lib/types'
import AdminUsers from './users'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok-7', name: 'root', provider: 'password', roles: ['admin'], components: ['access'] } }))
afterEach(() => vi.unstubAllGlobals())

const dbUser = (over: Partial<LocalUser> = {}): LocalUser => ({
  id: 1,
  username: 'alice',
  email: 'alice@example.com',
  source: 'database',
  active: true,
  revocation_gen: 0,
  created_by: 'password:root',
  created_at: '2026-11-30T12:00:00Z',
  updated_at: '2026-11-30T12:00:00Z',
  last_login_at: null,
  ...over,
})

const fileUser: LocalUser = {
  id: 0,
  username: 'root',
  email: '',
  source: 'file',
  active: true,
  revocation_gen: 0,
  created_by: '',
  created_at: '0001-01-01T00:00:00Z',
  updated_at: '0001-01-01T00:00:00Z',
  last_login_at: null,
}

const invite = (over: Partial<UserInvite> = {}): UserInvite => ({
  id: 10,
  hint: 'ab12',
  username: '',
  email: 'bob@example.com',
  roles: ['insights'],
  note: 'backend team',
  created_by: 'password:root',
  created_at: '2026-11-30T12:00:00Z',
  expires_at: '2026-12-07T12:00:00Z',
  used_at: null,
  used_by: '',
  status: 'pending',
  ...over,
})

const options = {
  providers: ['password', 'oauth2'],
  roles: ['admin', 'insights'],
  token_roles: {},
  local_users_enabled: true,
  smtp_configured: true,
  public_url: 'https://np.example.com',
}

describe('the users and invites admin page', () => {
  it('lists config-file and database accounts and invites', async () => {
    stubFetch({
      'GET /v1/admin/users': () => json({ users: [fileUser, dbUser()], local_enabled: true }),
      'GET /v1/admin/invites': () => json({ invites: [invite()] }),
      'GET /v1/admin/options': () => json(options),
    })
    const user = userEvent.setup()
    render(<AdminUsers />)

    await screen.findByText('alice')
    expect(screen.getByText('Config file')).toBeInTheDocument()
    expect(screen.getByText('Database')).toBeInTheDocument()
    expect(screen.getByText('Read only')).toBeInTheDocument()

    await user.click(screen.getByRole('tab', { name: /invites/i }))
    expect(await screen.findByText('bob@example.com')).toBeInTheDocument()
    expect(screen.getByText('Pending')).toBeInTheDocument()
  })

  it('creates an invite with CSRF and shows the one-time link', async () => {
    const net = stubFetch({
      'GET /v1/admin/users': () => json({ users: [fileUser], local_enabled: true }),
      'GET /v1/admin/invites': () => json({ invites: [] }),
      'GET /v1/admin/options': () => json(options),
      'POST /v1/admin/invites': () =>
        json(
          {
            invite: invite(),
            path: '/auth/invite/npi_SECRET123',
            url: 'https://np.example.com/auth/invite/npi_SECRET123',
            email_sent: true,
          },
          201,
        ),
    })
    const user = userEvent.setup()
    render(<AdminUsers />)

    await user.click(await screen.findByRole('button', { name: /invite user/i }))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByLabelText('Email (optional)'), 'bob@example.com')
    await user.click(within(dialog).getByRole('switch', { name: /send invite email/i }))
    await user.click(within(dialog).getByRole('button', { name: 'Create invite' }))

    expect(await screen.findByTestId('one-time-link')).toHaveTextContent('https://np.example.com/auth/invite/npi_SECRET123')
    expect(screen.getByText(/email sent to bob@example\.com/i)).toBeInTheDocument()
    const post = net.calls.find((c) => c.method === 'POST' && c.url === '/v1/admin/invites')
    expect(post?.headers['X-CSRF-Token']).toBe('tok-7')
    expect(post?.body).toMatchObject({ email: 'bob@example.com', roles: ['insights'], send_email: true })
  })

  it('issues a password reset link and toggles account status', async () => {
    const net = stubFetch({
      'GET /v1/admin/users': () => json({ users: [dbUser()], local_enabled: true }),
      'GET /v1/admin/invites': () => json({ invites: [] }),
      'GET /v1/admin/options': () => json(options),
      'POST /v1/admin/users/1/reset': () =>
        json(
          {
            reset: { id: 1, user_id: 1, username: 'alice', hint: 'zz11', created_by: 'password:root', created_at: '2026-11-30T12:00:00Z', expires_at: '2026-12-01T12:00:00Z' },
            path: '/auth/reset/npr_RESETSECRET',
            url: 'https://np.example.com/auth/reset/npr_RESETSECRET',
            email_sent: false,
          },
          201,
        ),
      'PATCH /v1/admin/users/1': () => json({ user: dbUser({ active: false }) }),
    })
    const user = userEvent.setup()
    render(<AdminUsers />)

    await screen.findByText('alice')
    await user.click(screen.getByRole('button', { name: 'Reset password for alice' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: 'Create reset link' }))
    expect(await screen.findByTestId('one-time-link')).toHaveTextContent('https://np.example.com/auth/reset/npr_RESETSECRET')
    await user.click(screen.getByRole('button', { name: 'Done' }))

    await user.click(screen.getByRole('button', { name: 'Disable alice' }))
    const patch = net.calls.find((c) => c.method === 'PATCH' && c.url === '/v1/admin/users/1')
    expect(patch?.body).toEqual({ active: false })
  })
})
