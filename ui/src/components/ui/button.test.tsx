import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Button, ExternalLinkButton, LinkButton } from './button'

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

  // A link styled as a button must look like the button of the same variant and size, in
  // every class: colours, hover and focus states as well as the size. The two are built
  // from one set of variants, and this holds them to it.
  it.each(['default', 'outline', 'secondary', 'ghost', 'destructive', 'link'] as const)('wears every class of the %s button, at every size', (variant) => {
    for (const size of ['default', 'xs', 'sm', 'lg', 'icon', 'icon-xs', 'icon-sm', 'icon-lg'] as const) {
      const { unmount } = render(
        <MemoryRouter>
          <Button variant={variant} size={size}>Save</Button>
          <LinkButton to="/x" variant={variant} size={size}>Go</LinkButton>
        </MemoryRouter>,
      )
      const button = screen.getByRole('button', { name: 'Save' }).className
      expect(button.length).toBeGreaterThan(40) // a real set of classes, not two empty strings that agree
      expect(screen.getByRole('link', { name: 'Go' }).className).toBe(button)
      unmount()
    }
  })
})

describe('ExternalLinkButton', () => {
  it('opens a new tab and hands the opened page nothing, whatever the caller passes', () => {
    render(
      <>
        <ExternalLinkButton href="https://example.com/a">Plain</ExternalLinkButton>
        <ExternalLinkButton href="https://example.com/b" target="_self" rel="opener">Pushed</ExternalLinkButton>
      </>,
    )
    for (const name of ['Plain', 'Pushed']) {
      const link = screen.getByRole('link', { name })
      expect(link).toHaveAttribute('target', '_blank')
      expect(link).toHaveAttribute('rel', 'noopener noreferrer')
      expect(link.getAttribute('role')).toBeNull()
    }
  })

  it('wears the classes of the button of the same variant and size', () => {
    render(
      <>
        <Button variant="outline" size="sm">Save</Button>
        <ExternalLinkButton href="https://example.com" variant="outline" size="sm">Go</ExternalLinkButton>
      </>,
    )
    expect(screen.getByRole('link', { name: 'Go' }).className).toBe(screen.getByRole('button', { name: 'Save' }).className)
  })
})
