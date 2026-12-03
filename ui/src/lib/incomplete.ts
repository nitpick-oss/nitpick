import type { IncompleteReason } from '@/lib/types'

/** One line for a cause the way the runner would say it, so the page and the log read alike. */
export function describeReason(r: IncompleteReason): string {
  switch (r.kind) {
    case 'unread':
      return `${r.name ?? 'A file'} was not reviewed because a batch failed`
    case 'skipped':
      return `${r.name ?? 'A file'} was not reviewed${r.detail ? ` (${r.detail})` : ''}`
    case 'stage':
      return `The ${r.name ?? 'unnamed'} stage did not complete${r.detail ? ` (${r.detail})` : ''}`
    case 'practices':
      return `Practices evidence is incomplete${r.detail ? `: ${r.detail}` : ''}`
    case 'result':
      return r.detail ?? 'The review ended without a result'
    case 'unknown':
      return 'The runner did not say why'
    default:
      return r.detail ?? r.name ?? 'Another cause the page does not know'
  }
}

/**
 * What to show under a review that did not finish. A review kept before the causes were stored
 * has no list, and that is not the same as a list with nothing in it, so it says the cause was
 * not recorded instead of showing nothing.
 */
export function incompleteLines(reasons: IncompleteReason[] | undefined): string[] {
  if (!reasons || reasons.length === 0) return ['This review was kept before the cause was recorded']
  return reasons.map(describeReason)
}
