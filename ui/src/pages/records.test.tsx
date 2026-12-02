import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, useLocation, useNavigate } from 'react-router'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { json, stubFetch } from '@/test/fetch'
import type { RecordSummary } from '@/lib/types'
import Records from './records'

vi.mock('@/lib/session', () => ({ session: { csrf: 'tok', name: 'root', provider: 'oidc', roles: ['authoritative'], components: ['notary'] } }))
afterEach(() => vi.unstubAllGlobals())

const record = (n: number, over: Partial<RecordSummary> = {}): RecordSummary => ({
  hash: String(n).padStart(2, '0').repeat(32), created: '2026-11-30T12:00:00Z', tool: '3.0.0', provider: 'openrouter', model: `vendor/model-${n}`, source: 'cli', complete: true, batches: 4, answers: 4, clears: 0, ...over,
})

function Where() {
  const { search } = useLocation()
  return <output aria-label="address">{search}</output>
}
const open = (path = '/notary') =>
  render(
    <MemoryRouter initialEntries={[path]}>
      <Records />
      <Where />
    </MemoryRouter>,
  )

describe('the records page', () => {
  it('has a pager above the table and one below it, each with Newer-to-Older controls that work', async () => {
    const net = stubFetch({
      'GET /v1/records/view?limit=20': () => json({ records: [record(1), record(2)], next_cursor: 'c2' }),
      'GET /v1/records/view?limit=20&cursor=c2': () => json({ records: [record(3)], next_cursor: '' }),
    })
    const user = userEvent.setup()
    open()
    await screen.findByText('vendor/model-1')
    const tops = screen.getByRole('navigation', { name: 'Pages, above the table' })
    const bottom = screen.getByRole('navigation', { name: 'Pages, below the table' })
    expect(within(tops).getByRole('button', { name: 'Next page' })).toBeEnabled()
    expect(screen.getAllByText('Showing 1 to 2')).toHaveLength(2)

    await user.click(within(tops).getByRole('button', { name: 'Next page' }))
    expect(await screen.findByText('vendor/model-3')).toBeInTheDocument()
    expect(screen.getByLabelText('address')).toHaveTextContent('?cursor=c2&page=2')
    expect(screen.getAllByText('Showing 21 to 21')).toHaveLength(2)
    expect(within(bottom).getByRole('button', { name: 'Next page' })).toBeDisabled() // no cursor is the end

    await user.click(within(bottom).getByRole('button', { name: 'Previous page' }))
    expect(await screen.findByText('vendor/model-1')).toBeInTheDocument()
    expect(screen.getByLabelText('address')).toHaveTextContent('')
    expect(net.calls).toHaveLength(3)
  })

  it('asks for the size chosen and starts again from the first page', async () => {
    const net = stubFetch({
      'GET /v1/records/view?limit=20&cursor=zzz': () => json({ records: [record(5)], next_cursor: '' }),
      'GET /v1/records/view?limit=50': () => json({ records: [record(6)], next_cursor: '' }),
    })
    const user = userEvent.setup()
    open('/notary?cursor=zzz&page=4')
    await screen.findByText('vendor/model-5')
    expect(screen.getAllByText('Page 4')).toHaveLength(2) // the page a link carried
    expect(screen.getAllByRole('button', { name: 'Previous page' })[0]).toBeDisabled() // its way back is not known
    await user.click(screen.getAllByRole('combobox')[0])
    await user.click(await screen.findByRole('option', { name: '50' }))
    expect(await screen.findByText('vendor/model-6')).toBeInTheDocument()
    expect(screen.getByLabelText('address')).toHaveTextContent('?page_size=50')
    expect(net.calls.at(-1)?.url).toBe('/v1/records/view?limit=50')
  })

  it('goes back to the first page when a filter changes', async () => {
    stubFetch({
      'GET /v1/records/view?limit=20&cursor=zzz': () => json({ records: [record(5)], next_cursor: '' }),
      'GET /v1/records/view?limit=20&model=m': () => json({ records: [record(7)], next_cursor: '' }),
    })
    const user = userEvent.setup()
    open('/notary?cursor=zzz&page=3')
    await screen.findByText('vendor/model-5')
    await user.type(screen.getByLabelText('Filter by model, exactly'), 'm')
    expect(await screen.findByText('vendor/model-7')).toBeInTheDocument()
    expect(screen.getAllByText('Page 1')).toHaveLength(2)
    expect(screen.getByLabelText('address')).toHaveTextContent('?model=m')
  })

  it('keeps the page it has in view and says so when the next one cannot be read', async () => {
    stubFetch({
      'GET /v1/records/view?limit=20': () => json({ records: [record(1)], next_cursor: 'c2' }),
      'GET /v1/records/view?limit=20&cursor=c2': () => json({ error: 'could not read the records' }, 500),
    })
    const user = userEvent.setup()
    open()
    await screen.findByText('vendor/model-1')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    expect(await screen.findByRole('alert')).toHaveTextContent('could not be loaded')
    expect(screen.getByText('vendor/model-1')).toBeInTheDocument()
  })

  // The rows a cursor opens depend on the filter in force when it was handed out. Going
  // back through the browser's history returns to a page of the first list after the
  // second list has handed out its own cursors for the same page numbers, and Previous
  // from there must use the first list's.
  it.each([['model', 'Filter by model, exactly'], ['version', 'Filter by version, exactly']])('uses the cursor of the list it is on after the browser goes back across a %s filter', async (field, label) => {
    const net = stubFetch({
      'GET /v1/records/view?limit=20': () => json({ records: [record(1)], next_cursor: 'a2' }),
      'GET /v1/records/view?limit=20&cursor=a2': () => json({ records: [record(2)], next_cursor: 'a3' }),
      'GET /v1/records/view?limit=20&cursor=a3': () => json({ records: [record(3)], next_cursor: '' }),
      [`GET /v1/records/view?limit=20&${field}=m`]: () => json({ records: [record(4)], next_cursor: 'b2' }),
      [`GET /v1/records/view?limit=20&cursor=b2&${field}=m`]: () => json({ records: [record(5)], next_cursor: '' }),
    })
    const user = userEvent.setup()
    function Back() {
      const go = useNavigate()
      return <button onClick={() => go(-2)}>browser back</button>
    }
    render(
      <MemoryRouter initialEntries={['/notary']}>
        <Records />
        <Back />
      </MemoryRouter>,
    )
    await screen.findByText('vendor/model-1')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    await screen.findByText('vendor/model-2')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    await screen.findByText('vendor/model-3')

    await user.type(screen.getByLabelText(label), 'm')
    await screen.findByText('vendor/model-4')
    await user.click(screen.getAllByRole('button', { name: 'Next page' })[0])
    await screen.findByText('vendor/model-5')

    // Two steps back: the filtered list's page 1, then the unfiltered page 3.
    await user.click(screen.getByRole('button', { name: 'browser back' }))
    await screen.findByText('vendor/model-3')
    await user.click(screen.getAllByRole('button', { name: 'Previous page' })[0])
    await screen.findByText('vendor/model-2')
    expect(net.calls.at(-1)?.url).toBe('/v1/records/view?limit=20&cursor=a2') // a2, which the first list handed out
  })

  // Rule 10: an empty store and an empty filter both render no rows, so each is pinned to its own
  // words. Without this the page could show either message for either cause and stay green.
  it('says how to get a record when the server holds none, and links to how', async () => {
    stubFetch({ 'GET /v1/records/view?limit=20': () => json({ records: [], next_cursor: '' }) })
    open()
    expect(await screen.findByText('No records yet')).toBeInTheDocument()
    expect(screen.getByText(/A record is the model answers from one review/)).toBeInTheDocument()
    expect(screen.getByText('-notary')).toBeInTheDocument()
    const link = screen.getByRole('link', { name: 'How a review saves a record' })
    expect(link).toHaveAttribute('href', 'https://github.com/nitpick-oss/nitpick/blob/main/docs/notary.md#using-one')
    expect(link).toHaveAttribute('rel', expect.stringContaining('noopener'))
    expect(screen.queryByText('No record matches this filter')).not.toBeInTheDocument()
  })

  it('says to reset the filter when a filter matches nothing, and does not explain records', async () => {
    stubFetch({ 'GET /v1/records/view?limit=20&model=none': () => json({ records: [], next_cursor: '' }) })
    open('/notary?model=none')
    expect(await screen.findByText('No record matches this filter')).toBeInTheDocument()
    expect(screen.getByText('Reset the filter to see every record.')).toBeInTheDocument()
    expect(screen.queryByText('No records yet')).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'How a review saves a record' })).not.toBeInTheDocument()
  })
})
