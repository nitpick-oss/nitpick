import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import AdminNotifications from './notifications'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['admin'], components: ['access'] } }))
afterEach(() => vi.unstubAllGlobals())

describe('admin notifications page', () => {
  it('lists targets, sends a test delivery, and shows delivery history', async () => {
    let deliveries = [
      {
        id: 1,
        target_id: 7,
        target_name: 'sec-slack',
        event: 'review.critical_vulnerability',
        repo: 'acme/api',
        status_code: 200,
        ok: true,
        duration_ms: 42,
        delivered_at: '2026-12-19T10:00:00Z',
      },
    ]
    const net = stubFetch({
      'GET /v1/admin/notifications/targets': () =>
        json({
          targets: [
            {
              id: 7,
              name: 'sec-slack',
              format: 'slack',
              url: 'https://hooks.slack.com/services/T0/B0/XX',
              events: ['review.critical_vulnerability'],
              repo_filter: 'acme/*',
              enabled: true,
              secret_set: false,
              created_by: 'oidc:root',
              created_at: '2026-12-18T10:00:00Z',
              updated_at: '2026-12-18T10:00:00Z',
            },
          ],
          formats: ['webhook', 'slack', 'discord', 'teams'],
          events: ['review.high_risk', 'review.incomplete', 'review.critical_vulnerability', 'gateway.spend_cap'],
          has_sealer: true,
        }),
      'GET /v1/admin/notifications/deliveries': () => json({ deliveries }),
      'POST /v1/admin/notifications/targets/7/test': () => {
        const next = {
          id: 2,
          target_id: 7,
          target_name: 'sec-slack',
          event: 'notification.test',
          repo: '',
          status_code: 202,
          ok: true,
          duration_ms: 19,
          delivered_at: '2026-12-19T10:05:00Z',
        }
        deliveries = [next, ...deliveries]
        return json({ delivery: next })
      },
    })

    render(
      <MemoryRouter initialEntries={['/admin/notifications']}>
        <AdminNotifications />
      </MemoryRouter>,
    )

    const targetsTable = await screen.findByRole('table', { name: 'Notification targets' })
    expect(within(targetsTable).getByText('sec-slack')).toBeInTheDocument()

    const user = userEvent.setup()
    await user.click(within(targetsTable).getByRole('button', { name: /Test/i }))
    expect(net.of('POST', '/v1/admin/notifications/targets/7/test')).toHaveLength(1)

    const deliveriesTable = await screen.findByRole('table', { name: 'Notification deliveries' })
    expect(await within(deliveriesTable).findByText('OK (202)')).toBeInTheDocument()
  })
})
