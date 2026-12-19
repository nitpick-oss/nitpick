import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import Rules from './rules'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights'], components: ['insights'] } }))
afterEach(() => vi.unstubAllGlobals())

describe('rules page', () => {
  it('renders redacted repository policy summaries and analyzers', async () => {
    stubFetch({
      'GET /v1/insights/rules': () =>
        json({
          items: [
            {
              repo: 'acme/api',
              review_mode: 'deep',
              min_severity: 'warning',
              fail_on: 'error',
              whole_pr: true,
              analyzers: ['golangci-lint', 'gitleaks'],
              custom_rules: ['Enforce context propagation'],
              updated_at: '2026-12-19T10:00:00Z',
            },
          ],
        }),
    })
    render(
      <MemoryRouter initialEntries={['/insights/rules']}>
        <Rules />
      </MemoryRouter>,
    )
    const table = await screen.findByRole('table', { name: 'Repository review rules' })
    expect(within(table).getByText('acme/api')).toBeInTheDocument()
    expect(within(table).getByText('golangci-lint')).toBeInTheDocument()
    expect(within(table).getByText('1 rule')).toBeInTheDocument()
  })
})
