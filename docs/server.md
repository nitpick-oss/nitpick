# Self-hosted server

`nitpick-server` hosts shared team services behind one listener and web hub (`/ui/`).

| Component | Role |
|---|---|
| `notary` | Replayable review response store ([Notary](notary.md)) |
| `insights` | Review analytics, hotspots, spend tracking, and `/mcp` ([Insights](insights.md)) |
| `access` / `scim` | RBAC bindings, machine tokens, SCIM 2.0 provisioning, and audit log ([Access & SSO](access.md)) |
| `device` | Browser-approved `nitpick login` CLI sign-in |
| `idp` | Built-in OIDC identity provider for companion apps |
| `gateway` | Centralized LLM proxy with encrypted provider keys and spend budgets |

Running without `-config` starts `notary` only without `/ui/` or `/auth/`.

```bash
nitpick-server -addr 127.0.0.1:8484 -database-url "$NITPICK_DATABASE_URL" \
  -token ci:authoritative:$CI_SECRET
```

## Database requirements

`nitpick-server` is stateless and requires Postgres or MySQL 8.0+ via `-database-url` or
`NITPICK_DATABASE_URL`.
MariaDB and MySQL 5.7 are rejected at startup.
All session state, replay guards, rate limits, records, reviews, bindings, and gateway
ledgers live in SQL so replicas stay consistent.

- Migrations run automatically under a startup lock (2-minute wait).
- Each replica opens up to **20 connections**; size database `max_connections`
  accordingly.
- MySQL tables use binary collation (`utf8mb4_0900_bin`) so user/group keys match
  case-sensitively like Postgres. Legacy loose-collation auth/SCIM tables must be
  converted (`ALTER TABLE <table> CONVERT TO CHARACTER SET utf8mb4 COLLATE
  utf8mb4_0900_bin;`, or temporarily bypass with `-allow-inexact-tables`).
- Import legacy file-backed notary/insights data with [`nitpick-server
  import`](notary.md#moving-records-from-a-data-directory).

## Enabling the hub and authentication

The server stays behind TLS because session cookies require `Secure` outside
`localhost`. Pass `-config server.yaml` or `NITPICK_SERVER_CONFIG`. Unknown keys fail
startup, and secrets are always loaded from `*_file` paths rather than inline strings.

```yaml
public_url: https://nitpick.example.com
components: [notary, insights, access, device]

session:
  idle: 30m
  absolute: 12h

auth:
  password:
    users_file: /etc/nitpick/users  # optional break-glass admin file
    database: true                  # enable database-backed local accounts and invites
  oauth2:
    preset: github
    client_id: Iv1.example
    client_secret_file: /etc/nitpick/github-client-secret
    redirect_url: https://nitpick.example.com/auth/oauth2/callback
  oidc:
    issuer: https://accounts.example.com
    client_id: nitpick
    client_secret_file: /etc/nitpick/oidc-secret
    redirect_url: https://nitpick.example.com/auth/oidc/callback
    groups_claim: groups
    directory_claim: sub
    label: Company SSO

# Optional outbound SMTP for emailing invite and password-reset links.
# Requires public_url so emailed links never trust the request Host header.
mail:
  host: smtp.example.com
  port: 587
  username: noreply@example.com
  password_file: /etc/nitpick/smtp-password
  from: "nitpick <noreply@example.com>"
  tls: starttls                     # starttls (default) | tls | none

roles:
  - { role: admin, provider: oidc, group: platform }
  - { role: insights, provider: oidc, group: engineering }
  - { role: authoritative, provider: password, user: alice }
```

### Supported sign-in providers

| Provider | Key settings | Security notes |
|---|---|---|
| **Password** | `users_file` (`user:$argon2id$...:g1,g2`), `database: true` | Generate file hashes via `printf %s "$PW" \| nitpick-server -hash-password`. Enable `database: true` for admin-managed accounts, single-use invites, self-service password changes (`POST /v1/me/password`, which revokes other sessions), and password resets while keeping `users_file` as break-glass admin. When `database: true`, `public_url`, and `mail:` SMTP are configured, `/auth/forgot-password` sends non-enumerating, rate-limited 1-hour reset links. Locks after 5 user / 20 IP failures in 15m (`auth.trust_forwarded_for: true` behind proxy). |
| **OIDC** | `issuer`, `client_id`, `client_secret_file`, `redirect_url`, `groups_claim`, `directory_claim` | Auth code + PKCE, nonce/state cookie binding. Fails closed if IdP omits groups due to overage (e.g., Entra ID). |
| **SAML 2.0** | `idp_metadata_file`, `entity_id`, `acs_url`, `key_file`, `cert_file`, `groups_attribute`, `directory_attribute` | SP metadata at `/auth/saml/metadata`; rejects IdP-initiated responses, XML signature wrapping, and assertion replay. |
| **OAuth 2.0** | `preset: github \| gitlab` (plus optional `base_url`), or explicit `auth_url`/`token_url`/`user_url`/`groups_url` | PKCE + HTTPS-only; immutable numeric subject (`github#<id>`); exact group matching only (no wildcards). |

### Inviting users and managing local accounts

Admins can invite users from **Users** under **Administration** (`/ui/admin/users`) or from the CLI:

```bash
nitpick-server invite -database-url "$NITPICK_DATABASE_URL" \
  -public-url https://nitpick.example.com -role insights -email teammate@example.com
```

- Single-use invite links (`/auth/invite/<token>`) store only a SHA-256 hash and expire after 7 days by default (1-90 days).
- Leave the invite username blank so invitees can either create a local password account (when `auth.password.database: true`) or click **Accept with GitHub / OIDC** to bind the pre-assigned roles to their SSO identity automatically. Set a username to lock the invite to a local password account.
- If `mail` and `public_url` are configured, the admin UI can email invite and password-reset links over SMTP in addition to showing a copyable link.
- Disabling, deleting, revoking sessions, or resetting the password of a database-backed local user invalidates active sessions on the next request across all replicas. Accounts defined in `users_file` stay read-only so operators cannot be locked out by database state.

Signing in alone grants no permissions; roles are recomputed on every request from
`roles`, dynamic `bindings`, and SCIM directory membership (see [Access &
SSO](access.md)).

### Sessions, security headers, and DB settings

- Sessions use 256-bit random tokens in `__Host-nitpick_session` (`HttpOnly`, `Secure`,
  `SameSite=Lax`), stored hashed in `server_state`.
- Cookie-authenticated writes require CSRF tokens (`X-CSRF-Token`) and same-origin
  verification.
- Strict CSP forbids inline scripts/styles and external origins; paths containing `//`,
  `.`, or `..` return `404`.
- Selected settings (`session.*`, `auth.trust_forwarded_for`, `auth.oidc.*`) can live in
  `server_settings` when omitted from YAML (YAML always wins). Database secret
  references must point inside `-secrets-dir` (`/etc/nitpick-secrets`) or
  `env:NITPICK_SECRET_*`.

## The notary pages

Users with `authoritative` can browse records in the hub or via `GET /v1/records`.
Supported query filters are `model`, `version`, `since`, `until`, `limit` (up to 200),
and `cursor`.
The record page is read-only and displays model metadata, completion state, clear
history, and cached answers.

## Insights and forge links

Enable `insights` to serve the analytics dashboard and `/mcp` (see
[Insights](insights.md)). Set `-forge-url` or `NITPICK_FORGE_URL` (default
`https://github.com`) so PR and line links open your GitHub or GitHub Enterprise
instance.

## CLI device login (`nitpick login`)

Enable `device` so developers authenticate laptops via browser approval (`nitpick login
-url https://np.example.com`) without manual token distribution:

```yaml
components: [notary, insights, access, device]
device:
  token_days: 90
```

Approved sessions mint scoped machine tokens (`insights:write`, `notary:provisional`,
plus `gateway:use` when `gateway` is enabled) visible and revocable on the **Tokens**
page. Grants expire in 10 minutes, redeem once, and rate-limit wrong codes across
replicas.

### Turning on Investigation tracing

Issue per-device Investigation ingest keys automatically during `nitpick login`:

```yaml
device:
  investigation:
    url: https://investigation.example.com
    issuer_key_file: /run/secrets/investigation-issuer-key   # mode 0600
```

`url` must be HTTPS (HTTP allowed on loopback only). `issuer_key_file` is re-read on
every sign-in for zero-downtime key rotation. If Investigation is unreachable, `nitpick
login` still completes the remaining tokens and logs the failure in the audit trail.

## Built-in OIDC Identity Provider (`idp`)

Enable `idp` to provide SSO (Authorization Code + PKCE S256, ES256 P-256 signing keys,
5-minute ID tokens) to companion services such as Investigation:

```yaml
components: [notary, insights, access, idp]
idp:
  issuer: https://nitpick.example.com
  key_files: [/etc/nitpick-secrets/idp.pem]
  email_domain: example.com
  clients:
    - id: investigation
      secret_hash: <sha256-hex-of-client-secret>
      redirect_uris: [https://nitpick.example.com/investigation/api/v1/auth/sso/default/callback]
      role: insights
      name: Investigation
      launch_url: https://nitpick.example.com/investigation/api/v1/auth/sso/default/start?return_to=/
```

Discovery is served at `/.well-known/openid-configuration` (`/ui/oauth/authorize`,
`/oauth/token`, `/oauth/jwks`, `/oauth/userinfo`). Clients with `launch_url` appear in
the hub sidebar for users holding `role`.

## Model gateway

Enable `gateway` (requires `access`) to centralize provider API keys, model pricing,
spend caps, and usage ledgers across teams without distributing raw provider keys to
developer laptops:

```yaml
components: [notary, insights, access, gateway]
gateway:
  master_key_file: /etc/nitpick-secrets/gateway-master-key
  previous_key_files: []
  observability:
    enabled: true
    endpoint: https://investigation.example.com
    headers_env: NITPICK_GATEWAY_TRACE_HEADERS
    capture_content: false
    sample_ratio: 1
    service_name: nitpick-gateway
```

### Key encryption and rotation

Generate a master key and store provider keys encrypted at rest with AES-256-GCM (bound
to each provider row):

```bash
nitpick-server gateway-keygen > /etc/nitpick-secrets/gateway-master-key
```

Rotate keys without downtime by placing the new key in `master_key_file`, moving the old
key to `previous_key_files`, restarting, and running (this re-seals both gateway provider
keys and notification webhook signing secrets):

```bash
nitpick-server rotate-gateway-key -config server.yaml
```

### Providers, pass-through models, and pricing

Administrators register providers, explicit model aliases, or `allow_all_models`
pass-through prefixes such as `openrouter:qwen/qwen3.8-27b`.
Supported provider kinds cover OpenAI, OpenRouter, DeepSeek, Groq, Together, Fireworks,
Mistral, Cerebras, Perplexity, Z.AI, Ollama, and custom OpenAI-compatible servers.
Public providers enforce HTTPS and reject private or loopback DNS resolution unless
marked private.

Every call must resolve a price so spend caps cannot be bypassed. Pass-through calls
check the SDK catalog first, then the live provider listing (cached 15 minutes), then
the provider `default_price`, then `ceiling_price`, and finally the best-effort SDK
estimate. Local hardware models may set an explicit price of `$0`.

### Spend budgets and strict request validation

Configure calendar UTC spend caps (`hour`, `day`, `week`, or `month`) at `server`,
`person`, or `default` scope.
Before forwarding a request, the gateway reserves worst-case cost from input bytes plus
the output ceiling.
Once upstream responds, the reservation settles to actual cost.
Exceeded caps return HTTP `402` (`budget_exceeded`) so SDK retry loops stop.

- Manage temporary limit raises and self-service requests (`nitpick gateway status` and
  `nitpick gateway request`) under **Model gateway** in the hub UI.
- Requests validate against an allow-list of OpenAI and OpenRouter fields. Unpriced
  remote URLs, duplicate JSON keys, and unapproved parameters are rejected before
  reaching upstream providers.
- CLI traffic streams with 15-second `: keepalive` SSE comments so reverse proxies do
  not drop long reasoning calls.

### Gateway API routes

| Route | Purpose |
|---|---|
| `POST /v1/gateway/chat/completions` | OpenAI-compatible chat completions (streamed or non-streamed) |
| `POST /v1/gateway/embeddings` | OpenAI-compatible embeddings |
| `GET /v1/gateway/models` | Callable models, prices, and pass-through prefixes |
| `GET /v1/gateway/standing` | Caller's current spend vs active budgets |
| `GET` / `POST /v1/gateway/requests` | Request or inspect temporary budget raises |
| `GET /v1/gateway/admin/usage` | Aggregated spend ledger by person, model, and day (never stores prompts) |

## GitHub Actions OIDC (keyless CI)

Accept short-lived GitHub Actions OIDC JWTs across **notary**, **insights**, and
**gateway** so repositories need zero static secrets. Configure OIDC either in
`server.yaml` under top-level `oidc:` or via `-oidc-audience` / `-oidc-allow`
flags (and Helm `oidc.*` values). Setting both is refused at startup so one
source cannot silently shadow the other.

```yaml
components: [notary, insights, access, gateway]
oidc:
  audience: np.example.com
  issuer: https://token.actions.githubusercontent.com   # optional default
  allow:
    - "notary:authoritative:repo:acme/app:ref:refs/heads/main"
    - "notary:provisional:repo:acme/app:*"
    - "insights:write:repo:acme/app:*"
    - "gateway:use:repo:acme/app:*"
```

### Rule syntax and component isolation

Each rule has the form `<component>:<role>:<subject-pattern>` (`*` matches any
run of characters including `/` and `:`). Rules are evaluated in order per
component, first match wins, and every refusal returns a uniform HTTP `401`:

| Rule syntax | Component | Roles |
|---|---|---|
| `notary:<role>:<pattern>` | Notary | `authoritative`, `provisional`, `read` |
| `<role>:<pattern>` (shorthand) | Notary only | `authoritative`, `provisional`, `read` |
| `insights:<role>:<pattern>` | Insights | `write`, `read` |
| `gateway:use:<pattern>` | Model gateway | `use` |

- **Strict isolation**: a rule grants access only to the component it names.
  Existing shorthand notary rules (`provisional:repo:acme/app:*`) never grant
  insights or gateway access.
- **Startup checks**: rules naming a component that is not enabled under
  `components` fail startup immediately.
- **Verification**: tokens must be RS256-signed by the issuer's JWKS (cached
  across all components with 1-minute unknown-`kid` throttling), carry a
  non-empty `sub` and unexpired `exp`, and match both `issuer` and `audience`.
- **Gateway spend tracking**: OIDC gateway callers are accounted and capped
  under `oidc:<sub...>` (clamped deterministically to 200 bytes for very long
  subjects), so `server`, `default`, and per-subject spend budgets apply
  automatically.
- **Immutable subjects**: check whether a repository signs with numeric IDs via
  `gh api repos/OWNER/REPO/actions/oidc/customization/sub` and write rules
  against the exact `sub` prefix it emits.

See [Zero-secret GitHub Actions OIDC](ci.md#zero-secret-github-actions-oidc-recommended)
for the matching workflow configuration.

## Building and deploying

- **Build with embedded UI**: `make server` (runs `make ui` with Node 24 then embeds
  `ui/dist` into `bin/nitpick-server`). Develop UI offline against typed fixtures via
  `cd ui && npm run mock`.
- **Docker Compose**: see `deploy/docker-compose.yml` (unprivileged image, read-only
  root FS, Postgres or MySQL 8.4).
- **Kubernetes Helm chart**: `oci://ghcr.io/nitpick-oss/charts/nitpick-server`:

```bash
kubectl create secret generic nitpick-server \
  --from-file=server.yaml --from-file=users
helm install nitpick oci://ghcr.io/nitpick-oss/charts/nitpick-server \
  --set 'tokens[0].name=ci' --set 'tokens[0].role=authoritative' --set 'tokens[0].hash=<64 hex>' \
  --set config.existingSecret=nitpick-server
```

Mount database-referenced secrets via `secretsExistingSecret` (`/etc/nitpick-secrets/`)
and SCIM hashes via `scimTokens` / `scimExistingSecret`. See [Notary Kubernetes
options](notary.md#kubernetes) for replica and database tuning.

## Outbound webhooks and notifications

When `access` is enabled, administrators can configure outbound HTTPS webhook targets
under `/admin/notifications` (`GET`/`POST`/`PUT`/`DELETE /v1/admin/notifications/targets`,
`POST /v1/admin/notifications/targets/{id}/test`, and `GET /v1/admin/notifications/deliveries`).

- **Formats**: `webhook` (structured JSON with `X-Nitpick-Event`, `X-Nitpick-Timestamp`, and optional HMAC-SHA256 `X-Nitpick-Signature-256`), `slack`, `discord`, and `teams`.
- **Events**: `review.high_risk`, `review.incomplete`, `review.critical_vulnerability`, and `gateway.spend_cap`, optionally scoped by `repo_filter` (`owner/repo` or `owner/*`).
- **Security**: destinations must use `https://` on public hosts; dial-time IP checks refuse loopback, private, link-local, and cloud metadata addresses, redirects are never followed, and optional signing secrets are sealed with the server's master key.

## Writing a custom component

Implement `server.Component` (name, URL prefixes, routes with required roles, pages,
health check) and optionally `server.RoleDeclarer` so invalid role names fail config
validation at startup.
