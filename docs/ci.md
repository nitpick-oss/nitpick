# GitHub Actions and other CI

The optional [selected execution pilot](guide/execution-evidence.md) attaches
baseline/candidate evidence to authorized fix proposals. It is operator-enabled
and does not change the default review or approval policy.

Running the reviewer on a runner rather than from a terminal: the Action and
the workflow it goes in, the inputs and permissions it needs, what an
incremental review is, what a fork changes, and the same review as a plain CLI
call in any other CI. [Usage](usage.md) is the same tool locally.

## GitHub Actions

```yaml
name: Review
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]

permissions:
  contents: read
  pull-requests: write

concurrency:
  # A new push supersedes an in-flight review of the same pull request.
  group: nitpick-${{ github.event.pull_request.number }}
  cancel-in-progress: true

jobs:
  review:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0        # the reviewer needs history to diff against base
      - uses: nitpick-oss/nitpick@v1
        with:
          provider: openrouter
          model: z-ai/glm-5.3-flash
          api-key: ${{ secrets.OPENROUTER_API_KEY }}
          # Omit fail-on (or set it to none) until you have seen how the model
          # behaves on your codebase. A reviewer that blocks merges on its first
          # false positive is a reviewer the team switches off.
          fail-on: none
          dry-run: true  # inspect the summary before allowing publication
          skip-drafts: true
```

The first run is intentionally non-publishing. Inspect the job summary, then
remove `dry-run: true` when the configuration and results are ready to publish.

### Talking to it

A comment on the pull request that mentions `@nitpick-review`, or has a line
that starts with `/nitpick`, is answered by a second workflow on `issue_comment` and
`pull_request_review_comment` events, running the Action with
`command: respond`:

```yaml
name: Respond
on:
  issue_comment:
    types: [created]
  pull_request_review_comment:
    types: [created]
permissions:
  contents: read
  pull-requests: write
  issues: write
jobs:
  respond:
    if: >-
      (contains(github.event.comment.body, '@nitpick-review') ||
       contains(github.event.comment.body, '@open-nitpick') ||
       contains(github.event.comment.body, '/nitpick') ||
       github.event.comment.in_reply_to_id != null) &&
      github.event.comment.user.type != 'Bot'
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
      - uses: nitpick-oss/nitpick@v1
        with:
          command: respond
          provider: openrouter
          model: z-ai/glm-5.3-flash
          api-key: ${{ secrets.OPENROUTER_API_KEY }}
```

Both triggers do the same thing: `/nitpick review` is `@nitpick-review review`.
The slash command notifies no account, and it does not depend on the App's name.
`nitpick respond` counts it only on a line that starts with it, outside a code
fence, so a quoted reply or a pasted log cannot start a run. The workflow's `if:`
is looser, a prefilter that starts a runner for any comment containing `/nitpick`
(a link to this repository's URL does) and lets `respond` decide; it only avoids
starting runners for unrelated comments. `@open-nitpick` is accepted for one
release while `review.mention` is unchanged. `fix` and `apply` count only after
exactly one space, as in `/nitpick fix`. The workflow that is allowed to write is
chosen by a text match that sees one space and nothing else, so a fix written with
two spaces, a tab or a line break is read as a question, which is answered and
writes nothing.

`@nitpick-review review` resumes the previous review, or starts one if none exists.
`@nitpick-review restart-review` reviews the whole PR afresh. The older `re-review`
and `rereview` aliases also restart.
`@nitpick-review resolve` on an inline thread resolves it with a reply naming who
asked. `@nitpick-review improve` runs the wider pass, below.
`@nitpick-review learn convention <reason>` or `learn false-positive <reason>`, written
in a thread under one of the reviewer's findings, drafts a repository reference from
the reason and posts it with the finding it applies to. It is off unless the operator
sets `review.learnings.learn_from_replies`, it writes nothing to the repository, and
the draft is not active. The entry's path, language and class come from the thread and
the finding, never from the reply, and findings of the security and data-loss classes
are not learned from.

`@nitpick-review learn accept <hash>`, written in the thread of that draft by someone with
write access, opens a draft pull request that adds the entry to
`.nitpick/learnings/manifest.json`, with the accepter as its approver. It runs in
`nitpick-learn.yml`, the only workflow here that can write for this. The author of the pull
request may accept by default; an operator who wants a second person sets
`review.learnings.require_other_accepter`. Before
it writes, it checks that the draft comment is the one the reviewer posted and that the finding's
class, the file and the reply's classification are the thread's. The entry is active when a
person merges that pull request, so the default branch should require a review the App cannot
give (see [Trust model](trust-model.md)). A manifest holds at most 100 entries, and an accept past that says so in the thread.
An accept that arrives after `review.respond.max_per_pull_request` is spent is told so in
the thread; every other command past the cap is dropped with a log line and no reply.
`nitpick learn list -repository owner/repo` prints what a checkout's manifest holds. Anything else is a
question, answered in the same thread by the
review model with the diff, the lines around the thread, and the thread
so far as its context; forge-authored text is fenced as untrusted, so a
comment cannot instruct the model. The comment gets an eyes reaction when
the run starts and a thumbs-up when it has answered. The handle is
`review.mention` in `.nitpick.yaml`. This repository's own is
[.github/workflows/nitpick-respond.yml](https://github.com/nitpick-oss/nitpick/blob/main/.github/workflows/nitpick-respond.yml).

### Replying to a finding

Every inline finding ends with an invitation to reply. A reply under it needs
no mention: the reviewer reads it with the finding, the diff and the lines
around the thread, and either resolves the thread with a short reason or says
what would settle it. A reply that only asserts, or that asks it to approve,
leaves the thread open. A finding it resolved this way is not posted again on
later pushes; a thread someone resolved by hand can come back if the code still
shows the problem.

Replies pass through the same gates as a mention: `review.respond.from` and
`max_per_pull_request`. Closing a finding takes more than that. By default only
an owner of the finding's file in CODEOWNERS, read from the base branch so the
change cannot name itself, or the author of the pull request, may close it
with a reply or `@nitpick-review resolve`. Other replies are read by no one and
logged. A repository without CODEOWNERS, or a file no rule covers, falls back
to `review.respond.from`. A team named as owner is checked through the
organisation's API, which the default `GITHUB_TOKEN` cannot read; give the
workflow a token with `read:org`, or owners named only through a team cannot
close findings. `review.respond.dismiss.authority: association`
restores that rule everywhere, and is what to set to keep the behaviour of
releases before this key, when any collaborator `review.respond.from` admitted
could close any finding, and `review.respond.dismiss.allow_author:
false` stops authors closing findings on their own change. To start a run on a reply, the workflow's `if:` also
accepts any comment with `in_reply_to_id` from an account that is not a bot;
the run stops before spending any model credit when the thread was not started
by the reviewer. A runner still starts for each such reply, because an `if:`
expression cannot see who began the thread, so a busy pull request costs a
short run per reply. `review.respond.replies: false` makes `nitpick respond`
ignore replies and drops the invitation from new comments; removing the
`in_reply_to_id` clause from the `if:` stops the runner starting for them.

### Ending a series of reviews

A review run again after every round of fixes only ends when it finds nothing,
and a model rarely does. Two keys give the series an end. Both read their state
from the pull request, so a runner that keeps nothing between jobs still knows
which round it is on.

- `review.max_rounds` (input `max-rounds`, flag `-max-rounds`): once that many
  reviews from finished runs are on the pull request, the next run calls no
  model, lists the threads still open, sets `result: limit` and exits 3. A run
  that failed, or got no usable answer from the model, is not a round; a run
  that finished but skipped an oversized file is. A fast review is not. The check stays red until
  someone raises the limit in the base branch's configuration or the
  workflow's input, which is the point: the series ends where a person decides
  whether it continues. `@nitpick-review improve` is not counted or limited.
- `review.stop_at` (input `stop-at`, flag `-stop-at`): when nothing at or
  above that severity remains, from this run or from a thread still open
  since an earlier round, the series is `settled` and the run exits 0. A
  thread whose severity cannot be read, including every thread published
  before comments carried one, counts as open at every level.

Both keys are policy: a pull request that edits `.nitpick.yaml` is reviewed
under the base branch's values, so it cannot settle its own series. On a
working tree there is no pull request to count, so `max_rounds` does nothing
and `stop_at` judges the run alone, which is the stopping rule for an agent
re-running `nitpick review` on its own checkout.

Every run with either key ends with a line such as `round 3 of 3: 2
unresolved, 4 declined`. If the earlier reviews cannot be read, the line says
the limit was not enforced, and the series is not called settled. Declined
counts findings closed by an accepted reply; who may close one is set by
`review.respond.dismiss`. A thread closed with GitHub's own resolve button
leaves the open count without passing that gate: this release does not check
who resolved a thread, so branch protection is what limits who can. A finding that
asks to undo an earlier fix is not flagged yet.

### Superseded comments

On a later review, an earlier inline comment whose file was rechecked and
whose finding did not recur is resolved with a reply
saying so, and the walkthrough counts them. `review.resolve_superseded:
false` leaves threads for a person to close.

### Skipping a pull request

`skip-drafts: true` leaves drafts alone until
they are marked ready. A pull request that should never be reviewed says
so with `[skip review]` (or `[skip nitpick]`) in its title, its body, or
its head commit's message; the run reports `result: skipped`, posts
nothing, and the job summary says which marker it found. The phrases are
`review.skip_markers` in `.nitpick.yaml`, so a repository can choose its
own.

### Posting as your own GitHub App

With the job token the review is posted by `github-actions[bot]`. A GitHub App
has its own identity and repository permissions. Create and install an App with
Contents read, Metadata read, and Pull requests read and write; it does not need
a webhook. Save its **installation ID** and private key as repository secrets.

The Action can mint and refresh its own installation tokens. This avoids handing
it a one-hour static token, which can expire before a long review publishes:

```yaml
      - uses: nitpick-oss/nitpick@v1
        env:
          NITPICK_APP_ID: ${{ vars.NITPICK_APP_ID }}
        with:
          app-installation-id: ${{ secrets.NITPICK_APP_INSTALLATION_ID }}
          app-private-key: ${{ secrets.NITPICK_APP_PRIVATE_KEY }}
          bot-login: ${{ vars.NITPICK_APP_SLUG }}[bot]
          provider: openrouter
          model: z-ai/glm-5.3-flash
          api-key: ${{ secrets.OPENROUTER_API_KEY }}
```

Set `NITPICK_APP_ID` and `NITPICK_APP_SLUG` as repository variables and both App
inputs as secrets. The current action reads `NITPICK_APP_ID` to enable its
refreshable App credentials, and the example builds `bot-login` from
`NITPICK_APP_SLUG`. `bot-login` must be the App slug followed by `[bot]`, and lets
the reviewer recognize its own earlier work. Use the default `github-token`
instead when an App identity is not needed. The job’s `permissions` still
control the default token; the App token uses the App’s installation permissions.

### Inputs

Every input the Action takes, with its default. The examples above set the
ones most runs need; the rest are here because reading `action.yml` should not
be the way to find out that the configuration file can live somewhere other
than the repository root.

| input | default | what it does |
|---|---|---|
| `bot-login` | `github-actions[bot]` | account whose earlier reviews may be reused; use `<app-slug>[bot]` with App credentials |
| `github-token` | `${{ github.token }}` | reads the pull request and publishes the review. Needs `pull-requests: write`; fork tokens cannot publish |
| `app-installation-id` | none | GitHub App installation ID. With `app-private-key` and `NITPICK_APP_ID` in the calling step environment, mints replacement tokens before expiry during a long run |
| `app-private-key` | none | GitHub App private key. Set only with `app-installation-id`, as a secret |
| `config` | `.nitpick.yaml` | configuration path relative to the workspace |
| `provider` | config | overrides `models.default.provider`; `nitpick providers` lists providers |
| `model` | config | overrides `models.default.model` |
| `api-key` | none | provider key; pass a secret, never a literal |
| `fail-on` | `review.fail_on` | lowest severity that fails: `nit`, `info`, `warning`, `error`, `critical`, or `none` |
| `max-rounds` | `review.max_rounds` | stops after this many complete reviews of one pull request: later runs call no model and exit 3 with `result: limit` |
| `stop-at` | `review.stop_at` | `result: settled` and exit 0 when nothing at or above this severity remains |
| `instruction` | none | one extra instruction for this run |
| `pr-number` | triggering pull request | set for `workflow_dispatch` and comment events |
| `dry-run` | `false` | writes to log and job summary without publishing |
| `skip-drafts` | `false` | skips draft pull requests |
| `allow-degraded-triage` | `false` | when only triage or the critique failed, publishes the findings, applies `fail-on` and reports `result: degraded` instead of exiting 2 |
| `version` | `latest` | release tag or `latest`; falls back to building the Action checkout when its release is unavailable |
| `analyzers` | empty | catalog names to install, comma separated; `auto` selects ones for changed languages; empty uses runner tools |
| `command` | `review` | `review` (general agent, up to 6 turns), `fast-review`, `deep-review` (general and security agents, up to 10 turns, about twice the cost of `review`), `respond`, or `autofix`; a checkout enables `grep_repo` and analyzers for `review` and `deep-review` (without one, remote PRs still read files via the forge API) |
| `args` | none | flags passed to `review`, `fast-review` and `deep-review` |
| `notary-url` | none | notary to replay recorded reviews from and record this one to. Needs `notary-token` or `notary-oidc-audience`. `review`, `fast-review` and `deep-review` only |
| `notary-token` | none | token from the server's Tokens page; pass a secret |
| `notary-oidc-audience` | none | authenticate with the job's identity token for this audience instead of a token; the job needs `permissions: id-token: write` |
| `require-notary` | `false` | label the review UNOFFICIAL and do not post it unless a notary kept its record |
| `fresh` | `false` | clear the notary's record for these inputs and review again; spends the saved model calls |
| `clear-by` | token name | name kept in the record's history when `fresh` clears it |
| `insights-url` | none | nitpick-server URL to report findings to. Needs `insights-token` |
| `insights-token` | none | write token for the insights component; pass a secret |
| `insights-repo` | pull request's repository | repository name to report under |
| `observability-exporter` | none | `otlp` or `langfuse`; empty exports nothing |
| `observability-endpoint` | none | collector base URL for `otlp`; spans go to `<endpoint>/v1/traces` |
| `observability-headers` | none | `key=value,key=value` headers for `otlp`; pass a secret |
| `langfuse-host` | `https://cloud.langfuse.com` | Langfuse base URL |
| `langfuse-public-key`, `langfuse-secret-key` | none | Langfuse project keys; pass secrets |
| `observability-capture-content` | `true` | `false` sends metadata only, with no prompt text and no answers |
| `observability-sample-ratio` | `1` | fraction of runs exported, 0 to 1; a run is kept or dropped whole |
| `observability-service-name` | `nitpick` | the `service.name` traces are grouped under |

### The notary, insights and traces

A run that spends model calls on every push can stop paying for work it has
already done, report what it found, and show where its time and money went. All
three read from a [nitpick server](server.md) or a collector you run, and none is
on unless you set its URL or exporter.

```yaml
permissions:
  contents: read
  pull-requests: write
  id-token: write            # only for notary-oidc-audience

steps:
  - uses: actions/checkout@v4
  - uses: nitpick-oss/nitpick@v1
    with:
      notary-url: https://np.example.com
      notary-oidc-audience: np.example.com   # or notary-token: ${{ secrets.NITPICK_NOTARY_TOKEN }}
      insights-url: https://np.example.com
      insights-token: ${{ secrets.NITPICK_INSIGHTS_TOKEN }}
      observability-exporter: langfuse
      langfuse-public-key: ${{ secrets.LANGFUSE_PUBLIC_KEY }}
      langfuse-secret-key: ${{ secrets.LANGFUSE_SECRET_KEY }}
```

- **The notary** replays a recorded review for the same inputs and keeps this
  one, so a rerun, or a run cut off partway, asks the model only for what is
  missing. The record is keyed by the whole resolved configuration, so keep the
  model inputs stable between runs or replays will miss. Details are in
  [the notary](notary.md). `require-notary` makes a review that no notary kept
  UNOFFICIAL and withholds it. `fresh` clears the record and reviews again: use it
  on a manual run, since on every push it throws the saving away.
- **Insights** reports the findings so the server can show where bugs
  concentrate. A failure to report is a warning and never fails the review.
  See [insights](insights.md).
- **Traces** send the run, its stages and every model request to an
  OpenTelemetry collector or Langfuse, as described in
  [observability](observability.md). With `observability-capture-content` left on,
  the prompts (the diff and the files sent to the model) and the answers go to
  the collector, with secrets redacted by pattern, which is not a guarantee. Set
  it to `false` to send metadata only.

These apply to `review`, `fast-review` and `deep-review`. `respond` and
`autofix` build their own model clients, so they are not traced either, and
setting a notary, insights or observability input on them logs a warning and
does nothing. An input that cannot work, such as
`notary-url` with no credential or `fresh` with no notary, stops the run with
`result: error` and a message that names the input.

**Pull requests from forks** get no secrets and no identity token. A run that
has a URL but no credential logs a notice and goes ahead without that
component, so the review still posts. Only a missing credential is forgiven:
a malformed input is still an error.

**Where configuration comes from.** The user-level config file is not read in CI,
and a repository's own `.nitpick.yaml` may not supply the `observability`
section, so these inputs are the only way to turn the features on. They are set
by the workflow, which a pull request from the same repository can edit; for
repositories that take pull requests from people you do not trust, keep the
credentials in secrets the workflow only reaches on `pull_request_target` or on
a trusted branch.

**A workflow that already uses the server.** After `nitpick login`, `nitpick login workflow`
writes this workflow for you (see [`login`](reference/cli.md#login)). The tokens
`nitpick login` gives a machine are for that person's machine and are not for a repository
secret; make CI tokens on the server's Tokens page, or authenticate with
`notary-oidc-audience`.

### What a run does

The release binary for the runner is downloaded and its
checksum verified; when no release matches `version`, or the repository is a
private copy whose releases cannot be fetched, the binary is built from the
Action's own checkout. The pull request is reviewed and the review is posted as
one GitHub review with inline comments. The same review (walkthrough,
findings table, analyzer roster) is written to the job summary, and the
step sets outputs a later step can read:

| output | value |
|---|---|
| `result` | `clean`, `findings`, `settled`, `limit`, `skipped`, `degraded` or `error`. A completeness failure is `error`, not a clean review; `degraded` appears only with `allow-degraded-triage`; `settled` and `limit` appear only with `stop-at` and `max-rounds`. |
| `round` | this run's number in the series, set when `max-rounds` or `stop-at` is on |
| `findings` | number of findings published |
| `practice_findings` | practice-report findings, including advisory findings and accepted exceptions; may overlap inline findings |
| `practice_blocking` | engineering-policy violations without an accepted exception or unresolved uncertainty |
| `critical`, `error`, `warning` | findings at each severity |
| `files` | files reviewed |
| `withheld` | findings not republished because an earlier review already posted them |
| `complete` | whether the selected policy’s required assessment completed |
| `failed_stages` | comma-separated model stages that did not complete; empty when none did |


Exit codes: `0` clean or settled, `1` findings at or above `fail_on`, `2` the
review could not run, `3` the round limit was reached and no model was called. CI can tell "this change has problems" apart from "the reviewer
broke", and `result` says which without parsing the log.

### Analyzers on the runner

A stock runner has none of the deterministic
analyzers installed, so the roster says "not on PATH" for every one. Set
`analyzers: auto` and the Action installs and caches, at whatever version each
tool's own installer serves that day, the analyzers for the languages the
change touches: golangci-lint for Go, ruff
and pylint for Python, shellcheck, hadolint, yamllint, actionlint and zizmor,
tflint and checkov, sqlfluff, rubocop and brakeman, cppcheck, biome, buf, and
gitleaks always. A comma-separated list installs exactly those. The installs
are not pinned: they run `go install ...@latest`, package-manager installs,
"latest" release downloads, and for actionlint, tflint and dotenv-linter the
vendor's install script fetched from its default branch, inside a job that
holds the model key and a write-scoped `GITHUB_TOKEN`. That is the same
exposure as any workflow that installs tools from upstream, and it is the
reason the roster names the tool and version it ran; pin by preinstalling
the tools you trust and listing them, or leave `analyzers` unset. This is what
the hosted reviewers do implicitly; here it is a line in the workflow.

### Try it first

`dry-run: true` prints the review to the log and the job
summary and posts nothing. `nitpick explain-config` shows the resolved configuration for a path without running a model.

### Events

On `pull_request` the pull request is found from the environment.
On `workflow_dispatch` or `issue_comment`, set `pr-number`. On `push` there is
no pull request: the pushed range is reviewed and printed to the log and the
summary, nothing is posted, and `fail-on` still gates the job; `fetch-depth: 0`
is required so the range is in the checkout. Any other event fails with a
message rather than reviewing an empty tree.

### Forks

On a public repository a `pull_request` from a fork is not
reviewed at all. GitHub withholds every secret except `GITHUB_TOKEN` from such
a run, so the `api-key` input arrives empty and the run exits 2 with "API key
is required". It gets as far as parsing the diff first, which is why the log
shows the files it read and then a credential error rather than a diff error.

A related rule, not the same one, is why the workflow in this repository skips
`dependabot[bot]`: those runs read from a separate Dependabot secret store, so
they start with no model credential and fail the same way.

Where a key *is* present, on a private repository or a self-hosted setup that
supplies one, the remaining limit is the token: `GITHUB_TOKEN` is read-only on
a fork run, so the review cannot be posted. It is not lost there. The run
prints it to the log, writes it to the job summary, gates on it, and emits a
warning annotation saying why it was not posted.

Do **not** switch to `pull_request_target` to get either of these back. That
runs the workflow with your secrets against the fork's code, and this tool's
own trust model is not a substitute for that mistake. There is no arrangement
that reviews an untrusted fork with a credential the fork cannot reach, and
saying so is more use than a workaround that leaks the key.

### Incremental review

A review reuses successful model requests from its latest published review when
the prompts, code and related context, model settings, and resolved policy still
match. Failed requests retry. New commits rerun affected batches; unchanged
batches keep their results. Changing one file can invalidate its whole batch or
another batch that includes it as context.

A push is also scoped before batching: only the files that changed since the
last reviewed head are read, widened to include any file still carrying an
unresolved comment from an earlier run, so that comment can still be verified
or closed. A file that neither changed nor carries a standing comment is left
alone; its earlier findings still stand. Scoping falls back to the whole
change whenever the comparison itself is unavailable: no earlier head, no
provider that can answer it, or a force push that made the earlier head
unreachable.

Analyzers, triage, validation, and approval run again over the combined results.
Earlier findings still count, and unresolved threads still prevent approval.
The summary reports how many model requests were reused. `review.incremental:
false` disables reuse; `nitpick review -full` and `@nitpick-review restart-review`
bypass it for one run.

Progress is stored in the review on GitHub, so a new Actions runner can resume.
Legacy reviews without these records start fresh. Records are bounded to fit
GitHub's review body limit; omitted results are reviewed again. A run that never
publishes a review does not save new progress.

How a finding is recognised as already posted: every comment carries a
fingerprint of its path, class and title, and a review carries the revision it
read. A finding matches an earlier comment when the fingerprints agree
(which survives the line moving), or when the class and file agree and the line is
within two of where the forge now shows the earlier comment, which survives a
rewording. Deleting the bot's comment is how a reviewer says "do not post this
again"; it will not come back.

### Pinning

`@v1` follows the latest 1.x release of the Action; the binary it
installs follows `version`, which defaults to the latest release. Pin both to
a tag for a build that never changes under you. GitHub Enterprise Server is
supported: the API URL comes from the runner; releases are fetched from
github.com.

A pinned binary and a `.nitpick.yaml` written for a newer one is the mismatch
worth knowing about: a key the pinned build does not have fails the run before
the diff is read. Set `NITPICK_IGNORE_UNKNOWN_KEYS=1` on that workflow to
ignore those keys and continue; see
[Keys this version does not recognise](configuration.md#keys-this-version-does-not-recognise).

## Fixing findings automatically

!!! warning "Beta"
    `nitpick autofix` is new. It writes to your repository without being asked, so try it
    first on one repository with `-dry-run` and a small `max_findings`.

`@nitpick-review fix` applies a finding when a maintainer asks. `nitpick autofix` does it
without being asked, for the findings a policy selects. It is off, and turning it on is a
decision to let a workflow write a branch and open a draft pull request.

```yaml
# .nitpick.yaml on the default branch
review:
  autofix:
    enabled: true
    min_severity: error        # fix errors and criticals only
    classes: [correctness, security]
    max_findings: 5
    use_model: false           # only the replacement a finding already carries
    require_checks: true       # the default: propose only what the checks passed
    denied_paths: [internal/billing, "*.sql"]
    fix_partial: false         # true also fixes a finding an expert confirmed on part of the evidence
```

Two things turn it on, and a pull request can supply neither. The repository variable
`NITPICK_AUTOFIX` must be `true`, which turns on `.github/workflows/nitpick-autofix.yml`.
That workflow runs when a review finishes, and it carries `contents: write` in a file of
its own. And `review.autofix.enabled` must be set in the configuration on the base branch.
A pull request that edits `.nitpick.yaml` does not change the policy it is fixed under.

What a pass does, in order:

1. It selects findings: at or above `min_severity`, in the listed `classes`, most severe
   first, at most `max_findings`. Every finding it was given is either selected or
   reported with the reason it was not. A finding whose comment says `Not settled` is
   never selected: a check could not decide about it, or did not run, so no one has
   confirmed it. An expert answer this tool cannot act on (a refutation or a re-rating
   with no reason, a level that is not one, a verdict it does not know) is treated the
   same way. The finding is kept as the reviewer wrote it and marked not settled with
   that reason. It also blocks a residual approval. The validation stage is not
   reported as failed, since the expert did answer; only an expert that could not be
   reached fails the stage. The summary says how many answers this happened to, as
   "3 of 7 expert answers could not be used", beside the notice for a stage that did not
   complete. The 7 counts the findings an expert replied about, so a finding that was never
   put to one is not in it. A finding on a function with so many callers that the
   evidence does not fit the expert's prompt is checked on part of it: the finding's own file and whatever
   else fits whole, with the expert told how many files were left out (not their names).
   That view can corroborate the finding and cannot delete or lower it: a refutation or a
   re-rating is kept as doubt on the comment, and a confirmation is kept with a note that
   it rests on part of the evidence. A confirmation of that kind is not selected unless
   `fix_partial` is on, since a fix would change the callers the expert did not see. With
   `fix_partial: true` it is selected and the draft pull request names it and says the
   expert saw part of the evidence. A doubt is never selected, whatever `fix_partial` is.
   When not even the finding's own
   file fits, no expert is asked, the comment says the check did not run, and the review
   still completes, since a limit of the input is not a fault. Such a
   finding also never earns a residual approval. `@nitpick-review fix all` leaves it out
   and says how many. Replying `/nitpick fix` on its own thread applies it with a note,
   whatever `fix_partial` is, and says when an expert saw only part of the evidence.
2. It applies the exact replacement that a finding publishes as a suggestion, with no
   model. Several suggestions in one file are applied from the bottom up, and two that
   want the same lines are not both applied.
3. With `use_model: true` it asks `models.fix` for the findings that carry no suggestion.
4. It runs `execution.checks` in the sandbox on the whole change. A failure goes back to
   the model, as untrusted text, up to `max_attempts` times. A change that never passes
   is not proposed, and the output says which findings were left and why.
5. It opens a draft pull request into the branch under review, named
   `nitpick/fix/<pull request>-<key>` where the key comes from the findings it fixed. The
   same findings give the same branch, so a repeat writes nothing.

The write has limits that no setting removes. It never touches a pull request from a
fork, or one that is itself a fix this tool opened, or one that is closed. It never writes
under `.github/`, to the reviewer's own configuration, to a lock file, or to a file that
looks like a key or a credential. It refuses a change that creates a file, that is larger
than `max_files` or `max_changed_lines`, that is not text, that adds a line that looks
like a credential, or that leaves a Go file that was `gofmt`-formatted unformatted or
unparseable. A suggestion that dropped the indentation of the lines it replaces gets it
back first, since a model often answers with the line trimmed. The review does the same
before it publishes a suggestion. It restores only when the shape is clear: every line at
column 0, or the outermost level repeating at column 0 as a closing brace does, and in the
indentation characters the file uses. A suggestion whose first line is trimmed and whose
later lines are all indented is left as written, since the text does not say whether they
are nested or already at the file's level. For a Go file the review also runs `gofmt` on
the suggestion as a fragment. If the lines it replaces are formatted and the suggestion
is not, it is published as a described change with a line saying why, not as a one-click
block. It cannot see what the whole file would look like, so it says nothing about a
fragment that does not parse (a `case` clause), one that holds a label, lines that were
unformatted to begin with, or lines the diff does not show. It does not compare runs of
spaces inside a line, which `gofmt` pads to line up neighbours it cannot see, so a wrongly
padded line passes and is left to the repository's formatting check. Autofix refuses an
unformatted Go file outright. `denied_paths` adds to that list. At most `max_per_pull_request` fix
branches are made for one pull request.

Each fix it proposes leaves a record in the comment it posts on the pull request: the
fingerprints of the findings it fixed, in a hidden marker. The next pass reads only the
comments the reviewer itself wrote, and leaves a finding that has a record alone before any
model is asked, so deleting a fix branch does not make the same fix come back. If the
comments cannot be read, the pass stops and writes nothing.

With `require_checks: true`, which is the default, an automatic fix is proposed only when
`execution` is configured and its checks ran and passed. Set it to `false` to propose a
change that was never run, which its pull request says plainly.

`execution` is operator configuration: a repository's own `.nitpick.yaml` cannot set it,
and its image is the checker built by `tools/execution/build.sh`, not a plain Go image.
[Selected execution evidence](guide/execution-evidence.md) has the setup. Without it every
pass ends `checks are required for an automatic fix and none could be run`. A check the
sandbox could not start is reported that way too, and never sent to the implementer as a
failure of its change.

The sandbox reads at most 1,024 entries of a repository, counting each file and each
directory. A repository with more cannot run a check at all, so with `require_checks` on
every pass ends `checks are required for an automatic fix and none could be run`. For one
that large, set `require_checks: false` and rely on the draft pull request's own CI: it is
opened with the App token, so it runs the repository's workflows as any pull request does.
nitpick's own repository is one of these.

`nitpick autofix -dry-run` works out the same fix and writes nothing.

### A reviewer, an implementer and a critic

`models.fix` sees only the file a finding names, and the cause of a defect is often
somewhere else. With `use_model: true` and `agentic: true`, a finding that carries no
suggestion goes through three roles that do not share a conversation. This is the split
deep review uses for its own findings.

```yaml
models:
  fix: {provider: openrouter, model: vendor/implementer}
  fix_review: {provider: openrouter, model: vendor/reviewer}   # optional, defaults to models.fix
  fix_critic: {provider: openrouter, model: vendor/critic}     # optional, defaults to models.fix
review:
  autofix:
    use_model: true
    agentic: true
    agent_rounds: 2      # implementer and critic, at most 4
    agent_turns: 8       # model calls one role makes in one round, at most 20
    add_tests: true      # the default
```

1. The reviewer reads the repository and judges each finding as `confirmed`, `refuted` or
   `uncertain`. It also names the cause, the files that must change, and a contract: what
   a correct fix has to satisfy, taken from doc comments, tests and callers. A finding it
   refutes, or cannot confirm, is left alone with its reason, and no code is written for
   it. It writes no code.
2. The implementer writes the change, given the diagnosis and the contract. It may add one
   regression test to an existing test file, after the tests already there. It may not
   change or remove a line of a test file.
3. The guards and `execution.checks` run on the change. A failure goes back to the
   implementer with what the checks printed.
4. The critic has not seen how the change was made. It reads the diff against the contract
   and reads the changed files, and it accepts, sends the change back or rejects it. The
   change is proposed only if the critic accepts. A critic that cannot run, or says
   `accept` beside a statement it marked unmet, has not accepted.

A role ends by calling one tool, which the last turn forces. A provider that refuses a forced
tool is asked in the next weaker way (any tool, then the model's own choice), and the way that
worked is kept. A last turn that comes back with no call, with a cut-off answer, or with one
that does not fit the format gets one more try with reasoning off and room to finish, and
then the role ends with an error and the findings are left unfixed.

All three can read files, list directories and search, and none can write or run anything.
They are barred from the paths the write guards refuse, because what they read goes to the
model provider. The pull request lists what each role said under "How it was validated".

An independent check is worth more than the same model reading its own work, so name a
different model for `fix_critic` if you can. Each pass costs several model calls for each
finding, which is why it is off.

!!! warning "What this does not show"
    Passing checks show that the tests that exist pass, and not that the fix is complete.
    The critic is a model and can be wrong. The diff is the thing to read.

## Any other CI

```bash
nitpick review -owner acme -repo-name widgets -pr 42
```

with `GITHUB_TOKEN` in the environment. Inside GitHub Actions the repository and
pull request number are detected automatically.

### Review identity and retries

The Action's `bot-login` input identifies the account whose review history may
be reused. For an App token, set it to the app slug followed by `[bot]`, as the
App example above does with `${{ vars.NITPICK_APP_SLUG }}[bot]`. For the CLI,
set `NITPICK_BOT_LOGIN`; personal tokens can leave it unset to resolve their
authenticated user. A comment's HTML markers alone establish no identity.

Only completed reviews carrying the completion marker can be reused. Legacy
reviews and failed runs trigger a full review. While earlier findings remain,
the files that carry them are rechecked alongside whatever changed; confirmed
findings still affect `fail_on` even
when their comments are not posted twice. Strict analyzer failures exit 2.

On `merge_group`, the Action reviews the event's base/head SHAs as a local
range. Both commits must be available in the checkout; use `fetch-depth: 0`.
