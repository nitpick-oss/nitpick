import { render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { pageNamesForge } from '@/test/forge'
import { PullRequestButton, PullRequestLink } from './forge-link'

beforeEach(() => pageNamesForge('https://github.com'))
afterEach(() => pageNamesForge(null))

describe('PullRequestLink', () => {
  it('links the pull request in a new tab, without handing the opened page this window', () => {
    render(<PullRequestLink repo="nitpick-oss/nitpick" reference="pull/337" />)
    const link = screen.getByRole('link', { name: /#337/ })
    expect(link).toHaveAttribute('href', 'https://github.com/nitpick-oss/nitpick/pull/337')
    expect(link).toHaveAttribute('target', '_blank')
    expect(link.getAttribute('rel')).toContain('noopener')
    expect(link.getAttribute('rel')).toContain('noreferrer')
    expect(link).toHaveTextContent('opens in a new tab') // said to a screen reader, as well as shown
  })

  it('follows the forge the page names', () => {
    pageNamesForge('https://ghe.example.com/git/')
    render(<PullRequestLink repo="a/b" reference="pull/2" />)
    expect(screen.getByRole('link')).toHaveAttribute('href', 'https://ghe.example.com/git/a/b/pull/2')
  })

  // Rule 10: each way a link cannot be made leaves the table as it was before it linked, and
  // none of them leaves a link to nowhere.
  it('shows the ref as plain text when it cannot be linked, and a dash when there is none', () => {
    const { rerender } = render(<PullRequestLink repo="a/b" reference="refs/heads/main" />)
    expect(screen.queryByRole('link')).toBeNull()
    expect(screen.getByText('refs/heads/main')).toBeInTheDocument()

    rerender(<PullRequestLink repo="not a repo" reference="pull/9" />)
    expect(screen.queryByRole('link')).toBeNull()
    expect(screen.getByText('pull/9')).toBeInTheDocument()

    pageNamesForge(null) // a page from a server that names no forge
    rerender(<PullRequestLink repo="a/b" reference="pull/9" />)
    expect(screen.queryByRole('link')).toBeNull()
    expect(screen.getByText('pull/9')).toBeInTheDocument()

    rerender(<PullRequestLink repo="a/b" reference={undefined} />)
    expect(screen.queryByRole('link')).toBeNull()
    expect(screen.getByText('–')).toBeInTheDocument()
  })

  it('never links an address a posted string could have steered', () => {
    for (const repo of ['a/b/../c', '../b', 'a/..', 'a/b?x=1', 'javascript:alert(1)//x', 'a/b#x']) {
      const { unmount } = render(<PullRequestLink repo={repo} reference="pull/1" />)
      expect(screen.queryByRole('link'), repo).toBeNull()
      unmount()
    }
  })
})

describe('PullRequestButton', () => {
  it('is a button-sized link to the pull request, named by its number', () => {
    render(<PullRequestButton repo="nitpick-oss/nitpick" reference="pull/337" />)
    const link = screen.getByRole('link', { name: /Open pull request #337/ })
    expect(link).toHaveAttribute('href', 'https://github.com/nitpick-oss/nitpick/pull/337')
    expect(link).toHaveAttribute('target', '_blank')
    expect(link.getAttribute('rel')).toContain('noopener')
    expect(link.getAttribute('role')).toBeNull() // a link to another site stays a link
  })

  it('draws nothing when there is nothing to open', () => {
    const { container, rerender } = render(<PullRequestButton repo="a/b" reference="main" />)
    expect(container).toBeEmptyDOMElement()
    pageNamesForge(null)
    rerender(<PullRequestButton repo="a/b" reference="pull/1" />)
    expect(container).toBeEmptyDOMElement()
  })
})
