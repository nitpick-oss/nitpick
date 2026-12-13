# Insights: findings over time

The insights component of the [nitpick server](server.md) keeps the findings that
reviews report and answers where bugs concentrate. It shows a dashboard in the
hub, ranks files by how much and how recently they have produced findings, and
serves the same data to agents over MCP.

It holds what a review reported. It does not read your code and it does not run
reviews.

## Turn it on

```yaml
# nitpick-server.yaml
components: [notary, insights]
roles:
  - {role: insights, provider: oidc, group: engineering}
```

```sh
nitpick-server -config nitpick-server.yaml -database-url "$NITPICK_DATABASE_URL" \
  -insights-token ci:write:$CI_SECRET \
  -insights-token agent:read:$AGENT_SECRET
```

The server keeps reviews in its database (see [the notary](notary.md#where-records-are-kept)
for the URL), in the table `insights_reviews`. Any number of servers may share it.
Each review gets an id from its content, so a CI job that retries, or reaches a
different server, stores the review once. To bring in reviews from an earlier
file-backed server, run `nitpick-server import`. It prints how many it copied.

| Token role | May |
|---|---|
| `write` | post reviews and read |
| `read` | read |

A signed-in person needs the `insights` role, and a sign-in alone grants nothing: the
server refuses to start the component unless a token is configured or a role rule
grants `insights`. The role reads and never writes. Secrets
can also be given as `name:role:sha256:<hex>`, or in `NITPICK_INSIGHTS_TOKENS`.

## Send a review

```sh
export NITPICK_INSIGHTS_TOKEN=...
nitpick review -insights https://nitpick.example.com
```

`-insights-repo` names the repository when it cannot be read from the pull request
or `GITHUB_REPOSITORY`. The post happens after the review is published and printed.
If it fails, `nitpick` logs a warning and the exit status stays what the review
decided: a data point that did not arrive does not fail a build that passed.

The server accepts the report that `-format json` prints, with the repository, ref
and commit it ran against. The same review sent twice is kept once, with or without a time. Finding text is
scrubbed of credential-shaped strings before it is stored, a review keeps at most
500 findings (the page says how many were dropped), and a path that leaves the
repository is refused.

### Why a review did not finish

A report with `complete` false carries `incomplete_reasons`: one entry per cause, each
with a `kind` (`unread` for a file no batch read, `stage` for a stage that failed,
`practices` for incomplete practices evidence, `skipped` for a file a fast review left
unread, `result` when the run ended as an error
or a limit with every stage and file intact), a `name` and a short `detail`. The
runner's log prints the same list. The reasons are short kinds, not a provider's answer.

The server keeps them in the review's own body as `incomplete`, so `get_review` and the
review page show them. They are clipped, scrubbed of secrets and control characters, and
limited to 50 entries. A complete review keeps none. An incomplete review whose poster
sent none keeps one entry of kind `unknown`, so the page never shows "did not finish"
with no cause. A review kept before this has no list, and the page says its cause was
not recorded.

### Findings that were not posted

During a review the model raises findings, and later checks can drop some before they
are posted: an expert that refutes one, a repository check that cannot confirm it, a
filter below a confidence floor, or a check that agrees it is real but rates it below
the repository's minimum severity. The report lists each of them with the check that
dropped it and its reason, in `withheld`.

The server keeps all of them, in their own table, `insights_withheld`, apart from the
review. Every page that lists reviews reads the body of each review in its window, so
the findings are not in it, and only the review's page reads them, a page at a time.
A review carries two counts: `withheld`, how many were dropped, and `withheld_listed`,
how many have their details kept. A finding that cannot be read (an unknown severity,
or a path outside the repository) is counted and not kept, and does not cost the review.
A review kept before this has a count and no details, and the page says so.

`GET /v1/reviews/{id}/withheld` answers one page in the same envelope as the other
lists, with a finding's own fields, `by` (the check) and `reason`, and `revised` when the
check agreed it was real and rated it lower. It takes `page` and `page_size`, `sort`
(`severity`, the default and most severe first, `path` or `title`), `order`, and `q`,
which finds text in the path, the title or the check's name. A review that dropped
nothing is an empty page, and one that does not exist is a 404.

### The findings of one review

A review can hold up to 500 findings, so the page of one review does not carry them.
`GET /v1/reviews/{id}` answers the review with `findings_total`, how many it has, and no
list. `GET /v1/reviews/{id}/findings` answers one page of them in the same envelope as the
other lists, with `all`, how many the review has whatever the filters, and `classes`, the
classes of the whole review, so that choosing one does not empty the choices. A filter
that matched nothing has `total` 0 and `all` above it, which a review with no findings
does not.

It takes `page`, `page_size` (at most 100), `sort` (`severity`, the default and most
severe first, `path`, or `class`), `order`, and these filters, which combine:

- `severity`, one or more of `nit`, `info`, `warning`, `error`, `critical`, separated by commas.
- `class`, the class exactly.
- `path`, text the path holds, ignoring case.
- `settled`, `true` for findings a check settled and `false` for the rest. A finding that
  no check settled carries `unresolved`, the reason.
- `q`, at most 200 characters, a case-insensitive substring match over the path, the title
  and the rationale. It is `LIKE` with the pattern characters escaped, not the database's
  text search, because that has a different syntax and different results on Postgres and
  MySQL, and a review's 500 findings are few enough for a scan.

A value it does not know is a 400, and not ignored. Every sort ends in the order the
findings arrived in, so a finding does not move between pages. The rows are in
`insights_findings`, written with the review in one transaction. A review kept before
that table existed has its rows made from its body the first time its page is read.

The review's stored body still holds its findings and is the source of truth, as the
analytics read them there; the rows are a copy made for paging. `GET /v1/reviews/{id}` used
to return a `findings` array and no longer does: read `findings_total` and the route above,
or the MCP `get_review` tool, which still returns the whole review. A review kept before
`unresolved` existed has none, so every finding of it reads as settled. The page of what was
not posted keeps its page in `np_page` and `np_page_size`, since `page` is the findings'.

## Size and retention

There is no retention yet. Every review stays in the table. A request reads the
window it asks for and the window before it (for the change against the period).
`days` is at most 365. The cost of a page depends on the window, not on the whole
history.

A review with the maximum 500 findings is about 1 to 2 MB. A typical one is a few
kilobytes. If the database cannot be read, the page returns a 500 and says so. It
does not show an empty dashboard. A stored review that cannot be decoded fails the
read in the same way. To trim, delete the rows in `insights_reviews` that are older
than you want to keep. Then delete the findings that belonged to them:

```sql
DELETE FROM insights_withheld WHERE review_id NOT IN (SELECT id FROM insights_reviews);
DELETE FROM insights_findings WHERE review_id NOT IN (SELECT id FROM insights_reviews);
```

A write token may post up to 8 MiB per request and there is no rate limit. Give
write tokens only to CI jobs you trust. A review dated more than five minutes
ahead of the server's clock is refused with 400, since no page would show it. If
the database cannot take a post, the post fails with 500 and nothing is kept.

Text in a finding (title and rationale) is scrubbed of credential-shaped strings.
Repository, ref, commit, path and result are not, so do not put a secret there.

## The pages

The web app is at `/ui/`. Every table in it pages, sorts, searches and filters, and
the choices are in the address, so a reload or a shared link shows the same rows.

| Page | Question it answers |
|---|---|
| Overview | How many reviews and findings, up or down against the period before, by day, week or month, severity and class |
| Repositories | Which repositories are being reviewed, and which have the most findings |
| Hotspots | Which files keep producing findings, and whether that is getting worse |
| Findings | The findings themselves, searched and filtered by file, class and severity |
| Reviews | Each run, and whether it finished |
| Learnings | What each repository's accepted learnings were in its newest review that reported them, and which a run applied |

A review that did not finish is marked everywhere it appears. Its zero findings are
not a clean result, and the overview counts those reviews apart.

### How a hotspot is scored

A hotspot counts findings per review, not distinct defects. A pull request that is
pushed to five times and still has the same finding counts it five times. A file
that is reviewed often therefore ranks above an equally buggy file that is
reviewed rarely, and findings on a pull request that was fixed before merge still
count. Read the rank as "where reviews keep reporting", which tracks where bugs
are but is not a count of them.

Each finding adds a weight by severity: nit 0.25, info 0.5, warning 1, error 3,
critical 8. The weight halves for every 21 days since the review reported it. A
file's score is the sum. A file with many old findings therefore ranks below one
with a few recent severe ones. Only findings inside the period count.

Trend compares a file's findings in the period with the period before it:
up, down or the same. A file with no findings in the period is not listed.

## MCP

The server speaks MCP over streamable HTTP at `/mcp`, with the same bearer tokens:

```json
{ "mcpServers": { "nitpick-insights": {
    "type": "http", "url": "https://nitpick.example.com/mcp",
    "headers": { "Authorization": "Bearer ${NITPICK_INSIGHTS_TOKEN}" } } } }
```

| Tool | Does | Token |
|---|---|---|
| `get_overview` | Counts and the daily series for a period | read |
| `list_hotspots` | Files ranked by score, with trend | read |
| `list_findings` | Findings by file, class and severity, with the number that matched | read |
| `get_review` | One review with its findings | read |
| `submit_review` | Report a review that ran | write |

A read token is not offered `submit_review`. Each request is authenticated on its
own and the server keeps no MCP session, so what a caller may do never depends on
an earlier request.

Every tool has a title and annotations. The four read tools are marked
`readOnlyHint` and closed-world, so a host can run them without asking;
`submit_review` is marked idempotent (the same review sent twice is kept once)
and not destructive. Each tool publishes an `outputSchema` and returns the same
object as `structuredContent` and as JSON text, so a client may read either.
`list_findings` and `list_hotspots` return `total` and, when more rows remain,
`next_cursor`; pass it back as `cursor` for the next page. Cursors pin the walk
to the first page's timestamp so results do not shift mid-walk. A cursor the
server did not issue is refused in the result, with what to pass instead. A tool
error comes back as a result with `isError` set, so the model reads it and can
retry.

Both MCP servers (`nitpick mcp` and `/mcp`) advertise the Skills extension
(`io.modelcontextprotocol/skills`), answer `skills/list` and `skills/get` with
SHA-256 digests, and expose each skill file as a `skill://` resource. On the
hub, a read token sees only `find-hotspots`; a write token sees both
`find-hotspots` and `report-review`. The **MCP** page in the hub UI
(`/insights/mcp`) lists the endpoint, copyable client configuration snippets,
tools and skills.

## HTTP

| Route | Token |
|---|---|
| `POST /v1/reviews` | write |
| `GET /v1/reviews`, `GET /v1/reviews/{id}` | read |
| `GET /v1/insights/overview`, `/hotspots`, `/findings`, `/repos`, `/facets`, `/mcp` | read |

The read routes take `days` (1 to 365, default 30) and `repo`. A bad value is a
400, not a default.

`/v1/insights/overview` also takes `bucket`: `day` (the default), `week` or `month`.
The answer's `series` then has one point per day, per week from Monday or per
calendar month, in UTC, and the answer says which in `bucket`. A point carries the
first day it covers (`day`), the last (`through`) and how many days that is
(`days`). A week or month cut short by the edge of the period has fewer days than a
whole one, so a short bar at either end is not a quiet week. The totals of a weekly
or monthly series equal the totals of the daily one, because it is folded from it.
Any other `bucket` is a 400.

### What a review cost

A review posted with `-format json` carries `elapsed_ms` (how long the pipeline ran)
and, in `usage`, the tokens of each model call. The hub keeps two numbers from them:
`tokens`, the prompt and completion tokens over every call, and `duration_ms`.
Each is unset when the poster did not report it, and unset is not zero. Tokens are
kept only when the report says every call was metered, because a sum over some of
the calls is a lower bound and would read as the review's own. A review stored
before these were kept, a poster that predates them, a run with no meter and a run
that failed before the pipeline started all leave them unset. A review that made no
model call used zero tokens, and that is kept as a zero.
A review sent again is the same review, so it keeps the usage it was first stored with and
the second post's numbers are dropped.

The overview answer carries `usage` with the totals and how many reviews each one
covers: `token_reviews` and `tokens`, `duration_reviews` and `duration_ms`. Each
point of the series carries `tokens` and `token_reviews` the same way. The page
divides `duration_ms` by `duration_reviews` for the average review time and says
"From 3 of 40 reviews" when a figure covers fewer reviews than the period has. When
no review reported, it says "Not recorded" and shows no number.

### What a review took in

A report also carries `scope`: how many files with text were in the diff the run took
and how many lines were added to them. That is the diff after incremental narrowing and
before anything is skipped, windowed or fails to read, so a file the run could not read
still counts. A push that moved no file has a scope of zero files and zero lines, and
that is kept as a zero. A run that failed after narrowing keeps its scope, so the totals
include reviews that errored, as the token totals do. The totals measure the work the
pipeline was handed, not the size of the pull requests: with incremental review on, a
small re-review adds little. A
report with no `scope` (a poster that predates it, or a run that failed before it
narrowed the change) leaves the review's scope unset and not zero. The overview answer
carries `scope_reviews`, `files` and `lines` in `usage`, and each point of the series
carries `lines` and `scope_reviews`, read the way the token fields are. Removed lines,
context lines and binary files are not counted. Comments per pull request are not a
separate figure: the findings each review reported are already in the record, which
counts withheld and truncated ones apart from the ones posted.

### Findings by class and by category

The overview answer counts the period's findings in `by_class` and `by_category`, each a
list of `{label, n}` with the most frequent first and ties in label order. The class is
the closed taxonomy the filter uses. The category is free text the model chose, such as
`correctness` or `security`, so its labels vary between models and runs. A finding with no
category is counted under the empty label, and the page shows it as uncategorised. A
window with no findings answers `[]`, and a server that predates the field sends no
`by_category`, which the page reads as no breakdown and not as no findings.

### What a repository's learnings were

A report carries `learnings`: the state of the repository's accepted learnings for the run
(`state`, `revision`, `digest`), how many applied to the change and how many reached the
prompt, and the entries the overlay held. Each entry is named by id, title, the classes,
languages and paths it covers, its classification, source URL, approver and content hash.
The body is not sent: it stays in the repository, the prompt's only source. A report names at
most 100 entries and `total` says how many the overlay held, so a long overlay is not read as a
short one.

`GET /v1/insights/learnings` lists, for each repository with a review in the period that
reported its overlay, the overlay of the newest such review, with the same paging, search and
`repo` filter as the other lists. A row has the counts and `listed`, which says whether the
report named its entries. The entries are in a row only when one repository is asked for with
`repo`, so a list of every repository stays small. A repository whose reviews reported none is
absent. That is not
the same as an overlay of no entries: a run with learnings off reports no overlay, a run whose
overlay holds nothing reports `entries: []`, and a report from a reviewer that predates the list
has no `entries`, which the hub keeps as no list.
Every text field is stripped of control and direction characters and has secrets redacted, and
`source_url` is kept only when it is an absolute `http` or `https` address with no credentials.
The approver is what the poster wrote, so it is a label for a page and not a record to trust. This is what the run used and not a store the
reviewer reads: the repository's file is still the source.

Every list route (`/v1/reviews`, `/hotspots`, `/findings`, `/repos`) pages, sorts
and searches the same way and answers in one envelope:

```json
{ "items": [], "total": 134, "page": 1, "page_size": 20, "pages": 7 }
```

| Parameter | Meaning |
|---|---|
| `page` | A whole number from 1. A page past the end is empty, with the true `total`. |
| `page_size` | 1 to 100, default 20. |
| `sort`, `order` | A field the route allows, and `asc` or `desc`. A field it does not allow is a 400. |
| `q` | Text to find, ignoring case, in the fields the route searches. At most 200 characters. |

Each route also has its own filters and sort fields:

| Route | Sort by | Filters |
|---|---|---|
| `/v1/reviews` | `at`, `repo`, `findings`, `errors`, `result` | `complete` (`true` or `false`) |
| `/v1/insights/hotspots` | `score`, `findings`, `path`, `repo`, `delta`, `worst`, `last` | `trend` (`up`, `down`, `flat`), `min_severity` |
| `/v1/insights/findings` | `at`, `severity`, `path`, `repo`, `class`, `title` | `path` (a file, or a directory ending in `/`), `class`, `min_severity` |
| `/v1/insights/repos` | `repo`, `reviews`, `findings`, `errors`, `last` | none |
| `/v1/insights/learnings` | `repo`, `at`, `entries` | `repo` (also returns that repository's entries) |

`/v1/insights/facets` lists the repositories and classes that exist in the
period, so a filter menu offers only values that match something.

## What this does not have

The hub's dashboard follows [Mira](https://github.com/miracodeai/mira)'s
(Apache 2.0): totals with a period toggle, charts, a repository list and a review
history. Mira's other pages depend on features nitpick does not have, and they are
not here.

| Mira | Here |
|---|---|
| Dashboard | Overview |
| Repositories | Repositories |
| Review history and timeline | Reviews, Review |
| Contributor analytics | not here: findings are not attributed to people |
| Packages, Vulnerabilities | not here: `nitpick security` reports these per run |
| Relationships, blast radius | not here |
| Rules | not here: the effective policy can hold addresses and names that should not be posted, so it needs its own review |
| Learnings | here, as what each run used: the repository's file is still the source |
| Users, Settings, model choice | configuration is a file, and sign-in is the server's |
| (none) | Hotspots, over time: findings per file, ranked, with trend |
