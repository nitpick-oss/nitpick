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

Static analyzers run alongside the model pass (after agent loops finish so analyzer text never enters agent prompts):

- **`nitpick fast-review`**: runs single-pass diff requests with reasoning off and no tool loop, returning at most ten findings.
- **`nitpick review` (default)**: runs a compact parallel wave with reasoning off over up to 5 turns (up to 3 balanced sweep shards plus the security agent on batches of 3 or more files, or general plus security on smaller batches) using `read_file`, `grep_repo`, and `list_files`.
- **`nitpick deep-review`**: runs general and security agents in parallel for up to 10 turns each alongside a bounded production-file sweep (up to 6 balanced shards, 6 turns each, `low` reasoning) with reasoning-off forced submissions.
- **`nitpick swarm-review`**: runs `N` concurrent peers (default 4, up to 10 turns each) over one shared PR-wide asynchronous message board with specialist lenses, production-first focus sharding, and inline `[Live board update]` pushes. When `models.ensemble` is set, peers fan out round-robin across those models on the same board; when `models.validate` is set, an active `overseer` peer supervises the board.
- **`-profile engineering`**: stays on the single-pass engine to pack design tasks under its own batch limits.

On remote pull requests without a local checkout of the PR head, agents read files through the forge API without `grep_repo`. If one batch fails, nitpick logs and skips it while marking coverage incomplete. If every batch fails, the command exits with an error instead of returning zero findings.

## 4. Filter and critique (or triage)

- **Agent modes (`review`, `deep-review`, `swarm-review`)**: applies the confidence floor (`0.70` in default `review`, `0.60` in `deep-review` and `swarm-review`), runs a parallel chunked tool-backed critique pass (up to 4 turns in `review`, up to 5 turns in `deep-review` and `swarm-review`, routed to `models.validate` when configured) against the cited code and any swarm board digest, merges surviving duplicates (preserving distant sites), and applies the low-priority cap (`8` by default). Unsupported claims are withheld with a recorded reason.
- **Single-pass modes (`fast-review`, `-profile engineering`, `improve`, whole-tree)**: runs triage or a lightweight diff recheck to merge duplicates and write a walkthrough without inventing findings for unread files.

## 5. Anchor

Snaps near-miss line numbers onto valid changed lines and drops findings that cannot be placed on the diff. Any analyzer finding dropped at anchor time is counted and reported under *Analyzed less than it ran over*.

## 6. Render

Formats surviving findings with severity, rationale, provenance, and commit-ready `suggestion` blocks when applicable. The walkthrough, coverage receipt, and file table form the summary comment.

## 7. Publish

Posts results to the configured target (terminal, SARIF, GitHub PR comments, or MCP response). On GitHub re-runs, `review.incremental` reuses valid prior work and `review.resolve_superseded` resolves threads fixed by newer commits. Partial runs still publish, naming failed batches and counting only reviewed files.
