# Trust model

**nitpick treats the diff, source code, and PR-modified `.nitpick.yaml` as untrusted input.** Because CI jobs hold model API keys and forge tokens while reviewing code authored by others, every boundary below is enforced in code and verified by tests.

## Untrusted configuration boundaries

### Stripped keys in repository `.nitpick.yaml`

The following keys are always dropped from a repository's `.nitpick.yaml` (across all model roles) unless `NITPICK_TRUST_CONFIG_ENDPOINTS=1` is set:

- **Endpoints & credentials**: `base_url`, `api_key_env`, `extra`, `allow_private_endpoint`, `api_key_keyring`, `credential_command`
- **System prompt injection**: `persona.custom`
- **Code execution & local file reads**: `linters.trusted`, `review.knowledge_index`
- **Data exfiltration / external sinks**: `review.jev`, `observability`, `server` (`server.url`, `server.gateway`)

Stripped keys are logged and surfaced in `nitpick explain-config`. After YAML decoding, a post-decode verification pass rejects the config if any stripped setting survived through YAML merge keys (`<<`) or anchors. `api_key_env` can never name a forge credential (`GITHUB_TOKEN`, etc.) in any file, trusted or untrusted.

Place these settings in your user config (`~/.config/nitpick/config.yaml`) locally, or pass them via CI environment variables / Action inputs (user config is never loaded when `CI` or `GITHUB_ACTIONS` is set unless `NITPICK_USER_CONFIG` is explicitly set).

### Base-branch policy substitution

When a pull request modifies `.nitpick.yaml`, `config.ResolvePolicy` discards the PR checkout's copy and loads policy from the **base branch** (falling back to built-in defaults if none exists). This holds across `review`, `deep-review`, `swarm-review`, `fast-review`, `improve`, `respond`, `autofix`, `full-review`, `slop`, and MCP tools. The substitution is disclosed in the review summary.

Note: `nitpick repo-standards -profile engineering` reads `.nitpick.yaml` from `-base` (or `HEAD` if omitted), so always pass `-base` in CI.

### provider and model are not stripped, and a merged change chooses them

`provider`, `model`, and OpenRouter `providers` pins are permitted in `.nitpick.yaml`. During an unmerged PR, base-branch policy substitution stops the PR from switching its own reviewer model. Once a `.nitpick.yaml` change is **merged**, it becomes the base policy and decides which provider/upstream receives reviewed code on future PRs. Review `.nitpick.yaml` edits with the same scrutiny as `.github/workflows/` changes.

## Spend and write gates

- **Comment triggers**: `nitpick respond` answers only accounts in `review.respond.from` (default `[owner, member, collaborator]`; `contributor` excluded by default). Unauthorized mentions receive no reaction and trigger no model call. See [Who may trigger a review that spends](configuration.md#who-may-trigger-a-review-that-spends).
- **Automated fixes (`/nitpick fix`, `nitpick autofix`)**: read policy exclusively from the base branch, require repository write permission (or `NITPICK_AUTOFIX=true` + base-branch `review.autofix.enabled`), refuse forks and closed/self-opened PRs, forbid creating files or writing to `.github/`, `.nitpick.yaml`, lockfiles, or credential-like paths, and open draft PRs using a GitHub App token so normal CI checks run.
- **Repository learnings (`learn accept`)**: writes only `.nitpick/learnings/manifest.json` on a new `nitpick/learn/` branch and opens a draft PR after verifying an active GitHub ruleset requires approving human review (check readiness with `nitpick learn check -repository owner/repo`). Security and data-loss findings can never be learned from, and entries become active only after human merge.

## Prompt fencing and untrusted data

Forge metadata, comments, analyzer messages, findings handed to triage/critique/residual judges, and router diffs are flattened, defanged, and wrapped in centralized fence markers (`internal/fence`). The main review diff ships unfenced by default (set `review.fence_diff: true` to fence and defang it).

- **`fix` prompts**: use a fresh random per-request delimiter and pass file contents verbatim so defang placeholders never corrupt written code.
- **Repository `instructions[].prompt`**: comes from accepted base-branch policy and is presented as trusted repository guidance (protected by base-branch substitution, not untrusted markers).
- **Analyzer messages**: deterministic tools quote source code verbatim (such as Go struct tags or cgo `#error` strings), so analyzer text is treated as trusted-source / untrusted-content data inside triage fences. `Engine.runLinters` runs after model review and deep-agent passes finish, so analyzer output never enters review prompts or deep-agent tool loops; `deepSelect`/`deepCritique`, `verify`, `jev`, and `holdAdvisories` (`osv-scanner`) bypass analyzer findings completely. Beyond single-pass `triage`, the only LLM consumers that can read analyzer text are `converse.Answer` (guarded by `converse.CheckReply`) and opt-in `review.approve.residual` (fenced inside `untrustedClaimFence` and bounded by `residualMaxSeverity`).
- **Published PR comments**: raw HTML is escaped; markdown links inside quoted compiler/analyzer errors are not stripped, so rendered failure reasons remain display-only and never feed back into prompts.

## Static analyzer isolation and silencing defenses

- **PATH-only execution & external configs**: binaries must resolve from `PATH` outside the repository. Analyzer configs (`golangci_config`, `ruff_config`, `eslint_config`, `configs.*`) must resolve outside the repo (following symlinks; git does not store hard links). `semgrep_config` registry references allow only `p/` or `r/` ruleset names with no traversal or scheme.
- **Go line directives**: `//line` and `/*line ...*/` directives (detected via `go/scanner`) rewrite analyzer file/line reports; packages containing them are refused as `did not run` and named in the roster.
- **Compile & load failures**: Go package load errors, broken `_test.go` files, and missing `go.mod` files are reported as analyzer failures (`did not run`) rather than zero findings.
- **Partial coverage disclosures**: every review discloses under *Analyzed less than it ran over* any changed Go file excluded by build constraints / OS suffixes, cgo imports when `CGO_ENABLED=0`, missing parent `go.mod`, `review.ignore` exclusions, newly added `//nolint` directives, or `go.mod` `go` directives older than the analyzing toolchain.
- **Known limits**: inline suppressions for non-Go analyzers (`# noqa`, `# nosemgrep`, `eslint-disable`) are not stripped or enumerated.

## Local filesystem, structured output, and commit identity

- **Checkout containment**: local reviews refuse symlinks escaping the repository root (for example, a symlink to `~/.ssh/id_rsa`).
- **Structured output**: `structured_output: auto` tries JSON Schema first, falls back to JSON mode, and then falls back to plain text on provider rejection. Responses failing validation mark the batch incomplete rather than returning zero findings.
- **Review markers & head pinning**: incremental reuse markers are trusted only when posted by the verified `bot-login` account (model-authored markers are stripped). Pull request reads pin to the captured head SHA and refuse publishing or approving if the branch moved mid-run.
- **Reply output guard (`converse.CheckReply`)**: replies from `@nitpick-review` / `/nitpick` questions pass through a deterministic output check that strips planted directive tokens originating from untrusted PR text (while keeping tokens explicitly asked for in the question itself) and refuses ungrounded finding concessions claiming a fix in an unseen commit or following a planted concession directive without citing visible code from the diff or excerpt. Accepted residual limit: concessions that cite a visible identifier or line number from the buggy excerpt pass `citesVisibleCode` (measured at `3/60` across three model families in `docs/findings.md`) so genuine author fixes are not falsely blocked.
