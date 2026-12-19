# Access control and provisioning

Configure role-based authorization, runtime bindings, machine tokens, SCIM 2.0 user/group provisioning, and audit logging on [nitpick-server](server.md).

!!! warning "Beta"
    Role rules, bindings, and SCIM are in beta. Configuration keys and admin API routes may change before stabilization.

## Authorization model

Roles are recomputed on every authenticated request from three sources: static `roles` in the config file, dynamic database `bindings`, and SCIM directory membership (when enabled). Changes take effect immediately without waiting for re-login. If the database or directory cannot be read, sessions fail closed as signed out.

## Static role rules and hierarchy

Signing in grants no roles by default. Grant or deny roles explicitly in `nitpick-server.yaml`:

```yaml
roles:
  - { role: admin, provider: oidc, group: "platform-*" }
  - { role: read, provider: oidc, group: engineering }
  - { role: read, provider: oidc, user: "https://idp.example.com#2f1c", deny: true }

role_hierarchy:
  admin: [authoritative, insights, read]
```

| Field | Behavior |
|---|---|
| `role` | Role granted (or revoked when `deny: true`). Must be declared by an enabled component. |
| `provider` | `password`, `oidc`, `saml`, or `oauth2` (required). |
| `user` | Exact match against the provider's stable user identifier. |
| `group` | Glob match (`*` within a segment, `**` across `/`, `?` single char). Pure wildcards like `*` are rejected at startup. Wildcards are forbidden on `oauth2`. |
| `deny` | Always overrides allow rules and strips transitive hierarchy roles too. |

`role_hierarchy` expands granted roles transitively (cycles fail startup). Deny rules always win over allow rules.

## Admin API and dynamic bindings

Enable the `access` component alongside at least one config rule granting `admin`:

```yaml
components: [notary, access]
roles:
  - { role: admin, provider: oidc, group: platform }
```

All `/v1/admin/*` routes require an authenticated `admin` session (plus CSRF header on writes). Dynamic bindings layer on top of config rules; the server prevents creating a deny binding for `admin` or any role that includes `admin` through `role_hierarchy`, and refuses deleting your own `admin` grant.

| Route | Purpose |
|---|---|
| `GET /v1/admin/bindings` | List database role bindings |
| `POST /v1/admin/bindings` | Create binding (`provider`, `kind`, `selector`, `roles`, `deny`) |
| `DELETE /v1/admin/bindings/{id}` | Remove a binding |
| `GET /v1/admin/effective` | Preview effective roles for `provider`, `subject`, `group` (ignores SCIM status) |
| `GET /v1/admin/options` | Available providers and component roles |
| `GET /v1/admin/tokens` | List admin-provisioned machine tokens |
| `POST /v1/admin/tokens` | Mint a new machine token (returns `npt_...` secret once, `no-store`) |
| `DELETE /v1/admin/tokens/{id}` | Revoke a machine token immediately |
| `GET /v1/admin/users` | List local password accounts (both `users_file` and database-backed) |
| `PATCH /v1/admin/users/{id}` | Enable/disable or update email on a database-backed local account |
| `DELETE /v1/admin/users/{id}` | Delete a database-backed local account and its local user role bindings |
| `POST /v1/admin/users/{id}/revoke-sessions` | End all open sessions for a database-backed local account |
| `POST /v1/admin/users/{id}/reset` | Mint a single-use password reset link (`npr_...`, optional SMTP delivery) |
| `GET /v1/admin/invites` | List pending, accepted, and expired invites |
| `POST /v1/admin/invites` | Mint a single-use invite link (`npi_...`) with pre-assigned roles (optional SMTP delivery) |
| `DELETE /v1/admin/invites/{id}` | Revoke an invite |
| `GET /v1/admin/audit` | Query audit trail (`actor`, `action`, `limit` 1-200, `before`) |
| `GET /v1/admin/settings` | Read-only view of effective config and source (file / DB / default; redacts secrets) |
| `GET /v1/admin/system` | Build version, commit, Go runtime, uptime, DB engine, active components |

The hub UI exposes **Access**, **Users**, **Tokens**, and **Audit log** under **Administration** for users with `admin`.

## Machine tokens

Mint revocable CI/agent tokens without restarting the server (max 200 tokens; only SHA-256 hashes and last 4 characters are stored):

```bash
curl -X POST https://nitpick.example.com/v1/admin/tokens \
  -H "X-CSRF-Token: $CSRF" -H "Content-Type: application/json" --cookie "$SESSION" \
  -d '{"component": "insights", "name": "github-ci", "role": "write", "expires_in_days": 90}'
```

- `component`: `insights` (`write`, `read`) or `notary` (`authoritative`, `provisional`, `read`). Tokens are strictly scoped to their component.
- `expires_in_days`: `1` to `3650`, or omit for non-expiring.
- Revocation takes effect immediately across all replicas sharing the database. Startup tokens (`-token`, `-insights-token`, `-scim-token`) remain managed via flags/env and are not listed in the UI.

## SCIM

Enable SCIM 2.0 provisioning (RFC 7643/7644) for Okta, Entra ID, or Keycloak at `https://<host>/scim/v2`:

```yaml
components: [notary, scim]

auth:
  oidc:
    issuer: https://idp.example.com
    client_id: nitpick
    client_secret_file: /etc/nitpick/oidc-secret
    redirect_url: https://nitpick.example.com/auth/oidc/callback
    directory_claim: oid

scim:
  provider: oidc
  match: externalId
  require_provisioned: true
  base_url: https://nitpick.example.com
```

Supply at least one bearer token (minimum 32 characters, or pre-hashed `name:sha256:<hex>`) via `-scim-token` or `NITPICK_SCIM_TOKENS`.

### Supported SCIM surface

- **Resources**: `Users` and `Groups` (`POST`, `GET`, list, `PUT`, `PATCH`, `DELETE`), plus `ServiceProviderConfig`, `ResourceTypes`, `Schemas`.
- **Filters**: `eq`, `ne`, `co`, `sw`, `ew`, `pr` with `and`, `or`, `not`, parentheses over `id`, `userName`, `externalId`, `displayName`, `active`, `name.givenName`, `name.familyName`, `emails.value` (primary email only).
- **Pagination & limits**: `startIndex`/`count` up to 200; max body 4 MiB; max 10,000 members per group; max 1,000 PATCH ops; max 10 emails per user.
- **Not supported**: Bulk operations, sorting, ETags, passwords.

### Matching a person to a sign-in

Every SCIM-governed provider must supply an immutable identity attribute matching `scim.match` (`userName` case-insensitive or `externalId` exact):

| Provider | Config key | Allowed immutable keys (unless `scim.allow_mutable_key: true`) |
|---|---|---|
| `oidc` | `directory_claim` (required) | `sub`, `oid`, `id`, `uid`, `guid`, `objectid`, `object_id` |
| `oauth2` | `directory_field` (required) | `id`, `uid`, `guid`, `node_id` |
| `saml` | `directory_attribute` (defaults to NameID) | NameID or suffix `objectidentifier`, `objectguid`, `immutableid`, `persistentid`, `uid`, `guid`, `sub`, `oid`, `id` |

Mutable attributes (`email`, `mail`, `sAMAccountName`, usernames) are rejected by default for `oidc` and `oauth2` to prevent account takeover via rename. With SAML, omitting `directory_attribute` falls back to NameID without validating immutability, so configure a persistent NameID on the IdP or set `directory_attribute` to an immutable attribute. With Entra ID + OIDC, use `directory_claim: oid` and `match: externalId`.

### Group authority and deactivation

Control which group list feeds role rules via `scim.groups`:

- **`directory` (default)**: uses SCIM groups only (recommended; prevents self-created org name spoofing on GitHub/GitLab).
- **`provider`**: uses IdP login claims; SCIM governs activation only.
- **`both`**: union of SCIM and provider groups.

Deactivating (`active: false`), deleting, or renaming a user increments a monotonic revocation counter stored in the database, invalidating existing sessions immediately on the next request across all replicas without relying on clock sync. `require_provisioned: true` (default) blocks unprovisioned accounts from signing in through the governed provider.

## Audit trail

`audit_events` logs sign-ins, denied logins, session rejections, binding edits, token lifecycle events, and SCIM mutations (never secrets; control characters scrubbed; failed logins rate-limited to prevent log flooding). Default retention is 90 days (`audit.retention: 2160h`; `0` keeps indefinitely).

## Settings reference

| Setting | Source | Description |
|---|---|---|
| `components: [access]` | config | Enables `/v1/admin/*` and Administration UI pages |
| `components: [scim]` | config | Enables `/scim/v2` (requires `scim` block and token) |
| `scim.provider` | config | Governed provider: `oidc`, `saml`, or `oauth2` |
| `scim.match` | config | `userName` (default) or `externalId` |
| `scim.require_provisioned` | config | Require SCIM record to sign in (default `true`) |
| `scim.allow_mutable_key` | config | Permit non-immutable directory claim (default `false`) |
| `scim.groups` | config | `directory` (default), `provider`, or `both` |
| `scim.base_url` | config | Public base URL for SCIM resource locations |
| `role_hierarchy` | config | Transitive role inheritance map |
| `roles[].deny` | config | Explicit role revocation rule |
| `audit.retention` | config | Audit log retention duration (default `90d`) |
| `-scim-token` | flag / `NITPICK_SCIM_TOKENS` | `name:secret` or `name:sha256:<hex>` |
