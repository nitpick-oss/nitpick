import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { CursorPagination, Pagination } from './pagination'

const props = { page: 2, pageSize: 20, pages: 7, total: 135, onPage: vi.fn(), onPageSize: vi.fn() }

describe('Pagination', () => {
  it('says where the reader is in the whole', () => {
    render(<Pagination {...props} />)
    expect(screen.getByText('Showing 21 to 40 of 135')).toBeInTheDocument()
    expect(screen.getByText('Page 2 of 7')).toBeInTheDocument()
  })

  it('says so for the short last page and for no rows', () => {
    const { rerender } = render(<Pagination {...props} page={7} />)
    expect(screen.getByText('Showing 121 to 135 of 135')).toBeInTheDocument()
    rerender(<Pagination {...props} page={1} pages={0} total={0} />)
    expect(screen.getByText('No rows')).toBeInTheDocument()
    expect(screen.getByText('Page 1 of 1')).toBeInTheDocument()
  })

  it('goes to the page each button names', async () => {
    const onPage = vi.fn()
    render(<Pagination {...props} onPage={onPage} />)
    await userEvent.click(screen.getByRole('button', { name: 'Next page' }))
    await userEvent.click(screen.getByRole('button', { name: 'Previous page' }))
    await userEvent.click(screen.getByRole('button', { name: 'First page' }))
    await userEvent.click(screen.getByRole('button', { name: 'Last page' }))
    expect(onPage.mock.calls.map((c) => c[0])).toEqual([3, 1, 1, 7])
  })

  it('cannot go before the first page or after the last', () => {
    const { rerender } = render(<Pagination {...props} page={1} />)
    expect(screen.getByRole('button', { name: 'First page' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Previous page' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Next page' })).toBeEnabled()
    rerender(<Pagination {...props} page={7} />)
    expect(screen.getByRole('button', { name: 'Next page' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Last page' })).toBeDisabled()
  })

  // The table shows two of these. Their controls must work the same, and neither may
  // share an id or a landmark name with the other, or a screen reader is told two
  // different things are one thing.
  it('works the same at the top, with its own label and landmark', async () => {
    const onPage = vi.fn()
    render(
      <>
        <Pagination {...props} onPage={onPage} position="top" />
        <Pagination {...props} onPage={onPage} position="bottom" />
      </>,
    )
    const [topNext, bottomNext] = screen.getAllByRole('button', { name: 'Next page' })
    await userEvent.click(topNext)
    await userEvent.click(bottomNext)
    expect(onPage.mock.calls.map((c) => c[0])).toEqual([3, 3])

    expect(screen.getByRole('navigation', { name: 'Pages, above the table' })).toBeInTheDocument()
    expect(screen.getByRole('navigation', { name: 'Pages, below the table' })).toBeInTheDocument()
    const ids = [...document.querySelectorAll('[id]')].map((e) => e.id)
    expect(new Set(ids).size).toBe(ids.length)
    const [topSize, bottomSize] = screen.getAllByRole('combobox')
    expect(topSize.getAttribute('aria-labelledby')).not.toBe(bottomSize.getAttribute('aria-labelledby'))
  })

  it('faces its rule toward the table, and announces changes from one end only', () => {
    const { container, rerender } = render(<Pagination {...props} position="top" />)
    expect(container.firstElementChild).toHaveClass('border-b')
    expect(container.querySelector('[aria-live]')).toBeNull()
    rerender(<Pagination {...props} position="bottom" />)
    expect(container.firstElementChild).toHaveClass('border-t')
    expect(container.querySelector('[aria-live="polite"]')).not.toBeNull()
  })
})

const cursor = { page: 3, pageSize: 20, count: 20, hasNext: true, canFirst: true, canPrevious: true, onFirst: vi.fn(), onPrevious: vi.fn(), onNext: vi.fn(), onPageSize: vi.fn() }

describe('CursorPagination', () => {
  // The server counts nothing, so the bar says which rows are on screen and nothing about the whole.
  it('says which rows are on screen and the page, and claims no total or last page', () => {
    render(<CursorPagination {...cursor} />)
    expect(screen.getByText('Showing 41 to 60')).toBeInTheDocument()
    expect(screen.getByText('Page 3')).toBeInTheDocument()
    expect(screen.queryByText(/of \d/)).toBeNull()
    expect(screen.queryByRole('button', { name: 'Last page' })).toBeNull()
  })

  it('says so for a short last page and for no rows, the two being different', () => {
    const { rerender } = render(<CursorPagination {...cursor} count={7} hasNext={false} />)
    expect(screen.getByText('Showing 41 to 47')).toBeInTheDocument()
    rerender(<CursorPagination {...cursor} count={0} hasNext={false} />)
    expect(screen.getByText('No rows')).toBeInTheDocument()
  })

  it('runs the control each button names, and turns off the ones that cannot go', async () => {
    const calls: string[] = []
    const props = { ...cursor, onFirst: () => calls.push('first'), onPrevious: () => calls.push('previous'), onNext: () => calls.push('next') }
    const { rerender } = render(<CursorPagination {...props} />)
    await userEvent.click(screen.getByRole('button', { name: 'First page' }))
    await userEvent.click(screen.getByRole('button', { name: 'Previous page' }))
    await userEvent.click(screen.getByRole('button', { name: 'Next page' }))
    expect(calls).toEqual(['first', 'previous', 'next'])

    rerender(<CursorPagination {...props} page={1} canFirst={false} canPrevious={false} hasNext={false} />)
    for (const name of ['First page', 'Previous page', 'Next page']) expect(screen.getByRole('button', { name })).toBeDisabled()
  })

  it('can offer First without Previous, for a page reached by a link whose way back is not known', () => {
    render(<CursorPagination {...cursor} canPrevious={false} />)
    expect(screen.getByRole('button', { name: 'First page' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Previous page' })).toBeDisabled()
  })

  it('names its landmark by the end it sits at, and sets its rule toward the table', () => {
    const { container, rerender } = render(<CursorPagination {...cursor} position="top" />)
    expect(screen.getByRole('navigation', { name: 'Pages, above the table' })).toBeInTheDocument()
    expect(container.firstElementChild).toHaveClass('border-b')
    rerender(<CursorPagination {...cursor} position="bottom" />)
    expect(screen.getByRole('navigation', { name: 'Pages, below the table' })).toBeInTheDocument()
    expect(container.firstElementChild).toHaveClass('border-t')
  })
})
