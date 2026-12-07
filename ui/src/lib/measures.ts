/**
 * The reported figures a usage chart can draw. The chart's table of fields is typed by this list,
 * so a measure added here without a field, or the other way round, does not compile; and the
 * stylesheet is held to the same list by a test, because each one needs a color of its own.
 */
export const MEASURES = ['tokens', 'lines', 'reviews'] as const

/** What a chart of one reported figure reads from a point: the figure, and how many reviews reported it. */
export type Measure = (typeof MEASURES)[number]
