# Get started

Install the CLI, point it at any LLM provider, and run your first local review in under a minute.
Your code stays on your machine; only the diff and any files the agent reads go to the provider you configure.
See [Providers](providers.md) for local models and [Trust model](trust-model.md) for data boundaries.

## 1. Install the CLI

On macOS or Linux:

```bash
curl -fsSL https://nitpick-oss.github.io/nitpick/install.sh | sh
nitpick version
```

On Windows (PowerShell):

```powershell
irm https://nitpick-oss.github.io/nitpick/install.ps1 | iex
nitpick version
```

The installer verifies the download against `checksums.txt` (plus its Sigstore signature when `cosign` is installed) and places the binary in `~/.local/bin` (`%LOCALAPPDATA%\Programs\nitpick` on Windows). It never uses `sudo`. Set `INSTALL_DIR` to change the target directory or `VERSION=v3.25.2` to pin a release.

You can inspect the scripts directly before running them:
[install.sh](https://nitpick-oss.github.io/nitpick/install.sh) and
[install.ps1](https://nitpick-oss.github.io/nitpick/install.ps1).

Other install options:

- **Upgrade later**: run `nitpick upgrade` (verifies `checksums.txt` and Sigstore internally) or `nitpick upgrade -check`.
- **Manual binary**: download from [GitHub Releases](https://github.com/nitpick-oss/nitpick/releases) and place on your `PATH`.
- **From source** (Go 1.27+):

```bash
go install github.com/nitpick-oss/nitpick/cmd/nitpick@latest
nitpick version
```

## 2. Configure a provider and initialize

Export a provider, model, and API key (OpenRouter example):

```bash
export LLM_PROVIDER=openrouter
export LLM_MODEL=z-ai/glm-5.3-flash
export OPENROUTER_API_KEY=sk-or-...
```

Initialize `.nitpick.yaml` at the root of your repository:

```bash
nitpick init
```

Commit `.nitpick.yaml` so local runs and CI share the same policy. Run `nitpick explain-config` to inspect the resolved settings, or see [Configuration](configuration.md) and [Providers](providers.md).

## 3. Run your first review

Edit a tracked file, then run:

```bash
nitpick review -dry-run
```

`nitpick review` runs available static analyzers, inspects the change with compact parallel sweep and security agents (up to 5 turns), filters speculative drafts through a tool-backed critique pass, and prints findings plus a coverage receipt. `-dry-run` keeps the run local even when GitHub credentials are present.

A clean review is valid only when the coverage receipt reports all planned stages completed.

## Troubleshooting

| Symptom | Fix |
|---|---|
| No changes found | Edit a tracked file, or pass an explicit range with `-base main -head HEAD`. |
| Authentication error | Verify `LLM_PROVIDER`, `LLM_MODEL`, and the provider's API key env var in [Providers](providers.md). |
| Config parse error | Run `nitpick explain-config` from the repository root and check [Configuration](configuration.md). |
| Incomplete review | Read the failed-stage summary in the receipt before treating zero findings as clean. See [How a review runs](how-a-review-runs.md). |

## Next steps

- [Reviewing changes](guide/reviewing-changes.md): choose between `fast-review`, `review`, `deep-review`, `swarm-review`, and whole-tree passes.
- [GitHub Actions & CI](ci.md): post inline PR comments and enforce gates in CI.
- [Agents & MCP](guide/agents-and-mcp.md): expose nitpick tools inside Claude Code, Cursor, Codex, or Gemini CLI.
- [All workflows](usage.md): repository standards, security scans, AI slop checks, and whole-tree scoring.
- [CLI reference](reference/cli.md): every command and flag.
