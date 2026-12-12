# Access control and provisioning

This page covers who may do what on the [nitpick server](server.md), how an
identity provider keeps that list current with SCIM, and the audit trail of
every change.

!!! warning "Beta"
    Role rules, bindings and SCIM are new in this release. The configuration keys and
    the admin API may change before they are marked stable, and SCIM is tested
    against the RFC and the request shapes Okta and Entra document, and has not yet been
    run against a live tenant of either.

## How a request is authorised

The server works out a person's roles again on every request that carries a
session. It reads the role rules in the configuration file, the bindings an
administrator keeps in the database, and, when SCIM is on, the person's state in
the directory. A change therefore applies on the person's next request. It does
not wait for them to sign in again.

If the server cannot read the database or the directory, it treats the session
as signed out. It does not guess.

A session keeps only what the sign-in provider reported: the subject, the name
and the groups. It does not keep the roles or the groups a directory added.

## Role rules

A sign-in grants nothing. Roles come from rules in the `roles` list.

```yaml
roles:
  - {role: admin, provider: oidc, group: platform-*}
  - {role: read, provider: oidc, group: engineering}
  - {role: read, provider: oidc, user: "https://idp.example.com#2f1c", deny: true}

role_hierarchy:
  admin: [authoritative, insights, read]
```

A rule names its `provider` and selects by exactly one of `user` and `group`.

| Field | Meaning |
|---|---|
| `role` | The role to give, or to take away when `deny` is true. |
| `provider` | `password`, `oidc`, `saml` or `oauth2`. Required, so a rule cannot match the same name on every provider. |
| `user` | The provider's stable name for the person, matched exactly. |
| `group` | A group the provider or the directory reported. `*` matches a run of characters within one segment, so it stops at `/`. `**` matches a run across segments. `?` matches one character other than `/`. |
| `deny` | Takes the role away. A deny rule beats every grant. |

A person holds the roles that the allow rules give them, plus the roles the
hierarchy adds, minus the roles any matching deny rule names.

There is no way to write a literal `*` or `?`. A group whose own name has one is
matched as a pattern, so a rule for it can match other groups too. Before role rules
read patterns a group was matched exactly, so look over any rule whose group name has
either character.

A group made only of wildcards, such as `*`, would match every group. The
server refuses it at start-up. Write a literal part, such as `eng-*`.

On the `oauth2` provider a rule must name its group exactly. Anyone can create a
GitHub organisation or a GitLab group, so `acme*` would match `acme-evil`. The
server refuses a wildcard there.

### Role hierarchy

`role_hierarchy` maps a role to the roles that holding it also confers, to any
depth. A cycle is an error. Every role named in it must be declared by a
component, as with a rule.

A deny rule removes the role it names and the roles that role includes. A person
refused `owner` is also refused what `owner` includes, even when another rule
grants one of those roles on its own. Deny wins.

A deny rule in the configuration file may name any role, including `admin`. Only
whoever runs the server can edit that file.

## Bindings

Bindings are role rules that an administrator manages while the server runs.
They are read on every request, so a change applies at once. Config rules are
the baseline, and bindings add to them. A deny binding beats both.

Turn the admin API on with the `access` component:

```yaml
components: [notary, access]
roles:
  - {role: admin, provider: oidc, group: platform}
```

The server refuses to start the component unless a rule grants `admin` to
someone who can sign in. Without that, no one could use it.

Every route needs a signed-in session with the `admin` role. A write needs the
CSRF token, as any change from the web app does.

| Route | What it does |
|---|---|
| `GET /v1/admin/bindings` | Lists the bindings. |
| `POST /v1/admin/bindings` | Adds one. The body is `{"provider": "oidc", "kind": "group", "selector": "eng-*", "roles": ["read"], "deny": false}`. |
| `DELETE /v1/admin/bindings/{id}` | Removes one. |
| `GET /v1/admin/effective?provider=oidc&subject=x&group=eng-api` | Shows the roles the rules and bindings give an identity now. It does not read the directory, so it does not know that SCIM has switched a person off. The server refuses that person at sign-in whatever this shows. |
| `GET /v1/admin/options` | Lists the providers that are configured and the roles a component declares, which is what a binding may name. The admin pages build their choices from it. |
| `GET /v1/admin/tokens` | Lists the machine tokens an administrator made. See [Machine tokens](#machine-tokens). |
| `POST /v1/admin/tokens` | Makes one and returns its secret, once. |
| `DELETE /v1/admin/tokens/{id}` | Revokes one. |
| `GET /v1/admin/audit` | Reads the audit trail. See below. |
| `GET /v1/admin/settings` | Lists every setting the server is running with: its value, and whether the file, the database or the default set it. A secret reference is listed as set and its value is not sent, so the page cannot show where the secret lives. It answers 404 with `{"error": ...}` on a server started without settings, and the page says so. Read only: change a setting in the configuration file. |
| `GET /v1/admin/system` | Says what this server is: its version, the commit it was built from, the Go version and platform, how long it has been running, the database engine, the components it hosts, the sign-in providers, and the connection limits it enforces. It holds no secret and no connection string. A build that was not given a version reports `"stamped": false` and the page warns, so a development server is not mistaken for a release. It answers 404 with `{"error": ...}` on a server started without system details. Compare it with the release you meant to deploy; the System page shows the same facts and can copy a one-line summary. |

The roles of one request are written one at a time. If the request fails part way, the
roles already written stay. Send the same request again to complete the set: a binding
that exists is returned as it is.

The server refuses a binding that names a role no component declares, a
provider that is not configured, a selector of only wildcards, a wildcard on the
`oauth2` provider, or a control character. Spaces around a field are removed first.

It refuses a deny binding for any role that is `admin` or includes it, for anyone.
Otherwise one administrator could lock out the others, and two could lock out each
other. To remove an administrator, take them out of the group that grants the role at
the identity provider or in SCIM, or write a deny rule in the configuration file. It
also refuses to delete the binding that gives the caller the `admin` role.

## Machine tokens

A machine that posts reviews or records, such as CI, needs a token. Without this
section a token is a start-up flag (`-insights-token`, `-token`), so a new one means
changing the deployment and restarting the server. An administrator can make one
instead, from the Tokens page or the routes above, while the server runs.

```sh
curl -X POST https://nitpick.example.com/v1/admin/tokens \
  -H "X-CSRF-Token: $CSRF" -H "Content-Type: application/json" --cookie "$SESSION" \
  -d '{"component": "insights", "name": "github-ci", "role": "write", "expires_in_days": 90}'
```

The answer holds the token and its `secret`. The server makes the secret, 256 random
bits after the prefix `npt_`, and keeps only its SHA-256. It cannot show the secret
again: a lost one is revoked and replaced. The answer is marked `no-store`. A listing
shows the last four characters, which is for telling tokens apart and nothing more.

| Field | Meaning |
|---|---|
| `component` | `insights` or `notary`, and only a component that is turned on. |
| `role` | One of that component's token roles: `write` or `read` for insights, `authoritative`, `provisional` or `read` for the notary. |
| `name` | 1 to 100 characters. It appears in the audit trail, and a component keeps a name once. |
| `expires_in_days` | 1 to 3650. Leave it out for a token that does not expire. |

A token made for one component is refused by the other. The component checks the
tokens it was started with first, then the ones made here, on every request, in the
database. Revoking a token therefore stops it on its next request, on every server
that shares the database. If the database cannot answer, the request is refused.

A token has a last-used time, written at most once a minute. The server keeps at most
200 tokens. Making and revoking a token are in the audit trail with the last four
characters and never the secret.

SCIM has no provisioned token: its token can create administrators, so it stays a
start-up setting for whoever runs the server. Tokens given at start-up are not listed
on the page and cannot be revoked there.

With the `access` component and a sign-in turned on, the insights component starts with
no `-insights-token`, since an administrator can make one.

## SCIM

SCIM 2.0 (RFC 7643 and 7644) lets an identity provider such as Okta, Entra ID
or Keycloak create people and groups on the server and switch them off. Turn it
on with the `scim` component and a `scim` section:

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

roles:
  - {role: read, provider: oidc, group: engineering}
```

Give the server at least one token, with `-scim-token name:secret` or in
`NITPICK_SCIM_TOKENS` (several, separated by spaces). A secret must be at least
32 characters. Make one with `openssl rand -hex 32`. You can also give only the
hash, `name:sha256:<hex>`, so the secret is never on the server. A token is
compared in constant time.

Point the identity provider at `https://nitpick.example.com/scim/v2` and give it
the token as a bearer token.

### What is supported

| Area | Supported |
|---|---|
| Resources | `Users` and `Groups`: `POST`, `GET`, list, `PUT`, `PATCH`, `DELETE`. |
| Discovery | `ServiceProviderConfig`, `ResourceTypes`, `Schemas`. |
| Filters | `eq`, `ne`, `co`, `sw`, `ew`, `pr`, with `and`, `or`, `not` and parentheses. The attributes are `id`, `userName`, `externalId`, `displayName`, `active`, `name.givenName`, `name.familyName` and `emails.value` for users, and `id`, `displayName` and `externalId` for groups. `emails.value` is matched against one address for each person, the one marked primary or, when none is, the first. A filter on another address finds no one. |
| Paging | `startIndex` and `count`, at most 200 a page. |
| `PATCH` | `add`, `replace` and `remove`, with a path or with an object of attributes and no path. It reads the forms Okta and Entra ID send, such as `"active": "False"` as a string and `members[value eq "id"]`. |
| Not supported | Bulk, sorting, ETags, passwords. A filter on an attribute not listed above is a 400. |

An attribute the server does not keep, such as the enterprise extension, is
accepted and ignored. A bad value for an attribute it does keep is a 400 with a
`scimType`.

A `PUT` that leaves out `active` keeps the stored value, so a client that does not
send the attribute cannot switch a deactivated person back on. A new user is
active.

A hashed token (`name:sha256:<hex>`) cannot be checked for strength, because the
server sees only the hash. Make the secret with `openssl rand -hex 32`, since a
short one can be guessed offline from a leaked configuration.

A body is at most 4 MiB. A group holds at most 10,000 members. A `PATCH` holds
at most 1,000 operations. A user has at most 10 emails.

### Matching a person to a sign-in

SCIM names a person by `userName` or `externalId`. A sign-in provider names them
by a subject that is often opaque, such as `issuer#sub`. The provider therefore
reports a second name for the directory. You must set it. There is no default,
because a default would be a name the person may be able to change:

| Provider | Setting | If you leave it empty |
|---|---|---|
| `oidc` | `directory_claim` | The server refuses to start. |
| `saml` | `directory_attribute` | The NameID is used. The identity provider signs it, but it is not checked to stay the same. See below. |
| `oauth2` | `directory_field` | The server refuses to start. |

`scim.match` says which SCIM attribute equals that name: `userName` (compared
without regard to case) or `externalId` (compared exactly). With Entra ID and
OpenID Connect, set `directory_claim: oid` and `match: externalId`.

Use a name the person cannot change. If a person can set their own email, login
or username to another person's, they become that person to the directory and
take their groups. The server accepts only names that are known to stay the same,
and refuses any other unless you set `scim.allow_mutable_key: true`:

| Provider | Accepted |
|---|---|
| `oidc` claims | `sub`, `oid`, `id`, `uid`, `guid`, `objectid`, `object_id` |
| `oauth2` fields | `id`, `uid`, `guid`, `node_id` |
| `saml` attributes | the NameID, or an attribute named `objectidentifier`, `objectguid`, `immutableid`, `persistentid`, `uid`, `guid`, `sub`, `oid` or `id` (the last part of the name, in any case) |

With SAML and no `directory_attribute`, the NameID is the name, and it is not checked.
The server already treats the NameID as who the person is: it is part of the SAML
subject, and a role rule with `user:` matches on it. If your provider sends an email
address or another name that can be reassigned as the NameID, a person who takes the
name takes both the roles and the SCIM groups. Set `directory_attribute` to a
persistent attribute instead, or have the provider send a persistent NameID.

An email, a login, a username and a name are refused, and so is a name that is not
on the list, such as `mail` or `sAMAccountName`. A claim name is compared exactly:
`OID` is not `oid`.

The list says what a name is called. It cannot say whether your identity provider
lets a person edit that field. A custom claim named `id` or `uid` is accepted, so
check that people cannot set it themselves. With the override, an `email`
claim is still offered to the directory only when the token says `email_verified`
is true.

### Whose groups count

A group name the sign-in provider reports can be one a stranger registered. If a
rule says `group: admins` and the provider is GitHub, anyone can create an
organisation called `admins`. For a person the feed lists, `scim.groups` says whose
groups they have:

| `scim.groups` | Groups the person has |
|---|---|
| `directory` (default) | The groups SCIM lists. Groups the provider reports are ignored. |
| `provider` | The groups the provider reports. SCIM only decides who may sign in. |
| `both` | Both lists, joined. A name in either list matches a rule. |

Use `provider` when the identity provider's own groups claim is the source of
truth and SCIM only manages who exists. Use `both` only where the provider's group
names are ones nobody else can register.

With `directory`, a role rule for the governed provider matches SCIM group names.
A rule you wrote for a group the provider reports matches nothing, and a deny rule
written that way stops denying. The server logs a warning that names every such rule
at start-up. With `require_provisioned: false`, a person SCIM never listed has no
groups at all in this mode, since the directory is the authority for groups.

Some providers hide groups from the list they give the server: a GitHub
organisation that restricts third-party apps does not show until its owners approve
this one, and GitLab leaves out members with minimal access. A deny rule for a group
the server cannot see does not apply. Approve the application in each organisation
that a deny rule names.

With `require_provisioned: false` a person the feed has never listed can sign in
on the provider's word alone. A person who can rename themselves can leave the
feed's view that way. Keep the default unless you have a reason.

### What a deactivation does

| Event | Effect |
|---|---|
| A user is created | They can sign in, if `require_provisioned` is on or the provider reports them. |
| `active` becomes false | They cannot sign in. Their open sessions stop working on their next request. |
| `active` becomes true again | They can sign in again. Sessions from before the deactivation stay dead. |
| A user is deleted | The same as a deactivation. A later user with the same name does not bring back an old session. |
| The matching name changes | Sessions of the old name stop working. |
| A group changes | The roles its name selects change on the person's next request. |

The revocation is a count for each person. A session records the count it
began under, and is void once the directory's count is higher. A count does not
depend on a clock, so servers whose clocks differ agree on which sessions a
revocation ended.

`require_provisioned` defaults to true: only people the feed has listed may sign
in through the governed provider. Set it to false to let people the feed has
never heard of sign in on the provider's word alone. A person the feed lists
always follows the feed, and a person it removed stays refused.

SCIM governs one provider. Other providers are not checked against it.

### The admin pages

The web app has an Administration group for anyone who holds the `admin` role on a
server that runs the `access` component. It has three pages, and each does only what
the routes above do.

**Access** lists the bindings and adds or removes them. The provider and the roles
are chosen from what the server offers, so a provider that is not configured, or a
role no component declares, cannot be typed. A group name may use `*` inside it, as
in `eng-*`. A person is matched exactly. The switch makes the binding a deny. When
the server refuses a change, the page shows its reason as it is, such as a deny for
the admin role, or a delete that would take away your own. A removal asks first.
Below the list, "Check someone's access" shows the roles a person would hold now. It
does not read the directory, so give it the person's groups.

**Tokens** lists the machine tokens with their component, role, the last four
characters of the secret, expiry and last use. "Make a token" asks for a component,
role, name and an optional expiry, then shows the secret in a dialog that closes only
when you say you have saved it. A revoke asks first. Tokens given at start-up are not
listed.

**Audit log** reads the trail, newest first. Who and Action match exactly, so the
page asks only when you press Filter. "Load older events" reads the next page.

An account without the role does not see the group, and the pages are not routed for
it. The server decides again on every request, so hiding a page is a courtesy and
not the control.

## The audit trail

The server records sign-ins, refused sign-ins, sign-outs, refused sessions, every
binding change and every SCIM write. A refused sign-in names the provider and not
an account, since the account is a name an attacker chose. These entries, and the
entry for an access check that could not be read, are recorded at most once in ten
seconds and once a minute, and the next entry says how many it left out. A record
holds the time, the actor, an action, a target,
an outcome (`ok`, `denied` or `error`) and one line of detail.

The actor is `provider:subject` for a person and `token:name` for a SCIM client.
A secret is never in a record. A control character in a name is replaced by a
space, so one name cannot forge a second line.

Records are kept for 90 days. Change that with `audit.retention`, or set it to
`0` to keep them for ever:

```yaml
audit:
  retention: 2160h
```

Read the trail with `GET /v1/admin/audit`, newest first. It takes `actor`,
`action`, `limit` (1 to 200) and `before` (an event id, for the next page).

A refused SCIM token is recorded at most twice a minute, so a client that tries
secrets cannot fill the table.

The trail is a table in the database, `audit_events`. Anyone who can write to
the database can change it. Send it elsewhere if you need that guarantee.

## Settings

| Setting | Where | Meaning |
|---|---|---|
| `components: [access]` | config | Turns on the admin API. |
| `components: [scim]` | config | Turns on SCIM. Needs a `scim` section and a token. |
| `scim.provider` | config | The provider the feed governs: `oidc`, `saml` or `oauth2`. |
| `scim.match` | config | `userName` (default) or `externalId`. |
| `scim.require_provisioned` | config | Default true. |
| `scim.allow_mutable_key` | config | Accepts a directory key that is not known to stay the same. Default false. |
| `scim.groups` | config | `directory` (default), `provider` or `both`. |
| `scim.base_url` | config | The public address, for the location of each resource. |
| `role_hierarchy` | config | A role and the roles it includes. |
| `roles[].deny` | config | Makes the rule take the role away. |
| `audit.retention` | config | How long to keep the trail. Default 90 days. |
| `-scim-token` | flag | `name:secret` or `name:sha256:<hex>`, repeatable. Also `NITPICK_SCIM_TOKENS`. |
