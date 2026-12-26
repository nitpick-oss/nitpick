---
title: CLI reference
description: Every nitpick command, its flags, and what it changes.
---

# CLI reference

`nitpick` reviews a Git repository from the directory you run it in. Run
`nitpick <command> -h` for the version installed on your machine; that help is
the source of truth when a newer release adds an option.

Commands that review a change exit non-zero when they find a result at or above
their configured failure level, unless `-stop-at` settles the run, which exits 0. An operational failure (bad revision, missing
credential, unavailable required tool) is also non-zero. `review` exits `3` when
`review.max_rounds` is reached, so a loop can tell "stop" from "findings" (1) and
from "could not run" (2). Use `-dry-run` with
`review` or `fast-review` before connecting a run to a pull request.

## Choose a command

| You want to… | Start with |
| --- | --- |
| Review the change you are about to commit (partitioned sweep shards plus security, reasoning off, up to 5 turns, medium-reasoning critique) | [`review`](#review) |
| Review a change where maximum recall and a dedicated security agent matter (general, security, and bounded production sweep, up to 10 turns) | [`deep-review`](#deep-review) |
| Review a change with `N` concurrent peers sharing a message board (plus optional `models.validate` overseer and critique) | [`swarm-review`](#swarm-review) |
| Get a quick first pass on changed diffs (~4 s median, top ten findings). Not an approval path | [`fast-review`](#fast-review) |
| Assess a whole repository or a focused directory | [`full-review`](#full-review) or [`repo-score`](#repo-score) |
| Enforce conventions, commits, security, or prose in CI | [`repo-standards`](#repo-standards), [`commits`](#commits), [`security`](#security), or [`slop`](#slop) |
| Move to a newer release, or check whether there is one | [`upgrade`](#upgrade) |
| Configure a provider, editor integration, or a new repository | [`auth`](#auth), [`mcp`](#mcp), or [`init`](#init) |
| Use your team's notary and insights server from this machine, or from CI | [`login`](#login) |
| Send traces of your reviews to an Investigation server | [`observability`](#observability) |
| Inspect configuration or generated reference material | [`explain-config`](#explain-config) or [`config-reference`](#config-reference) |
| Diagnose config, server health, budgets, and credentials | [`doctor`](#doctor) |

## `learn`

Propose and individually accept repository references. A draft is inactive;
acceptance prints one accepted entry to stdout for a normal reviewed policy change.
Only the trusted base revision can activate it. Repository configuration cannot
enable `review.learnings` or redirect its repository identity.

An entry classified `false_positive` or `accepted_risk` cannot cover `security` or
`data-loss` findings. A manifest that holds one is refused when a review loads it, and
a draft is refused when it is made, so a learned entry cannot tell the reviewer to stop
raising those classes.

### `learn draft`

```sh
nitpick learn draft -input feedback.json -scripted-entry entry.json > draft.json
nitpick learn draft -input feedback.json -provider openai -model gpt-4.1 -allow-provider-feedback > draft.json
```

Feedback names the repository, source URL and revision, evidence date,
classification, rationale, and quoted thread text. Resolved status alone is
insufficient. Bot-generated events are rejected. Thread text is redacted and
bounded before a model call; the drafting model has no tools. Drafts retain
the source excerpt hash and usage records instead of the original thread body.

| Flag | Meaning |
| --- | --- |
| `-input` | JSON feedback file. |
| `-scripted-entry` | Operator-authored entry JSON; makes no model call. |
| `-provider`, `-model` | Explicit model selection for a generated draft. |
| `-config` | Operator model configuration. |
| `-allow-provider-feedback` | Consent to send redacted feedback to that provider. |

### `learn accept`

Review the complete draft and supply its entry's `content_hash`. Editing the
entry changes that hash and requires another review. The command emits one
accepted entry; combine entries in a version-1
`.nitpick/learnings/manifest.json` through a reviewed change. It does not push
or activate policy.

| Flag | Meaning |
| --- | --- |
| `-input` | One reviewed draft JSON. |
| `-reviewed-hash` | Exact `content_hash` of the entry reviewed. |
| `-repository` | Explicit target owner/repository; must match the draft. |
| `-local-operator` | Attribute acceptance to the authenticated OS user. Without it, current GitHub write, maintain, or admin permission is required. |

### `learn list`

```sh
nitpick learn list -repository acme/service
```

Print the entries of a manifest through the loader a review uses, so a manifest that
would fail a review fails here with the same message. It reads the file it is given,
by default `.nitpick/learnings/manifest.json` in the checkout. A review reads only the
manifest at the trusted base revision, so what this prints is active once the change
that holds it is merged.

| Flag | Meaning |
| --- | --- |
| `-repository` | Owner/repository the entries must be bound to. Required. |
| `-manifest` | Manifest file to read. |

### `learn check`

```sh
nitpick learn check -repository acme/service
```

Say whether the repository's default branch has an active ruleset that requires an approving
review, which `learn accept` needs before it opens a pull request. It prints `ok` or `FAIL`.
A `FAIL` exits non-zero, and so does a read that could not be made, with a different message.
It cannot see the bypass list, so a pass still leaves confirming the app is not on it to you.
The credential is read from `NITPICK_GITHUB_TOKEN`, `GITHUB_TOKEN` or the App's variables. A personal token can read more than the App can, so run it with the App's credential to see what `learn accept` will see.

| Flag | Meaning |
| --- | --- |
| `-repository` | Owner/repository to check. Required. |

### `learn signals`

```sh
NITPICK_BOT_LOGIN=nitpick-review[bot] nitpick learn signals -repository acme/service
```

Print what people did on this reviewer's findings across recent merged pull requests, as
JSON: per file and class, how many threads were resolved by someone with write permission who
is neither the pull request's author nor the reviewer, how many distinct people and pull
requests that came from, and how many threads were followed by a change to the line. Every
thread that did not count is counted under the rule that excluded it, and `reason` says why
the result is what it is, so zero qualifying signals is told apart from nothing having been
read, a rate limit and a refused credential. It reads the forge and writes nothing, and it
prints no login and no comment text. Run it from a default-branch or scheduled job, not a
pull request job. It needs a credential that can read pull requests and
`NITPICK_BOT_LOGIN`, the login the reviewer posts as.

| Flag | Meaning |
| --- | --- |
| `-repository` | Owner/repository to read. Required. |
| `-last` | How many recently merged pull requests to read, at most 100. |

### `learn sync`

```sh
nitpick learn sync -repository acme/service -signals signals.json -repo . -insights https://nitpick.example.com
nitpick learn sync -repository acme/service -signals signals.json -dry-run
```

Evaluate merged-PR signal reports from `nitpick learn signals` and/or measured repository
conventions from `standards` against the configured evidence floors, TTL, and per-file /
per-repository caps, then push the resulting automatic learnings and retractions to
`nitpick-server` (`POST /v1/insights/auto-learnings`). `security` and `data-loss` classes
are never suppressed. Pass `-dry-run` to print the evaluated JSON payload without
posting to `nitpick-server`.

| Flag | Meaning |
| --- | --- |
| `-repository` | Owner/repository identity. Required. |
| `-signals` | Path to a JSON report produced by `nitpick learn signals`. |
| `-repo` | Local repository path to measure standards conventions from. |
| `-insights` | Insights server base URL (or `NITPICK_INSIGHTS_URL`). |
| `-insights-token` | Insights write token (or `NITPICK_INSIGHTS_TOKEN`). |
| `-min-signals` | Minimum qualifying resolutions per single-file exception. |
| `-min-people` | Minimum distinct reviewers per exception. |
| `-min-prs` | Minimum distinct merged pull requests per exception. |
| `-ttl-days` | Days before an automatic learning expires. |
| `-max-per-repo` | Maximum active automatic learnings per repository. |
| `-max-per-file` | Maximum active automatic learnings per file. |
| `-dry-run` | Print evaluated entries and retractions as JSON without posting. |

## `review`

```sh
nitpick review -base origin/main
nitpick review -pr 42 -owner acme -repo-name service
```

The normal change review. With no `-base`, it reviews uncommitted changes; with
`-pr`, it fetches the pull request and can publish its findings to GitHub.

It reads each pull request whole, up to 60 files or 120,000 tokens
(`review.whole_pull_request`), running a compact parallel wave with reasoning
off over up to five turns: up to three balanced per-file sweep shards plus the
security agent on batches of three or more files, or general plus security on
smaller batches. Draft findings at or above the `0.70` confidence floor pass a
medium-reasoning, tool-backed critique (up to four turns) that verifies claims,
consolidates duplicates, and applies the low-priority cap. Explicit settings
under `review.deep` (such as `agents`, `max_turns`, `coverage_sweep`,
`confidence_floor`, or `reasoning`) and explicit batch limits in
`review.max_files_per_request` or `review.token_budget_per_request` are kept;
set `review.whole_pull_request: false` to keep the built-in batch limits.
Without a local git checkout at the reviewed commit, remote pull request reviews
still read files through the forge API (without `grep_repo`); when neither a git
checkout nor a remote provider can read files, the review falls back to a single
diff-only call and reports the degraded stage. Its walkthrough is the receipt. None of this applies under the engineering profile,
chosen with `-profile engineering` or `practices.profile`: it stays on the
single-pass engine and keeps its own limits and critique setting, because it
packs its design tasks by those limits. Under it the run exits 1 when a
blocking finding stands (a linter finding on a changed line, a commit subject the policy
refuses, a convention break), whatever `fail_on` says, and 2 when its report cannot be
trusted. The log has one `ERROR` line for each blocking finding, or each problem, with its check,
rule, path, line and title, and nothing when the gate passes. The values are quoted, so
repository text such as a commit subject cannot start a line of its own. `review.votes` reviews each batch several times and keeps
what a majority reports; it is off by default. See [Choosing a review mode](../usage.md#choosing-a-review-mode).

| Flag | Meaning |
| --- | --- |
| `-repo` | Repository root (default `.`). |
| `-config` | Configuration file; default is `<repo>/.nitpick.yaml`. |
| `-base`, `-head` | Revisions that bound the diff. `-head` defaults to the working tree. |
| `-profile` | Opt in to an engineering assessment profile. |
| `-instruction` | One extra instruction for this invocation. |
| `-fail-on` | Override `review.fail_on`: `nit`, `info`, `warning`, `error`, `critical`, or `none`. |
| `-format` | `text` prints the review. `json` prints one object with `result`, `complete`, `failed_stages`, the published findings, each with `confidence` and `citation` when the reviewer gave them, `unresolved` when a check could not decide about it or did not run, and `unchecked` when no expert was asked because its evidence did not fit the expert's prompt (a review can be `complete` and still hold such a finding), `partial_view` when an expert confirmed it on part of that evidence, and `withheld`: the findings a later stage held back, each with that stage in `withheld_by`, its `reason`, and `revised` when an expert agreed and rated it below the publication level. These are not the Action's `withheld` output, which counts findings an earlier review already posted. The review text then goes to stderr. |
| `-max-rounds` | Override `review.max_rounds`. Once that many complete reviews are on the pull request, the run calls no model, lists what is unresolved and exits 3. `0` lifts the limit. |
| `-stop-at` | Override `review.stop_at`: `nit`, `info`, `warning`, `error` or `critical`; `none` turns a configured value off for this run. When nothing at or above it remains, `result` is `settled` and the exit status is 0. |
| `-vcs` | Forge provider for pull/merge request reviews: `auto` (default, detects GitHub Actions, GitLab CI, Bitbucket Pipelines, or Azure Pipelines), `github`, `gitlab`, `bitbucket`, or `azuredevops`. |
| `-owner`, `-repo-name`, `-pr` | Forge repository and pull/merge request to review. |
| `-dry-run` | Print the review instead of publishing it. |
| `-skip-draft` | Exit without work for a draft pull request. |
| `-allow-degraded-triage` | When only triage or the critique failed, publish the findings and apply the gate to them; `result` is `degraded` and the exit status is 0 or 1. Any other failed stage still exits 2. A model that cannot call tools fails the critique on every run: set `review.critique: false`, or use this flag. |
| `-merge-risk` | Include a deterministic 0–100 merge risk score, risk gauge graphic, and expandable **Risk Details** breakdown in the review summary. Enabled by default in the GitHub Action. |
| `-no-linters` | Skip configured linters. |
| `-full` | Review the whole change, even when a prior run would narrow it incrementally. |
| `-notary` | URL of a [notary](../notary.md). The same inputs replay the recorded model answers with no model call, an interrupted review asks only for what is missing, and a finished one is recorded. The credential is read from `NITPICK_NOTARY_TOKEN`. The JSON report's `notary` object says what happened: `mode` is `live`, `resumed`, `replayed` or `unreachable`, and empty only when no notary was configured. |
| `-notary-oidc-audience` | Authenticate to the notary with a GitHub Actions identity token minted for this audience, instead of `NITPICK_NOTARY_TOKEN`. The job needs `permissions: id-token: write`. |
| `-fresh` | Clear the notary's record for these inputs and review again. The cleared record is kept as history. Needs `-notary`. |
| `-clear-by` | Name kept in the record's history when `-fresh` clears it. Defaults to the token's name. |
| `-require-notary` | Label a review UNOFFICIAL and do not post it unless a notary kept its record. The findings still print, and the gate still applies. |
| `-insights` | URL of a `nitpick-server` with the [insights](../insights.md) component. After the review is published and printed, the report is posted so the server can show findings and hotspots over time. The credential is read from `NITPICK_INSIGHTS_TOKEN`, or pass `-insights-oidc-audience`. A failed post is a warning and does not change the exit status. |
| `-insights-oidc-audience` | Authenticate to the insights server with a GitHub Actions identity token minted for this audience, instead of `NITPICK_INSIGHTS_TOKEN`. The job needs `permissions: id-token: write`. Needs `-insights`. |
| `-insights-repo` | Repository name to report under, such as `acme/api`. Defaults to the pull request's, `GITHUB_REPOSITORY`, the local git remote (`origin`, then `upstream`), or the repository directory name. Needs `-insights`. |
| `-gateway` | URL of a `nitpick-server` with the [model gateway](../server.md#model-gateway) enabled. Routes model requests through the server using `NITPICK_GATEWAY_TOKEN` or `-gateway-oidc-audience`, overriding any local `nitpick login` sign-in. |
| `-gateway-oidc-audience` | Authenticate to the model gateway with a GitHub Actions identity token minted for this audience, instead of `NITPICK_GATEWAY_TOKEN`. The job needs `permissions: id-token: write`. Needs `-gateway`. |
| `-log-format` | Log format: `text` (default) or `json`. |
| `-v` | Print verbose logs. |

## `fast-review`

```sh
nitpick fast-review -base origin/main -dry-run
```

A bounded first pass for changed code. It reports at most ten findings; it does
not limit the number of files reviewed. It intentionally omits some full-review
stages, so do not use it as an approval decision. It accepts the same flags as
[`review`](#review) except `-profile`: fast review rejects the engineering
assessment profile because that assessment needs the full review path.

## `deep-review`

```sh
nitpick deep-review -base origin/main -dry-run
```

Reviews each pull request whole with two agents in parallel (a general reviewer
and a security reviewer, up to ten turns each) alongside a bounded production
coverage sweep (up to six balanced shards, up to six turns each, `low`
reasoning) using `read_file`, `grep_repo`, and `list_files`, with reasoning-off
forced submissions. What they file passes a confidence floor (`0.60`), a
parallel chunked tool-backed critique (up to five turns) that grades each
finding against the repository, post-critique deduplication (preserving distant
sites), and a low-priority cap; the review lists what was withheld and why. On
the 30-PR Martian corpus (`97` golden comments, `deepseek/deepseek-v4.1-flash-1214`),
it scored `52.1%` Terra / `51.0%` Sol F1 (`45.2%` / `46.2%` on
Holdout #3, which is not a blind set, at `113.1 s` median and `$0.048`/PR) ahead of `mira 0.11.1`
(`47.1%` / `45.1%` across 30 PRs, `35.3%` / `35.1%` on Holdout #3). Its
settings are under `review.deep`, and the agents review under Mira's prompts,
adapted, unless `review.deep.prompts` is `nitpick`. Without a local git
checkout at the reviewed commit, remote pull request reviews still read files
through the forge API (without `grep_repo`); when neither a git checkout nor a
remote provider can read files, the review falls back to a single diff-only
call and reports the degraded stage. Its walkthrough is always the receipt,
because the prose style is written by triage, which it does not run. It accepts
the same flags as [`review`](#review) except `-profile`: deep review rejects
`-profile engineering`, which belongs to [`review`](#review).

## `swarm-review`

```sh
nitpick swarm-review -base origin/main -peers 4 -dry-run
nitpick swarm-review -dump-contract
```

Reviews a pull request with N concurrent peer reviewers coordinating over one
shared asynchronous message board (`post_message`, `read_board`, `swarm_wait`)
alongside the repository lookup tools (`read_file`, `grep_repo`, `list_files`).
Each peer receives production-first primary focus files, a complementary
specialist lens, the team focus map, and inline `[Live board update]` pushes of
unread substantive peer messages (`claim`, `verify`, `refute`, `note`) plus a
live claims ledger. Independent code-backed `verify` posts credit multi-peer
corroboration, and the board digest is carried into parallel chunked critique
before final deduplication. When `models.ensemble` is configured, peers fan out
round-robin across `[primary, ensemble...]` on one shared board; when
`models.validate` is configured, `swarm-review` spawns an active `overseer`
agent on `models.validate` over the same board and routes final critique through
that model. See [Swarm review and training contract](../swarm-review.md) for the
board protocol, recommended ensemble config, and tool schemas. It accepts the
same flags as [`review`](#review) except `-profile` (swarm review rejects
`-profile engineering`), plus:

| Flag | Meaning |
| --- | --- |
| `-peers` | Number of concurrent peer reviewers sharing the message board (default `4`, max `16`). |
| `-dump-contract` | Print the JSON swarm peer system prompt and tool schemas (`system_prompt`, `tools`) and exit. |

## `full-review`

```sh
nitpick full-review
nitpick full-review ./internal/review
```

Reviews the complete tree, or only the positional paths supplied, and writes a
remediation plan. It is for codebase health work, rather than a pull-request
comment.

| Flag | Meaning |
| --- | --- |
| `-repo`, `-config` | Repository root and configuration path. |
| `-budget` | Stop the model pass after this many estimated source tokens; `0` reviews the whole tree. The report names omitted work. |
| `-instruction` | Extra instruction for this run. |
| `-no-linters` | Do not run configured linters. |
| `-insights` | URL of a `nitpick-server` with the [insights](../insights.md) component (`NITPICK_INSIGHTS_TOKEN` or `-insights-oidc-audience`). Defaults to the signed-in server when configured. |
| `-insights-repo` | Repository name to report under. Defaults to `GITHUB_REPOSITORY`, git remote, or directory name. Needs `-insights`. |
| `-insights-oidc-audience` | Authenticate to the insights server with a GitHub Actions identity token for this audience instead of `NITPICK_INSIGHTS_TOKEN`. Needs `-insights`. |
| `-log-format` | Log format: `text` (default) or `json`. |
| `-v` | Print verbose logs. |

## `repo-score`

```sh
nitpick repo-score ./cmd
```

Runs the full-tree assessment and adds slop, bug, and security findings per
thousand lines, grouped by language. Positional paths and flags are identical
to [`full-review`](#full-review).

## `repo-standards`

```sh
nitpick repo-standards -check
nitpick repo-standards -profile engineering -base origin/main -json
```

Measures repository conventions and, by default, runs applicable analyzers to
enforce them. `-check` is suitable for CI. The default command needs neither a
model nor credentials. Set `-profile engineering` for the engineering
assessment; `-base`, `-budget`, and `-no-model` are valid only with that profile.

| Flag | Meaning |
| --- | --- |
| `-repo`, `-config` | Repository root and standards-evidence configuration. |
| `-base` | Comparison base for the engineering profile; requires `-profile engineering`. |
| `-check` | Exit 1 for violations or 2 when a required check could not run. |
| `-budget` | Estimated source-token ceiling for engineering assessments; requires `-profile engineering`. |
| `-linters` | Comma-separated analyzer names; defaults to applicable analyzers. It cannot override the engineering profile or combine with `-no-linters`. |
| `-no-linters` | Measure conventions without analyzers; cannot combine with `-linters`. |
| `-no-model` | Omit engineering model assessments and report coverage as missing; requires `-profile engineering`. |
| `-profile` | Opt into the `engineering` assessment profile. |
| `-json` | Emit the evidence and recommendations as JSON. |

## `commits`

```sh
nitpick commits -base origin/main -head HEAD -check
```

Checks commit subjects against the repository policy, including the title passed
with `-title`. Use `-check` for a failing CI gate and `-json` for machine output.

| Flag | Meaning |
| --- | --- |
| `-repo`, `-config` | Repository root and policy path. |
| `-base` | Required base revision. |
| `-head` | Revision to inspect (default `HEAD`). |
| `-title` | Also validate this proposed squash title. |
| `-check` | Return failure for invalid subjects. |
| `-json` | Print JSON. |

## `standards`

```sh
nitpick standards -base origin/main
nitpick standards -agents AGENTS.md
```

Counts conventions the repository demonstrates. No model is called and no
credentials are read. With `-base`, it also scores changed lines against the
standards measured at that revision; `-agents` writes the measured block to the
named agent-instructions file. `-agents` cannot be combined with `-base` or
`-json`.

| Flag | Meaning |
| --- | --- |
| `-repo` | Repository root (default `.`). |
| `-config` | Configuration file; default is `<repo>/.nitpick.yaml`. |
| `-base` | Revision at which to measure standards and score changed lines. |
| `-agents` | Write measured standards into this file; cannot combine with `-base` or `-json`. |
| `-json` | Print JSON; cannot combine with `-agents`. |

## `improve`

```sh
nitpick improve -base origin/main
```

Runs a wider, pedantic review over the working tree by default and prints its
result; it does not publish GitHub findings. Use `@nitpick-review improve` in a
pull-request comment for the conversational version. It shares the revision,
configuration, instruction, linter, failure, logging, and narrowing controls
from [`review`](#review), but rejects pull-request publishing coordinates:
passing `-pr`, `-owner`, or `-repo-name`, or running in an Actions pull-request
job, exits with an error instead of posting. So `-dry-run` and `-skip-draft`
have nothing to act on here; every `improve` run prints locally, and it takes
none of the `-notary` or `-insights` flags, since there is no posted review for a
notary to certify or a server to track. It also accepts
the following local-only controls.

| Extra flag | Meaning |
| --- | --- |
| `-level` | Review level: `minimal`, `normal`, or `pedantic` (the default). |
| `-profile` | Select an optional assessment profile; use `engineering` for the engineering checks. |
| `-slop` | Include slop findings (default `true`). Set `-slop=false` to leave them out. |

## `slop`

```sh
nitpick slop -no-model docs/
```

Checks positional paths, or the repository if none are given, for mechanical
and model-driven writing tells. `-budget` caps the model pass in estimated
source tokens (`0` means all source); `-fail-over` exits 1 above the configured
tells-per-thousand-lines threshold. `-no-model` runs only deterministic checks
and does not read credentials.

| Flag | Meaning |
| --- | --- |
| `-repo` | Repository root (default `.`). |
| `-config` | Configuration file; default is `<repo>/.nitpick.yaml`. |
| `-budget` | Stop the model pass after this many estimated source tokens; `0` means all source. |
| `-fail-over` | Exit 1 when deterministic tells per thousand lines exceed this number; `-1` (default) never gates. |
| `-instruction` | Extra instruction for the model pass. |
| `-json` | Print the score and findings as JSON. |
| `-log-format` | Log format: `text` (default) or `json`. |
| `-no-linters` | Skip analyzers during the model pass. |
| `-no-model` | Run deterministic tells only; no credential is read. |
| `-insights` | URL of a `nitpick-server` with the [insights](../insights.md) component (`NITPICK_INSIGHTS_TOKEN` or `-insights-oidc-audience`). Defaults to the signed-in server when the model pass runs. |
| `-insights-repo` | Repository name to report under. Defaults to `GITHUB_REPOSITORY`, git remote, or directory name. Needs `-insights`. |
| `-insights-oidc-audience` | Authenticate to the insights server with a GitHub Actions identity token for this audience instead of `NITPICK_INSIGHTS_TOKEN`. Needs `-insights`. |
| `-v` | Print verbose logs. |

## `security`

```sh
nitpick security -no-model internal/review
```

Runs the security roster over positional paths or the repository. Required
scanner availability is part of the result. It rejects budget and linter-skip
controls because required scanners cannot be skipped. `-no-model` skips
only the optional model pass.

| Flag | Meaning |
| --- | --- |
| `-repo` | Repository root (default `.`). |
| `-config` | Configuration file; default is `<repo>/.nitpick.yaml`. |
| `-allow-clean-with-no-gate` | Required loud waiver when `-fail-on none` is used; it does not waive incomplete scanners. |
| `-fail-on` | Override `security.fail_on`: `nit`, `info`, `warning`, `error`, `critical`, or `none`. `none` requires `-allow-clean-with-no-gate`. |
| `-instruction` | Extra instruction for the optional model pass. |
| `-json` | Print the result as JSON. |
| `-log-format` | Log format: `text` (default) or `json`. |
| `-no-model` | Use deterministic scanners only. |
| `-insights` | URL of a `nitpick-server` with the [insights](../insights.md) component (`NITPICK_INSIGHTS_TOKEN` or `-insights-oidc-audience`). Defaults to the signed-in server when configured. |
| `-insights-repo` | Repository name to report under. Defaults to `GITHUB_REPOSITORY`, git remote, or directory name. Needs `-insights`. |
| `-insights-oidc-audience` | Authenticate to the insights server with a GitHub Actions identity token for this audience instead of `NITPICK_INSIGHTS_TOKEN`. Needs `-insights`. |
| `-v` | Print verbose logs. |

## `autofix`

```sh
nitpick autofix -pr 42
```

Fixes the findings a review published on a pull request, without anyone asking. It does
nothing unless `review.autofix.enabled` is set in the base configuration. It applies the
exact replacement a finding carries, asks the `models.fix` model for the rest when
`review.autofix.use_model` is set, runs the configured checks, and opens a draft pull
request only if the change passes them. A pass that fixes nothing prints why and exits 0.
See [Fixing findings automatically](../ci.md#fixing-findings-automatically).

| Flag | Meaning |
| --- | --- |
| `-config` | Configuration file. |
| `-dry-run` | Work out the fix and say what would be proposed, and write nothing. |
| `-event` | Event payload; the default comes from GitHub Actions. A `pull_request` event, or a `workflow_run` event for one pull request, names the pull request. |
| `-owner`, `-repo`, `-repo-name` | GitHub and checkout coordinates. |
| `-pr` | The pull request. The default is the one the event names. |
| `-gateway` | URL of a `nitpick-server` with the model gateway enabled (credential in `NITPICK_GATEWAY_TOKEN` or `-gateway-oidc-audience`). |
| `-gateway-oidc-audience` | Authenticate to the model gateway with a GitHub Actions identity token for this audience instead of `NITPICK_GATEWAY_TOKEN`. Needs `-gateway`. |
| `-log-format` | Log format: `text` (default) or `json`. |
| `-v` | Print verbose logs. |

## `respond`

```sh
nitpick respond -event "$GITHUB_EVENT_PATH" -event-name issue_comment
```

Handles a GitHub Actions comment event. `@nitpick-review review` resumes a review;
`restart-review` starts a fresh one; `resolve` resolves the thread; any other
mention is answered in that thread. It needs GitHub event data and credentials,
and is intended for `issue_comment` and `pull_request_review_comment` workflows.

| Flag | Meaning |
| --- | --- |
| `-config` | Configuration file. |
| `-event`, `-event-name` | Event payload and event name; defaults come from GitHub Actions. |
| `-mention` | Reviewer mention to recognize. |
| `-owner`, `-repo`, `-repo-name` | GitHub and checkout coordinates. |
| `-gateway` | URL of a `nitpick-server` with the model gateway enabled (credential in `NITPICK_GATEWAY_TOKEN` or `-gateway-oidc-audience`). |
| `-gateway-oidc-audience` | Authenticate to the model gateway with a GitHub Actions identity token for this audience instead of `NITPICK_GATEWAY_TOKEN`. Needs `-gateway`. |
| `-log-format` | Log format: `text` (default) or `json`. |
| `-v` | Print verbose logs. |

## `mcp`

```sh
nitpick mcp
nitpick mcp install cursor -command nitpick
nitpick mcp clients
```

Starts the Model Context Protocol server over standard input and output. Its
flags are `-repo`, `-v`.

### `mcp install`

Adds the MCP server to the named required client configuration. `-command`
sets the executable (default `nitpick`); `-repo` chooses the project
configuration; `-user` selects a user-level configuration; `-print` prints the
change rather than writing it. `nitpick mcp clients` lists supported clients and
their configuration locations.

### `mcp clients`

Lists supported MCP clients and their configuration locations. It takes no flags.

## `setup`

```sh
nitpick setup
nitpick setup -dry-run
nitpick setup -client codex,opencode -user
nitpick setup -yes
```

Finds the agent clients installed on this machine and registers the MCP server
with each, as `mcp install` would. A client counts as installed when its
executable is on PATH or its configuration directory exists in your home
directory. Clients with a project file (Claude Code, Cursor, VS Code, OpenCode,
Gemini CLI) get that file; clients with only a user file (Claude Desktop,
Windsurf, Codex) get the user file. `-user` sends every client to its user
file. `-client` names clients to set up whether or not they are detected.
`-dry-run` lists the files it would write without printing their contents.
Each client also gets the nitpick skills (`nitpick-review-change`,
`nitpick-full-review`, `nitpick-code-smell`, `nitpick-ai-slop`,
`nitpick-security`) in the folder it reads skills from: `.claude/skills`,
`.cursor/skills`, `.windsurf/skills`, `.github/skills`, `.opencode/skills`
or `.gemini/skills` in the project, and `.agents/skills` for Codex. With
`-user` they go to the matching folder under your home directory. A client
with no skills folder in that scope is skipped, and `-no-skills` installs the
MCP server alone. Rerunning replaces nitpick's own folders and leaves your other
skills alone.

Setup works out what each client already has before it writes anything, and
reports the servers and skills that are in place and current. A skill whose
files differ from the bundled ones is rewritten and counted as updated. Before it
creates or changes a file in the repository it lists the files and asks
`Write them? [y/N]`; anything but yes writes nothing. `-yes` skips the question,
and without an interactive terminal project files are skipped, so a script has to
pass `-yes`. Files in your home directory (`-user`, and the clients that only
have a user file) are written without asking, and `-dry-run` never writes or
asks.
`-command` and `-repo` behave as they do for `mcp install`. A client that
fails is reported and the rest are still configured; the exit status is then
non-zero.

## `auth`

```sh
printf '%s\n' "$OPENROUTER_API_KEY" | nitpick auth set openrouter
nitpick auth list
nitpick auth delete openrouter
```

Stores provider credentials in the operating system keystore. `set` reads one
credential from standard input, so a shell history or process list does not
receive it. `list` prints provider names only; `delete` removes that provider's
stored credential. `set` and `delete` take the provider as a positional
argument; `list` takes none. These subcommands have no flags.

Use `nitpick auth -h` for help; the subcommands take positional arguments and
do not support their own help flag.

### `auth set`

Reads a credential from standard input and stores it for the positional provider.

### `auth delete`

Removes the credential for the positional provider.

### `auth list`

Lists providers with a stored credential.

## `login`

```sh
nitpick login -url https://np.example.com
nitpick login status
nitpick login workflow
nitpick logout
```

Signs this machine in to a nitpick server. The command prints a code and an
address, opens the address in a browser if it can, and waits. Someone who is
already signed in to the server opens the page, checks that the code matches,
and approves it. The server then gives this machine tokens of its own for the
notary and for insights, and the command keeps them in the system keystore (or,
where there is none, in a file only you can read) and writes `server.url` to
your user-level configuration. From then on `review`, `fast-review` and
`deep-review` replay and record on that notary and report to that insights
server with no flags.

The tokens are made for one person on one machine. They have the insights
`write` role, the notary `provisional` role, which cannot clear a record or
replace a finished one, and, when the server's gateway is on, the gateway `use`
role. With a gateway token, `login` also sets `server.gateway: true` in your
configuration, unless you already wrote that key either way. Model requests then
go through the server, which holds the provider keys and counts what each call
costs against its spend caps. A model that names its own `api_key_env`,
`api_key_keyring`, `credential_command` or `base_url`, and a model of a local provider (`ollama`,
`llamacpp`), is yours and keeps using it. They appear on the server's Tokens page under the
approver's name and are revoked there. They last 90 days unless the server sets
`device.token_days`. The server must list `device` in `components`.

A flag always wins over the stored sign-in. A `-notary` address, a
`-notary-oidc-audience`, or a token in `NITPICK_NOTARY_TOKEN` (and the same for
insights) means you chose how to reach that component, so the stored token is
not used for it and is never sent to an address you did not sign in to.

The server address must be https, except for a loopback address such as
`http://127.0.0.1:8484`, because every request carries a token.

| flag | meaning |
| --- | --- |
| `-url` | the server to sign in to, such as `https://np.example.com` |
| `-name` | the name shown to whoever approves (default `nitpick login`) |
| `-no-browser` | print the address and do not try to open it |
| `-no-config` | keep the credential but do not write `server.url` to the user-level configuration |
| `-no-observability` | do not turn on Investigation tracing when the server offers a key for it |

### `login status`

Says which server you are signed in to, who approved it, which tokens are held
and when they expire. It never prints a token. With no `-url` it reports on the
server in your configuration.

| flag | meaning |
| --- | --- |
| `-url` | the server to report on (default: the one in your configuration) |

### `login workflow`

Writes `.github/workflows/nitpick.yml` that runs the Action against the same
server and lists any repository secrets to create. It never changes a workflow
that already exists: it prints the lines to add to your nitpick step instead,
unless you pass `-force`. The tokens `login` gave this machine are yours alone
and are not for a repository secret: make CI tokens on the server's Tokens
page, or pass `-oidc-audience` and `-gateway` for a zero-secret GitHub Actions
OIDC workflow.

| flag | meaning |
| --- | --- |
| `-repo` | the repository to write in (default `.`) |
| `-url` | the server the workflow uses (default: the one in your configuration) |
| `-oidc-audience` | authenticate to the server (notary, insights, and gateway) with the job's GitHub Actions identity token for this audience |
| `-gateway` | route model requests through the server's LLM gateway instead of a repository `LLM_API_KEY` secret |
| `-force` | replace an existing `nitpick.yml` |
| `-stdout` | print the workflow and write nothing |

## `observability`

```sh
nitpick observability enable -url https://investigation.example.com -key-stdin
nitpick observability status
nitpick observability disable
```

Sends a trace of each review to an Investigation server. `enable` writes the
`observability` block of your user-level configuration and changes nothing else
in the file. The key is never read from an argument. With the `key-stdin` flag it is
read from standard input and kept in the system keystore (or, where there is
none, in a file only you can read). With the `key-env` or `key-file` flag the key stays
where it is and the configuration holds only the name or path.

The key is looked for in this order: the variable `key_env` names, the file
`key_file` names, then the keystore entry for the URL. If none is found, a
review logs one warning and runs without tracing.

### `observability enable`

| flag | meaning |
| --- | --- |
| `-url` | the Investigation server. https, or http for a loopback address |
| `-key-stdin` | read the key from standard input and keep it in the keystore |
| `-key-env` | name of the variable that holds the key |
| `-key-file` | path of a file that holds the key. Only you may read it |
| `-service-name` | the `service.name` the traces carry (default `nitpick`) |
| `-no-content` | send metadata only, not prompts and model outputs |

### `observability status`

`status` prints whether tracing is on, the URL, the service name, the capture
setting and which source supplies the key (`env`, `file`, `keystore` or `none`).
It never prints the key, and it exits non-zero when tracing is on and no key is
found. It takes no flags.

### `observability disable`

`disable` turns tracing off and deletes the stored key. It takes no flags. See
[Observability](../observability.md#investigation).

## `gateway`

```sh
nitpick gateway status
nitpick gateway request -window day -amount 25 -note "release week"
```

Works with the model gateway of the server you signed in to with `login`. The
gateway sends your model requests through the server, which holds the provider
keys and stops a request that would pass a spend cap. Both commands use the
gateway token `login` kept, and neither prints it.

### `gateway status`

Shows what you have spent against each cap that applies to you, how much is left,
when each window resets, and which models you may call. A cap that an
administrator raised for a while shows the raise. With no cap set it says so.

| flag | meaning |
| --- | --- |
| `-url` | the server to ask (default: the one in your configuration) |

### `gateway request`

Asks an administrator for more room in one of your budgets. It does not raise
anything: an administrator approves or denies the request, and may grant a
different amount for a shorter time. You may have five requests waiting.

| flag | meaning |
| --- | --- |
| `-url` | the server to ask (default: the one in your configuration) |
| `-window` | which budget you need more room in: `hour`, `day`, `week` or `month` |
| `-amount` | how many dollars more you are asking for |
| `-note` | why, for the administrator who answers |

## `logout`

```sh
nitpick logout
nitpick logout -url https://np.example.com -keep-config
```

Forgets the stored sign-in for a server, and removes `server.url`, and `server.gateway`
with it, if it names that server. The tokens themselves keep working until someone revokes them on
the server's Tokens page.

| flag | meaning |
| --- | --- |
| `-url` | the server to sign out of (default: the one in your configuration) |
| `-keep-config` | leave `server.url` and `server.gateway` in the user-level configuration |

## `init`

```sh
nitpick init -provider openrouter -model z-ai/glm-5.3-flash
```

Writes a starter `.nitpick.yaml`; it refuses to overwrite an existing file
without `-force`. Add `-workflow` to also write `.github/workflows/nitpick.yml`.
`-repo` sets the target root, and `-provider` and `-model` select the starter
model (or their corresponding environment defaults).

## `explain-config`

```sh
nitpick explain-config -path internal/review/engine.go
```

Shows the resolved configuration, the model assigned to each role, and the
review prompt that would be sent. `-repo` chooses the repository and `-config`
chooses the configuration file. `-path` is a file path: it also shows the
path-scoped instructions that apply to that file.

## `doctor`

```sh
nitpick doctor
nitpick doctor -probe
nitpick doctor -format json
```

Checks configuration, server `/healthz` reachability, sign-in tokens, gateway
budgets and allowed models, direct provider credentials, and observability
setup. By default it makes no model calls; pass `-probe` to send a single
1-token test request to the resolved review model and classify budget,
credential, or proxy errors directly. Exits `0` when no check fails and `2`
when any check fails.

| flag | meaning |
| --- | --- |
| `-repo` | repository root (default `.`) |
| `-config` | path to `.nitpick.yaml` |
| `-format` | output format: `text` or `json` (default `text`) |
| `-probe` | send a 1-token test call to the resolved review model |
| `-gateway` | URL of a `nitpick-server` with the model gateway enabled (credential in `NITPICK_GATEWAY_TOKEN` or `-gateway-oidc-audience`) |
| `-gateway-oidc-audience` | authenticate to the model gateway with a GitHub Actions identity token for this audience instead of `NITPICK_GATEWAY_TOKEN`; needs `-gateway` |

## `providers`

```sh
nitpick providers
```

Lists model providers accepted by `models.*.provider`, including local and
OpenAI-compatible choices. It takes no flags; it does not show stored
credentials or validate provider endpoints. Use `nitpick auth list` to see
which providers have a stored credential.

## `linters`

```sh
nitpick linters
```

Prints the deterministic analyzer catalog, including file coverage, activation
mode, and configuration requirements. It takes no flags and does not run the
tools.

## `knowledge-index`

```sh
nitpick knowledge-index
```

Builds the local knowledge index. It needs `models.embed` configuration and its
provider credential. `-config` selects the configuration, `-provider` and
`-model` override the embedding model, and `-o` writes the index to that exact
output path. Without `-o`, `-d` selects the directory in which the command
writes a model-named JSON file; it defaults to `internal/knowledge/indexes`.

## `config-reference`

```sh
nitpick config-reference -o docs/configuration-reference.md
```

Generates configuration reference Markdown. `-o` is the output file and `-src`
chooses the configuration source used to build it. `make docs` writes
`docs/configuration-reference.md`; use that path for a checked-in regeneration.

## `upgrade`

```sh
nitpick upgrade
nitpick upgrade -check
nitpick upgrade -version v2.9.0
```

Replaces the running binary with a release. It looks up the latest release,
compares it with the version this binary reports, and does nothing when it is
already current. Run it when you want it: nothing checks for updates in the
background.

| Flag | Meaning |
| --- | --- |
| `-check` | Report whether a newer release exists and install nothing. It writes nothing to disk. It cannot be combined with `-version`. |
| `-version` | Install this release, such as `v2.10.0`, instead of the latest. It may be older, which is how to go back. |

A release is installed only when three things agree: the download's SHA-256 is
the one in the release's `checksums.txt`, its Sigstore bundle verifies against
Sigstore's public trusted root, and the bundle was signed by this repository's
release workflow for a version tag. Nothing is written next to the binary until
all three pass, so a refused upgrade leaves it exactly as it was and exits
non-zero. The trusted root is fetched over TUF when an install reaches the
signature check, so an install needs network access to Sigstore as well as
GitHub.

The signature is the trust anchor, and `checksums.txt` is not. The binary and its
`checksums.txt` come from the same GitHub release, so anyone who could replace one
could replace the other, and the two would still agree. The Sigstore bundle is the
check that one origin cannot forge: it proves the binary was built by this
repository's release workflow. The checksum catches a damaged download, not a
substituted one.

The new binary is written beside the old one and renamed over it. On Windows a
running `nitpick.exe` cannot be replaced, so it is renamed to `nitpick.exe.old`
and removed the next time nitpick starts.

When the directory is not writable, `upgrade` stops before downloading and names
the directory. It never asks for root or sudo access: use the package manager that
installed nitpick, or `go install` again if that is how you installed it.

A development build (version `dev`) has nothing to compare, so it is replaced
only when you name a release with `-version`. Releases are read over HTTPS; a
mirror can be set with `NITPICK_RELEASE_BASE` and `NITPICK_LATEST_BASE`, and a
plain `http://` address is accepted only for this machine. A mirror is trusted
with the files and nothing else, since the signature must still verify.

## `version`

```sh
nitpick version
```

Prints the installed version. It takes no flags.
