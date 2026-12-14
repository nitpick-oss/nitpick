# The nitpick server

`nitpick-server` hosts nitpick's hosted components behind one listener, one
sign-in and one web interface, the hub. The [notary](notary.md) is the first
component. A later one adds its own routes, storage and pages, and gets
authentication, sessions, roles and the interface shell from the server instead of
building them again.

The server owns what is shared: the listener and its limits, sign-in, sessions,
the mapping from a person to roles, CSRF protection, security headers, `/healthz`
and the UI shell. A component owns its routes, its storage and its pages.

Run with no configuration file, the server is the notary and nothing else: the same
routes and flags as the notary command it replaced, with no sign-in and no
UI.

```sh
nitpick-server -addr 127.0.0.1:8484 -database-url "$NITPICK_DATABASE_URL" \
  -token ci:authoritative:$CI_SECRET
```

## The database

The server keeps all of its state in a Postgres or MySQL database. It does not start
without one. Give it a `postgres://` or `mysql://` URL with `-database-url` or
`NITPICK_DATABASE_URL`. It writes nothing to disk.

At start-up the server creates and updates its own tables. It takes a lock first,
so several servers can start together against one database. A server that has to
wait for the lock waits up to two minutes. CI runs the tests against real Postgres
and MySQL servers.

What is in it:

| Table | Holds | Used by |
|---|---|---|
| `notary_records`, `notary_history` | records, and what a clear or a repair took out | the [notary](notary.md) |
| `insights_reviews` | reviews | [insights](insights.md) |
| `access_bindings`, `audit_events`, `machine_tokens` | role bindings an administrator manages, the audit trail, and the machine tokens an administrator made (as hashes) | [access](access.md) |
| `scim_users`, `scim_groups`, `scim_members`, `scim_revocations` | the people and groups a provisioning feed manages, and how many times each person's sessions were ended | [SCIM](access.md#scim) |
| `server_settings` | settings kept in the database | [settings](#settings-in-the-database) |
| `server_state` | sessions, sign-in in progress, the SAML replay guard, the sign-in limits, the CSRF key | the server |

No server keeps any of this in memory, so the servers agree with each other. A
person who signs in on one server is signed in on all of them. A sign-in can start
on one server and finish on another. A SAML assertion that is replayed against a
second server is refused. The sign-in limits count attempts across all servers.

If a server cannot reach the database, it refuses the request and logs the error.

Each server opens up to 20 connections. Set the database's connection limit above
20 times the number of servers.

MySQL must be 8.0 or newer. MariaDB is not supported, and the server refuses to
start against it or against MySQL 5.7. A deployment that ran on either must move to
MySQL 8 or Postgres before it upgrades. New tables compare strings exactly, as
Postgres does: "Ana", "ana" and "ana " are three different keys. Tables that an
earlier release made keep the collation they were made with. A table counts as loose
when its default collation is, and also when any one string column has a loose
collation of its own. The server refuses to
start when a table that role bindings or SCIM look people up in is one of them, because
"Ana" and "ana" would be the same person there. It names the table and the statement
that converts it:

```sql
ALTER TABLE scim_users CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin;
```

Run it for each table named, with the servers stopped. To start first and convert
later, pass `-allow-inexact-tables`: the server then logs a warning on every start
instead of refusing. Other tables with a loose collation only produce the warning.

To move from the file-backed server this one replaced, copy its data directory in
once: [`nitpick-server import`](notary.md#moving-records-from-a-data-directory).
Sessions are not copied: everyone signs in again.

## Turning on the hub

The hub is off until you configure a way to sign in. Pass a configuration file with
`-config`, or set `NITPICK_SERVER_CONFIG` (which suits a container):

```yaml
components: [notary]            # the default

session:
  idle: 30m                     # the defaults
  absolute: 12h

auth:
  password:
    users_file: /etc/nitpick/users

roles:
  - {role: authoritative, provider: password, user: alice}
```

With no provider configured, `/ui/` and `/auth/` answer 404. The file is read
strictly: a key the server does not know is an error, because a typo in a security
setting that was ignored would be the setting off. Every provider is built at
start-up, so one that cannot work stops the process instead of failing for the
first person who tries it. Secrets are read from files named in the configuration,
never written in it.

The server must sit behind TLS. Its cookies are `Secure`, so a browser sends them
only over HTTPS (and to `localhost`).

### Building the UI

The UI is a React app under `ui/`, built with Vite, Tailwind CSS and shadcn/ui, and
embedded in the binary. `make ui` installs its dependencies from the lockfile,
builds it, and copies the result into the directory the server embeds, each file
under a name that carries a hash of its content. `make server` does that and then
builds the binary. The release image does the same.

A plain `go build` skips it. The server it produces starts and serves its
components, and the UI pages say that the UI was not built. Node 24 is needed only
to build; the binary has no Node dependency.

### Working on the UI

`npm run mock`, run in `ui/`, starts the UI on sample data with no server and no
database. It signs in as an administrator with every role and answers each route the
pages call, from `ui/dev/routes.ts`. Open the address it prints, which ends in
`/ui/`. A page you edit reloads at once. A binding you add on the Access page lasts
until the mock stops.

The sample data is typed against `ui/src/lib/types.ts`, so a renamed field fails
`npm run typecheck`. A test in `ui/dev/routes.test.ts` fails if a page calls a route
the mock does not answer, or checks a role or component its session lacks. The mock
runs under `vite` only.
Nothing in `ui/dev/` is part of `npm run build` or of the binary.

The server sends a strict Content-Security-Policy: scripts, styles, fonts and
images come from the server itself, and nothing is inline. The build checks its
own output against that and fails on a `data:` URL or a file from another origin.

## Signing in

Four providers sit behind one interface, so the server does not hard-code a
vendor. Configure any of them together. None of them grants a role: that is the
role rules' job, below.

### Password

```yaml
auth:
  password:
    users_file: /etc/nitpick/users
```

The server creates no accounts and stores no credentials. You supply a users file,
one account per line, `name:hash`, optionally followed by `:group,group`:

```
alice:$argon2id$v=19$m=65536,t=3,p=4$…$…:ops
```

Make a hash with the server, from standard input so the password is not in the
process list:

```sh
printf %s "$PASSWORD" | nitpick-server -hash-password
```

Only argon2id is accepted. A line holding a plain password, or any other scheme, is
refused at start-up, and the error names the line and not its text. Account names
are not case-sensitive. The server warns if the file is readable by every account
on the machine; it holds hashes, but there is no reason to share it.

Sign-in is limited. Five failed attempts in 15 minutes lock the account for 15
minutes, and twenty from one address lock that address, so one account guessed at
from many addresses and many accounts guessed at from one are both stopped. A locked
account is refused before the password is hashed, and a correct password does not
lift a lock. Every refusal reads the same, whether the account does not exist, the
password is wrong or the account is locked, and an account that does not exist costs
the same time to refuse as one that does. The address is the connection's, unless
`auth.trust_forwarded_for: true`, which reads the last `X-Forwarded-For` entry and
is for a deployment behind a proxy that sets it. The limits are counted in the database, so they hold across
servers and a restart.

### OpenID Connect

```yaml
auth:
  oidc:
    issuer: https://accounts.example.com
    client_id: nitpick
    client_secret_file: /etc/nitpick/oidc-secret
    redirect_url: https://nitpick.example.com/auth/oidc/callback
    groups_claim: groups          # the default
    directory_claim: sub          # for SCIM: a name that never changes, see below
    label: Example SSO
```

This is the authorization code flow with PKCE. The provider is discovered at
start-up. The `state`, the nonce and the PKCE verifier are kept on the server, and a
sign-in is tied to the browser that began it by a cookie, so a sign-in someone else
started cannot be finished in your browser. A `state` is good for one answer. The ID
token must be signed by the provider's published key, name the issuer and this
client as audience, be unexpired and carry the nonce. A person's identity is the
issuer and the `sub`, so the same `sub` from two providers is two people. What the
person is told on a failure does not carry the reason, which goes to the log.

`directory_claim` names the ID token claim that holds the name a [SCIM
directory](access.md#matching-a-person-to-a-sign-in) knows the person by. It is
only for SCIM. It does not change who the person is. If the provider leaves the
groups out of the token because there are too many (Entra ID does this), the
sign-in is refused, since a rule that denies by group would not apply.

### SAML 2.0

```yaml
auth:
  saml:
    idp_metadata_file: /etc/nitpick/idp.xml
    entity_id: https://nitpick.example.com/auth/saml/metadata
    acs_url: https://nitpick.example.com/auth/saml/acs
    key_file: /etc/nitpick/sp.key
    cert_file: /etc/nitpick/sp.crt
    groups_attribute: groups      # the default
    directory_attribute: ""       # for SCIM; empty is the NameID
```

The provider's metadata comes from a file you give, so the certificate its
assertions are signed with is the one you chose and not one the network supplied.
Give the provider the server's metadata from `/auth/saml/metadata`. Requests go by
the redirect binding and answers come back by POST to `/auth/saml/acs`.

A response is accepted only if all of this holds, and each refusal has its own test:

- it answers a request this server made. Responses the provider started on its own
  are refused;
- an XML signature by the certificate in the metadata covers the assertion, or the
  response that holds it, and the element the server reads is the element the
  signature covers. An unsigned response, a response changed after signing, and a
  signature wrapped around a forged assertion (four arrangements are tried) are all
  refused;
- the audience is this server, the destination and recipient are the ACS URL, the
  issuer is the provider, the status is success and the assertion is within its
  validity window;
- the assertion's ID has not signed anyone in before. A genuine assertion is good
  once, and the server remembers the IDs it has accepted until they would have
  expired anyway;
- the answer arrives in the browser that began the sign-in. That browser's cookie
  is `SameSite=None`, because the answer is a cross-site POST that a `Lax` cookie
  would not accompany, and it holds only a random value.

### OAuth 2.0

For a provider that is not OpenID Connect, such as GitHub. A preset fills in the
endpoints:

```yaml
auth:
  oauth2:
    preset: github
    client_id: Iv1.abc123
    client_secret_file: /etc/nitpick/github-secret
    redirect_url: https://nitpick.example.com/auth/oauth2/callback
```

`preset` is `github` or `gitlab`. For GitHub Enterprise Server or a GitLab of your
own, add `base_url`. For any other provider, leave `preset` out and give
`auth_url`, `token_url` and `user_url`, and optionally `groups_url`,
`subject_field`, `name_field`, `directory_field` and `group_field`. A `groups_url` that
returns objects needs `group_field` to say which field holds each name. If the list
holds objects and none has that field, the sign-in is refused, since every person would
otherwise be read as having no groups. One object without the field among others that
have it is skipped.

This is the authorization code flow with PKCE, with the same `state` and browser
binding as OpenID Connect. After the code exchange the server asks the provider's
user API who the person is.

- Every endpoint must be an `https` URL. The server refuses to start otherwise.
- The subject is `github#<numeric id>`, not the login. A person can rename their
  login and another person can then take the old one. The id does not change. A role
  rule with `user:` needs the id. A rule with `group:` does not.
- The groups for GitHub are the organisations the person belongs to (`acme`) and
  their teams (`acme/platform`). A role rule for this provider must name a group
  exactly: anyone can create an organisation, so a wildcard would match a name a
  stranger registers. An organisation that restricts third-party apps
  does not show up until its owners approve this one. For GitLab they are the groups
  the person is a member of, by full path. Use `read_api` for GitLab groups, or use
  GitLab's OpenID Connect provider and its `groups` claim.
- If the groups cannot be read, the sign-in fails. The person is not signed in with
  fewer groups than they have. A person whose list is longer than this server reads
  (ten pages of 100) is refused for the same reason: the list was cut off. So is a
  person who has a group whose name is over 255 characters, since that group cannot be
  kept and a rule that denies by it would not apply.
- `directory_field` names the field a [SCIM directory](access.md#matching-a-person-to-a-sign-in)
  knows the person by. It has no default, and a login or an email is refused
  unless you accept the risk.
- The access token is not stored. The server refuses a redirect from the user API,
  since the token would go with it.

## Settings in the database

A setting can come from the configuration file, from the database, or be a default.
The file wins, key by key: a key the file names cannot be changed from the database,
and a key it leaves out is the database's to set. A deployment that must hold a
setting fixed puts it in the file. One that wants to change settings while it runs
leaves them out. A file that says `trust_forwarded_for: false` holds it off over a
database that says `true`; a file that does not mention it does not.

At start-up the server reads every setting from the database, settles each against the
file, and logs by name, never by value, each setting the file hides and each setting
in the database that this version does not know (a newer server may have written it).
It reads them once: a change takes effect when a server starts.

These settings are stored today. The file's own keys of the same names set them.

| Setting | Kind | File key | Default |
|---|---|---|---|
| `session.idle`, `session.absolute` | duration | `session.idle`, `session.absolute` | `30m`, `12h` |
| `auth.trust_forwarded_for` | bool | `auth.trust_forwarded_for` | `false` |
| `auth.oidc.issuer`, `redirect_url` | URL | same, under `auth.oidc` | none |
| `auth.oidc.client_id`, `groups_claim`, `directory_claim`, `label` | text | same | none, `groups`, none, none |
| `auth.oidc.scopes` | list | `auth.oidc.scopes` | `openid`, `profile`, `email` |
| `auth.oidc.client_secret` | secret reference | `auth.oidc.client_secret_file` | none |

A value that fails its kind (a URL that is not a URL, a duration that does not parse,
a pasted secret) is refused when it is written and again when it is read, whichever
layer holds it, even a database value the file hides, since the file may later be
changed. A server with such a row does not start, and names the setting. That is
separate from a value that is well formed and does not work, which is the next
section.

### Secrets

The database never holds a secret. A setting that needs one holds a reference to
where it is: `file:/absolute/path` or `env:NAME`. A secret pasted into the field is
refused, and the refusal does not repeat it. The reference is followed each time it
is needed, so rotating the file takes effect without a change to the database. An
empty or missing secret is an error and not an empty secret.

Where a reference may point depends on who wrote it. One in the configuration file is
the operator's and is not bounded. One in the database is chosen by whoever can write
settings, and the server sends what it reads to an issuer that same person names, so
it is bounded: a file inside `-secrets-dir` (default `/etc/nitpick-secrets`), or a
variable starting `NITPICK_SECRET_`. A database reference to the users file, the SAML
key, a service account token or `NITPICK_DATABASE_URL` is refused. With no secrets
directory configured, the database can name no file.

### What stays in the file

SAML, OAuth 2.0, the password provider, the role rules and the role hierarchy, SCIM
and the audit retention are read from the file alone. They are wiring, such as the
URLs a secret is sent to, and a change to one deserves a deploy. A key the table
above does not list is not a setting.

SCIM is checked against the file. The directory key must be one known to stay the
same for a person, and the file's value always wins over the database's, so the file
is where that can be checked. A provider that only the database sets up cannot be the
one a feed governs, and the server refuses to start if `scim.provider` names one.

### A sign-in method set up in the database

OpenID Connect may be set up wholly in the database. If the file names an `oidc`
section, the provider is strict as always: one that cannot be built stops the server.
If only the database sets it up, a provider that is well formed and cannot be built (an
issuer that is wrong or down, a missing secret file) is skipped and logged as an
error, because a server that refused to start could not be fixed from the UI that
would fix it, and would take the notary down with it. A malformed value still stops
the server, as above. A role rule may name a provider only the database sets up.

## Roles

A sign-in grants nothing by itself. Roles come from rules, and a person holds the
roles the rules give them, or none:

```yaml
roles:
  - {role: authoritative, provider: oidc, group: nitpick-admins}
  - {role: read, provider: password, user: alice}
  - {role: read, provider: oidc, group: eng-*}
  - {role: read, provider: oidc, user: "https://idp.example.com#2f1c", deny: true}
```

A rule names its `provider` and selects by exactly one of `user` (the provider's
stable name for them) and `group` (a group the provider reported, where `*` matches
a run within one segment and `**` a run across `/`). The provider is required: a rule without one would match the
same user or group on every sign-in provider. A `deny` rule takes the role away and
beats every grant. A rule with no provider, with neither or both selectors, with a
group of only wildcards, or naming a provider that is not configured, is refused at
start-up. So is a role that no enabled component declares: a typo such as
`authorative` would otherwise be the permission quietly not given, and the error
lists the roles that exist. The notary's are `authoritative`, `provisional` and
`read`.

The server works out a person's roles again on every request, so a change to a
binding or to a group in a SCIM directory applies on their next request. See
[Access control and provisioning](access.md) for the role hierarchy, bindings that an
administrator manages while the server runs, SCIM and the audit trail.

## Sessions and request protection

A session is a random 256-bit identifier in a cookie named `__Host-nitpick_session`:
`HttpOnly`, `Secure`, `SameSite=Lax`, `Path=/` and no `Domain`, which the `__Host-`
prefix makes a browser enforce. The server keeps sessions in the database, keyed by a hash
of the identifier, so every server accepts a session any server issued, a restart
signs no one out, and a dump of the table holds nothing that works as a cookie. A session ends at the first of: it has been idle for
`session.idle`, it is `session.absolute` old, or the person signs out. Signing in
always issues a new identifier.

A request that changes state and is authorised by a cookie needs a CSRF token, and
is refused if the browser says it came from another site. The token is an HMAC of a
secret bound to the session, so it is no use to anyone who cannot already read the
session; the login form has one of its own, bound to a cookie. A request carrying a
bearer token is not asked for one, since another site cannot attach it. The one
exception is the SAML consumer, which the identity provider posts and which is bound
to the sign-in it answers instead.

Every response carries `X-Content-Type-Options: nosniff`, `Referrer-Policy:
no-referrer`, `Cross-Origin-Opener-Policy: same-origin` and a
`Content-Security-Policy` that allows only the server's own script and style,
forbids framing and a `<base>` tag, and has no `unsafe-inline` or `unsafe-eval`.
Pages are not cached. A path that contains `//`, `.` or `..` segments is refused with
404 before routing, so a client cannot be redirected onto a route and have a write
performed there.

The text on a page comes from code the trust model treats as hostile (diffs, model
output). Component pages are `html/template`, which the shell parses, so a component
cannot switch the escaping off, and an error's text goes to the log and not to the
page.

## The notary pages

With an `authoritative` role, the hub shows what the notary holds. Only that role
may list or open records, on the pages and on `GET /v1/records`; a provisional or
read token reads and writes single records by hash, as before, and is refused the
listing (403).

`GET /v1/records` takes `model` and `version` (exact), `since` and `until` (RFC 3339),
`limit` (default 50, most 200) and `cursor`, and returns `{"records": […],
"next_cursor": "…"}` newest first. An empty store answers 200 with `"records": []`; a
store that cannot be read answers 500, so an empty list is never a failed read.

The record page shows the model, tool version, who wrote the record, the reasoning
level, how many times it has been cleared, whether it is complete (a review with
these inputs replays it) or incomplete (it resumes, asking only for the answers it
lacks), and each answer with the request it is for and its slot, the unusable ones
marked. It shows what a record holds. A record holds the answers and not the prompts
or the stage that asked, so the page does not show a stage; keeping them would
change the record format, which is a decision of its own. The pages only read: a
page request never writes or deletes a record.

## The insights pages

With `insights` in `components`, the hub also shows the findings that reviews report:
a dashboard, the files that keep producing findings, and an MCP endpoint for
agents. See [Insights](insights.md).

### Links to the pull request

A review records its repository as `owner/name` and its pull request as `pull/N`, and
not which host they are on. The Reviews, Review and Findings pages open the pull request
on the forge, and the Findings page opens the file at the reviewed commit with the
finding's lines selected. They build those links from an address the server gives the
page: `-forge-url`, or `NITPICK_FORGE_URL`, which is `https://github.com` when unset.
For GitHub Enterprise, give its address:

```sh
nitpick-server -forge-url https://github.example.com ...
```

The address must be a plain web address, `https://` or `http://`, with no user name,
password, query or fragment, and a path is kept for a forge served under one. The server
refuses to start with anything else. One server has one forge: reviews from another host
would link to the wrong place.

A link is built only from values that look right, and left out otherwise. A repository
must be exactly `owner/name`, a pull request exactly `pull/N`, a commit a hexadecimal
hash, and a path may not go up a directory. A review that does not fit, such as one
posted with a repository name that is not `owner/name`, shows its ref as text with no link.
Links open in a new tab and give the page they open nothing of the hub's.

## Signing in from the command line

With `device` in `components`, a person can sign a machine in with `nitpick login`
instead of an administrator making them tokens by hand:

```yaml
components: [notary, insights, access, device]
device:
  token_days: 90                # how long a sign-in lasts; the default
```

```sh
nitpick login -url https://np.example.com
```

The command shows a code and opens `/ui/device?code=...`. A person who is signed in to
the hub checks the code and the name of the machine, and approves. The machine then
receives two tokens of its own: insights `write` and notary `provisional`. A
provisional token can record and replay reviews, and cannot clear a record or replace a
finished one, so a laptop cannot undo what CI recorded. The roles are fixed by this
configuration; the client does not ask for them.

Who may approve is the role that already means "may read this server's data": `insights`
when that component is on, otherwise `admin`. A sign-in alone grants nothing, as
everywhere else. The server refuses to start the component if no role rule grants that
role to someone who can sign in, because a sign-in nobody could approve would start and
do nothing.

The tokens are ordinary machine tokens. They appear on the Tokens page under the
approver's name, in the form `device <host> <approver> <id>`, and revoking one there
stops it on its next request. Making them is audited (`device.request`, `device.approve`,
`device.deny`, `device.redeem`) without the secrets.

### Turning on Investigation tracing

A sign-in can also make an ingest key on an Investigation server, so that signing in
turns tracing on for that machine:

```yaml
device:
  investigation:
    url: https://investigation.example.com
    issuer_key_file: /run/secrets/investigation-issuer-key   # mode 0600
```

`url` must be https. Plain http is allowed only for `localhost` and loopback addresses,
because the issuer key travels in the request. `issuer_key_file` holds the key that
Investigation lets issue child keys. The server reads it when it starts and again on
every sign-in, so replacing the file rotates the key with no restart. The server
refuses to start if the address is not acceptable, or if the file is missing, empty,
unreadable, or readable by every account on the machine (the permission check does not apply on Windows).

After approval, when the client redeems the grant, the server asks Investigation
(`POST /v1/keys`) for a key named `nitpick login: <approver> on <client name>`, with
the `ingest` scope and the same lifetime as the other tokens. The redeem response then
holds one more entry:

```json
{"component": "investigation", "secret": "inv_...", "expires_at": "...", "url": "https://investigation.example.com"}
```

Clients that do not know the `investigation` component ignore the entry. If
Investigation cannot be reached or refuses, the other tokens are still made and
returned, and the response has no `investigation` entry. The server logs the status
code once and records `device.investigation` in the audit trail with the same status.
It never logs, stores, or puts in an error either key, or the body of a reply. The
grant is still spent, so the person signs in again to try once more. The server does
not connect to a private address unless the host in `url` is itself a loopback
address.

This key is not a nitpick token. It does not appear on the Tokens page. Revoke it on
Investigation, on its Ingest keys screen, where it shows as issued by the nitpick
issuer.

How it is kept safe:

- A grant lives ten minutes in the shared state and is redeemed once, in the step that
  deletes it, so any number of polls or replicas race for one set of tokens.
- Approving only marks the grant. The tokens are made when the client, which alone holds
  the device code, asks for them. No secret is stored at any point.
- The user code is eight letters with no vowels. Five wrong codes from one approver in
  fifteen minutes lock that approver out; the count is shared across replicas.
- At most 500 grants wait at once, because the two routes the client uses need no session.
- A client that polls faster than the interval is told to slow down, as RFC 8628 says.

## Signing in to other applications

With `idp` in `components`, the server is an OpenID Connect identity provider for
applications deployed with it, so a person signed in here signs in there without a
second password. It is the authorization code flow with PKCE (S256) and nothing else:
no implicit or hybrid flow, no password grant, no refresh token, no consent screen. A
client is one you wrote into the configuration, which is the consent.

```yaml
components: [notary, insights, access, idp]
idp:
  issuer: https://nitpick.example.com      # the address clients reach this server at
  key_files: [/etc/nitpick-secrets/idp.pem]
  email_domain: example.com                # a password user "alice" is alice@example.com
  clients:
    - id: investigation
      secret_hash: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08
      redirect_uris: [https://nitpick.example.com/investigation/api/v1/auth/sso/default/callback]
      role: insights                       # who may sign in to this client
      name: Investigation                  # the label of the link in the web app
      launch_url: https://nitpick.example.com/investigation/api/v1/auth/sso/default/start?return_to=/
```

Make the key with `openssl ecparam -name prime256v1 -genkey -noout`. Only P-256 is
accepted. The first key signs; the others are only published, so a key can be replaced
without breaking a token in flight: add the new one second, wait out a token's five
minutes, then put it first. Make the client secret with `openssl rand -base64 48`, give
it to the application, and put only `echo -n "$secret" | sha256sum` in the file. A secret
of 256 random bits is not guessable, so a fast hash is enough and the file holds nothing
that is a valid secret.

The application is pointed at the issuer. It finds the rest at
`/.well-known/openid-configuration`: the authorization endpoint is
`/ui/oauth/authorize` (under `/ui/` because that is where a sign-in may send a person
back to), the token endpoint `/oauth/token`, the keys `/oauth/jwks`, and `/oauth/userinfo`
answers for the access token.

**Who may sign in is decided here.** A client names one `role`, and a person who does not
hold it is sent back with `access_denied` before any code exists. The roles are the ones
the server works out at the moment of the request, so someone removed from a group is
refused at their next sign-in to the client, not at the next login here. The role must be
one that a role rule grants to someone; the server refuses to start otherwise, and a
`deny` rule does not count as a grant.

**A link to the application.** A client with a `launch_url` shows a link in the web app,
named by `name` (the id when `name` is empty), to every person who holds its `role`. The
link opens in the same tab and is the application's own start of sign-in, so a person
arrives signed in. The address must be https (http only for localhost) and on a host that
one of the client's `redirect_uris` uses, so a typo cannot send people to another site.
The list is worked out on each page load from the same roles, so it follows a role being
granted or removed.

**What the application is told.** The ID token (ES256, five minutes) carries `sub`
(`password:alice`), `email` with `email_verified: true`, `name`, `groups` (what the
sign-in provider reported) and `roles` (what the server granted), plus `nonce` and
`auth_time`. Only a password sign-in has an email: the user name, when it already is an
address, or the user name at `email_domain`. What another provider reports about a person is
that provider's word, and the server will not vouch for it as verified, so a person who
signed in with OIDC, SAML or OAuth 2.0 is refused with `access_denied` until this is
extended.

**What it does not do.** There is no consent page, no refresh token, no dynamic
registration and no logout propagation: ending the session here does not end the one at
the application. A code is good for a minute and for one redemption, and a wrong verifier
burns it. A wrong client secret is refused and counted nowhere, because a lockout keyed on
the client would let anyone lock the real one out; the secret's strength is the defence. A
client that sees its code redeemed twice does not get its tokens revoked, since nothing
holds them once issued beyond their five minutes. Sign-ins and refusals are in the audit
trail as `idp.authorize` and `idp.token`, without codes, tokens or secrets.

## The model gateway (preview)

With `gateway` in `components`, administrators register model providers in the server, and a
locally run `nitpick` will send its requests through the server instead of holding provider keys.
An administrator registers providers, the models they may serve, what each model costs, and the
spend caps that bound them. A person's machine, signed in with `nitpick login`, sends its model
requests to the server, which adds the provider's key, counts the cost against the caps, and records
the call. The server reads every prompt to forward it, which makes it a party to everything reviewed
through it (see the trust model).

```yaml
components: [notary, insights, access, gateway]
gateway:
  master_key_file: /etc/nitpick-secrets/gateway-master-key
  previous_key_files: []        # only while rotating, see below
```

The gateway needs `access` as well, because the admin role that manages it comes from there. The
server will not start without `master_key_file`.

### The master key and the provider keys

A provider's API key is entered once, over the admin API (or on the hub's Providers page), and is
kept in the database sealed with AES-256-GCM under a master key that you supply in a file. It is
never shown again: the API lists only whether a key is set and its last four characters, and none
for a key shorter than sixteen characters. Replacing a key is the only way to change it.

```sh
nitpick-server gateway-keygen > /etc/nitpick-secrets/gateway-master-key
```

What this protects: a copy of the database (a backup, a replica, a stolen disk) holds ciphertext
and reveals no key. The database together with the master key reveals every key, and so does the
running server, which holds both. It is encryption at rest with the key kept apart, and not a
vault. Keep the master key out of the database's backups. Each value is also bound to its provider,
so a ciphertext copied onto another provider's row does not open there.

The server reports a key file that other accounts can read, and still starts: a Kubernetes secret
mount is group-readable by default. It refuses to start if any provider's key is sealed under a master
key that no configured file provides, and names the provider and the key id.

To replace the master key, put the new key first in `master_key_file` and the old one in
`previous_key_files`, restart, run the rotation, then remove the old file:

```sh
nitpick-server rotate-gateway-key -config server.yaml
# 3 provider keys are now sealed under key 4f1c9a07e2b35d68
```

The rotation reseals every key in one transaction, so a key that cannot be opened leaves all of them
as they were, and it is harmless to run again. The server logs a warning at start-up while any key is
still under an earlier master key.

### Providers, models and prices

A provider has a kind (`openai`, `openrouter`, `deepseek`, `groq`, `togetherai`, `fireworks`,
`mistral`, `cerebras`, `perplexity`, `zai`, `ollama` or `custom`), a base URL and a key. Every kind is
reached through an OpenAI-compatible endpoint. The base URL is always given, and never defaulted,
because a wrong guess would send a key to a host you did not choose. The usual URL for each kind is
offered as a suggestion by `GET /v1/gateway/admin/options`.

A public provider must use https and must not name a private address, `localhost` or an internal
domain. Mark a provider private to reach a model server on your own network, where http and a private
address are allowed and no key is needed. The registration check is by name and literal address, and
the connection is checked again when it is made: a provider that is not marked private is refused if
its name resolves to a private address, whatever it resolved to when it was registered.

A model has an alias, which is what callers ask for (by default `kind:model`, lower-cased), the
upstream model name, and a price. The price is the first of these that exists:

1. the price an administrator set for the model, in dollars per million tokens;
2. the price in the SDK's catalog, for the kinds it covers (OpenAI, DeepSeek, Groq, Together, Fireworks,
   Mistral, Cerebras, Perplexity and Z.ai). The SDK dates none of its prices, so the hub shows which
   SDK release they came from;
3. none, and then the model cannot be called, because a dollar cap has nothing to count it with.

#### Allowing all models

A provider with `allow_all_models` set takes a model nobody defined. A caller writes the provider's name,
a slash or a colon and the upstream model, such as `openrouter/qwen/qwen3.8-27b` or `openrouter:qwen/qwen3.8-27b`
(the form `nitpick` itself writes), and the server sends `qwen/qwen3.8-27b` to that provider. The prefix ends at
the first colon or slash. The prefix is the only way a provider is chosen: a name with no matching prefix is an
unknown model. A defined model always wins, so an alias that happens to look like a prefix still means
the model it was defined as. A provider that is turned off refuses its pass-through names as it refuses
its models.

A pass-through call is priced by the first of these that exists, and the ledger records which one:

1. the SDK's catalog, for the provider's kind and the upstream model (`catalog`);
2. the price the provider itself lists for that exact model (`provider_listing`), read from
   `{base_url}/models` with the provider's own key, for the kinds whose listing states prices (OpenRouter
   today; the provider view shows `prices_from_listing`). A listing is kept in memory for 15 minutes (spread
   by 20 percent), one request serves every call that waits for it, and when a refresh fails the last good
   listing keeps pricing for up to a further hour. A missing, zero, negative, unreadable or implausible price
   (over $5,000 per million tokens for any rate) is not a price, and a listing that cannot be had is
   skipped, never treated as free. Editing a provider's key or address drops its listing. An unusable
   listing is logged once per provider;
3. the provider's `default_price` (`provider_default`);
4. the provider's `ceiling_price`, a deliberately high fixed rate so that a cap over-counts and holds
   (`ceiling`);
5. the SDK's best-effort price (`sdk_estimate`), used only when you set neither a default nor a ceiling. It
   matches more loosely than the catalog: case, a vendor prefix, a date or `-latest` suffix, or the same model
   sold by another provider, at the highest of their rates. It does not apply a long-context tier, so a request
   above a tier threshold can be under-counted. Set a `default_price` or `ceiling_price` to hold a cap to a
   rate you choose.

With none of the five the call is refused as unpriced, so a cap is never skipped. Set the prices with
`default_price` and `ceiling_price` on `POST` and `PUT /v1/gateway/admin/providers`, in the shape of a model's
price, and remove one with `clear_default_price` or `clear_ceiling_price`. `GET /v1/gateway/models` does
not list pass-through names, which are not known; it lists the providers that take them under
`allow_all_models`, each with the prefix to write.

OpenRouter models are priced from the provider's listing, or from the SDK's OpenRouter cards when the listing has none; `ollama` and
`custom` models have neither and need a price. An explicit price of zero is a price: a model on your own hardware does cost nothing a token.

#### Choosing a model

`GET /v1/gateway/admin/providers/{id}/models` lists what a provider offers, so that a model is chosen
and not typed from memory. The server asks the provider for `{base_url}/models` with the provider's own
key, through the client it forwards calls with: a redirect is never followed, and a private address is
refused unless the provider is marked private. The key is used for that call and is not in the answer.

`source` says where the list came from. `live` is the provider's own list. When the provider cannot be
asked (it refused the key, answered an error, was unreachable, or sent something that is not a list), the
answer is `catalog`: the models the SDK has a price for, for that kind, with a `note` that says which of
those happened. A `custom` provider has no bundled models, so the answer is empty and the note says to
type the provider's name for the model. A list is a suggestion and not a limit: a name that is not on it
is still accepted, and checked as any name is.

Each entry carries its price and where it came from. The catalog's price wins. Failing that, the price the
provider reports (OpenRouter does) is offered as a starting point, and saving it makes it yours. A price
the provider reports as zero, or in a form this server cannot read, is not offered, because a provider
that will not state a price has not said the model is free. A model the provider already serves is marked
`added` and sorted last.

### Spend caps

A budget caps spend in one window: an hour, a day, a week or a month. Windows are calendar windows in
UTC, so everyone agrees where one ends, and a week starts on Monday. A budget has one of three scopes:

- `server`: everyone's spend together;
- `person`: one person's spend, however many machines they use;
- `default`: stands in for every person who has no budget of their own in that window, so a new
  person is bound from their first request.

Several budgets can apply to one request, such as $5 an hour and $100 a month for a person and a
server-wide monthly cap. Each must have room. With no budget set, a request is allowed and the call
is still recorded: an administrator who set no cap asked for none. A budget of `0` blocks every
request that costs anything.

A request is admitted by reserving its worst case, which is every byte of it counted as an input
token plus the largest answer the model may give, at the model's price. The reservation counts
against every cap that applies, so requests that run at once cannot jointly overshoot. When the
upstream answers, the reservation is replaced by the real cost, which is the upstream's reported
cost when it gives one and the tokens times the price when it does not. A reservation that is never
answered, because the server stopped, stops counting after ten minutes. Because the estimate is
generous, a person close to a cap can be refused a request that would have fitted; the refusal says
what is spent, what is reserved, what is left and when the window resets.

The limit can be raised three ways, each in the audit trail:

1. an administrator edits the budget (`PUT /v1/gateway/admin/budgets`), which applies to the next request;
2. an administrator adds a temporary raise (`POST /v1/gateway/admin/raises`) that ends by itself at
   the time given, at most a year ahead, and can be revoked earlier. A raise belongs to a person or
   the server and a window, so it still applies when the person's limit comes from the default;
3. a person asks, and an administrator approves with an amount and an end time, which need not be
   what was asked for, or denies (`/v1/gateway/admin/requests`). A request is decided once, and a
   person may have five waiting.

A request is held to a list of fields. The reservation is made from what the request says it will cost: its
size, its output limit and the number of answers it asks for. A field that changes the bill in a way the
reservation cannot see would let a cap be passed by a multiple, so a field that is not on the list is
refused with its name, and nothing is sent to the provider. The list is what nitpick's own client sends
(sampling and token limits, `tools`, `response_format`, `reasoning`, `thinking`, the OpenRouter `provider`
routing object and `usage`, and `service_tier`), and a test drives the client through every option it has
and fails if one is missing. Notably not on it: `models` and `plugins`, `route` and `transforms`,
`web_search_options`, audio `modalities`, `best_of`, and a provider's own tools (only `function` tools are
sent on). Field names are matched as written, so `N` is not `n`.

Some limits inside the fields it does let through:

- `n` must be a whole number of 1 or more, and the output ceiling is counted once for each answer.
- A request that names `max_tokens` and `max_completion_tokens` is held at the larger, and a reasoning budget
  (`reasoning.max_tokens`, `thinking.budget_tokens`) larger than that is used, because which one a provider
  honours is its own affair and it spends a reasoning budget from the same output.
- `service_tier` may be `default`, `flex`, `priority` or `fast`: a tier that is named, and so priced. `auto` is
  refused, because the account behind a provider's key can set a premium tier as its default. A premium tier is
  held at twice the reservation.
- An image and a file must be sent inside the request as a `data:` address (`image_url.url`, `file.file_data`),
  and audio as base64 text (`input_audio.data`). One the provider fetches itself, by a URL or a file id, is
  refused: a hundred bytes of address can bill thousands of tokens, and the byte count the reservation uses
  cannot see them. A message's `content` must be a string, null, or a list in which every element is an object.
- A message part, and the object it holds, carry only the keys they declare (a text part is `type`, `text` and
  `cache_control`), a function tool is only `type`, `function` and `cache_control`, and a message may not carry
  `image_url`, `file`, `audio` or a similar key of its own. A lenient provider reads a stray one as the thing it
  names.
- A message holds text in `content`, in a text part, and in the keys the model itself writes (`reasoning`,
  `reasoning_content`, `reasoning_details`, `refusal`, a tool's `name` and `tool_call_id`). In any other key
  of a message, whatever it is called, a string that begins with `http://` or `https://`, at any depth, is
  refused, because the gateway cannot count what the provider fetches from an address. Text may begin with a
  URL. This is not an allow-list of message keys: the client echoes assistant messages with fields that are
  not all listed, so a message key that holds something other than an `http(s)` address, such as a
  `file://` path or a bare host, is not stopped by it.
- A key that appears twice in one object anywhere in the request is refused, without regard to case. Decoders
  disagree about which of two equal keys wins, and the gateway forwards nested objects as they came.
- `provider` routing (`only`, `order`, `max_price`) can send a call to a dearer endpoint of the same model
  than the one the card prices. The reservation does not see that spread. The call is settled at the cost its
  provider reports, so a cap is passed by at most one burst of such calls, and the next request counts the
  difference. If that matters, set the model's price in Models and prices to the dearest endpoint's.

A cost a provider reports as zero beside tokens it counted is charged at the card, since a call is not free
because its provider says so.

Who a cap counts is worth knowing:

- A person's cap is held by whoever approved their `nitpick login`. A person who approves a sign-in for
  another machine or another person funds that sign-in's model spend from their own cap.
- A token made by hand on the Tokens page is its own person, named `token:` and the token's name. An
  administrator can make several, each with the default cap. The server's own cap still binds them all.
- A person budget matches the name exactly, such as `oidc:ana`. A misspelled name leaves the person on the
  default budget, or on none. The Usage page lists the names that have spent.

The ledger holds one row per call: who, which model, token counts, cost, where the price came from.
It holds no prompt and no answer. `GET /v1/gateway/admin/usage` sums it by person, model and day.

### Exporting a trace of every call

With `gateway.observability` enabled, the gateway sends one OpenTelemetry span for every call it
proxies, to any OTLP/HTTP collector. The keys are the ones of the review exporter's `observability`
block, except that only `exporter: otlp` is offered here.

```yaml
gateway:
  master_key_file: /etc/nitpick-secrets/gateway-master-key
  observability:
    enabled: true
    endpoint: https://investigation.example.com   # spans go to <endpoint>/v1/traces
    headers_env: NITPICK_GATEWAY_TRACE_HEADERS    # holds "Authorization=Bearer <project key>"
    capture_content: false
    sample_ratio: 1
    service_name: nitpick-gateway
```

The headers are read from the environment variable named by `headers_env`, never from the file.
With `enabled: true` the server will not start if the endpoint is not an http or https URL, the
variable is empty, or the gateway is not in `components`. The server flushes queued spans when it
shuts down. A collector that is down loses spans and never fails a call.

On the Helm chart, put the variable in `extraEnv` and take its value from a Secret you manage:
`valueFrom: {secretKeyRef: {name: my-secret, key: headers}}`.

A span is a generation, named `gateway.chat` or `gateway.embeddings`, and covers one call from the
moment its model was found to the moment it settled. Calls refused before that, for a bad token or a
body that names no model the gateway has, have no span. It carries:

| Attribute | Meaning |
|---|---|
| `gen_ai.operation.name`, `gen_ai.system`, `gen_ai.provider.name` | `chat` or `embeddings`, and the provider kind. |
| `gen_ai.request.model`, `gen_ai.response.model`, `gen_ai.response.finish_reasons` | The provider's model name and, when reported, the response model and finish reason. |
| `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens` | What the provider reported. Absent when it reported none. |
| `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_creation.input_tokens`, `gen_ai.usage.reasoning.output_tokens` | Cached prompt and reasoning output tokens; emitted when non-zero. |
| `nitpick.alias`, `nitpick.provider` | The alias the caller used, and the provider's name in the hub. |
| `user.id`, `nitpick.caller` | A 16-character hash of the caller's owner. Never a name and never a token. |
| `nitpick.cost_usd`, `nitpick.price_source`, `nitpick.outcome` | What the call was charged, whether the figure was `catalog`, `admin`, `reported` or `none`, and `ok` or `estimated`. |
| `langfuse.observation.cost_details` | JSON USD cost (`total`, plus per-category parts when priced from a card) so collectors such as Investigation and Langfuse record spend automatically. |
| `nitpick.usage_reported` | `false` when the provider gave no usage and the call was charged its reservation. |
| `http.response.status_code`, `nitpick.error_code` | What the caller was told, and the gateway's code for a failure. Only the error's type is exported, never a provider's words. |
| `nitpick.duration_ms`, `nitpick.time_to_first_token_ms`, `langfuse.observation.completion_start_time` | The call's length, and for a stream the time to the first answer token. |
| `nitpick.stream` | Whether the call was streamed. |

With `capture_content: false` a span holds metadata only. With `true` it also holds the request body
and the answer text, after the same secret redaction the review exporter applies. A streamed answer
is kept to its first 64 KiB, and an embedding's vector is not kept. Content leaves the host, so turn
it on only for a collector you run or trust.

### Making calls

A gateway token has the role `use`. `nitpick login` mints one for a signed-in person when `gateway` is
on, owned by whoever approved the sign-in, so a person's several machines count against one cap. An
administrator can also make one by hand for a service; that token is its own owner. The body of the
request cannot name a different person.

| Route | |
|---|---|
| `POST /v1/gateway/chat/completions` | An OpenAI chat completion, streamed or not. `model` is the alias. |
| `POST /v1/gateway/embeddings` | An OpenAI embedding. |
| `GET /v1/gateway/models` | The models this token may call, with their prices. |
| `GET /v1/gateway/standing` | Where this person stands against each cap that applies. |
| `POST /v1/gateway/requests`, `GET /v1/gateway/requests` | Ask for more room, and see the answers. |

The gateway renames the model to the provider's own name, adds the provider's key, and forwards the
body otherwise as it came. It forwards none of the caller's headers and returns none of the
provider's. It never follows a redirect, because that would carry the key to a host the administrator
did not choose. On a stream it asks the provider for usage and adds the cost it charged to the last
chunk. An answer carries `usage.cost` and an `X-Nitpick-Cost-USD` header.

A call is refused, and nothing is sent to the provider, when the token is unknown (401), the model is
unknown (404), off or unpriced (403), or a cap has no room. A cap's refusal is **402** with type
`insufficient_quota` and code `budget_exceeded`, and says which cap, what is spent, what is left and
when the window resets. It is 402 and not 429 because the SDK retries 429 and would repeat a refusal
that waiting does not change. If the gateway cannot read a cap, it does not make the call (503): a cap
that fails open is not a cap.

A provider that refuses the gateway's key or account is reported to the caller as 502 with no detail,
and a provider's rate limit or fault keeps its own status so that the client retries. A provider's
message about the request itself, such as a prompt over the model's limit, is passed on, shortened. A
call the provider refused costs nothing and writes no ledger row. A call that reports no usage, or a
stream that ends without it, is charged its reservation and the row is marked `estimated`.

### Long calls and the proxy in front

The `nitpick` command asks the gateway for a stream on every call, and puts the answer back together
before it uses it. A call answered in one piece sends nothing until the model has finished, and a model
that reasons first can take minutes. A proxy in front of the server closes a response that has been
silent for its own limit: nginx's default is 60 seconds and Cloudflare's is about 100, and neither is
the server's. A stream is not silent. The gateway sends the response headers at once, and a comment line
(`: keepalive`) whenever the provider has said nothing for 15 seconds. The comment is ignored by every
reader of a stream and carries no answer.

A stream that ends without its final chunk is an error and never a short answer, so a connection that
dropped part way is not taken for a model that had nothing more to say. A call that goes through the
gateway is a stream whatever the provider, so an administrator needs no setting for it. The System page
shows the connection limits the server enforces. A proxy still needs a read timeout above the longest
quiet gap, which the keepalive bounds at 15 seconds, and `proxy-read-timeout` under nginx should not be
left at a value below the longest call you mean to allow.

### Turning it off

Taking `gateway` out of `components` stops the routes. Its tables stay, so turning it back on loses
nothing, and no new gateway token is made at sign-in. A person whose configuration still says
`server.gateway: true` then has reviews that stop and say what to run, since a review does not fall back
to their own keys. They set `server.gateway: false` to use those keys, or sign in again once it is on.

A reservation that is never answered, because the server stopped mid-call, stops counting after ten minutes
and leaves no record. A call that outlives its reservation is still recorded. Watch the share of calls
whose outcome is `estimated` on the Usage page: it is the calls a provider gave no usage for.

### The pages in the hub

With `gateway` and `access` on, an administrator sees a Model gateway group in the hub:

- **Providers**: add one with its key, turn it on or off, replace a key, remove it. The key is typed into
  a password field, sent once, and never sent back. The page lists only the last four characters of a
  key of sixteen or more, and says when a key is still sealed under an older master key.
- **Models and prices**: each model's price, where it came from (yours, or the catalog and the SDK
  release it comes from), and a warning for any model with no price, which cannot be called. Emptying
  every price field removes your price and brings back the catalog's. Adding a model shows the models
  its provider offers, searchable, with each price and the ones already added; a name that is not on the
  list can still be typed.
- **Budgets**: every cap with what is spent against it, what is raised, and when its window resets, and
  the raises in force, which an administrator can end early.
- **Requests**: what people asked for. Approve with an amount and a number of days of your own choosing,
  or deny with a note.
- **Usage**: spend by person, by model and by day, from the ledger.

These pages and every row's actions work at a phone's width.

### On a person's machine

`nitpick login -url <server>` makes the gateway token with the others and, when it did, sets
`server.gateway: true` in the person's own configuration. From then on `nitpick review` builds every
model so that it calls the server. The model is named to the server as `provider:model`, so a
configuration that says `provider: openrouter` and `model: anthropic/claude-sonnet-4` asks for the
alias `openrouter:anthropic/claude-sonnet-4`, and an administrator who registered that alias needs no
change to anyone's file. A model can also be written as `provider: nitpick` with the alias as `model`.

- A model that names its own `api_key_env`, `api_key_keyring`, `credential_command` or `base_url` is
  the person's own arrangement and is not taken over. Nor is a model of a local provider (`ollama`,
  `llamacpp`): the server cannot reach the person's machine. To send one through the gateway, write
  `provider: nitpick` and the alias as the `model`.
- The token is sent to the one address the person signed in to. A key for a provider is never sent to
  the server.
- `server.gateway` is read from the person's own file and never from a repository's. It is not read on
  a CI runner, where the user-level file is off.
- If it is on and the sign-in is missing or expired, a review stops and names the command to run. It
  does not fall back to the person's own keys, which would spend outside the caps without a word.
  Set `server.gateway: false` to use your own keys everywhere. A later `login` does not change a value
  you wrote.
- A request over a cap is refused with 402, and the SDK does not retry it. The refusal says which cap,
  what is spent, what is left, and when the window resets. When every batch of a review is refused, the
  run ends with that sentence as its error. Part of a review refused is reported as incomplete, with the
  cap named in the log.
- The reservation for a request that names no output limit uses the model's own ceiling, and otherwise
  32,768 tokens, which is large. A person close to a small cap can be refused a request that would have
  cost a fraction of that. Setting a ceiling on the model, on the Models page, lowers it.
- `nitpick gateway status` shows the caps and what is left, and `nitpick gateway request` asks an
  administrator for more.

Every change is in the audit trail (`gateway.provider.*`, `gateway.model.*`, `gateway.budget.*`,
`gateway.raise.*`, `gateway.request.*`, `gateway.key.rotate`) with who made it, and none of them
carries a key.

## Deploying

The image and chart are published to `ghcr.io` as `nitpick-server` when a release tag
is pushed. For Kubernetes, put the configuration and the files it names in a Secret
and name it:

```sh
kubectl create secret generic nitpick-server \
  --from-file=server.yaml --from-file=users
helm install nitpick oci://ghcr.io/nitpick-oss/charts/nitpick-server \
  --set 'tokens[0].name=ci' --set 'tokens[0].role=authoritative' --set 'tokens[0].hash=<64 hex>' \
  --set config.existingSecret=nitpick-server
```

The Secret is mounted read-only under `/etc/nitpick/`, so the configuration refers to
`/etc/nitpick/users`, `/etc/nitpick/oidc-secret` and so on. To let settings stored in
the database point at secrets, put those in a second Secret, one key per file, and set
`secretsExistingSecret`; it is mounted at `/etc/nitpick-secrets/`, which is where the
database's references may point (see [Secrets](#secrets)). With Docker Compose,
uncomment the two lines under `volumes` in `deploy/docker-compose.yml` and set
`NITPICK_SERVER_CONFIG`.

SCIM bearer tokens go in the chart as hashes, `scimTokens[0].name` and
`scimTokens[0].hash`, or in a Secret you manage with one key, `tokens`, named by
`scimExistingSecret`. The chart passes them to the server as `NITPICK_SCIM_TOKENS`.

The chart starts a database of its own unless you point it at one, and runs as many
servers as `replicaCount` says: see [the notary's Kubernetes
section](notary.md#kubernetes). With Docker Compose, `deploy/docker-compose.yml`
starts a Postgres beside the server. For MySQL, swap the `database` service for:

```yaml
  database:
    image: mysql:8.4
    environment:
      MYSQL_DATABASE: nitpick
      MYSQL_USER: nitpick
      MYSQL_PASSWORD: ${NITPICK_DB_PASSWORD:?set it in .env}
      MYSQL_ROOT_PASSWORD: ${NITPICK_DB_PASSWORD}
    volumes: [database:/var/lib/mysql]
    healthcheck:
      test: ["CMD-SHELL", "mysqladmin ping -h 127.0.0.1 -unitpick -p$$MYSQL_PASSWORD"]
      interval: 5s
      retries: 20
```

and set the server's `NITPICK_DATABASE_URL` to
`mysql://nitpick:${NITPICK_DB_PASSWORD}@database:3306/nitpick`.

## Writing a component

A component implements `server.Component`: a name, the URL prefixes it owns, its
routes, its pages and a health check. A route names the role it needs, and the server
refuses a request without a session (401) or without that role (403) before the
handler runs, or leaves the role empty to authenticate the request itself, as the
notary does with its machine tokens. Routes outside the component's prefixes and two
components on one prefix are errors at start-up. A component that declares its roles by implementing
`server.RoleDeclarer` gets a role rule that names any other role refused, with the
real roles listed. A disabled component mounts nothing, so its routes are 404.
