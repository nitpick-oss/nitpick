# Observability

nitpick exports OpenTelemetry traces for review runs to any OTLP/HTTP collector, Langfuse, or an [Investigation](#investigation) server. Traces record every pipeline stage, model call, retry, token count, provider-reported USD cost, and duration.

Tracing is off by default and applies across `review`, `fast-review`, `deep-review`, `full-review`, `security`, `slop`, `improve`, `fix`, `autofix`, `respond`, `reply`, `learn draft`, MCP tools, and engineering reviews.

## Local configuration

Place `observability` in your user config (`~/.config/nitpick/config.yaml`). Repository `.nitpick.yaml` files cannot configure exporters because prompt content capture can transmit source code; any `observability` block in a repo file is dropped and reported.

### OTLP / HTTP collector

```yaml
observability:
  enabled: true
  exporter: otlp
  endpoint: http://localhost:4318      # posts to <endpoint>/v1/traces
  headers_env: NITPICK_OTLP_HEADERS    # optional: "key=value,key=value"
```

### Langfuse

```yaml
observability:
  enabled: true
  exporter: langfuse
  langfuse:
    host: https://cloud.langfuse.com
    public_key_env: LANGFUSE_PUBLIC_KEY
    secret_key_env: LANGFUSE_SECRET_KEY
```

Credentials are always read from named environment variables, never stored in YAML. For `otlp` and `langfuse`, a missing named credential stops startup immediately with an error.

## Investigation

Configure an Investigation server from the CLI:

```bash
nitpick observability enable -url https://investigation.example.com -key-stdin
nitpick observability status
nitpick observability disable
```

- `enable` reads the bearer key from stdin, saves it to the OS keystore, and updates the `observability` block in `~/.config/nitpick/config.yaml`. Pass `-key-env NAME` or `-key-file PATH` to reference an external source, `-no-content` for metadata-only spans, and `-service-name NAME` to override `service.name`.
- If your `nitpick-server` issues Investigation keys, `nitpick login` enables tracing automatically (skip with `-no-observability`; see [Turning on Investigation tracing](server.md#turning-on-investigation-tracing)).
- URLs must use `https://` except for loopback addresses.
- Key lookup checks `key_env` first, then `key_file` (owner-only permissions), and finally the OS keystore. Unlike `otlp`, a missing Investigation key logs one warning and lets the review proceed without traces.

```yaml
observability:
  enabled: true
  exporter: investigation
  investigation:
    url: https://investigation.example.com
    key_env: NITPICK_INVESTIGATION_KEY
    key_file: ~/.config/nitpick/inv.key
```

## In CI

User config is not read on CI runners. Use the GitHub Action `observability-*` / `langfuse-*` inputs (see [The notary, insights and traces](ci.md#the-notary-insights-and-traces)) or set environment variables directly:

| Environment variable | Purpose |
|---|---|
| `NITPICK_OBSERVABILITY_EXPORTER` | `otlp` or `langfuse` (enables export) |
| `NITPICK_OBSERVABILITY_ENDPOINT` | Collector base URL for `otlp` |
| `NITPICK_OBSERVABILITY_HEADERS` | `key=value,key=value` headers for `otlp` |
| `LANGFUSE_HOST`, `LANGFUSE_PUBLIC_KEY`, `LANGFUSE_SECRET_KEY` | Langfuse endpoint and credentials |
| `NITPICK_OBSERVABILITY_CAPTURE_CONTENT` | Set `false` for metadata-only spans |
| `NITPICK_OBSERVABILITY_SAMPLE_RATIO` | Fraction of runs exported (`0` to `1`) |
| `NITPICK_OBSERVABILITY_SERVICE_NAME` | OpenTelemetry `service.name` |

On forked PRs without secrets, the Action skips trace export with a notice and continues the review.

## Trace structure

```text
review                         repository, PR number, finding count
├─ stage.generation            review passes
│  └─ model.call               one span per provider attempt (including retries)
├─ stage.analyzers
├─ stage.triage
│  └─ model.call
├─ stage.validation
├─ stage.verification
└─ stage.decision-filter
```

- **Cache & notary hits**: recorded as `model.cache_hit` events (`nitpick.cache: ledger | replay`) with no `model.call` span.
- **Usage & cost**: `gen_ai.usage.*`, `nitpick.cost_usd`, and `langfuse.observation.cost_details` are exported only when reported by the provider (absent values are never fabricated as `0`; unmeasured usage sets `nitpick.usage_reported: false`).
- **Errors**: failed spans record `nitpick.error_kind` (Go error type only, omitting raw provider error text that could echo prompt snippets).

## Privacy and failure behavior

| Key | Default | Effect |
|---|---|---|
| `capture_content` | `true` | Attach diffs, prompts, and responses (with pattern-based secret redaction) to `model.call` spans. Set `false` for metadata only. |
| `sample_ratio` | `1` | Head-sample whole runs between `0` and `1`. |
| `service_name` | `nitpick` | Group traces under this service name. |

Export runs asynchronously. Collector outages or errors log `trace export failed; the review is unaffected` and never fail a review or alter exit codes. On exit, nitpick flushes queued spans for up to 5 seconds.
