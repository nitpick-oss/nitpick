---
hide:
  - navigation
  - toc
---

<div class="np-hero" markdown>

# Pull request review with the model you choose and prompts that live in your repository.

<p class="np-lede">nitpick reads a pull request, reviews it with the model provider you choose, and can post inline comments. Run it as a GitHub Action, in any CI system, from an agent, or against local changes before a pull request exists. The reviewer is self-hosted; review input is sent to the model provider you configure. Choose a local provider to keep review input on your machine.</p>

<div class="np-actions" markdown>
[Get started](docs/getting-started.md){ .md-button .md-button--primary }
[CLI reference](docs/reference/cli.md){ .md-button }
[Set up CI](docs/ci.md){ .md-button }
</div>

<p class="np-fine"><a href="docs/guide/reviewing-changes/">Review changes</a> · <a href="docs/configuration/">Configure models and policy</a> · <a href="docs/guide/agents-and-mcp/">Use from an agent</a> · <a href="docs/usage/">All workflows</a> · <a href="docs/trust-model/">Trust model</a></p>

<p class="np-fine">Read the <a href="docs/providers/">provider guidance</a> before selecting a hosted endpoint, inspect the <a href="docs/findings/">measurements</a>, or read the <a href="https://github.com/nitpick-oss/nitpick">source on GitHub</a>.</p>

</div>

<div class="np-prose" markdown>

```bash
# A release binary, or `go install …/cmd/nitpick@latest` with Go 1.26.0.
v=$(gh release view --repo nitpick-oss/nitpick --json tagName -q .tagName)
os=$(uname -s | tr 'A-Z' 'a-z'); arch=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
curl -fsSLo nitpick "https://github.com/nitpick-oss/nitpick/releases/download/$v/nitpick_${v}_${os}_${arch}"
chmod +x nitpick && sudo mv nitpick /usr/local/bin/

export LLM_PROVIDER=openrouter
export LLM_MODEL=z-ai/glm-5.3-flash
export OPENROUTER_API_KEY=sk-or-...

nitpick review          # general agent with repo lookups (up to 6 turns) plus critique
nitpick fast-review     # parallel changed diffs, top ten findings (~4 s)
nitpick deep-review     # general and security agents (up to 10 turns) for maximum recall
```

</div>

<div class="np-grid" markdown>

<div class="np-card" markdown>
<p class="np-card-title">Three review tiers</p>
`fast-review` (~4 s) for local edits, `review` (general agent, 6 turns, 0.49 F1 on the 9-PR Martian set) for everyday PRs, and `deep-review` (general + security agents, 10 turns, 0.52 F1) for high-risk changes. [Compare tiers](docs/usage.md#choosing-between-fast-review-review-and-deep-review)
</div>

<div class="np-card" markdown>
<p class="np-card-title">18 providers and local models</p>
Any OpenAI-compatible endpoint, Ollama and llama.cpp. Route files by path to different models, pair separate fix models, or run an ensemble across providers. [Configuration](docs/configuration.md)
</div>

<div class="np-card" markdown>
<p class="np-card-title">Inspectable prompts</p>
Path-scoped instructions in your repo. `nitpick explain-config` prints the exact prompt. [Instructions](docs/configuration.md#personality-and-how-much-it-nitpicks)
</div>

<div class="np-card" markdown>
<p class="np-card-title">Related context</p>
Definitions the change uses, attached by default. Callers of what it redefines, opt-in. [Related context](docs/configuration.md#related-context)
</div>

<div class="np-card" markdown>
<p class="np-card-title">Trust model</p>
Policy comes from the target branch. By default, a PR cannot change endpoints or credentials. [Trust model](docs/trust-model.md)
</div>

<div class="np-card" markdown>
<p class="np-card-title">Analyzer output as evidence</p>
golangci-lint, ruff, eslint, semgrep and more. Their output is evidence for the model. [Analyzers](docs/analyzers.md)
</div>

<div class="np-card" markdown>
<p class="np-card-title">Measured against planted defects</p>
Detection is counted against defects planted in fixtures, with no model judging it. Tuning fixtures and a held-out set are kept separate. Each model-free metric is run against reviewers nobody would ship (silence, one comment per line, every comment critical), and a metric one of them scores as well as a correct reviewer is printed only beside the column that exposes it. [Measurement](docs/measurement.md) and [Findings](docs/findings.md)
</div>

</div>

<div class="np-prose" markdown>

## How a review runs

1. The change is read from GitHub or a local checkout, and the policy it is reviewed under comes from the target branch, not the pull request branch.
2. Analyzers that are installed run against the changed lines, isolated from the tree, and their output becomes evidence.
3. Files are bundled into batches under a token budget, with related context attached: what a changed line calls by default, and who calls what the change redefined when the caller walk is switched on.
4. Under `review` (the default), a general agent inspects the change and looks up callers or definitions over up to six turns (`deep-review` adds a dedicated security agent and up to ten turns), then a confidence filter and critique withhold unsupported drafts before anything is posted. Under `fast-review` or `-profile engineering`, the single-pass path runs instead.
5. The review is posted as inline comments, with a summary receipt that lists every file not reviewed, every analyzer that did not run, and every finding that was withheld and why.

[Read the full walkthrough](docs/how-a-review-runs.md)

<p class="np-fine" markdown>The quickstart uses OpenRouter with GLM-5.3-Flash, the reviewer this repository uses in CI. You can spend nothing first: `nitpick explain-config` prints what a review would send without sending it, and `LLM_PROVIDER=ollama` runs against a local model. [Why, and the alternatives](docs/providers.md#openrouter-recommended)</p>

</div>
