# Observability

nitpick can export a trace of each review run to an OpenTelemetry collector, to
Langfuse, or to an [Investigation](#investigation) server. A trace shows the run, the stages it went through, and every model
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

## Investigation

To send traces to an Investigation server, run three commands:

```sh
nitpick observability enable -url https://investigation.example.com -key-stdin
nitpick observability status
nitpick observability disable
```

`enable` reads the key from standard input, keeps it in the system keystore,
and writes the `observability` block of your user-level config file. It does
not touch the rest of the file. The key is never taken from an argument.
`status` shows whether tracing is on, the URL, the service name, the capture
setting, and which source supplies the key. It never prints the key. It exits
non-zero when tracing is on and no key is found. `disable` turns tracing off and
deletes the stored key.

If your nitpick server is set up to give out Investigation keys, you do not need
`enable`: `nitpick login` turns tracing on for you. The key the server returns is
kept in the system keystore, and the `observability` block is written to your
user-level config file. If you already send traces to another exporter, `login`
leaves that choice as it is and says so. If tracing cannot be turned on, you are
still signed in, and `login` prints the `enable` command to run by hand. Pass
`-no-observability` to `login` to skip this. See [server.md](server.md#turning-on-investigation-tracing)
for how an operator sets this up.

```yaml
observability:
  enabled: true
  exporter: investigation
  investigation:
    url: https://investigation.example.com   # spans go to <url>/v1/traces
    key_env: NITPICK_INVESTIGATION_KEY       # optional: tried first
    key_file: ~/.config/nitpick/inv.key      # optional: tried second
```

nitpick sends the key as `Authorization: Bearer <key>` and builds the path
itself. It looks for the key in this order: the variable named by `key_env`,
the file named by `key_file` (a regular file that only you can read), then the
keystore entry for the URL. Use `-key-env NAME` or `-key-file PATH` on `enable`
to name a variable or file instead of storing the key. Add `-no-content` to send
metadata only and `-service-name NAME` to change the `service.name`.

The URL must be https. Plain http is accepted only for a loopback address. A
repository's `.nitpick.yaml` cannot set this section.

If no key is found, the review still runs. nitpick logs one warning that names
the sources it tried and sends no traces. This differs from the `otlp` exporter,
where a named but unset `headers_env` stops the run at startup.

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
