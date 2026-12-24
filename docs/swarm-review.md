# Swarm Review and Training Contract

`nitpick swarm-review` runs `N` concurrent peer reviewers over one shared,
pull-request-wide asynchronous message board. Every peer inspects the
repository with read-only tools, posts candidate defect claims, cross-file
notes, and code-backed verifications or refutations, and finishes by calling
`submit_findings`.

Peers can all run on one model or span multiple model families via
`models.ensemble` on the same shared board, with an optional dedicated
`models.validate` overseer supervising the board and running final critique.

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

## When to use `swarm-review` vs. `review` and `deep-review`

- **Single model: start with `nitpick review` (or `deep-review` for high-recall
  audits).** On the strictly blind 10-PR Holdout #3 cohort
  (`deepseek/deepseek-v4.1-flash-1214`, 36 golden comments), default `review`
  scored `46.2%` Terra / `47.3%` Sol F1 at `23.8 s` median (`$0.016/PR`) and
  `deep-review` scored `45.2%` / `46.2%` F1 (`$0.048/PR`, `41.7%` Sol recall),
  both ahead of homogeneous 4-peer `swarm-review` (`38.7%` / `41.3%` F1 in v1,
  `35.1%` / `33.6%` F1 in v2).
- **Multi-model budget swarm + strict overseer: use `nitpick swarm-review`.**
  Combining four fast, cheap model families via `models.ensemble`
  (`deepseek/deepseek-v4.1-flash-1214`, `qwen/qwen4-35b-a3b`,
  `z-ai/glm-5.3-flash`, `thinkingmachines/inkling-2-small`) with
  `google/gemini-helium` as `models.validate` scored `45.9%` Terra / `46.9%`
  Sol F1 on Blind Holdout #3 at `120.0 s` mean and `$0.255/PR`, ahead of
  `deep-review` on both judges and beating `mira 0.11.1` (`35.3%` / `35.1%`)
  by `+11.2` F1. Even without a separate validator, the four-family budget
  swarm (`$0.061/PR`) beat every single constituent model solo on both the hard
  2-PR sweep (`59.0%` vs `32.1%` to `54.5%`) and Blind Holdout #3 (`40.3%` vs
  `34.4%` for homogeneous `ds41`).
- **Avoid stacking four expensive frontier workers on general PRs.** On Blind
  Holdout #3, four frontier workers (`claude-sonnet-5.6`, `gemini-helium`,
  `gpt-6.2-sol`, `glm-5.4`) cost `$1.51/PR` and over-reported minor warnings
  (`37` posted findings, `32.0%` Avg F1), trailing the `$0.26/PR` budget
  ensemble by `14.4` F1. See [Empirical findings](findings.md) for the full
  17-arm sweep and Blind Holdout #3 breakdown.

## How a swarm review runs

1. **Production-first focus sharding and specialist lenses**: Each batch's
   production code files are partitioned round-robin across peers so every
   production file gets top-to-bottom primary coverage while all peers still
   see the full batch diff. Each peer also receives a complementary specialist
   lens (Correctness & Cross-File Contracts, Security/Auth, Concurrency/State,
   Edge Cases & Adversarial Board Verifier) and the full team focus map so
   peers skip redundant `plan` messages. Batches with only trivial non-code
   files (locale JSONs, lockfiles, Markdown) are capped to one peer.
2. **Heterogeneous multi-model roster**: When `models.ensemble` is configured,
   `swarm-review` runs one shared swarm rather than separate swarms per model,
   assigning peer `i` round-robin across `[primary, ensemble...]`. Each peer
   keeps its own model's `reasoning`, `temperature`, `max_tokens`, and `Source`
   attribution (defaulting unset normal turns to `16384` tokens).
3. **Inline live board updates**: Every peer shares one thread-safe board with
   per-peer unread cursors and a `[Claims ledger]`. New substantive messages
   from teammates (claims, verifications, refutations, notes; never `plan`
   noise) are pushed inline as `[Live board update]` blocks on the last tool
   response of turns that did not call `read_board` or `swarm_wait`.
4. **Adversarial falsification and board corroboration**: Peers treat teammate
   claims as unverified until they inspect the cited code themselves. Posting
   `kind: "verify"` with a `claim_id` from a different peer credits that peer
   toward multi-peer corroboration on matching findings; posting
   `kind: "refute"` with exact `file:line` counter-evidence blocks unverified
   corroboration and warns teammates before submission.
5. **Critique with board evidence**: After peers finish, merged findings pass
   through the tool-backed critique stage, which receives a bounded, defanged
   digest of the claims ledger, refutations, verifications, and notes inside
   the untrusted-data fence before grading and deduplication.

## Recommended configuration: heterogeneous budget swarm + overseer

When `models.validate` is omitted, critique runs on `models.review` (or
`models.default`) and no overseer peer is spawned. When `models.validate` is
configured, nitpick spawns one dedicated `overseer` agent on `models.validate`
over the same shared board (running an initial high-risk sweep, adjudicating
open worker claims via `[Live board update]`, and corroborating verified
defects) and also routes final critique (`deepCritique`) through
`models.validate`.

```yaml
models:
  default:
    provider: openrouter
    model: deepseek/deepseek-v4.1-flash-1214
    reasoning: low
    timeout: 5m
  ensemble:
    - provider: openrouter
      model: qwen/qwen4-35b-a3b
      reasoning: low
      timeout: 5m
    - provider: openrouter
      model: z-ai/glm-5.3-flash
      reasoning: low
      timeout: 5m
    - provider: openrouter
      model: thinkingmachines/inkling-2-small
      reasoning: low
      timeout: 5m
  validate:
    provider: openrouter
    model: google/gemini-helium
    reasoning: low
    timeout: 5m
review:
  deep:
    reasoning: low
    max_turns: 10
```

For an ultra-low-cost setup (`~$0.06/PR` on OpenRouter), omit `models.validate`
to keep the four-family budget ensemble with DeepSeek critique.

## Board tools

Every peer receives the standard repository lookup tools (`read_file`,
`grep_repo`, `list_files` when a local git checkout is available), the terminal
submission tool (`submit_findings`), and three board tools:

| Tool | Parameters | Purpose |
| --- | --- | --- |
| `post_message` | `content` (required), `kind` (`claim`, `verify`, `refute`, `note`, `plan`), `claim_id`, `path`, `line` | Broadcast a candidate bug claim, cross-file fact, or code-backed verification or refutation. Only `content` is required so models trained on plain message boards stay compatible. |
| `read_board` | `unread` (default `true`), `since` | Read board messages and the current `[Claims ledger]` (`OPEN`, `VERIFIED`, `REFUTED`, `CONTESTED`). |
| `swarm_wait` | `timeout` (1 to 15 s, default 5 s) | Block briefly until another peer posts an unread message, all other peers finish, or the timeout elapses. |

### Claims ledger rules

- Posting `kind: "claim"` registers a tracked claim under its message ID
  (`claim_id`).
- A `verify` or `refute` counts only when its author has read the claim's file
  in this review (`read_file`, or `grep_repo` scoped to that file). Verdicts
  posted without reading are kept on the board, shown as `unread=<n>` in the
  ledger, and answered with a note telling the peer to read the code and post
  again.
- Posting `kind: "verify"` with a matching `claim_id` from a **different** peer
  increments the claim's independent verification count and credits that peer
  onto the nearest matching finding of each submitting peer (same file, within
  five lines) unless another peer refutes the claim without an
  overseer verification. Self-verifications do not count.
- Posting `kind: "refute"` with a matching `claim_id` marks the claim `REFUTED`
  (or `CONTESTED` if another peer also verified it). An author may refute their
  own earlier claim to retract a false positive.

## Exporting the exact training contract

To avoid train/serve skew when training or fine-tuning a board-aware review
model, export the exact base system prompt and JSON tool definitions directly
from the binary:

```sh
nitpick swarm-review -dump-contract > swarm-contract.json
```

The output is a single JSON object containing the full contract:

- `contract_version`: contract version identifier (`"v2"`).
- `system_prompt`: the verbatim contents of `internal/prompt/templates/swarm_review.md`.
- `peer_addendum_example`: an example of the runtime peer identity, specialist
  lens, focus map, and turn-budget addendum appended to `system_prompt`.
- `tools`: the full ordered list of peer tool definitions (`read_file`,
  `grep_repo`, `list_files`, `post_message`, `read_board`, `swarm_wait`, and
  `submit_findings`), each with `name`, `description`, and JSON Schema
  `parameters`.
- `board_formats`: exact response templates for `post_message`, `read_board`,
  `[Claims ledger]`, and `[Swarm note: ...]` turn-pacing nudges.
- `defaults`: runtime defaults and caps (`peers`, `max_peers`, `max_turns`,
  `max_posts_per_peer`, `max_message_chars`, wait bounds, and default
  temperature).

During live runs, `nitpick swarm-review` appends only the peer identity,
specialist lens, focus map, and turn-budget addendum plus any
repository-configured review policy addendum.
