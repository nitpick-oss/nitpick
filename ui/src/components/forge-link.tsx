import { ExternalLinkIcon } from 'lucide-react'
import { ExternalLinkButton } from '@/components/ui/button'
import { forgeBase, pullNumber, pullUrl } from '@/lib/forge'

const NEW_TAB = <span className="sr-only"> (opens in a new tab)</span>

/**
 * The pull request of a review, as a small link for a table. A ref that is not a pull
 * request, a repository that cannot be linked, and a server that names no forge show the
 * ref as plain text, as the table did before it linked.
 */
export function PullRequestLink({ repo, reference }: { repo: string; reference?: string }) {
  const href = pullUrl(forgeBase(), repo, reference)
  const n = pullNumber(reference)
  if (!href || !n) return reference ? <>{reference}</> : <span className="text-muted-foreground">–</span>
  return (
    <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 hover:underline">
      #{n}
      <ExternalLinkIcon className="text-muted-foreground size-3" aria-hidden />
      {NEW_TAB}
    </a>
  )
}

/** The pull request of a review, as a button. Nothing, when it cannot be linked. */
export function PullRequestButton({ repo, reference }: { repo: string; reference?: string }) {
  const href = pullUrl(forgeBase(), repo, reference)
  const n = pullNumber(reference)
  if (!href || !n) return null
  return (
    <ExternalLinkButton variant="outline" size="sm" href={href}>
      Open pull request #{n} <ExternalLinkIcon />
      {NEW_TAB}
    </ExternalLinkButton>
  )
}
