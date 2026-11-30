import { describe, expect, it } from 'vitest'
import { asSession } from '@/test/session'

const load = (roles: string[], components: string[]) => asSession(roles, components, () => import('./session'))

describe('canAdminister', () => {
  it('needs both the access component, which serves the admin pages, and the admin role', async () => {
    expect((await load(['admin'], ['access'])).canAdminister()).toBe(true)
    expect((await load(['admin'], ['notary'])).canAdminister()).toBe(false) // the role without the component
    expect((await load(['read'], ['access'])).canAdminister()).toBe(false) // the component without the role
    expect((await load([], [])).canAdminister()).toBe(false)
  })
})

describe('home', () => {
  const home = async (roles: string[], components: string[]) => (await asSession(roles, components, () => import('@/pages/not-found'))).home()

  it('is the first page the account can open, and the admin pages come last', async () => {
    expect(await home(['insights', 'admin'], ['insights', 'access'])).toBe('/insights')
    expect(await home(['authoritative', 'admin'], ['notary', 'access'])).toBe('/notary')
    expect(await home(['admin'], ['access'])).toBe('/admin/access')
  })

  it('is nowhere for an account with no role that opens a page', async () => {
    expect(await home([], ['insights', 'notary', 'access'])).toBeNull()
  })
})
