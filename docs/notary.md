# Notary

The notary component inside [nitpick-server](server.md) stores model responses for review runs so repeated reviews replay without paying the provider again, and interrupted runs resume only missing requests. `nitpick review`, `fast-review`, and `deep-review` speak to it natively.

## What a record stores

Each record is keyed by a length-prefixed SHA-256 hash of every input that shapes the review: CLI version, provider, model, system prompt, resolved policy, mode flags (`deep`, `fast`, skip-triage, instruction), and sorted diff batches. Changing any input changes the hash so unrelated reviews never collide.

Inside a record, individual model responses (batch reviews, triage, critique, and vote passes) are keyed by provider, model, and message content, not by endpoint URL or API key, so a CI record replays cleanly on a workstation.

- **Complete vs partial**: a record is marked complete only when every stage finishes cleanly. Partial runs leave partial records that resume on the next run. Truncated, empty, or malformed JSON responses are never stored.
- **Reasoning level**: stored with the record (outside the hash). Replays return the recorded level; partial records from a different reasoning level are not mixed with live calls.
- **Checkpoint precedence**: when a notary is active, it replaces the GitHub PR checkpoint so every request flows through one source of truth.

## Where records are kept

Records live in Postgres or MySQL via `-database-url` or `NITPICK_DATABASE_URL`:

```text
postgres://user:password@host:5432/nitpick?sslmode=require
mysql://user:password@host:3306/nitpick?tls=true
```

Migrations run automatically under a database lock on startup, allowing multi-replica rollouts. Row-level write locks prevent partial writes from overwriting complete records.

### Moving records from a data directory

If upgrading from a legacy file-backed `nitpick-notary` directory, stop the old server and import once (idempotent; newer DB records are never overwritten):

```bash
nitpick-server import -data-dir /var/lib/notary -database-url "$NITPICK_DATABASE_URL"
```

## Moving from nitpick-notary

`nitpick-server` replaces `nitpick-notary` with the same routes, roles, and record hashing backed by Postgres or MySQL:

| Before | Now |
|---|---|
| `nitpick-notary -addr ... -data ... -token ...` | `nitpick-server -addr ... -database-url ... -token ...` |
| `ghcr.io/nitpick-oss/nitpick-notary` | `ghcr.io/nitpick-oss/nitpick-server` |
| `oci://ghcr.io/nitpick-oss/charts/nitpick-notary` | `oci://ghcr.io/nitpick-oss/charts/nitpick-server` |

The old image and chart receive no new versions, and there is no pointer release under the old name.

## Authentication and roles

Start `nitpick-server` with static tokens (`-token name:role:secret` or `-token name:role:sha256:<hex>`, or whitespace-separated in `NITPICK_NOTARY_TOKENS`):

```bash
nitpick-server -addr 127.0.0.1:8484 -database-url "$NITPICK_DATABASE_URL" \
  -token ci:authoritative:$CI_SECRET \
  -token dev:provisional:$DEV_SECRET \
  -token viewer:read:$VIEW_SECRET
```

Hash secrets for deployment manifests so raw tokens never sit in YAML or Kubernetes Secrets:

```bash
printf %s "$SECRET" | nitpick-server -hash   # sha256:<64 hex>
```

| Role | Permissions |
|---|---|
| `authoritative` | Write trusted CI records, replace existing records, clear records (`-fresh`), and list `GET /v1/records`. |
| `provisional` | Write only when no complete record exists (never overwrites a complete record). Pass `-author-clear` to permit `-fresh`. |
| `read` | Replay existing records only. |

### GitHub Actions OIDC

Authenticate GitHub Actions runners without long-lived tokens (supports
component-scoped rules across `notary`, `insights`, and `gateway`, as well as
the shorthand notary-only syntax):

```bash
nitpick-server -oidc-audience np.example.com \
  -oidc-allow 'notary:authoritative:repo:acme/app:ref:refs/heads/main' \
  -oidc-allow 'notary:provisional:repo:acme/app:*'
```

You can also place the same configuration under top-level `oidc:` in
`server.yaml` or `oidc.*` in Helm `values.yaml`. Tokens must be RS256-signed by
`-oidc-issuer` (default GitHub Actions), match `-oidc-audience`, and match a
notary rule (first match wins). Check whether your repository uses immutable
numeric subject IDs (`repo:acme@1234/app@5678:...`) via:

```bash
gh api repos/acme/app/actions/oidc/customization/sub
```

See [GitHub Actions OIDC (keyless CI)](server.md#github-actions-oidc-keyless-ci)
and [Zero-secret GitHub Actions OIDC](ci.md#zero-secret-github-actions-oidc-recommended)
for full multi-component setup.

## Deploying

`GET /healthz` returns `ok` plus per-component status without authentication; use `nitpick-server -healthcheck` in distroless container probes.

### Docker

```bash
cd deploy
cp .env.example .env    # add token hashes and Postgres password
docker compose up -d --build
curl -s localhost:8484/healthz
```

Runs as an unprivileged user on a read-only root filesystem beside Postgres bound to loopback.

### Kubernetes

```bash
helm install nitpick oci://ghcr.io/nitpick-oss/charts/nitpick-server
```

Default values deploy `nitpick-server` with a bundled Postgres StatefulSet, auto-generated DB password (`<release>-nitpick-server-db`), and an initial notary token.

| Goal | Helm values |
|---|---|
| Scale horizontally | `replicaCount: 3` (each pod opens up to 20 DB connections) |
| Bundle MySQL | `database.bundled: mysql` |
| External database | `database.bundled: none` + `externalDatabase.url` or `externalDatabase.existingSecret` |
| Custom tokens / OIDC | `tokens`, `existingSecret`, or `oidc.*` |

Deleting the Helm release preserves the PVC and DB password secret so reinstalling under the same release name reattaches existing data. See [The notary pages](server.md#the-notary-pages) for hub UI browsing.

## Using the notary from the CLI

```bash
export NITPICK_NOTARY_TOKEN=...
nitpick review -base origin/main -notary https://notary.example.com
nitpick review -base origin/main -notary https://notary.example.com -fresh
```

- **`-fresh`**: archives the existing record to history (recording `-clear-by`) and re-runs live models.
- **`-notary-oidc-audience`**: fetches fresh GitHub OIDC tokens per request (requires `permissions: id-token: write`).
- **`-require-notary`**: labels runs `UNOFFICIAL` and suppresses GitHub publishing unless the notary stored the record (findings still print and `fail_on` still gates). Without `-require-notary`, notary outages log a warning and fall back to live review. After three consecutive write failures in one run, the client stops writing and marks the run unofficial.

## Verifying replay vs unrun reviews

`-format json` includes a `notary` object:

| Field | Meaning |
|---|---|
| `Mode` | `live`, `resumed`, `replayed`, or `unreachable` (empty when unconfigured). |
| `Replayed`, `Live`, `Recorded` | Counts of replayed calls, live model calls, and accepted notary writes. |
| `Complete` | Whether the stored record was complete at run end. |
| `Hash` | Record SHA-256 hash. |
| `Err` | Failure detail when unreachable or rejected. |

## Trust boundaries

Anyone holding an `authoritative` token controls what replays return, so restrict `authoritative` credentials to protected-branch CI jobs. A notary record caches model answers under role-based write control; it records who stored the responses rather than cryptographically proving a model produced them.
