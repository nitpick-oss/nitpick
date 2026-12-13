import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { MCPInfo } from '@/lib/types'
import { json, stubFetch } from '@/test/fetch'
import InsightsMCP, { snippetFor } from './mcp'

vi.mock('@/lib/session', () => ({
  session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['insights', 'admin'], components: ['insights', 'access'] },
  canAdminister: () => true,
}))
afterEach(() => vi.unstubAllGlobals())

const sample = (over: Partial<MCPInfo> = {}): MCPInfo => ({
  endpoint: '/mcp',
  extension: 'io.modelcontextprotocol/skills',
  instructions: 'Findings that nitpick reviews reported.',
  tools: [
    { name: 'get_overview', title: 'Overview of a window', description: 'Counts of reviews and findings.', read_only: true, idempotent: false, requires_write: false },
    { name: 'submit_review', title: 'Report a review that ran', description: 'Report a review JSON.', read_only: false, idempotent: true, requires_write: true },
  ],
  skills: [
    { name: 'find-hotspots', uri: 'skill://find-hotspots/SKILL.md', description: 'Find risky files.', requires_write: false, resources: ['skill://find-hotspots/SKILL.md'] },
    { name: 'report-review', uri: 'skill://report-review/SKILL.md', description: 'Report a review.', requires_write: true, resources: ['skill://report-review/SKILL.md'] },
  ],
  ...over,
})

describe('MCP client snippets', () => {
  it('references the token through an environment variable rather than an inline secret', () => {
    for (const kind of ['claude', 'json', 'curl'] as const) {
      const text = snippetFor(kind, 'https://hub.example.com/mcp')
      expect(text).toContain('https://hub.example.com/mcp')
      expect(text).toContain('${NITPICK_INSIGHTS_TOKEN}')
    }
  })
})

describe('the insights MCP page', () => {
  it('lists the endpoint, tools and SEP-2640 skills returned by the server', async () => {
    stubFetch({ 'GET /v1/insights/mcp': () => json(sample()) })
    render(
      <MemoryRouter>
        <InsightsMCP />
      </MemoryRouter>,
    )
    expect(await screen.findByText('get_overview')).toBeInTheDocument()
    expect(screen.getByText('submit_review')).toBeInTheDocument()
    expect(screen.getByText('find-hotspots')).toBeInTheDocument()
    expect(screen.getByText('report-review')).toBeInTheDocument()
    expect(screen.getByText('io.modelcontextprotocol/skills')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /make a token/i })).toHaveAttribute('href', '/admin/tokens')
  })

  it('switches client snippet formats and copies the selected snippet', async () => {
    stubFetch({ 'GET /v1/insights/mcp': () => json(sample()) })
    const user = userEvent.setup()
    const write = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: write }, configurable: true })
    render(
      <MemoryRouter>
        <InsightsMCP />
      </MemoryRouter>,
    )
    await screen.findByText('get_overview')
    await user.click(screen.getByRole('button', { name: 'JSON' }))
    expect(screen.getByTestId('mcp-snippet').textContent).toContain('"mcpServers"')
    await user.click(screen.getByRole('button', { name: /copy snippet/i }))
    await waitFor(() => expect(write).toHaveBeenCalledTimes(1))
    expect(write.mock.calls[0][0]).toContain('"nitpick-insights"')
  })

  it('retries cleanly after an initial error', async () => {
    let calls = 0
    stubFetch({ 'GET /v1/insights/mcp': () => (++calls === 1 ? json({ error: 'down' }, 500) : json(sample())) })
    const user = userEvent.setup()
    render(
      <MemoryRouter>
        <InsightsMCP />
      </MemoryRouter>,
    )
    await user.click(await screen.findByRole('button', { name: /try again|retry/i }))
    expect(await screen.findByText('find-hotspots')).toBeInTheDocument()
    expect(calls).toBe(2)
  })
})
