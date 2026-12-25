# Providers and models

Any registered provider works in `models.default.provider`. Run `nitpick providers` to print the exact list compiled into your binary.

## Supported providers

| Provider | Default API key env | Base URL | Notes |
|---|---|---|---|
| `openrouter` | `OPENROUTER_API_KEY` | `https://openrouter.ai/api/v1` | Recommended router; supports upstream pinning |
| `anthropic` | `ANTHROPIC_API_KEY` | Native API | Claude native SDK |
| `openai` | `OPENAI_API_KEY` | `https://api.openai.com/v1` | Also works for vLLM, LiteLLM, and OpenAI-compatible gateways |
| `gemini` | `GEMINI_API_KEY` / `GOOGLE_API_KEY` | Native API | Google Gemini native API |
| `azure` | `AZURE_OPENAI_API_KEY` / `AZURE_OPENAI_KEY` | **Required** | `model` is your deployment name |
| `synthetic` | `SYNTHETIC_API_KEY` | `https://api.synthetic.new/openai/v1` | Open-weight flat subscription or usage billing |
| `deepseek` | `DEEPSEEK_API_KEY` | `https://api.deepseek.com/v1` | |
| `mistral` | `MISTRAL_API_KEY` | `https://api.mistral.ai/v1` | |
| `groq` | `GROQ_API_KEY` | `https://api.groq.com/openai/v1` | |
| `cerebras` | `CEREBRAS_API_KEY` | `https://api.cerebras.ai/v1` | |
| `fireworks` | `FIREWORKS_API_KEY` | `https://api.fireworks.ai/inference/v1` | |
| `togetherai` | `TOGETHER_API_KEY` | `https://api.together.xyz/v1` | |
| `perplexity` | `PERPLEXITY_API_KEY` / `PPLX_API_KEY` | `https://api.perplexity.ai` | |
| `featherless` | `FEATHERLESS_API_KEY` | `https://api.featherless.ai/v1` | Hugging Face model paths |
| `runpod` | `RUNPOD_API_KEY` | Derived | Requires `extra.endpoint_id` |
| `zai` | `ZAI_API_KEY` | `https://api.z.ai/api/coding/paas/v4` | Set `extra.coding: "true"` for Coding API |
| `ollama` | `OLLAMA_API_KEY` | `http://localhost:11434/v1` | Local server; key usually unset |
| `llamacpp` | `LLAMA_CPP_API_KEY` | `http://localhost:8080` | Local server; loopback allowed by default |

`LLM_API_KEY` acts as a fallback environment variable for all hosted providers (used by the GitHub Action's `api-key` input).

## Quick configuration examples

Most providers require only `provider` and `model`:

```yaml
# OpenRouter (recommended)
models:
  default:
    provider: openrouter
    model: deepseek/deepseek-v4.1-flash-1214
```

```yaml
# Anthropic
models:
  default:
    provider: anthropic
    model: claude-sonnet-4-5
```

```yaml
# OpenAI
models:
  default:
    provider: openai
    model: gpt-5
```

```yaml
# Google Gemini
models:
  default:
    provider: gemini
    model: gemini-2.5-pro
```

```yaml
# Local Ollama
models:
  default:
    provider: ollama
    model: qwen2.5-coder:14b
```

Providers needing extra fields:

```yaml
# Azure OpenAI (deployment name + endpoint)
models:
  default:
    provider: azure
    model: my-gpt5-deployment
    base_url: https://my-resource.openai.azure.com
    api_key_env: AZURE_OPENAI_API_KEY
```

```yaml
# RunPod (endpoint ID)
models:
  default:
    provider: runpod
    model: meta-llama/Llama-3.3-70B-Instruct
    extra:
      endpoint_id: abc123xyz
```

```yaml
# Z.AI Coding API
models:
  default:
    provider: zai
    model: glm-4.6
    extra:
      coding: "true"
```

Security note: `base_url`, `api_key_env`, `extra`, `credential_command`, `api_key_keyring`, and `allow_private_endpoint` are ignored in a repository's `.nitpick.yaml` unless `NITPICK_TRUST_CONFIG_ENDPOINTS=1` is set. Place them in `~/.config/nitpick/config.yaml` instead. See [Trust model](trust-model.md) and [Configuration](configuration.md#two-files).

## Credentials

Store provider keys once in your OS keystore (macOS Keychain, Windows Credential Manager, Linux Secret Service) under the service `open-nitpick` with automatic fallback to `0600` `~/.config/nitpick/provider-credentials.json` on headless machines:

```bash
nitpick auth set openrouter      # reads secret from stdin
nitpick auth list                # shows configured providers only
nitpick auth delete openrouter
```

Credential resolution order (first match wins; an explicit source that fails stops the run):

1. `credential_command` (argv array, never shell-expanded)
2. `api_key_keyring` (`service/account`)
3. `api_key_env` (named environment variable)
4. Default OS keystore / fallback file entry for the provider
5. Provider's default environment variable or `LLM_API_KEY`

External secret manager example (in `~/.config/nitpick/config.yaml`):

```yaml
models:
  default:
    provider: anthropic
    model: claude-sonnet-4-5
    credential_command: ["op", "read", "op://Private/anthropic/credential"]
```

## OpenRouter

OpenRouter exposes frontier and open-weight models behind one compiled-in endpoint, so `.nitpick.yaml` needs no `base_url`:

```yaml
models:
  default:
    provider: openrouter
    model: z-ai/glm-5.3-flash
  triage:
    provider: openrouter
    model: qwen/qwen3.8-27b
    temperature: 0
```

`OPENROUTER_API_KEY` takes precedence over `LLM_API_KEY`; `OPENAI_API_KEY` is never sent to OpenRouter.

### Pinning a router to one upstream

When an OpenRouter model has multiple upstreams with different latency or structured-output support, restrict requests to specific upstream slugs:

```yaml
models:
  default:
    provider: openrouter
    model: google/gemma-4-31b-it
    providers: [deepinfra/turbo]
```

List available upstreams with `curl https://openrouter.ai/api/v1/models/<model>/endpoints`.

## Synthetic

[Synthetic](https://synthetic.new) serves open-weight models (`hf:<org>/<name>` or `syn:large:text` aliases) behind a compiled-in endpoint on flat subscription or usage-based billing:

```yaml
models:
  default:
    provider: synthetic
    model: hf:zai-org/GLM-5.3-Flash
  triage:
    provider: synthetic
    model: hf:Qwen/Qwen3.8-27B
    temperature: 0
```

Export `SYNTHETIC_API_KEY` (or store with `nitpick auth set synthetic`). For measured Kimi-K3 and GLM-5.3-Flash results on Synthetic, see [Empirical findings](findings.md#kimi-k3-and-the-second-half-of-the-multi-file-corpus) and [Callers](findings.md#callers-2026-09-05).

## Recommended recipes by review mode

Measured on OpenRouter across the 27-PR Qodo Cohort B benchmark (`3–51` files/PR; full tables, bootstrap intervals, and tested alternatives in [Empirical findings](findings.md#model-selection-screen-and-cohort-b-confirmation-deepseek-v41-flash-1214-qwen4-and-muse-glimmer-15-2026-12-24)):

| Command | Recommended model setup | Cohort B Terra / Sol F1 (26 common PRs) | Mean time | Mean cost / PR |
|---|---|---:|---:|---:|
| `nitpick fast-review` | `deepseek/deepseek-v4.1-flash-1214` *(shipped fallback)* | 45.5 / 45.5 *(75.8% precision)* | `3.7 s` | `$0.001` |
| `nitpick review` | `deepseek/deepseek-v4.1-flash-1214` solo *(no `models.validate`)* | 58.6 / 59.6 *(66.7 / 68.2 on ≤10 files)* | `31.4 s` | `$0.026` |
| `nitpick swarm-review` | 4-family budget ensemble + `google/gemini-helium` overseer/critique | **62.0 / 62.9** *(50.9 / 53.6 on >10 files)* | `99.7 s` | `$0.355` |

Everyday CI (`nitpick review` and `nitpick fast-review`):

```yaml
models:
  default:
    provider: openrouter
    model: deepseek/deepseek-v4.1-flash-1214
```

High-stakes or large multi-file pull requests (`nitpick swarm-review -peers 4`):

```yaml
models:
  default:
    provider: openrouter
    model: deepseek/deepseek-v4.1-flash-1214
    reasoning: low
  ensemble:
    - provider: openrouter
      model: qwen/qwen4-35b-a3b
      reasoning: low
    - provider: openrouter
      model: z-ai/glm-5.3-flash
      reasoning: low
    - provider: openrouter
      model: thinkingmachines/inkling-2-small
      reasoning: low
  validate:
    provider: openrouter
    model: google/gemini-helium
    reasoning: low
```

`qwen/qwen4-35b-a3b` earns its seat as a cheap heterogeneous peer inside `swarm-review`, not as a solo reviewer (behind `deepseek-v4.1-flash-1214` at the same price). Both `qwen/qwen4-max` and `meta/muse-glimmer-1.5` trailed these recipes on recall and cost; see [Empirical findings](findings.md).

## Choosing a model by price

Summary of the 12-model sweep across the tuning, multi-file, and info corpora (38 planted defects with related context enabled; full tables and caveats in [Against Incumbent](comparison.md#twelve-models-three-corpora-the-costperformance-sweep-2026-09-04)):

| Profile | Model | Weighted recall | $/review | Trade-off |
|---|---|---|---|---|
| Best value routed | Gemma pinned + Qwen3.8-27B (security/TS) + GLM-5.3-Flash router | 0.81 | $0.005-$0.011 | Strong recall and low noise; three models to maintain |
| Highest recall ensemble | Gemma pinned + GLM-5.3-Flash + Qwen triage | 0.84 | $0.010-$0.011 | Best info-corpus recall; noisier |
| Lowest cost | `google/gemma-4-31b-it` (`deepinfra/turbo`) | 0.75 | $0.0003 | Strong on multi-file; weak on info corpus |
| Low cost, no pin | `openai/gpt-5.6-luna` | 0.76 | $0.0005-$0.0023 | Very quiet on multi-file (0.04 noise) |
| Reliable budget | `z-ai/glm-5.3-flash` | 0.82 | $0.0017 | Zero dropped reviews; slightly noisier on multi-file |
| Quality per dollar | `qwen/qwen3.8-27b` | 0.82 | $0.017 | High recall and low noise across all corpora |
| Quietest | `x-ai/grok-4.6` | 0.74 | $0.020 | Zero noise on two corpora; lower recall |
| Shipped baseline | `anthropic/claude-sonnet-4.6` | 0.79 | $0.021 | Measured on the held-out corpus ([Measurement](measurement.md)) |
| Frontier | `openai/gpt-5.6-sol` | 0.85 | $0.027 | Highest single-model recall |

## Routing batches and ensembles

Route individual batches by file language, file count, or router-assigned change kind (`security`, `concurrency`, `contract`, `data`, `config`, `logic`, `test`, `docs`). First matching route wins:

```yaml
models:
  default:
    provider: openrouter
    model: google/gemma-4-31b-it
    providers: [deepinfra/turbo]
  triage:
    model: qwen/qwen3.8-27b
  router:
    model: z-ai/glm-5.3-flash
  routes:
    - name: security
      match:
        kinds: [security, concurrency]
      review:
        model: qwen/qwen3.8-27b
    - name: typescript
      match:
        languages: [typescript, javascript]
      review:
        model: qwen/qwen3.8-27b
    - name: cross-file
      match:
        min_files: 2
      review:
        model: z-ai/glm-5.3-flash
  ensemble:
    - model: z-ai/glm-5.3-flash
```

- `models.router` runs only when at least one route matches on `kinds`. If classification fails, the batch falls back to the default model.
- `models.ensemble` runs additional reviewers on every batch and pools findings for triage deduplication. A route's `ensemble` overrides the global list (`[]` disables it for that route).
- Every route overlays `models.default`, except `providers` pins do not carry over when a route changes `model`.

## Retries, reasoning, and structured output

- **Timeouts and retries**: default HTTP timeout is 10 minutes (`timeout`) with up to 3 retries (`max_retries`). Retries cap output at 16k tokens if unset and nudge temperature to `0.3` after truncated runaway generations. HTTP `429` and `5xx` responses back off exponentially and honor `Retry-After` (capped at 30s).
- **Models without `temperature`**: if a provider rejects `temperature`, nitpick retries once without it and caches that capability for the rest of the run.
- **Reasoning effort**: set `reasoning: minimal | low | medium | high | xhigh | max | off` to trade wall-clock time and token cost against depth.
- **Structured output**: `structured_output: auto` tries JSON Schema, downgrades to JSON mode, and finally falls back to schema-in-prompt lenient parsing (remembered per run). Set `schema`, `json`, or `text` explicitly to skip discovery.

## Custom OpenAI-compatible gateways and local servers

Point the `openai` provider at vLLM, LiteLLM, or an internal gateway in your user config (`~/.config/nitpick/config.yaml`) or with `NITPICK_TRUST_CONFIG_ENDPOINTS=1`:

```yaml
models:
  default:
    provider: openai
    model: my-model
    base_url: http://192.168.1.10:8000/v1
    api_key_env: MY_GATEWAY_KEY
    allow_private_endpoint: true   # required for RFC1918 / loopback on non-local providers
```
