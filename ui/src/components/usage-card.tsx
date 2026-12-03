import { Card, CardContent } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'

type Props = {
  label: string
  /** The figure as shown, or undefined while loading. Ignored when no review reported. */
  value?: string
  /** How many reviews the figure covers, and how many the period has. */
  reporting?: number
  reviews?: number
  /** What the figure is, for a reader who wonders what it counts. */
  hint: string
}

/**
 * A figure the reviews report themselves, which not every review does. When none did, the card says
 * so and shows no number: a zero would read as reviews that cost nothing. When only some did, the
 * figure says how many it covers, because a total over 3 of 40 reviews is not the period's total.
 */
export function UsageCard({ label, value, reporting, reviews, hint }: Props) {
  const loading = value === undefined || reporting === undefined || reviews === undefined
  const none = !loading && reporting === 0
  const partial = !loading && reporting > 0 && reporting < reviews
  return (
    <Card size="sm">
      <CardContent className="space-y-1">
        <p className="text-muted-foreground text-sm font-medium">{label}</p>
        {loading ? <Skeleton className="h-8 w-20" /> : none ? <p className="text-muted-foreground text-xl font-medium">Not recorded</p> : <p className="text-3xl font-semibold tracking-tight tabular-nums">{value}</p>}
        <p className="text-muted-foreground min-h-5 text-xs">
          {loading ? '' : none ? 'No review in this period reported it.' : partial ? `From ${reporting} of ${reviews} reviews. ${hint}` : hint}
        </p>
      </CardContent>
    </Card>
  )
}
