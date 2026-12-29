# Configuration

Every configuration key is optional.
With no config file, `LLM_PROVIDER` and `LLM_MODEL` are enough to run.
Run `nitpick init` to generate `.nitpick.yaml` and `nitpick explain-config` to inspect
resolved settings without calling a model.
See [Configuration reference](configuration-reference.md) for the complete generated key
list.

## Two files

Configuration merges in order from lowest to highest precedence.

1. Built-in defaults
2. User config (`$XDG_CONFIG_HOME/nitpick/config.yaml` or
   `~/.config/nitpick/config.yaml`)
3. Repository config (`.nitpick.yaml`)
4. Environment variables (for unset keys)
5. CLI flags

User config is trusted for endpoint, credential, and privilege keys.
That set covers `base_url`, `api_key_env`, `extra`, `allow_private_endpoint`,
`api_key_keyring`, `credential_command`, `persona.custom`, `linters.trusted`,
`review.knowledge_index`, `review.jev`, `observability`, and `server`.
When any of these appear in a repository `.nitpick.yaml`, nitpick strips them unless
`NITPICK_TRUST_CONFIG_ENDPOINTS=1` is set.
Dropped keys are always reported in logs and `nitpick explain-config`.

User config is disabled automatically on CI runners where `CI` or `GITHUB_ACTIONS` is
set.
Pass `NITPICK_USER_CONFIG=/path/to/config.yaml` to opt in explicitly, or
`NITPICK_NO_USER_CONFIG=1` to disable locally.
See [Trust model](trust-model.md).

## Starter configuration

```yaml
models:
  default:
    provider: openrouter
    model: z-ai/glm-5.3-flash
    timeout: 10m
    fallback:
      model: qwen/qwen3.8-27b
  triage:
    provider: openrouter
    model: qwen/qwen3.8-27b
    temperature: 0

review:
  fail_on: none                    # none | nit | info | warning | error | critical
  min_severity: info               # drop findings below this level
  incremental: true                # reuse valid prior model calls
  related_context: true            # attach imported definitions used on changed lines
  related_context_callers: false   # walk callers of redefined exports (up to 150 files)
  slop: false                      # off by default; set true to enable the 12-rule slop class
  max_files: 60
  token_budget_per_request: 60000
  include_full_files: true
  ignore: ["**/vendor/**", "**/*.pb.go"]

instructions:
  - path: "**/*.go"
    prompt: Flag unchecked errors and goroutine leaks. Ignore formatting.
  - path: "**/migrations/**"
    prompt: Treat any non-reversible DDL as a blocking finding.

linters:
  mode: auto                       # auto | strict | off
  enabled: [golangci-lint, ruff]
  auto_detect: true
  only_changed_lines: true
  max_severity: critical
  build_tags: []
```

Severities order from lowest to highest: `nit` < `info` < `warning` < `error` <
`critical`.

## Credentials

Store keys in your OS keystore or `0600` fallback file using `nitpick auth set
<provider>`.
Credential lookup follows a strict order.

| Order | Source | On failure |
|---|---|---|
| 1 | `credential_command` (argv array, no shell expansion) | Error |
| 2 | `api_key_keyring` (`service/account`, for example `api_key_keyring: open-nitpick/openrouter`) | Error |
| 3 | `api_key_env` (never a forge token like `GITHUB_TOKEN`) | Error |
| 4 | Default keystore under `open-nitpick/<provider>` | Falls through |
| 5 | Provider environment variable / `LLM_API_KEY` | Provider error |

!!! warning "These three keys are dropped from a repository's config"
    `api_key_keyring`, `credential_command`, and `api_key_env` (along with `base_url`,
`extra`, and `allow_private_endpoint`) are stripped from `.nitpick.yaml`. Place them in
`~/.config/nitpick/config.yaml`.

## Model routing, ensembles, and fallback

- `models.routes` matches batches by `languages`, `kinds` (classified by
  `models.router`), `min_files`, or `max_files`. The first matching route wins and
  overlays `models.default`, except `providers` pins reset whenever `model` changes.
- `models.ensemble` runs multiple models on every batch and deduplicates findings in
  triage. A route's `ensemble` overrides the global list, and an empty list disables it.
- `models.<role>.fallback` escalates one step when structured output fails to parse.
  Timeouts, auth errors, and explicit `max_tokens` cutoffs do not trigger fallback. If
  both primary and fallback fail on a multi-file batch, nitpick bisects the batch down
  to single files before reporting any file unreviewed.
- `models.fix` must be configured explicitly for `/nitpick fix` and `nitpick autofix`
  and never falls back to `models.default`.
- `models.security` overrides the model used by `nitpick security` and falls back to
  `models.review` or `models.default` when unset.

## Related context and knowledge corpus

- `review.related_context` (default `true`) attaches imported definitions used on
  changed lines across Go, TS/JS (including `tsconfig.json` aliases and barrel files),
  Python (`__init__.py` re-exports), Rust, Ruby/Rails (Zeitwerk), Java/Kotlin, and
  C/C++.
- `review.related_context_callers` (default `false`) walks up to 150 untouched
  repository files to attach callers of redefined Go, Python, and TS/JS exports (up to 3
  call sites per symbol). Bounded by `review.related_context_tokens`; see [Callers
  findings](findings.md#callers-2026-09-05).
- `review.knowledge` (default `false`) retrieves matching entries from the bundled
  antipattern corpus using `models.embed`. Prebuilt indexes ship for
  `synthetic/hf:nomic-ai/nomic-embed-text-v1.5`, `openrouter/voyageai/voyage-code-4`,
  `openrouter/openai/text-embedding-3-small`, and `openrouter/qwen/qwen3-embedding-8b`.
  Tune retrieval with `knowledge_query`, `knowledge_min_score`, `knowledge_tokens`, or
  an operator-only `knowledge_index` path. See [Evaluating retrieved
  knowledge](knowledge-evaluation.md).

## Persona, voice, and model notes

```yaml
persona:
  nitpick: normal          # off | minimal | normal | pedantic
  verbosity: normal        # terse | normal | detailed
  politeness: neutral      # blunt | neutral | warm
  confidence: direct       # direct | hedged
  address: impersonal      # impersonal | author
  emoji: true
  praise: false
```

`persona.nitpick` filters which finding classes publish without altering defect recall.
`pedantic` is the only level that adds a dedicated style pass.

| Level | Classes published |
|---|---|
| `off` | `correctness`, `concurrency`, `security`, `resource`, `data-loss` |
| `minimal` | Above + `contract` |
| `normal` | Above + `tests`, `maintainability` (with named cost) |
| `pedantic` | Above + `naming`, `docs`, `idiom`, `consistency` |

The voice axes (`verbosity`, `politeness`, `confidence`, `address`, `emoji`, `praise`)
change wording only, never which defects are reported. Findings are scrubbed before
publishing to enforce concise titles (at most 12 words), tight rationales (at most 3
sentences), and zero chat filler.

!!! warning "`custom` is dropped unless the config is trusted"
    `persona.custom` injects text directly into the system prompt, so it is stripped
from `.nitpick.yaml` unless `NITPICK_TRUST_CONFIG_ENDPOINTS=1` is set. Place custom
persona prompts in `~/.config/nitpick/config.yaml`.

Model-family prompt notes (for example, Qwen's diff-first reminder) are inspectable
under `layer: model` in `nitpick explain-config` and can be disabled with
`review.model_notes: false` (see
[Comparison](comparison.md#tuning-for-glm-53-flash-and-qwen38-27b-2026-09-04)).

## Who may trigger a review that spends

Comment triggers execute with base-repository secrets, so `nitpick respond` restricts
who can invoke model calls.

```yaml
review:
  mention: "@nitpick-review"
  respond:
    from: [owner, member, collaborator]
    max_per_pull_request: 0
    replies: true
    fix:
      from: [owner, member, collaborator]
```

- `contributor` is excluded by default so a single past merged commit does not grant
  unlimited spend.
- Unauthorized comments are ignored silently (no reaction, no model call).
- `max_per_pull_request` counts prior bot replies on the PR (excluding review findings
  and summaries); `resolve` and `learn accept` do not consume model budget.
- `/nitpick fix` requires write/admin repository permission, forbids `none` in
  `fix.from`, refuses forks, and writes only to files already changed by the PR (never
  `.github/`, `.nitpick.yaml`, or `.git/`).

!!! warning "A fix pass has no spending ceiling"
    `review.budget.max_spend` applies to review plans, not `/nitpick fix`. Bound fix
spend through `review.respond.fix.from` and repository write permissions.

## The walkthrough at the top of a review

```yaml
review:
  summary: true
  summary_style: receipt        # receipt | prose
  thread: review                # review | sticky
  finding_index: true
  finding_index_grouped: false
  finding_index_off_diff: false
  agent_prompt: false           # attach structured agent-readable block per finding
  fix_prompt_all: false         # attach combined fix prompt in summary
  images: false                 # SVG severity badges from website/assets/review/v1
  images_url: ""                # custom https:// host for self-hosted badges
  fence_diff: false             # wrap main review diff in untrusted fence markers
```

- `receipt` (default) outputs deterministic counts of reviewed files, unreviewed files,
  severity breakdown, and analyzer roster with zero extra tokens. `nitpick review` and
  `deep-review` always emit receipts.
- `prose` asks the triage model for a narrative walkthrough in single-pass modes (see
  [Findings](findings.md#should-triage-see-the-change-2026-09-07)).
- `thread: sticky` edits one persistent PR comment in place across pushes instead of
  creating a new summary body per round.
- `agent_prompt: true` and `fix_prompt_all: true` append structured, zero-model-cost
  context blocks for coding agents.

## Spending ceiling

Limit per-run spend by ranking files and dropping lower-priority files when a diff
exceeds budget.

```yaml
review:
  budget:
    max_spend: 1.00        # USD; 0 disables ceiling
    scope: run             # run | pull_request
    prices:                # required when max_spend > 0 (USD per 1M tokens)
      input: 0.30
      output: 1.20
    completion_ratio: 0.25
    overhead: 1.0
    min_files: 0
```

Files are ranked deterministically from the diff.
Control flow, scattered hunks, new files, and sensitive paths (auth, crypto, SQL,
migrations) rank higher.
Tests, deletions, and prose rank lower.
Dropped files always appear under *Files not reviewed*, while static analyzers still run
over the full diff.
`scope: pull_request` reads earlier review spend markers from the pull request and
subtracts them from the ceiling so cumulative spend across pushes stays bounded.

## Triage, validation, and PR approval

- `review.walkthrough.enabled` (default `false`) appends a collapsed deterministic
  file-by-file change table to the pull request summary; `review.walkthrough.diagram: true`
  adds a Mermaid flowchart grouped by directory when two or more files changed.

- `review.triage_no_new_claims` (default `false`) restores the original reviewer's
  title, rationale, and suggestion over triage edits and drops findings moved more than
  10 lines.
- `validation.enabled` (default `false`) asks `models.validate` (or `models.default`) to
  verify each finding before publishing. Narrow scope with `classes`, or set `targeted:
  true` to pass retrieved knowledge entries. Refuted or unresolved findings are
  disclosed rather than silently discarded.
- `review.approve.enabled` (default `false`) submits a GitHub `APPROVE` review when zero
  findings publish and every planned file was reviewed. Set `require_analyzers: true` to
  require zero analyzer failures or coverage gaps. Enable
  `review.approve.residual.enabled: true` (`max_severity: nit`, `info`, or `warning`,
  strictly below `fail_on`) to let triage judge whether minor remaining findings are
  non-blocking.
- `review.resolve_superseded` (default `true`) resolves earlier bot threads when
  modified lines no longer trigger the finding.
- `review.skip_markers` (default `["[skip review]", "[skip nitpick]"]`) matches
  case-insensitive markers in the PR title, body, or head commit message. Set `[]` to
  disable skipping.

## Server, observability, and local LLM cache

- `server.url` and `server.gateway` are managed in `~/.config/nitpick/config.yaml` by
  `nitpick login` and `nitpick logout` (see [`login`](reference/cli.md#login)) and
  ignored in `.nitpick.yaml`.
- `observability` configures user-config-only OTLP, Langfuse, or Investigation trace
  export (see [Observability](observability.md)).
- `NITPICK_LLM_CACHE_DIR` enables an operator-only disk cache keyed by endpoint, model,
  messages, and options. It records dispatch intent before calling providers so
  interrupted requests do not double-charge silently. Override one interrupted request
  via `NITPICK_LLM_RETRY_REQUEST=<hash>:<token>`.
- `NITPICK_TRACE_DIR` enables an operator-only JSONL model trajectory exporter writing
  each model request (`messages`, `tools`, `tool_choice`, sampling/reasoning options) and
  response (`content`, `reasoning`, `tool_calls`, `usage`) to `<dir>/traces.jsonl`.

## Keys this version does not recognise

Unknown YAML keys fail at load time so typos never disable policy silently.
When a pinned older binary reads a `.nitpick.yaml` written for a newer release, opt in
via environment variable.

```bash
export NITPICK_IGNORE_UNKNOWN_KEYS=1
```

Ignored keys are logged and disclosed in `nitpick explain-config` and PR summaries. Type
errors and untrusted keys merged via YAML anchors (`<<`) remain fatal even with this
variable set.
