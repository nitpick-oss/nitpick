import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Button, LinkButton } from './button'

describe('LinkButton', () => {
  afterEach(() => vi.restoreAllMocks())

  // Base UI's Button puts role="button" on anything that is not a native
  // button, so a link styled through it read as a button to a screen reader and
  // warned in the console on every render. A link must stay a link.
  it('is a link with its address, and says nothing to the console', () => {
    const error = vi.spyOn(console, 'error').mockImplementation(() => {})
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})

    render(
      <MemoryRouter>
        <LinkButton to="/notary" variant="ghost" size="sm">
          Back
        </LinkButton>
      </MemoryRouter>,
    )

    const link = screen.getByRole('link', { name: 'Back' })
    expect(link.getAttribute('href')).toBe('/notary')
    expect(link.getAttribute('role')).toBeNull()
    expect([...error.mock.calls, ...warn.mock.calls]).toEqual([])
  })

  it('wears the same classes as the button of the same variant and size', () => {
    render(
      <MemoryRouter>
        <Button variant="outline" size="sm">Save</Button>
        <LinkButton to="/x" variant="outline" size="sm">Go</LinkButton>
      </MemoryRouter>,
    )
    const classes = (el: HTMLElement) => el.className.split(' ').filter((c) => c.startsWith('h-') || c.startsWith('border') || c.startsWith('px-'))
    expect(classes(screen.getByRole('link', { name: 'Go' }))).toEqual(classes(screen.getByRole('button', { name: 'Save' })))
  })
})
