# Swarm Review and Training Contract

`nitpick swarm-review` runs `N` concurrent peer instances of a review model over
one shared, pull-request-wide asynchronous message board. Every peer inspects
the repository with read-only tools, posts plans, candidate defect claims,
cross-file notes, and code-backed verifications or refutations, and finishes by
calling `submit_findings`.

## Quick start

```sh
# 4 concurrent peers sharing one message board (local dry run)
nitpick swarm-review -base origin/main -peers 4 -dry-run

# Export the exact system prompt and tool schemas for model training
nitpick swarm-review -dump-contract > swarm-contract.json
```

`swarm-review` accepts the same flags as `nitpick review` except `-profile`
(it rejects `-profile engineering`), plus `-peers` (default `4`, max `16`) and
`-dump-contract`. Runtime budgets (`max_turns`, `reasoning`, `max_tokens`,
`timeout`) are configured under `review.deep`.

## When to use `swarm-review` vs. `deep-review`

- **Start with `nitpick deep-review` on a strong single model.** On the strictly
  blind 10-PR Holdout #3 cohort (`deepseek/deepseek-v4.1-flash-1214`, 36 golden
  comments), `deep-review` scored `45.2%` Terra / `46.2%` Sol F1 at `119.0 s`
  mean latency (`113.2 s` median), ahead of homogeneous 4-peer `swarm-review`
  (`38.7%` / `41.3%` F1 at `174.7 s` mean) and `mira 0.11.1` (`35.3%` / `35.1%`
  F1).
- **Use `nitpick swarm-review` for paired small-worker + strong-overseer setups,
  board-native models, or adversarial peer verification.** Configuring
  `models.validate` pairs cheap/local worker peers with a stronger board
  overseer and critique (`+13.2` to `+18.4` F1 lift on `inkling-2-mini` and
  `qwen3.8-27b` on Dev 10), and `-dump-contract` exports the exact prompt and
  tool schema needed to train or fine-tune board-aware models. See
  [Empirical findings](findings.md) for full measurements and limits.

## How a swarm review runs

1. **Deterministic primary focus sharding**: Each batch's files are partitioned
   round-robin across peers (code files first) so every file receives dedicated
   top-to-bottom coverage while all peers still share the full batch diff and
   the PR-wide board. Batches containing only trivial non-code files (such as
   locale JSONs, lockfiles, or Markdown) are capped to a single peer.
2. **PR-wide asynchronous message board**: Every peer shares one thread-safe
   board initialized for the pull request, with per-peer unread cursors and a
   live `[Claims ledger]` rendered on every `read_board` and `swarm_wait` call.
3. **Adversarial falsification**: Peers treat teammates' claims as unverified
   until they read the cited code themselves. Confirming a claim in code posts
   `kind: "verify"` with `claim_id` and submits the finding independently
   (building multi-peer corroboration); disproving a claim posts `kind: "refute"`
   with `claim_id` and exact `file:line` counter-evidence.
4. **Critique with board evidence**: After peers finish, merged findings pass
   through the tool-backed critique stage, which receives a bounded, defanged
   digest of the claims ledger, refutations, verifications, and cross-file notes
   inside the untrusted-data fence before grading and deduplication.

## Paired validator critique and active board overseer

When `models.validate` is omitted, every swarm peer and the critique stage run
on `models.review` (or `models.default`). When `models.validate` is configured,
nitpick activates a paired small-worker / authoritative-overseer architecture:

- **Active board overseer (`overseer`)**: `swarm-review` spawns one dedicated
  `overseer` agent on `models.validate` alongside the `N` worker peers on
  `models.review` over the same shared message board. The overseer monitors
  incoming claims, independently checks cited code with repository tools, posts
  authoritative `verify`, `refute`, and `note` messages, wakes immediately when
  all workers finish, and submits every defect it independently verified
  (corroborating confirmed worker leads). Overseer posts are prioritized first
  in the bounded board digest passed to critique.
- **Paired critique (`deepCritique`)**: Across `review`, `deep-review`, and
  `swarm-review`, the final tool-backed critique routes through
  `models.validate` (using `models.validate.reasoning` when set) instead of
  re-grading with the worker weights.

```yaml
models:
  default:
    provider: openrouter
    model: qwen/qwen3.8-27b
    reasoning: low
  validate:
    provider: openrouter
    model: deepseek/deepseek-v4.1-flash-1214
    reasoning: medium
```

## Board tools

Every peer receives the standard repository lookup tools (`read_file`,
`grep_repo`, `list_files` when a local git checkout is available), the terminal
submission tool (`submit_findings`), and three board tools:

| Tool | Parameters | Purpose |
| --- | --- | --- |
| `post_message` | `content` (required), `kind` (`plan`, `claim`, `verify`, `refute`, `note`), `claim_id`, `path`, `line` | Broadcast a plan, candidate bug claim, cross-file fact, or code-backed verification/refutation. Only `content` is required so models trained on plain message boards remain compatible. |
| `read_board` | `unread` (default `true`), `since` | Read board messages and the current `[Claims ledger]` (`OPEN`, `VERIFIED`, `REFUTED`, `CONTESTED`). |
| `swarm_wait` | `timeout` (1–15 s, default 5 s) | Block briefly until another peer posts an unread message, all other peers finish, or the timeout elapses. |

### Claims ledger rules

- Posting `kind: "claim"` registers a tracked claim under its message ID
  (`claim_id`).
- Posting `kind: "verify"` with a matching `claim_id` from a **different** peer
  increments the claim's independent verification count. Self-verifications are
  recorded on the board but do not count as independent corroboration.
- Posting `kind: "refute"` with a matching `claim_id` marks the claim `REFUTED`
  (or `CONTESTED` if another peer also verified it). An author may refute their
  own earlier claim to retract a false positive.

## Exporting the exact training contract

To eliminate train/serve skew when training or fine-tuning a board-aware review
model, export the exact base system prompt and JSON tool definitions directly
from the binary:

```sh
nitpick swarm-review -dump-contract > swarm-contract.json
```

The output is a single JSON object containing the full contract:

- `contract_version`: contract version identifier (`"v1"`).
- `system_prompt`: the verbatim contents of `internal/prompt/templates/swarm_review.md`.
- `peer_addendum_example`: an example of the runtime peer identity, primary focus
  file list, and turn-budget addendum appended to `system_prompt`.
- `tools`: the full ordered list of peer tool definitions (`read_file`,
  `grep_repo`, `list_files`, `post_message`, `read_board`, `swarm_wait`, and
  `submit_findings`), each with `name`, `description`, and JSON Schema
  `parameters`.
- `board_formats`: exact response templates for `post_message`, `read_board`,
  `[Claims ledger]`, and `[Swarm note: ...]` turn-pacing nudges.
- `defaults`: runtime defaults and caps (`peers`, `max_peers`, `max_turns`,
  `max_posts_per_peer`, `max_message_chars`, wait bounds, and default
  temperature).

During live runs, `nitpick swarm-review` appends only the peer identity and
turn-budget addendum (peer index, assigned primary focus files, and `max_turns`)
plus any repository-configured review policy addendum.
