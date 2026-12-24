# Reviewing changes

Pick the command that fits your feedback loop. Exact flags for every subcommand live in the [CLI reference](../reference/cli.md).

## Choosing a pass

| Command | Depth | Typical use |
|---|---|---|
| `nitpick fast-review` | Single pass, no tool loop (`~3–6 s`, top 10 findings) | Pre-commit sanity check, rapid local iteration |
| `nitpick review` | Compact parallel sweep + security (up to 5 turns) + tool-backed critique (`~24–38 s` median) | Default local and pull-request review (best speed/F1/cost balance) |
| `nitpick deep-review` | General + security (10 turns) + bounded production sweep (up to 6 shards, 6 turns, `low` reasoning) + parallel critique (`~113–151 s` median) | High-risk PRs, auth/security changes, maximum single-model recall |
| `nitpick swarm-review` | `N` concurrent peers over one shared message board + specialist lenses + optional `models.ensemble` and `models.validate` overseer (`~120 s` mean) | Multi-model budget ensembles + strict overseer, board-native models |
| `nitpick full-review [paths...]` | Whole-tree assessment + remediation plan | Auditing an existing repo or package |
| `nitpick repo-score [paths...]` | Whole-tree assessment + normalized scorecard | Tracking repository health over time |
| `@nitpick-review improve` | Non-blocking PR comment reply | Naming, docs, structure, idiom, and slop feedback |

See [Choosing a review mode](../usage.md#choosing-a-review-mode) for measured F1 and latency numbers across all four diff tiers.

## Default review

Review uncommitted changes locally without publishing:

```bash
nitpick review -dry-run
```

Review an explicit git range:

```bash
nitpick review -base main -head HEAD -dry-run
```

Output includes findings, withheld drafts with critique reasons, analyzer outcomes, and a completion status. Treat zero findings as clean only when completion is `true`.

## Deep review

Run general correctness, security, and bounded production sweep agents in parallel:

```bash
nitpick deep-review -base origin/main -dry-run
```

Configured under `review.deep`. Accepts the same flags as `nitpick review` except `-profile`.

## Swarm review

Run `N` peer instances coordinating over a shared message board, one per batch, and claims ledger:

```bash
nitpick swarm-review -base origin/main -peers 4 -dry-run
```

Configure `models.ensemble` to run multiple model families round-robin on the same board, and set `models.validate` to add an active board overseer and route final critique through a stronger model. See [Swarm review and training contract](../swarm-review.md) for the board tools, recommended ensemble config, and `-dump-contract`.

## Fast review

Run a fast single-pass check over changed diffs:

```bash
nitpick fast-review -dry-run
```

Returns at most ten highest-ranked findings with reasoning disabled. Pass `-full` to bypass incremental narrowing. Fast review is an early signal, not a merge-approval gate.

## Whole-tree review and scorecard

Inspect an entire repository or specific directories:

```bash
nitpick full-review ./internal ./cmd
nitpick repo-score
```

Both commands inspect every eligible file under the selected paths, so scope paths when working in large repositories to bound model cost. Use `repo-score` to compare one repository across commits rather than comparing unrelated codebases.

## PR improvement pass

Mention the reviewer on a pull request conversation or inline thread:

```text
@nitpick-review improve
```

Inline mentions focus on that file; conversation mentions cover the entire PR. The reply focuses on clarity, naming, structure, documentation, and AI slop without blocking merge.

## Incremental reviews

On GitHub PRs, nitpick reuses completed review work when code, context, model, and policy are unchanged. New commits recheck modified files and any files with open comment threads so resolved issues close cleanly. Run `nitpick review -full` or comment `@nitpick-review restart-review` to force a full re-review. See [CI incremental review](../ci.md#incremental-review).
