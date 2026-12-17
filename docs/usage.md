# All workflows

Beyond single pull-request reviews, nitpick supports repository onboarding, three diff-review depths, measured conventions, Go call-flow diagrams, whole-tree audits, security scans, AI slop detection, and engineering-practice gates. See [First review](getting-started.md#1-install-the-cli) for installation and [GitHub Actions & CI](ci.md) for CI automation.

## Starting a repository off

```bash
nitpick init                                                 # write .nitpick.yaml
nitpick init -provider openrouter -model z-ai/glm-5.3-flash  # prefill model
nitpick init -workflow                                       # also write .github/workflows/nitpick.yml
nitpick init -force                                          # overwrite existing config
```

`nitpick init` inspects your repository languages, writes matching defaults for `linters.enabled` (for example `[golangci-lint]` for Go or `[ruff]` for Python), lists applicable auto/opt-in analyzers as comments, and validates the generated YAML before writing it. If no model is passed via flags or `LLM_PROVIDER` / `LLM_MODEL`, the `models` block is written commented out until you set one. Every accepted YAML key is documented in [Configuration reference](configuration-reference.md).

## Running reviews locally

```bash
nitpick review                          # uncommitted changes (default: general agent, 6 turns)
nitpick review -base main               # working tree against main
nitpick review -base main -head feature # committed branch range
nitpick fast-review                     # parallel diff-only pass (~4.3s, top 10 findings)
nitpick deep-review                     # general + security agents (up to 10 turns)
nitpick explain-config -path src/db.go  # inspect resolved config and prompt layers
nitpick providers                       # list supported providers
```

Local output formats findings as `path:line` so terminals and editors jump straight to the line.

## Choosing between fast-review, review and deep-review

| Dimension | `fast-review` | `review` (default) | `deep-review` |
|---|---|---|---|
| Best for | Rapid feedback while editing | Every push and pull request | High-risk PRs and security-sensitive changes |
| Context & tools | Parallel changed-file diffs only (up to 4 files/req, reasoning off) | Whole PR + general agent (`read_file`, `grep_repo`, up to 6 turns) | Whole PR + general and security agents (up to 10 turns each) |
| Filtering | Lightweight diff-only recheck; top 10 by severity | Confidence floor, dedup, low-priority cap, critique pass | Same filter and critique across both agents |
| Martian F1 (Terra / Sol) | 0.24 / 0.25 | 0.49 / 0.48 | 0.52 / 0.52 |
| Precision (Terra / Sol) | 0.29 / 0.30 | 0.57 / 0.52 | 0.50 / 0.50 |
| Recall (Terra / Sol) | 0.20 / 0.21 | 0.43 / 0.46 | 0.55 / 0.55 |
| Median cost / PR (10 PRs) | $0.0007 (0.07¢) | $0.010 (1.0¢) | $0.022 (2.2¢) |
| Median time / PR (9 PRs) | 4.3 s | 75 s | 114 s |

`fast-review` skips analyzers, related context, validation, and triage, and never approves PRs or closes threads. `review` is the default for both the CLI and GitHub Action. Configure `review.deep` (`agents`, `max_turns`, `reasoning`, `token_budget_per_request`) to customize agent budgets, or set `review.whole_pull_request: false` to keep standard batch limits.

### Benchmark notes

Numbers above come from the December 2026 Martian 10-PR offline benchmark (`e616e84`, 9 shared PRs / 33 golden comments where Mira finished) using `deepseek/deepseek-flash-latest` judged over three passes each by `openai/gpt-6.1-terra` and `openai/gpt-6.2-sol`. Replacing single-pass `review` (0.32/0.30 F1, 131s, 1.2¢) with the 6-turn general agent raised F1 by +17 to +19 points while cutting both latency and cost. See [Empirical findings](findings.md) for the full Pareto sweep and confidence intervals.

## Repository standards and measured conventions

Measure conventions directly from your codebase instead of maintaining stale style docs:

```bash
nitpick standards                    # count conventions in the current tree
nitpick standards -base main         # check changed lines against base-branch conventions
nitpick repo-standards -check        # CI gate: conventions + isolated linters (no model)
nitpick repo-standards -no-linters   # convention probes only
nitpick repo-standards -json         # machine-readable counts and locations
```

- **Thresholds**: a pattern becomes an established standard only when it clears `standards.min_share` over at least `standards.min_sites` sites; lower patterns are marked `contested`.
- **Base-branch immutability**: `-base main` measures conventions from the base commit so a PR cannot weaken the rules it is checked against, and scores only touched lines.
- **Passing into LLM review**: set `review.standards: true` to supply established conventions as reference context to the reviewer.
- **Included linters**: `repo-standards` runs isolated `golangci-lint` (Go), `ruff` (Python), built-in `eslint` (JavaScript), `pmd` (Java), and `rubocop` (Ruby) when installed. Exit `0` passes, `1` flags violations, `2` reports unavailable analyzers or unmeasured trees.

Supported lexical convention probes (in addition to Go AST probes):

| Language | Probe | Linter counterpart |
|---|---|---|
| Python | `python-function-snake-case`, `python-class-pascal-case` | Ruff `N802`, `N801` |
| JavaScript | `javascript-class-pascal-case`, `javascript-strict-equality` | ESLint class-name, `eqeqeq` |
| Java | `java-type-pascal-case`, `java-package-lowercase` | PMD `ClassNamingConventions`, `PackageCase` |
| Ruby | `ruby-method-snake-case`, `ruby-type-pascal-case` | RuboCop `Naming/MethodName`, `ClassAndModuleCamelCase` |

## Go call-flow diagrams

Enable `review.flow: true` to attach a collapsed Mermaid call graph to Go PR summaries (up to 30 nodes, 4 caller hops up to entry points/HTTP routes, 2 callee hops down to filesystem/DB/network effects). Solid arrows mark direct calls; dashed arrows mark inferred or ambiguous method matches; unparsed files, generated code, and `reflect`/`plugin` limits are disclosed underneath.

## Whole-repository review and scorecard

```bash
nitpick full-review                     # review all tracked files + remediation plan
nitpick full-review internal/vcs cmd    # scope to named directories
nitpick full-review -budget 200000      # cap source tokens (~200k) and list unreviewed files
nitpick repo-score                      # full review + weighted findings per kloc
```

Both commands enable related context in both directions, run `osv-scanner` on lockfiles, enable the `slop` class, and report unbudgeted/skipped files transparently. `repo-score` computes per-language severity-weighted rates (`critical: 8`, `error: 4`, `warning: 2`, `info: 1`, `nit: 0.5`) per 1,000 reviewed lines.

## AI slop detection

```bash
nitpick slop                       # deterministic tells + model slop pass
nitpick slop docs README.md        # scan specific paths
nitpick slop -no-model             # free deterministic check only (no API key)
nitpick slop -fail-over 1.0        # CI gate on tells per 1,000 lines
nitpick slop -json                 # JSON output
```

Deterministic tells scan prose files whole and source files inside comments only:

- **Prose tells**: `em-dash`, `en-dash-separator`, `arrow-in-prose`, `filler-qualifier`, `triplet-rhythm`, `antithesis`, `shouting-emphasis`, `prose-cadence`, `contrast-heading`, `slogan-heading`, `stock-word`, `summary-opener`, `not-just-but`.
- **Comment tells**: `chat-prose`, `restating-comment`, `oversized-doc-comment`, `essay-comment`, `changelog-comment`.

Enable `review.slop: true` in `.nitpick.yaml` to include the 12 model-checked `slop` rules during normal pull-request reviews (on by default in `full-review` and `repo-score`).

## Security scan

```bash
nitpick security -no-model         # required deterministic scanners only
nitpick security -fail-on warning  # default severity gate
nitpick security -json             # roster + findings JSON
```

Runs mandatory deterministic scanners (`osv-scanner`, `gitleaks`, plus language-applicable tools including `golangci-lint` with `gosec` forced on) and an optional model pass (`models.security` or `models.default`). If any required scanner fails or skips, `complete` is `false` and the scan exits non-zero rather than reporting clean.

## Engineering practice coverage

The opt-in engineering profile evaluates conventions, linters, Conventional Commit subjects, deterministic slop tells, Go import boundaries, and optional model-based design/slop tasks:

```bash
nitpick repo-standards -profile engineering -base main -check
nitpick review -profile engineering -base main
nitpick commits -base main -check
```

Example policy in `.nitpick.yaml`:

```yaml
practices:
  profile: engineering
  required: [conventions, linters, commits, slop-tells, slop, design]
  required_conventions: [go-doc-comment-name]
  slop_rules: [chat-prose]
  boundaries:
    - from: example.com/app/api
      forbid: [example.com/app/db]
      reason: API handlers use the service contract.
```

- Exit `0`: policy satisfied; exit `1`: blocking findings; exit `2`: incomplete required coverage (takes precedence over findings).
- `review.max_design_tasks` (default `24`, `0` unlimited) bounds model design tasks per PR; deferred tasks are listed in the summary.
- Exceptions require an accepted rule, exact target, evidence fingerprint, reason, and optional UTC expiry date (`YYYY-MM-DD`), invalidating automatically when file evidence changes.

## Resuming or restarting a PR review

Comment `@nitpick-review review` (or `/nitpick review`) to resume unfinished work, `@nitpick-review restart-review` to start fresh, or pass `-full` from the CLI (`nitpick review -owner OWNER -repo-name REPO -pr NUMBER -full`). See [Incremental review](ci.md#incremental-review).
