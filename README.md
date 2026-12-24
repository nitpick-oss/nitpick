<p align="center"><img src="website/assets/logo.svg" width="112" alt="nitpick"></p>

# nitpick

[![CI](https://github.com/nitpick-oss/nitpick/actions/workflows/ci.yml/badge.svg)](https://github.com/nitpick-oss/nitpick/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/nitpick-oss/nitpick)](https://github.com/nitpick-oss/nitpick/releases)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](https://github.com/nitpick-oss/nitpick/blob/main/LICENSE)

Self-hosted, model-agnostic pull request review.

Documentation: <https://nitpick-oss.github.io/nitpick/>

nitpick reads a pull request, reviews it with a model you choose, and posts
inline comments. Run it as a GitHub Action, as a CLI in any CI system, as MCP
tools inside an agent session, or against your uncommitted working tree.

Nothing is hosted here. You supply the model, which can be one running on your
own machine. The prompts and the configuration that drive the review are files
in your repository that you can read and edit.

## Quick start

```bash
# The latest release, checked against its published checksums.
curl -fsSL https://nitpick-oss.github.io/nitpick/install.sh | sh

export LLM_PROVIDER=openrouter LLM_MODEL=z-ai/glm-5.3-flash
export OPENROUTER_API_KEY=sk-or-...

nitpick init            # writes .nitpick.yaml for this repository
nitpick review          # compact parallel sweep + security (up to 5 turns) plus tool-backed critique
nitpick fast-review     # parallel changed diffs, top ten findings (~3-6 s); not for approval
nitpick deep-review     # general + security + bounded production sweep for maximum single-model recall
nitpick swarm-review    # N peer agents over a shared board (models.ensemble + optional models.validate overseer)
```

The script puts `nitpick` in `~/.local/bin` (`INSTALL_DIR` changes that), never
uses `sudo`, and installs a chosen release with `VERSION=v3.25.2`. It checks the
download against `checksums.txt`, and its Sigstore signature too when `cosign` is
installed. `nitpick upgrade` later replaces the binary with the latest release and
verifies the signature itself. On Windows, `irm https://nitpick-oss.github.io/nitpick/install.ps1 | iex`
does the same into `%LOCALAPPDATA%\Programs\nitpick`. Both are short files you can
read first: [install.sh](https://nitpick-oss.github.io/nitpick/install.sh),
[install.ps1](https://nitpick-oss.github.io/nitpick/install.ps1).

Releases carry linux and darwin on amd64 and arm64, plus windows on amd64, each
with a Sigstore bundle, so you can also download one by hand;
[Development](docs/development.md#releases) shows how to verify it. Building
from source instead is `go install github.com/nitpick-oss/nitpick/cmd/nitpick@latest`,
which needs Go 1.27.0 or newer, as required by `go.mod`.

`init` is optional: with those two variables set, a review runs with no config
file at all. What it buys is a file that names the model, the analyzers this
checkout's languages call for, and the dozen settings most worth changing,
commented. It is a starting point, not the whole surface: [the configuration
reference](docs/configuration-reference.md) lists every key the loader accepts.
Every value written is already the one in force except two, so deleting a key
changes nothing: the model, which no default supplies, and `linters.enabled`,
which is matched to this checkout rather than copied from the default. A
Go-only tree is written `[golangci-lint]` and a Python-only one `[ruff]`, where
the shipped default is both, and under `mode: strict` that list is the one
whose absence fails a run. It refuses to overwrite an existing file without
`-force`, and `-workflow` writes the Actions workflow beside it.

The quickstart uses OpenRouter with GLM-5.3-Flash, the reviewer this repository uses
in CI. One OpenRouter key can also select a different supported model when its
cost, latency, or data-handling terms better suit your repository.

You can spend nothing first. `nitpick explain-config` prints what a review would
send without sending it, and `LLM_PROVIDER=ollama` runs against a local model.
For OpenRouter, an OpenAI-compatible endpoint or a local model, see
[Providers](docs/providers.md).

## What it does

- **Model choice.** 16 providers via [llm-go-sdk][sdk], plus built-in
  `synthetic` (open-weight models on a subscription) and `openrouter` (the rest
  of the catalogue on one key) for 18 in all, plus any OpenAI-compatible
  endpoint through `base_url`, plus local models via `ollama` and `llamacpp`.
  `nitpick providers` prints the list.
- **Separate models per job.** Route files by path to different models,
  pair an expensive reviewer with a cheaper triage or fix model, or run
  an ensemble across providers.
- **Prompts in your repository.** Path-scoped instructions sit next to the code
  they describe. `nitpick explain-config` prints the exact
  prompt that will be sent, before you spend a token on it.
- **Analyzer output as evidence.** golangci-lint, ruff, eslint, semgrep
  and more. Their output is evidence for the model, and your pull request
  never receives the raw text.
- **Runs on a local checkout.** No credentials and no network beyond the
  model call. With `ollama` or `llamacpp`, no network at all.

[sdk]: https://github.com/nocturnium/llm-go-sdk

## Documentation

| page | what it covers |
|---|---|
| [Get started](docs/getting-started.md) | install, choose a model, and run a first review |
| [Guide](docs/guide.md) | reviewing a change, CI, configuration, agents, and understanding results |
| [Swarm review](docs/swarm-review.md) | multi-peer message-board review, paired `models.validate` overseer, and training contract export |
| [CLI reference](docs/reference/cli.md) | every command and subcommand, with flags, examples, outputs, and side effects |
| [GitHub Actions and other CI](docs/ci.md) | the Action, its inputs and permissions, incremental review, forks, and running the CLI in any other CI |
| [Configuration](docs/configuration.md) | `.nitpick.yaml`: models per role, budget, related context, personality and instructions, model-family notes, severities |
| [Configuration reference](docs/configuration-reference.md) | every key the loader accepts, with its type and shipped default, generated from the binary |
| [Analyzers](docs/analyzers.md) | the 33 deterministic tools, how they are detected, isolated and fed to the model as evidence, and what strict mode means |
| [Providers and models](docs/providers.md) | OpenRouter, Synthetic, choosing a model by price, routing and ensembles, pinning an upstream, stalls, other gateways, local models |
| [Trust model](docs/trust-model.md) | what a pull request can and cannot change about its own review, and why |
| [How a review runs](docs/how-a-review-runs.md) | the pipeline from diff to posted comments |
| [Development](docs/development.md) | tests, commits and releases, iterating cheaply, and evaluating prompts against real models |

## Measurement

This project makes empirical claims about review quality. These pages say how the numbers are produced.

- [Measurement](docs/measurement.md): the fifteen rules a number from the
  benchmark code has to satisfy before it is published, including separate
  tuning and held-out fixtures and a check against reviewers nobody would ship.
  The LLM judge runs at temperature 0 and still scores byte-identical input
  anywhere from 3.66 to 3.98, so prefer the judge-free columns.
- [Against Incumbent](docs/comparison.md): capabilities and measured results
  by language, with what each iteration changed.
- [Findings](docs/findings.md): every measurement taken and what it
  supports, with a table of the measurement bugs found so far and which
  reviewer each one favoured or counted against.

## Status

Active and measured across public open-source PRs. On the 10-PR
Martian Holdout #3 cohort (`36` golden comments, not blind: an earlier prompt
was tuned after scoring the same pull requests,
`deepseek/deepseek-v4.1-flash-1214`, 3-pass `openai/gpt-6.1-terra` and
`openai/gpt-6.2-sol`), default `nitpick review` scores `46.2% / 47.3%` F1 in
`23.8 s` median (`$0.016`/PR), heterogeneous `nitpick swarm-review`
(`models.ensemble` + `google/gemini-helium` overseer) scores `45.9% / 46.9%`
F1 (`$0.255`/PR), and `nitpick deep-review` scores `45.2% / 46.2%` F1
(`$0.048`/PR), ahead of `mira 0.11.1` (`35.3% / 35.1%` F1 in `49.5 s` median).
Across all 30 Martian PRs (`97` golden comments), `deep-review` leads
`mira 0.11.1` at `52.1% / 51.0%` vs `47.1% / 45.1%` F1. See
[Findings](docs/findings.md) for per-slice tables, the 17-arm OpenRouter swarm
sweep, earlier Incumbent comparisons, and
the twenty measurement bugs found along the way.

GitHub, GitLab, Bitbucket, Azure DevOps, and local checkouts are supported via
`-vcs`. Reviews default to advisory, so nothing blocks a merge until you set
`fail_on`.

## License

Apache-2.0.
