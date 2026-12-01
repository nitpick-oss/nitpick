import type { WithheldFinding } from './types'

const noun = (n: number) => (n === 1 ? 'finding' : 'findings')

/**
 * The line on the review page about findings that were raised and not posted, in words
 * a reader can act on. The count is every finding that was dropped, and the list may hold
 * fewer: a review kept before the details were stored has none, and one with many keeps
 * only the first.
 */
export function notPostedSummary(count: number, listed: number): string {
  const what = `${count} ${noun(count)} the reviewer raised, then dropped after a check`
  if (listed === 0) return `${what}. The details were not kept for this review.`
  if (listed < count) return `${what}. ${listed} of them ${listed === 1 ? 'is' : 'are'} listed below.`
  return `${what}. ${count === 1 ? 'It is' : 'They are'} listed below.`
}

/**
 * Why a finding was not posted, as a sentence. A check that refuted or filtered it
 * dropped it. A check that agreed it was real and rated it below the repository's minimum
 * severity re-rated it, which is a different thing for a reader to weigh, and is said
 * apart.
 */
export function whyNotPosted(w: WithheldFinding): string {
  const by = w.by || 'A check'
  const reason = w.reason ? `: ${w.reason}` : '.'
  if (w.revised) return `${by} agreed this is a real problem but re-rated it from ${w.severity} to ${w.revised}, below this repository's minimum severity${reason}`
  return `${by} dropped it${reason}`
}
