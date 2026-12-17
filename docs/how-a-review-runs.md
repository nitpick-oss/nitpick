# How a review runs

Every review moves a diff through seven stages. Each stage discloses what it skipped, dropped, or failed so a partial run never looks like a clean pass.

```text
diff -> select & batch -> analyzers + review agent -> filter & critique -> anchor -> render -> publish
```

## 1. Select

Drops ignored, binary, deleted, and generated files. Everything excluded outside your own ignore patterns is listed under *Files not reviewed*. If an ignore pattern hides a file that an analyzer would otherwise inspect, the file is still disclosed under *Analyzed less than it ran over*. When every changed file is excluded, the summary states directly that nothing was reviewed.

## 2. Batch

Groups eligible files under the configured token budget. Files that fit are sent in full; larger files send a window around changed hunks.

## 3. Analyze and review

Static analyzers run in parallel alongside the model pass:

- **`nitpick review` (default)**: runs a single general agent with read-only repository tools (`read_file`, `grep_repo`, `list_files`) for up to 6 turns so it verifies callers and surrounding code before submitting findings.
- **`nitpick deep-review`**: runs general and security agents in parallel for up to 10 turns each alongside parallel per-file coverage sweep shards (up to 8 turns each).
- **`nitpick fast-review` and `-profile engineering`**: runs single-pass diff requests with no tool loop.

On remote pull requests without a local checkout of the PR head, agents read files through the forge API without `grep_repo`. If one batch fails, nitpick logs and skips it while marking coverage incomplete. If every batch fails, the command exits with an error instead of returning zero findings.

## 4. Filter and critique (or triage)

- **Agent modes (`review`, `deep-review`)**: applies the confidence floor (`0.55` by default), runs a tool-backed critique pass (up to 5 turns) against the cited code, then merges surviving duplicates and applies the low-priority cap (`8` by default). Unsupported claims are withheld with a recorded reason.
- **Single-pass modes (`fast-review`, `-profile engineering`, `improve`, whole-tree)**: runs triage to merge cross-batch duplicates and write a summary walkthrough without inventing findings for unread files.

## 5. Anchor

Snaps near-miss line numbers onto valid changed lines and drops findings that cannot be placed on the diff. Any analyzer finding dropped at anchor time is counted and reported under *Analyzed less than it ran over*.

## 6. Render

Formats surviving findings with severity, rationale, provenance, and commit-ready `suggestion` blocks when applicable. The walkthrough, coverage receipt, and file table form the summary comment.

## 7. Publish

Posts results to the configured target (terminal, SARIF, GitHub PR comments, or MCP response). On GitHub re-runs, `review.incremental` reuses valid prior work and `review.resolve_superseded` resolves threads fixed by newer commits. Partial runs still publish, naming failed batches and counting only reviewed files.
