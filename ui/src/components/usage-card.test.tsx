import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { UsageCard } from './usage-card'

const card = (p: Partial<Parameters<typeof UsageCard>[0]>) => render(<UsageCard label="Tokens used" value="1.2M" reporting={10} reviews={10} hint="Prompt and completion" {...p} />)

describe('a figure the reviews report themselves', () => {
  it('shows the figure and what it counts when every review reported it', () => {
    card({})
    expect(screen.getByText('1.2M')).toBeInTheDocument()
    expect(screen.getByText('Prompt and completion')).toBeInTheDocument()
    expect(screen.queryByText(/From \d+ of/)).not.toBeInTheDocument()
  })

  // Rule 10: no review reporting is not a total of nothing, and the value passed in is not shown.
  it('says it is not recorded, and shows no number, when no review reported it', () => {
    card({ reporting: 0, value: '0' })
    expect(screen.getByText('Not recorded')).toBeInTheDocument()
    expect(screen.queryByText('0')).not.toBeInTheDocument()
    expect(screen.getByText('No review in this period reported it.')).toBeInTheDocument()
  })

  it('says how many reviews a partial figure covers', () => {
    card({ reporting: 3, reviews: 40 })
    expect(screen.getByText('From 3 of 40 reviews. Prompt and completion')).toBeInTheDocument()
    expect(screen.getByText('1.2M')).toBeInTheDocument()
  })

  it('does not call the figure partial when every review reported it', () => {
    card({ reporting: 40, reviews: 40 })
    expect(screen.queryByText(/From 40 of 40/)).not.toBeInTheDocument()
  })

  it('shows a placeholder and no claim while the numbers load', () => {
    card({ value: undefined, reporting: undefined, reviews: undefined })
    expect(screen.queryByText('Not recorded')).not.toBeInTheDocument()
    expect(screen.queryByText('Prompt and completion')).not.toBeInTheDocument()
  })
})
