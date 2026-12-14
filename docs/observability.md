# Observability

nitpick can export a trace of each review run to an OpenTelemetry collector or to
Langfuse. A trace shows the run, the stages it went through, and every model
request each stage made, with the model, the role, the tokens, the cost the
provider reported, and how long it took.

It exports nitpick's own runs. It does not read traces from other agents, and it
adds no dashboard: the backend you send it to is the dashboard.

## Turning it on

Off by default. On a workstation, put the section in your
[user-level config file](configuration.md); in CI, use the Action's inputs or
environment variables, below. Never put it in a repository's `.nitpick.yaml`. A repository file cannot enable it or
point it anywhere, because with content capture on the exporter sends the
reviewed source to whatever it names. nitpick drops the section from a repository
file and says so in the run's `Dropped` list.

```yaml
# OpenTelemetry: any collector that takes OTLP over HTTP
observability:
  enabled: true
  exporter: otlp
  endpoint: http://localhost:4318      # spans go to <endpoint>/v1/traces
  headers_env: NITPICK_OTLP_HEADERS    # optional: "key=value,key=value"
```

```yaml
# Langfuse
observability:
  enabled: true
  exporter: langfuse
  langfuse:
    host: https://cloud.langfuse.com   # or your self-hosted URL
    public_key_env: LANGFUSE_PUBLIC_KEY
    secret_key_env: LANGFUSE_SECRET_KEY
```

Credentials are read from the environment variables the config names. They are
never written in the file. If the section is on and a named variable is unset,
the command stops at startup and names the variable, so you do not find out from
an empty dashboard.

Langfuse accepts OTLP at `<host>/api/public/otel`, so the `langfuse` exporter is
the `otlp` one with that path, Basic authentication from the two keys, and the
attribute names Langfuse reads for input and output.

## In CI

The user-level file is not read on a runner, so a CI job turns it on from the
environment, which `nitpick` reads after the repository's file has been pruned.
With the GitHub Action, set the `observability-*` and `langfuse-*` inputs listed
in [CI](ci.md#the-notary-insights-and-traces). Without it, set the variables
yourself:

| Variable | Meaning |
| --- | --- |
| `NITPICK_OBSERVABILITY_EXPORTER` | `otlp` or `langfuse`. Setting it is what turns export on; the others do nothing alone. |
| `NITPICK_OBSERVABILITY_ENDPOINT` | collector base URL for `otlp` |
| `NITPICK_OBSERVABILITY_HEADERS` | `key=value,key=value` for `otlp` |
| `LANGFUSE_HOST`, `LANGFUSE_PUBLIC_KEY`, `LANGFUSE_SECRET_KEY` | the `langfuse` exporter, under the names Langfuse's own SDKs use |
| `NITPICK_OBSERVABILITY_CAPTURE_CONTENT` | `false` for metadata only |
| `NITPICK_OBSERVABILITY_SAMPLE_RATIO` | 0 to 1 |
| `NITPICK_OBSERVABILITY_SERVICE_NAME` | the `service.name` |

A value that does not parse, or an exporter with no endpoint, stops the run at
startup and names the variable. A pull request from a fork has no secrets: the
Action then skips export with a notice and the review goes ahead.

## What a trace contains

```
review                         one per run: repository, pull request number, finding count
├─ stage.generation            the defect pass
│  └─ model.call               one per provider attempt
├─ stage.analyzers
├─ stage.triage
│  └─ model.call
├─ stage.validation
├─ stage.verification
└─ stage.decision-filter
```

- A retried request is several `model.call` spans, one per attempt, so the
  failed attempt is visible.
- An answer served from the [notary](notary.md) or the response cache is a
  `model.cache_hit` event with `nitpick.cache` set to `ledger` or `replay`. No
  request ran, so there is no `model.call` for it.
- Tokens and cost (`nitpick.cost_usd` and `langfuse.observation.cost_details`)
  appear only when the provider reported them. A call with no reported usage
  carries `nitpick.usage_reported: false`, and a call with no reported cost has
  no cost attribute. Neither is exported as zero, which would read as a free
  request.
- A failed span records the error's Go type in `nitpick.error_kind`. The error
  text is not exported, because provider error text can echo the request.

Spans follow the OpenTelemetry GenAI attribute names where one exists
(`gen_ai.request.model`, `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`),
`langfuse.observation.cost_details` for reported USD cost, plus `nitpick.*` for
what nitpick adds (`nitpick.role`, `nitpick.stage`, `nitpick.cost_usd`).

## Scores

The `review` run span also carries three numbers in the `investigation.score.*`
convention: `investigation.score.findings` (findings kept), `investigation.score.errors`
(those at `error` severity) and `investigation.score.stages_failed` (stages that did not
complete). An [Investigation](https://github.com/nitpick-oss/investigation) server turns
each into a score on the run, so the review's outcome can be charted and alerted on
without reading the trace. The server does this only for a key with the `feedback`
scope; with a key that has only `ingest` it stores the trace and answers with a warning
that the scores were left out. Other collectors keep the attributes as ordinary span
attributes. A count of zero is exported as zero: a clean review is a result, not an
absence. There is no pass or fail score, because that depends on the `fail-on` threshold
of the command that ran the review.

## What leaves your machine

With `capture_content: true`, which is the default once the exporter is on, each
`model.call` carries the prompt and the model's answer. The prompt contains the
diff and the files nitpick sent the model, so reviewed source goes to your
collector. Secrets are redacted first with the same filter used on the notary's
views, but redaction is pattern based and is not a guarantee.

Set `capture_content: false` to send metadata only: no prompt text, no answer.

Two other settings bound what is sent:

| Key | Default | Effect |
| --- | --- | --- |
| `capture_content` | `true` | Include prompts and answers on `model.call` spans. |
| `sample_ratio` | `1` | Fraction of runs exported. A run is kept or dropped whole. |
| `service_name` | `nitpick` | The `service.name` your backend groups traces under. |

## When the collector is down

Export runs in the background. A collector that is down, slow or returning errors
does not fail a review and does not change its exit status. Failures are logged as
`trace export failed; the review is unaffected` with the error's type only.

At exit nitpick waits up to five seconds for queued spans. An interrupted review
still flushes what it has.

## Where it applies

The exporter is attached across `review`, `fast-review`, `deep-review`,
`full-review`, `security`, `slop`, `improve`, `fix`, `autofix`, `respond`,
`reply`, `learn draft`, the MCP tools, and the engineering review.
