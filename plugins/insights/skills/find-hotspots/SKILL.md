---
name: find-hotspots
description: Find where bugs keep appearing in a repository and read the findings behind them, using the nitpick insights server's list_hotspots, list_findings and get_review tools. Use when asked which files are risky, where bugs cluster, what nitpick keeps flagging, whether reviews are finishing, or what one review found.
---

# Find hotspots

Start from the question, not from the largest list.

1. `get_overview` with `repo` and `days`: how many reviews ran, how many did
   not finish (`incomplete`), and findings by severity and class. If
   `overview.empty` is true the hub holds no review in the window, so say so
   and stop: an empty window is not a clean repository.
2. `list_hotspots`: files ranked by finding count, severity and recency.
   `trend` compares the window with the one before it. Take the top few.
3. `list_findings` with `path` set to a hotspot (end a directory with `/`),
   and `min_severity` of `warning` or higher when the list is long.
4. `get_review` with a `review_id` from a finding, when you need everything
   one run found or why it did not finish.

## Reading the answer

- `total` is how many rows matched. When `next_cursor` is present the list
  was cut short; pass it back as `cursor` for the next page. Do not report a
  cut list as all of them.
- A review with `complete: false` has zero findings because it stopped, not
  because the code is clean. Read its `incomplete` reasons before concluding
  anything.
- A tool error comes back as a result with `isError` set. Its text says what
  to change, such as a `min_severity` value or a cursor to use instead.

## When not to use it

To review code you have in front of you, use the local nitpick server's
`review` tool. This server reports what earlier reviews found; it does not
run one.
