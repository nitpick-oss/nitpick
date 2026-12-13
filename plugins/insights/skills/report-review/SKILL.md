---
name: report-review
description: Report a nitpick review that already ran to the insights hub with the submit_review tool, so its findings count toward hotspots. Use when asked to send, upload, record or publish a review result to the hub. Needs a write token.
---

# Report a review

Call `submit_review` with:

- `repo`: the repository as `owner/name`, the same string every time, because
  hotspots group by it.
- `commit` and `ref` (for example `pull/12`) when you have them.
- `at`: when the review ran, as an RFC 3339 time. Leave it out only for a
  review that just finished.
- `report`: the object `nitpick review -format json` printed, unchanged.
  Do not trim `findings` or set `complete` yourself; an unfinished review
  reported as complete reads as a clean one.

The same review sent twice is kept once, so retrying after a failure is safe.
The answer carries the stored `id`, how many findings were kept and
`truncated`, the number dropped past the hub's per-review limit. Say so when
`truncated` is above zero.

## When not to use it

To read what the hub holds, use `find-hotspots`. A read token is not offered
this tool; do not look for a way around that.
