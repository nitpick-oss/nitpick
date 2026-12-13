import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { describe, expect, it } from 'vitest'
import { asSession } from '@/test/session'

const sidebar = async (links: { name: string; url: string }[]) => {
  // The modules are loaded again for each session, so the provider must come from the same load as the sidebar.
  const { AppSidebar, SidebarProvider, TooltipProvider } = await asSession(
    ['insights'],
    ['insights'],
    async () => ({ ...(await import('./app-sidebar')), ...(await import('@/components/ui/sidebar')), ...(await import('@/components/ui/tooltip')) }),
    links,
  )
  render(
    <MemoryRouter>
      <TooltipProvider>
        <SidebarProvider>
          <AppSidebar />
        </SidebarProvider>
      </TooltipProvider>
    </MemoryRouter>,
  )
}

describe('AppSidebar application links', () => {
  it('opens each application the server listed, in this tab', async () => {
    await sidebar([{ name: 'Investigation', url: 'https://np.example.com/investigation/start?return_to=/' }])
    const link = screen.getByRole('link', { name: 'Open Investigation' })
    expect(link).toHaveAttribute('href', 'https://np.example.com/investigation/start?return_to=/')
    expect(link).not.toHaveAttribute('target')
  })

  it('shows no applications group when the server listed none', async () => {
    await sidebar([])
    expect(screen.queryByText('Applications')).toBeNull()
    expect(screen.queryByRole('link', { name: /^Open / })).toBeNull()
  })
})
