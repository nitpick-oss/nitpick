# Insights

The insights component inside [nitpick-server](server.md) stores review reports over time, ranks hotspot files, tracks token and duration metrics, and serves analytics through the web UI, HTTP API, and MCP (`/mcp`). It stores reported review outputs only; it never reads source code or executes reviews.

## Enable insights

Add `insights` to `components` in `nitpick-server.yaml` and grant UI read access via `roles`:

```yaml
components: [notary, insights]
roles:
  - { role: insights, provider: oidc, group: engineering }
```

Start the server with write/read tokens (`-insights-token name:role:secret`, `name:role:sha256:<hex>`, or `NITPICK_INSIGHTS_TOKENS`), or mint tokens dynamically via the `access` admin UI:

```bash
nitpick-server -config nitpick-server.yaml -database-url "$NITPICK_DATABASE_URL" \
  -insights-token ci:write:$CI_SECRET \
  -insights-token agent:read:$AGENT_SECRET
```

| Token role | Permissions |
|---|---|
| `write` | Post reviews (`POST /v1/reviews`, MCP `submit_review`) and read analytics. |
| `read` | Read analytics and reviews only. |

Data lives in `insights_reviews`, `insights_findings`, and `insights_withheld` inside the server's Postgres or MySQL database (see [Where records are kept](notary.md#where-records-are-kept)). Every review is content-addressed so retries are idempotent.

## Reporting reviews

```bash
# With a static token:
export NITPICK_INSIGHTS_TOKEN=...
nitpick review -insights https://nitpick.example.com

# Or keyless in GitHub Actions (with permissions: id-token: write):
nitpick review -insights https://nitpick.example.com -insights-oidc-audience nitpick.example.com
```

To accept GitHub Actions OIDC tokens on `nitpick-server`, add
`insights:write:repo:OWNER/REPO:*` (or `insights:read:...`) to `oidc.allow` in
`server.yaml` or `-oidc-allow` (see
[GitHub Actions OIDC](server.md#github-actions-oidc-keyless-ci)).

Pass `-insights-repo owner/repo` when running outside GitHub Actions or without a PR context. Reporting runs after review publishing; upload errors log a warning without changing the CLI exit code.

Payload limits and sanitization:
- Max request body: 8 MiB; max 500 stored findings per review (truncation count is recorded).
- Finding titles and rationales are scrubbed for credential patterns before storage (repo, ref, commit, and paths are not scrubbed).
- Paths escaping the repository root and timestamps more than 5 minutes in the future are rejected (`400`).

### Incomplete runs and withheld findings

- **Incomplete runs**: when `complete` is `false`, `incomplete_reasons` lists up to 50 structured causes (`kind`: `unread`, `stage`, `practices`, `skipped`, `result`, or `unknown`). Incomplete runs are marked across the UI and never counted as clean passes.
- **Withheld drafts**: findings dropped by critique, validation, confidence floor, or `min_severity` are stored in `insights_withheld` and served via `GET /v1/reviews/{id}/withheld` (paginated with `np_page` / `np_page_size` in the UI).

## Hub UI pages

Available under `/ui/` with URL-synced sorting, search, and filters:

| Page | Purpose |
|---|---|
| **Overview** | Review/finding counts, period-over-period trends (`day`, `week`, `month`), severity and class charts, token/duration/scope totals. |
| **Repositories** | Per-repository review volume, error counts, and latest activity. |
| **Hotspots** | Files ranked by recency-weighted finding score and trend. |
| **Findings** | Filterable cross-repo findings table by file, class, severity, and search query. |
| **Reviews** | Per-run history showing completion state, findings, withheld drafts, and cost. |
| **Learnings** | Latest accepted repository learnings overlay reported by each repository. |
| **Packages** | Latest declared dependency snapshots per repository, filterable by ecosystem and search. |
| **Vulnerabilities** | Known package advisories ranked by severity across repositories. |
| **Rules** | Redacted effective `.nitpick.yaml` review policy summaries per repository. |
| **Relationships** | Cross-repository dependency graph derived from reported package manifests. |

### Hotspot scoring

Hotspots measure where reviews repeatedly report issues rather than deduplicated distinct bugs. Each finding adds a severity weight (`nit: 0.25`, `info: 0.5`, `warning: 1`, `error: 3`, `critical: 8`) with a 21-day half-life over the selected period. Trend (`up`, `down`, `flat`) compares the current window against the immediately preceding window.

## MCP endpoint (`/mcp`)

Connect coding agents over Streamable HTTP using an insights bearer token:

```json
{
  "mcpServers": {
    "nitpick-insights": {
      "type": "http",
      "url": "https://nitpick.example.com/mcp",
      "headers": { "Authorization": "Bearer ${NITPICK_INSIGHTS_TOKEN}" }
    }
  }
}
```

| Tool | Purpose | Token |
|---|---|---|
| `get_overview` | Period totals, usage metrics, and time series | `read` |
| `list_hotspots` | Cursor-paginated hotspot ranking with trend | `read` |
| `list_findings` | Cursor-paginated findings search | `read` |
| `get_review` | Complete single review with all findings | `read` |
| `submit_review` | Idempotently submit a review report | `write` |

Each MCP request is statelessly authenticated. Both `nitpick mcp` and `/mcp` advertise `io.modelcontextprotocol/skills` (`find-hotspots`, plus `report-review` for write tokens). Visit `/insights/mcp` in the hub UI for copyable client snippets.

## HTTP API

| Route | Role | Key parameters |
|---|---|---|
| `POST /v1/reviews` | `write` | JSON review report (`nitpick review -format json`) |
| `GET /v1/reviews` | `read` | `days` (1-365), `repo`, `complete`, `page`, `page_size`, `sort`, `order`, `q` |
| `GET /v1/reviews/{id}` | `read` | Review metadata and `findings_total` (read findings via `/findings` or MCP `get_review`) |
| `GET /v1/reviews/{id}/findings` | `read` | `severity`, `class`, `path`, `settled`, `q`, `page`, `page_size` (max 100), `sort`, `order` |
| `GET /v1/reviews/{id}/withheld` | `read` | `page`, `page_size`, `sort` (`severity`, `path`, `title`), `order`, `q` |
| `GET /v1/insights/overview` | `read` | `days`, `repo`, `bucket` (`day`, `week`, `month`); includes `usage`, `by_class`, `by_category` |
| `GET /v1/insights/hotspots` | `read` | `days`, `repo`, `trend` (`up`, `down`, `flat`), `min_severity`, pagination/sort |
| `GET /v1/insights/findings` | `read` | `days`, `repo`, `path` (file or `dir/`), `class`, `min_severity`, pagination/sort |
| `GET /v1/insights/repos` | `read` | `days`, pagination/sort |
| `GET /v1/insights/learnings` | `read` | `days`, `repo` (returns full entry list when filtering to one repo) |
| `GET /v1/insights/auto-learnings` | `read` | `repo`, `include_inactive` (`1` to include expired/revoked/retracted entries) |
| `POST /v1/insights/auto-learnings` | `write` | Upsert evaluated automatic learnings and retractions from `nitpick learn sync` |
| `POST /v1/insights/auto-learnings/{id}/revoke` | `admin` | Revoke an active automatic learning from the Hub UI or admin tooling |
| `GET /v1/insights/packages` | `read` | `repo`, `ecosystem`, `q`, `page`, `page_size` |
| `GET /v1/insights/vulnerabilities` | `read` | `repo`, `ecosystem`, `severity`, `q`, `page`, `page_size` |
| `POST /v1/insights/inventory` | `write` | Replace latest package and/or vulnerability snapshot for a repository |
| `GET /v1/insights/rules` | `read` | `repo`, `q` (redacted repository policy summaries) |
| `POST /v1/insights/policies` | `write` | Upsert redacted `.nitpick.yaml` policy summary for a repository |
| `GET /v1/insights/relationships` | `read` | `repo`, `q` (cross-repository dependency nodes and edges) |
| `POST /v1/insights/relationships` | `write` | Replace outbound dependency edges for a source repository |
| `GET /v1/insights/facets` | `read` | Active repositories and classes in the period |

All list endpoints return `{ "items": [...], "total": N, "page": P, "page_size": S, "pages": K }`. Unknown query parameters or sort fields return `400`.

### Usage, scope, and retention

- **Unreported vs zero**: `tokens`, `duration_ms`, and `scope` (`files`, `lines` added) remain unset (`Not recorded`) when not metered rather than reporting `0`. Overview responses include `token_reviews`, `duration_reviews`, and `scope_reviews` denominators alongside totals.
- **Retention**: reviews are retained indefinitely by default (a typical review is a few KB; 500 findings is ~1-2 MB). To prune older rows manually:

```sql
-- Standard ISO-8601 UTC cutoff (works on both Postgres and MySQL)
DELETE FROM insights_reviews WHERE created_at < '2026-01-01 00:00:00';
DELETE FROM insights_withheld WHERE review_id NOT IN (SELECT id FROM insights_reviews);
DELETE FROM insights_findings WHERE review_id NOT IN (SELECT id FROM insights_reviews);
```
