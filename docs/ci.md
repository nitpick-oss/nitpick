# GitHub Actions and other CI

Run nitpick inside your CI runner to post inline PR comments and enforce merge gates.
Follow-up pushes reuse valid prior review work automatically.
See [All workflows](usage.md) for local usage.

## GitHub Actions

Start with `dry-run: true` to inspect the job summary before posting PR comments.

```yaml
name: Review
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]

permissions:
  contents: read
  pull-requests: write

concurrency:
  group: nitpick-${{ github.event.pull_request.number }}
  cancel-in-progress: true

jobs:
  review:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
      - uses: nitpick-oss/nitpick@v3
        with:
          provider: openrouter
          model: z-ai/glm-5.3-flash
          api-key: ${{ secrets.OPENROUTER_API_KEY }}
          fail-on: none
          dry-run: true
          skip-drafts: true
```

Once the summary looks right, remove `dry-run: true` and set `fail-on` (`error` or
`critical`) when ready to gate merges.

### Talking to it

Add a second workflow with `command: respond` so maintainers can mention
`@nitpick-review` or start a line with `/nitpick` on pull requests.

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
      - uses: nitpick-oss/nitpick@v3
        with:
          command: respond
          provider: openrouter
          model: z-ai/glm-5.3-flash
          api-key: ${{ secrets.OPENROUTER_API_KEY }}
```

Supported commands work with both `@nitpick-review <cmd>` and `/nitpick <cmd>` at the
start of a line outside code fences.

| Command | Effect |
|---|---|
| `review` | Resume the previous review or start a new one. |
| `restart-review` | Review the full PR from scratch (aliases: `re-review`, `rereview`). |
| `resolve` | Resolve an inline review thread with attribution. |
| `improve` | Run a non-blocking pass covering naming, docs, structure, idiom, and slop. |
| `fix` / `apply` | Apply a finding's fix (must follow exactly one space, e.g., `/nitpick fix`). |
| `learn convention <reason>` | Draft a repository learning entry from the thread (requires `review.learnings.learn_from_replies`). |
| `learn false-positive <reason>` | Draft a false-positive learning entry (excludes `security` and `data-loss`). |
| `learn accept <hash>` | Open a draft PR adding an approved draft to `.nitpick/learnings/manifest.json` (max 100 entries). |
| Any other text | Answered in-thread using the diff, surrounding lines, and thread history as untrusted fenced context. |

Configure the mention handle with `review.mention`. Set
`review.learnings.require_other_accepter: true` to require a second person to accept
learning drafts. Run `nitpick learn list -repository owner/repo` to inspect stored
learnings.

### Replying to a finding

Inline findings invite direct replies without a mention. nitpick reads the reply against
the diff and thread context, then either resolves the thread with a reason or explains
what remains unresolved. Resolved findings are not re-posted on later pushes.

Authority rules:

- Replies obey `review.respond.from` and `review.respond.max_per_pull_request`.
- By default, only a CODEOWNERS owner (read from the base branch) or the PR author may
  close a finding. Team owners require a token with `read:org`.
- Repositories without matching CODEOWNERS rules fall back to `review.respond.from`.
- Set `review.respond.dismiss.authority: association` to allow any admitted
  collaborator, `review.respond.dismiss.allow_author: false` to prevent authors from
  closing findings on their own PR, and `review.respond.replies: false` to disable reply
  handling.

### Ending a series of reviews

Both keys are read from the base branch so a PR cannot relax its own stopping policy. On
local working trees, `max_rounds` is ignored and `stop_at` evaluates the current run
alone.

- `review.max_rounds` (`max-rounds` input, `-max-rounds` flag) stops after N completed
  reviews on a PR. Later runs skip model calls, list open threads, set `result: limit`,
  and exit `3`. Failed runs, `fast-review`, and `improve` do not count.
- `review.stop_at` (`stop-at` input, `-stop-at` flag) sets `result: settled` and exits
  `0` when no finding at or above that severity remains open.

### Superseded comments

When a follow-up push fixes an earlier inline finding and rechecking confirms it no
longer occurs, nitpick resolves the thread automatically. Set
`review.resolve_superseded: false` to leave threads open for manual resolution.

### Skipping a pull request

- `skip-drafts: true` skips draft PRs until marked ready.
- Including `[skip review]` or `[skip nitpick]` (configurable via `review.skip_markers`)
  in the PR title, body, or head commit message sets `result: skipped` and posts
  nothing.

### Posting as your own GitHub App

Using the default `GITHUB_TOKEN` posts as `github-actions[bot]`.
To post under a dedicated GitHub App with auto-refreshing tokens (avoiding 1-hour expiry
on long runs), create an App with **Contents: read**, **Metadata: read**, and **Pull
requests: read & write**.

```yaml
      - uses: nitpick-oss/nitpick@v3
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

`bot-login` must match `<app-slug>[bot]` so nitpick recognizes its own prior reviews for
incremental reuse.

### Inputs

| Input | Default | Description |
|---|---|---|
| `bot-login` | `github-actions[bot]` | Account whose prior reviews may be reused (`<app-slug>[bot]` for Apps). |
| `github-token` | `${{ github.token }}` | Token for reading PRs and publishing reviews (`pull-requests: write`). |
| `app-installation-id` | none | GitHub App installation ID (pair with `app-private-key` and `NITPICK_APP_ID`). |
| `app-private-key` | none | GitHub App private key secret. |
| `config` | `.nitpick.yaml` | Config file path relative to the workspace. |
| `provider` | config | Overrides `models.default.provider`. |
| `model` | config | Overrides `models.default.model`. |
| `api-key` | none | Provider API key secret. |
| `fail-on` | `review.fail_on` | Minimum failing severity: `nit`, `info`, `warning`, `error`, `critical`, or `none`. |
| `max-rounds` | `review.max_rounds` | Maximum completed review rounds per PR before exiting `3` (`result: limit`). |
| `stop-at` | `review.stop_at` | Settles (`result: settled`, exit `0`) when nothing at or above this severity remains. |
| `instruction` | none | Extra one-off review instruction for this run. |
| `pr-number` | triggering PR | Required on `workflow_dispatch` and comment events. |
| `dry-run` | `false` | Print to logs and job summary without publishing PR comments. |
| `skip-drafts` | `false` | Skip draft pull requests. |
| `allow-degraded-triage` | `false` | Publish findings with `result: degraded` when only triage or critique failed. |
| `merge-risk` | `true` | Include a 0–100 merge risk score, visual risk gauge graphic, and **Risk Details** breakdown in the PR review summary and job summary. |
| `version` | `latest` | Release tag to install (falls back to building from Action checkout if unavailable). |
| `analyzers` | empty | Comma-separated analyzer names or `auto` to install tools for changed languages. |
| `command` | `review` | `review`, `fast-review`, `deep-review`, `respond`, or `autofix`. |
| `args` | none | Extra CLI flags passed to `review`, `fast-review`, or `deep-review`. |
| `server-url` | none | Unified `nitpick-server` base URL for notary, insights, and (with `gateway: true`) the LLM gateway. Overridden by component-specific `*-url` inputs. |
| `oidc-audience` | none | Unified GitHub Actions OIDC audience for keyless auth to notary, insights, and gateway (needs `permissions: id-token: write`). Overridden by `*-oidc-audience` inputs; static tokens take precedence when set. |
| `gateway` | `false` | Set `true` to route model calls through `nitpick-server`'s LLM gateway so the repository needs no `api-key` secret. Applies to `review`, `fast-review`, `deep-review`, `respond`, and `autofix`. |
| `gateway-url` | `server-url` | Explicit `nitpick-server` URL for the LLM gateway (defaults to `server-url` when `gateway: true`). |
| `gateway-token` | none | Static gateway token secret (alternative to `oidc-audience` / `gateway-oidc-audience`). |
| `gateway-oidc-audience` | `oidc-audience` | OIDC audience for keyless LLM gateway auth only (needs `permissions: id-token: write`). |
| `notary-url` | `server-url` | Notary server URL for replay and attestation (`review`, `fast-review`, `deep-review`). |
| `notary-token` | none | Notary token secret (alternative to `notary-oidc-audience` / `oidc-audience`). |
| `notary-oidc-audience` | `oidc-audience` | OIDC audience for keyless notary auth (needs `permissions: id-token: write`). |
| `require-notary` | `false` | Mark reviews `UNOFFICIAL` and withhold posting unless recorded by a notary. |
| `fresh` | `false` | Clear existing notary record for these inputs and re-run models. |
| `clear-by` | token name | Actor recorded in notary history when `fresh: true` clears a record. |
| `insights-url` | `server-url` | `nitpick-server` URL for reporting review findings and spend. |
| `insights-token` | none | Write token secret for insights (alternative to `insights-oidc-audience` / `oidc-audience`). |
| `insights-oidc-audience` | `oidc-audience` | OIDC audience for keyless insights auth (needs `permissions: id-token: write`). |
| `insights-repo` | PR repository | Repository identifier reported to insights. |
| `observability-exporter` | none | `otlp` or `langfuse`. |
| `observability-endpoint` | none | Collector base URL for `otlp` (posts to `<endpoint>/v1/traces`). |
| `observability-headers` | none | `key=value,key=value` OTLP header secret. |
| `langfuse-host` | `https://cloud.langfuse.com` | Langfuse base URL. |
| `langfuse-public-key`, `langfuse-secret-key` | none | Langfuse API credentials. |
| `observability-capture-content` | `true` | Set `false` to export metadata only (no diffs or prompts). |
| `observability-sample-ratio` | `1` | Fraction of runs exported (`0` to `1`). |
| `observability-service-name` | `nitpick` | Value for OpenTelemetry `service.name`. |

### Zero-secret GitHub Actions OIDC (recommended)

Connect a repository to a [nitpick server](server.md) with **zero repository secrets**.
GitHub Actions mints a short-lived RS256 identity token for each job, and
`nitpick-server` verifies it per component for the **LLM gateway**, **notary**,
and **insights**:

```yaml
name: Review
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]

permissions:
  contents: read
  pull-requests: write
  id-token: write

concurrency:
  group: nitpick-${{ github.event.pull_request.number }}
  cancel-in-progress: true

jobs:
  review:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
      - uses: nitpick-oss/nitpick@v3
        with:
          server-url: https://np.example.com
          oidc-audience: np.example.com
          gateway: true
          fail-on: none
          skip-drafts: true
```

On the server side, grant each component explicitly in `server.yaml` (or via
`-oidc-audience` / `-oidc-allow` flags or Helm `oidc.*` values; see
[GitHub Actions OIDC](server.md#github-actions-oidc-keyless-ci)):

```yaml
oidc:
  audience: np.example.com
  allow:
    - "notary:authoritative:repo:acme/app:ref:refs/heads/main"
    - "notary:provisional:repo:acme/app:*"
    - "insights:write:repo:acme/app:*"
    - "gateway:use:repo:acme/app:*"
```

1. **Generate the workflow automatically**: run
   `nitpick login workflow -oidc-audience np.example.com -gateway` in a repo to
   write `.github/workflows/nitpick.yml` and print the matching server rules.
2. **Check immutable subject claims**: if your repository or organization uses
   immutable numeric subject IDs, match the prefix shown by:
   ```bash
   gh api repos/acme/app/actions/oidc/customization/sub
   ```
3. **Validate in CI**: run `nitpick doctor -gateway https://np.example.com -gateway-oidc-audience np.example.com -probe`
   in a workflow step to confirm `/healthz`, OIDC token minting, gateway spend
   standing, allowed models, and a 1-token live completion.
4. **Fork pull requests**: on `pull_request` events from forks, GitHub
   withholds repository secrets and restricts `id-token: write`. The Action
   logs a notice and skips server credentials automatically rather than failing
   on a missing credential.

### The notary, insights and traces

You can also mix OIDC with static tokens or configure individual components
separately (`notary-url`, `insights-url`, `gateway-url`) alongside OpenTelemetry
or Langfuse trace export:

```yaml
permissions:
  contents: read
  pull-requests: write
  id-token: write

steps:
  - uses: actions/checkout@v4
  - uses: nitpick-oss/nitpick@v3
    with:
      server-url: https://np.example.com
      oidc-audience: np.example.com
      gateway: true
      observability-exporter: langfuse
      langfuse-public-key: ${{ secrets.LANGFUSE_PUBLIC_KEY }}
      langfuse-secret-key: ${{ secrets.LANGFUSE_SECRET_KEY }}
```

- [Notary](notary.md) replays recorded reviews keyed by resolved config and diff. Use
  `fresh: true` only on manual re-runs.
- [Insights](insights.md) records findings, latency, and model spend. Reporting errors
  warn without failing the review.
- [Model gateway](server.md#model-gateway) centralizes provider keys and spend caps;
  `gateway: true` works with `review`, `fast-review`, `deep-review`, `respond`, and
  `autofix`.
- [Observability](observability.md) exports spans to OTLP or Langfuse. Set
  `observability-capture-content: false` to omit prompt and diff text.

Notary, insights, and observability inputs apply to `review`, `fast-review`, and
`deep-review`. On forked PRs without secrets, missing credentials log a notice and
continue without those components. Generate a ready-made workflow after signing in
with `nitpick login workflow` (see [`login`](reference/cli.md#login)).

### Outputs and exit codes

Every run writes the summary, findings table, and analyzer roster to the GitHub job
summary and sets step outputs.

| Output | Value |
|---|---|
| `result` | `clean`, `findings`, `settled`, `limit`, `skipped`, `degraded`, or `error`. |
| `round` | Current review round (set when `max-rounds` or `stop-at` is active). |
| `findings` | Total findings published. |
| `practice_findings` | Engineering-practice findings (including advisories and exceptions). |
| `practice_blocking` | Blocking practice violations without an accepted exception. |
| `critical`, `error`, `warning` | Finding counts per severity. |
| `files` | Number of files reviewed. |
| `withheld` | Findings suppressed because an earlier review already posted them. |
| `complete` | `true` when all required stages finished. |
| `failed_stages` | Comma-separated failed model stages (empty on complete runs). |
| `merge_risk_score` | Deterministic 0–100 merge risk score (empty when skipped). |
| `merge_risk_level` | Merge risk tier: `low`, `moderate`, `high`, `critical`, `incomplete`, or `unknown`. |

Exit codes are `0` for clean or settled, `1` for findings at or above `fail-on`, `2` for
reviewer or strict analyzer failure, and `3` when the round limit is reached.

### Analyzers on the runner

Stock GitHub runners do not ship with most static analyzers.
Set `analyzers: auto` to install and cache analyzers matching the changed languages, or
pass an explicit comma-separated list.
Auto-installed tools cover Go (`golangci-lint`), Python (`ruff`, `pylint`), shell,
Dockerfiles, YAML, GitHub Actions, Terraform, SQL, Ruby, C/C++, JS/TS (`biome`),
Protobuf (`buf`), and `gitleaks`.

Because `analyzers: auto` fetches upstream latest releases inside the runner, teams
requiring strict supply-chain pinning should preinstall pinned binaries in a workflow
step or runner image and leave `analyzers` unset.

### Events and forks

- `pull_request` detects the PR automatically.
- `workflow_dispatch` and `issue_comment` require passing `pr-number`.
- `push` and `merge_group` review the commit range locally (requires `fetch-depth: 0`),
  print to the job summary, and enforce `fail-on`.
- Forked PRs withhold secrets on public repositories, so paid API calls cannot run.
  Where a key is present on a private repo, GitHub's read-only `GITHUB_TOKEN` still
  prevents posting comments, so nitpick writes findings to the job summary and enforces
  `fail-on`. Do not switch to `pull_request_target` to expose secrets to untrusted fork
  code.

### Incremental review

Follow-up pushes reuse prior model responses whenever prompts, code, related context,
model settings, and policy still match:

- Scoping inspects only files modified since the last reviewed head plus files carrying
  unresolved review threads.
- Force pushes or missing base history fall back automatically to a full PR review.
- Findings are deduplicated across pushes by fingerprint (path, class, title) or same
  path/class within two lines. Deleting a bot comment prevents that finding from
  reappearing.
- Progress is stored in the GitHub review metadata. Disable with `review.incremental:
  false`, or bypass once with `nitpick review -full` / `@nitpick-review restart-review`.

### Pinning

`@v3` tracks the latest 3.x Action release; `version` defaults to the latest CLI binary.
Pin both to an exact tag (or commit SHA for the Action) for reproducible CI runs. GitHub
Enterprise Server is supported automatically via the runner's API URL.

If a pinned CLI encounters YAML keys added in a newer version, set
`NITPICK_IGNORE_UNKNOWN_KEYS=1` (see [Keys this version does not
recognise](configuration.md#keys-this-version-does-not-recognise)).

## Fixing findings automatically

!!! warning "Beta"
    `nitpick autofix` writes commits and opens draft pull requests automatically.
Validate first with `nitpick autofix -dry-run` and a low `max_findings` cap.

While `@nitpick-review fix` applies a single finding on request, `nitpick autofix`
applies policy-selected findings into a draft pull request targeting the PR branch.
It is off by default.
Enabling it requires both the repository variable `NITPICK_AUTOFIX=true` and
`review.autofix.enabled: true` on the base branch.

```yaml
review:
  autofix:
    enabled: true
    min_severity: error
    classes: [correctness, security]
    max_findings: 5
    use_model: false
    require_checks: true
    denied_paths: [internal/billing, "*.sql"]
    fix_partial: false
```

### How an autofix pass works

1. Select picks up to `max_findings` at or above `min_severity` in allowed `classes`,
   ordered most severe first. Findings marked `Not settled`, doubtful validations, or
   partial-evidence confirmations (unless `fix_partial: true`) are skipped.
2. Apply suggestions writes commit-ready suggestion blocks bottom-up without invoking a
   model.
3. Model fix asks `models.fix` for findings without inline suggestions when `use_model:
   true`.
4. Verify runs `execution.checks` in the sandbox (up to `max_attempts` retries) when
   `require_checks: true`. See [Selected execution
   evidence](guide/execution-evidence.md).
5. Open draft PR creates `nitpick/fix/<pr>-<key>` targeting the PR branch and records
   fixed fingerprints in a PR comment so deleted branches are not recreated.

Hard safety guards cannot be disabled. Autofix never runs on forks, closed PRs, or its
own fix PRs. It never edits `.github/`, `.nitpick.yaml`, lockfiles, or credential paths,
never creates new files, and enforces `max_files`, `max_changed_lines`, and `gofmt`
validity on Go files.

The execution sandbox supports repositories up to 1,024 filesystem entries. On larger
repositories, set `require_checks: false` and rely on the draft PR's normal CI
workflows.

### Multi-role agentic autofix

Enable `use_model: true` and `agentic: true` to split non-suggestion fixes across
isolated roles.

```yaml
models:
  fix: { provider: openrouter, model: vendor/implementer }
  fix_review: { provider: openrouter, model: vendor/reviewer }
  fix_critic: { provider: openrouter, model: vendor/critic }
review:
  autofix:
    use_model: true
    agentic: true
    agent_rounds: 2
    agent_turns: 8
    add_tests: true
```

1. The reviewer inspects the repo, checks each finding (`confirmed`, `refuted`, or
   `uncertain`), and writes a behavioral contract from callers and tests.
2. The implementer edits code to satisfy the contract and may append one regression test
   to an existing test file.
3. Write guards and `execution.checks` validate the resulting diff.
4. The critic independently inspects the diff against the contract (ideally using a
   distinct model in `fix_critic`) and accepts or rejects the proposal.

!!! warning "What this does not show"
    Passing checks confirm existing tests pass, not that a fix is complete. Always read
the generated diff before merging.

## GitLab CI

`nitpick review` auto-detects GitLab Merge Request pipelines via `CI_PROJECT_PATH`,
`CI_MERGE_REQUEST_IID`, `CI_MERGE_REQUEST_DIFF_BASE_SHA`, `CI_COMMIT_SHA`, and
`CI_API_V4_URL` (or pass `-vcs gitlab -owner group/subgroup -repo-name project -pr 42`).

Provide a GitLab project or group access token with `api` scope in `NITPICK_GITLAB_TOKEN`
(or `GITLAB_TOKEN`), plus `NITPICK_BOT_LOGIN` set to that token's bot username for
incremental review reuse and sticky summaries:

```yaml
nitpick-review:
  stage: test
  image: golang:1.25
  rules:
    - if: '$CI_PIPELINE_SOURCE == "merge_request_event"'
  variables:
    GIT_DEPTH: "0"
  script:
    - curl -fsSL https://nitpick-oss.github.io/nitpick/install.sh | sh
    - nitpick review -skip-draft
```

Fork merge requests (`source_project_id != target_project_id`) follow the same untrusted
policy rules as GitHub forks: `.nitpick.yaml` is always read from the target base commit.

## Bitbucket Pipelines

Use `vcs.NewBitbucket` (`NITPICK_BITBUCKET_TOKEN` or `NITPICK_BITBUCKET_USERNAME` +
`NITPICK_BITBUCKET_APP_PASSWORD`) with `BITBUCKET_WORKSPACE`, `BITBUCKET_REPO_SLUG`,
`BITBUCKET_PR_ID`, and `BITBUCKET_COMMIT`:

```yaml
pipelines:
  pull-requests:
    '**':
      - step:
          name: nitpick review
          image: golang:1.25
          script:
            - curl -fsSL https://nitpick-oss.github.io/nitpick/install.sh | sh
            - nitpick review -vcs bitbucket -owner "$BITBUCKET_WORKSPACE" -repo-name "$BITBUCKET_REPO_SLUG" -pr "$BITBUCKET_PR_ID"
```

## Azure Pipelines

Use `vcs.NewAzureDevOps` with `SYSTEM_ACCESSTOKEN` (or `NITPICK_AZURE_DEVOPS_TOKEN`),
`SYSTEM_TEAMFOUNDATIONCOLLECTIONURI`, `SYSTEM_TEAMPROJECT`, `BUILD_REPOSITORY_NAME`, and
`SYSTEM_PULLREQUEST_PULLREQUESTID`:

```yaml
steps:
  - script: |
      curl -fsSL https://nitpick-oss.github.io/nitpick/install.sh | sh
      nitpick review -vcs azuredevops -owner "$(System.TeamProject)" -repo-name "$(Build.Repository.Name)" -pr "$(System.PullRequest.PullRequestId)"
    displayName: nitpick review
    env:
      SYSTEM_ACCESSTOKEN: $(System.AccessToken)
```

## Pre-packed analyzer container image

`ghcr.io/nitpick-oss/nitpick-ci` bundles the `nitpick` CLI with pinned static analyzers (`go`, `golangci-lint`, `ruff`, `yamllint`, `pylint`, `actionlint`, `gitleaks`, `osv-scanner`, `checkmake`, `hadolint`, `shellcheck`, `cppcheck`) for `linux/amd64` and `linux/arm64`. Use it directly in GitLab CI, Bitbucket Pipelines, Buildkite, Jenkins, or CircleCI without installing toolchains on each run:

```bash
docker run --rm \
  -v "$PWD:/workspace" \
  -e ANTHROPIC_API_KEY \
  -e GITHUB_TOKEN \
  ghcr.io/nitpick-oss/nitpick-ci:<version> \
  review -repo /workspace -owner acme -repo-name widgets -pr 42
```
## Any other CI

Run the CLI directly in GitLab CI, Buildkite, Jenkins, or CircleCI with `GITHUB_TOKEN`
exported.

```bash
nitpick review -owner acme -repo-name widgets -pr 42
```

### Review identity and retries

Set `NITPICK_BOT_LOGIN` (or the Action's `bot-login` input) to identify which account's
prior reviews may be reused for incremental runs. Only completed reviews carrying the
completion marker are reused; failed runs trigger a fresh pass. Confirmed standing
findings continue to affect `fail_on` even when comments are deduplicated.
