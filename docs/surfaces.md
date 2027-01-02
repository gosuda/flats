# HTTP API, CLI, MCP and console

The management server serves these surfaces from one mux:

| Path | Surface | `via` recorded in events and approvals |
| --- | --- | --- |
| `/api/` | HTTP API for agents and the CLI | `api`, or `cli` when the request sends `X-Flats-Client: cli` |
| `/mcp` | MCP (Streamable HTTP, stateless) | `mcp` |
| `/console/api/` | the web console's API | `console` |
| `/llms.txt`, `/llms-full.txt`, `/docs/…` | agent discovery documents ([Connecting agents](agents.md#llmstxt)) | none |
| `/metrics` | host metrics in the Prometheus text format ([Metrics](design.md#metrics)) | none |

Everything else under `/` is the console page itself. Core behavior behind
these surfaces (Draft, versions, frozen approvals, result DTOs, provider IDs)
is in the [lifecycle core contract](lifecycle-core-contract.md); who can
decide approvals, and why, is in [Approvals](design.md#approvals).

## Request guards

Every request to the management server must name it in `Host`, and any
`Origin` must be one of those names (see [Approvals](design.md#approvals)).
The management listener also accepts operator-declared
[`console.external_origins`](configuration.md#external-origins-behind-a-reverse-proxy).
For these requests, any Origin must match the declared scheme and the request
hostname/effective port exactly; even another declared origin is refused.
Forwarded headers do not influence admission or link generation.
On top of that:

- **`/api`** refuses browser requests with `Sec-Fetch-Site: cross-site` or
  `same-site`, or an `Origin` other than the requested host (403). Requests
  other than GET/HEAD/OPTIONS must send `Content-Type: application/json`, an
  archive type (`application/gzip`, `application/x-tar`, `application/zip`,
  `application/octet-stream` and their `x-` variants) or an `X-Flats-Client`
  header (415 otherwise). None of these is CORS-safelisted, so a web page
  cannot send them without a preflight, which Flats never grants.
- **`/console/api`** requires `X-Flats-Console: 1`, refuses any
  `X-Flats-Client` header (the CLI and the MCP relay send one), and needs a
  same-origin `Origin` when one is present. Mutations also need
  `Sec-Fetch-Site: same-origin` and an `Origin` header.
- **`/metrics`** is enabled on the management listener by default; configure
  [`metrics.expose_on`](configuration.md#prometheus-metrics) to expose it on
  console domains or declared external origins. Outer Host/Origin guards apply
  to every method. GET and HEAD also apply the `/api` browser rule:
  `Sec-Fetch-Site: cross-site` or `same-site`, or an `Origin` other than the
  requested host, is 403. A scraper sends neither header and needs no credential. After those guards,
  a disabled or excluded endpoint returns 404 for every method, without
  `Allow`. Otherwise GET and HEAD serve metrics; other methods are 405 with
  `Allow: GET, HEAD`. It is never served on a flat's route, a preview or a
  public provider.
- **NetBird console domains and declared HTTP external origins** are plain HTTP, where browsers send no Fetch
  Metadata. Only their handlers mark requests as plain-HTTP console requests;
  on those, a mutation without `Sec-Fetch-Site` is accepted when `Origin` is
  present, uses `http`, and matches the requested host and port (a missing port
  is 80). A present `Sec-Fetch-Site` must still be `same-origin`. The custom
  header still needs a preflight from any other origin, including another flat
  on the same NetBird domain. The loopback listener and Tailscale console
  domains keep the strict rule.
- **Credentials.** After those guards (on `/metrics` after
  `metrics.expose_on`), `/api`, `/mcp` and `/metrics` check a credential that a
  request sends as `Authorization: Bearer` ([Built-in
  authentication](spec/built-in-auth.md)): a client token, or on `/api` the
  local credential of the host CLI, which works only on a loopback request and
  gets 403 elsewhere and on `/mcp` and `/metrics`. A malformed, unknown,
  expired or revoked credential gets 401 `unauthenticated` with
  `WWW-Authenticate: Bearer realm="flats", error="invalid_token"`, never the
  answer of a request without one. A token with the read scope gets `GET` and
  `HEAD` on `/api`, the read tools of MCP and `/metrics`, and 403 `This token
  has the read scope.` for any other method. No token calls the host commands
  under `/api/auth` and `/api/tokens`, setting secret values or network
  origins, the Portal sign-in routes of the host, or `/console/api`, which
  answers a request with `Authorization` 403 `A client token never opens the
  console API.` The host reads no cookie on these paths. This release requires
  no credential yet: a request without one is answered as before.

These checks are CSRF protection, not authentication: a local process that
sends the same headers to the loopback listener can act as the console,
including deciding approvals. A separate operator credential is an open design
item. Whoever can reach an enabled metrics endpoint can read its host and
aggregate figures. Per-flat series, including Private and unpublished slugs,
are included by default; `metrics.per_flat: false` omits them. Allow only
trusted scrapers. Selecting `localhost` means the `host.console_addr` management listener, not caller
authentication, a DNS-name restriction or a source-address filter. A
non-loopback console bind remains reachable there.

The approver recorded with a decision is the tailnet login on a Tailscale
console domain, `netbird:<peer FQDN>` on a NetBird console domain, and none on
the loopback listener (the audit actor is then `console`). An agent decision
under Autopilot records an `autopilot:` value with the agent's name, the
network it arrived on and the client token that authenticated it instead
([Autopilot](design.md#autopilot)). An approval records its requester in
`requested_by`: `token:<name>` for a client token, `cli` for the local
credential, the console's decider for a console request, and nothing for a
request without a credential.

## Errors and status codes

Errors are JSON: `{"error", "category", "problems": [{"path","message","fix"}], "health"}`.
`category` is the typed cause; guide topic `refusal.<category>` explains each.

| Status | Meaning |
| --- | --- |
| 202 | A pending approval was created; the body carries `status: "pending_approval"`, the approval and `approval_url` |
| 400 | Invalid input, including malformed or repeated `expected_revision` |
| 403 | Not allowed from this surface, or a cross-site browser request |
| 404 | Not found, or the host does not manage that feature |
| 409 | Conflict: stale Draft revision, unpublished flat made Public through an approval, not deployed, unavailable, stale approval, provider not permitted or not ready, unconfirmed public stop, unchanged content, provider in use, unusable or changed public instance network, preview while public instance mode is on, a public provider that Portal sign-in excludes |
| 412 | `config_changed`: `config.json` changed since the host read it, or the console page is stale |
| 415 | A mutating `/api` request without a JSON or archive type or `X-Flats-Client` |
| 422 | Bundle validation, a failed health check or runtime start, a board write or import over the disk quota (`board_capacity`), a notebook write over a content limit or the disk quota (`notebook_capacity`), or a sheet write over a sheet limit or the disk quota (`sheet_capacity`) |
| 500 | Server fault |

A failed decision (`POST approvals/{id}/approve`) answers with the error body
plus the persisted `approval`, whose `result_data` carries the typed
`failure_code` (see [Data and result DTOs](lifecycle-core-contract.md#data-and-result-dtos)).

## HTTP routes

Paths are relative to `/api` or `/console/api`. **Both** means the route is
mounted under both prefixes; **console** routes exist only under
`/console/api`; **api** routes only under `/api`.

| Method | Path | Mounted | Purpose |
| --- | --- | --- | --- |
| GET | `/status` | both | `{ok, system, upload_max_bytes}`: host, networks, limits, build version. `system` also holds `portal_require_auth`, the value of that [host setting](configuration.md#configjson), and `portal_refused`, the sorted slugs of the flats that it refuses on Portal now (derived from the stored facts, empty with the setting off, `null` when the host cannot read the store) |
| GET | `/client` | both | Client manifest: server build, client contract, guide and bootstrap revisions, `server_url` ([Updating a client](release.md#updating-a-client)) |
| GET | `/flats` | both | List; `?q=` filters by slug or name |
| POST | `/flats` | api | `{slug, name}` creates an empty flat (201): Private by default, Public with view-only access while public instance mode is on. The console never creates flats |
| GET | `/flats/{slug}` | both | Flat view |
| GET | `/flats/{slug}/document` | both | `?doc=`: live Markdown of a docs flat, or its saved content when not running |
| GET | `/flats/{slug}/draft` | both | Current Private Draft metadata, or 404 |
| POST, PUT | `/flats/{slug}/draft` | both | Complete archive (tar, tar.gz, zip); query `expected_revision`, `git_sha`, `git_dirty`, `message`. 201 `{draft}` normally; public instance publication on save also returns the published version, deployment and flat. No approval is created by a save. Documents are refused here |
| POST | `/flats/{slug}/document` | both | Complete docs archive; replaces the whole live bundle without approval. 201 `{flat}` |
| GET | `/flats/{slug}/board` | api | `get_board` read of a board: `?revision=&frame=&rect=x,y,w,h&ids=a,b&format=full\|outline&cursor=&limit=`; answers `{seq, revision, pending, meta, elements, next?}` |
| POST | `/flats/{slug}/board` | api | An `update_board` body `{op_id, ops, layout?, assets?, if_seq?, message?, replace?}` (assets' `content` in base64; the body at most `upload_max_bytes × 4/3` plus 16 MiB, so one call carries images of about one upload limit in total; send more over several calls or in a data file through the import route); applies at once without approval and creates a missing board. Answers `{revision, seq, ids, layout, results, assets?, created?, warning?}` |
| GET | `/flats/{slug}/notebook` | api | `get_notebook` read of a notebook: `?page=&row=&database=&view=&sort=&filter=&today=&time_zone=&format=&limit=&revision=`, or `?cursor=` (with `op_id=` for a write's mapping) for the next part; `page`, `row`, `database` and `view` take an id or a JSON reference. Answers the `get_notebook` result |
| POST | `/flats/{slug}/notebook` | api | An `update_notebook` body `{op_id, ops, guards?, message?, assets?}`; applies at once without approval and creates a missing notebook. Answers the `update_notebook` result. A refusal answers 400 (`invalid`, `not_notebook`), 403, 404, 409 (`conflict`), 422 (`notebook_capacity`) or 503 (`unavailable`) |
| GET | `/flats/{slug}/sheet` | api | `get_sheet` read of a sheet: `?tab=&range=&format=json\|csv&include=shown,formats,widths&limit=&revision=`, or `?cursor=` (with `revision=` for a cursor of a revision read) for the next page. Without `tab` it lists the tabs. Answers the `get_sheet` result |
| POST | `/flats/{slug}/sheet` | api | An `update_sheet` body `{state, ops, op_id?, message?, guard?}` without `slug`, at most 8 MiB; applies at once without approval and creates a missing sheet. Answers `{result, revision, pending, created?, flat?}`, where `result` is the `update_sheet` result and `flat` is the new flat with its address when the call created the sheet. A refusal answers 400 (`invalid`, `not_sheet`), 403, 404, 409 (`conflict`), 422 (`sheet_capacity`) or 503 (`unavailable`), with `reason`, `retry` and, for a limit, `limit`, `max` and `value`. A body over 8 MiB answers 422 `sheet_capacity` with `limit: "call_bytes"`, and `value` when the request declares its length |
| POST | `/flats/{slug}/board/import` | api | A board data file as the raw body (`.zip`, up to `upload_max_bytes × 4`, streamed to a temporary file); query `mode` (`add`, the default, or `replace`) and `op_id` (random when absent; resending with the same `op_id` imports once); applies at once without approval and creates a missing board |
| POST | `/flats/{slug}/versions` | both | `{revision, hash?}` (revision 0 selects current): 202 `create_version` request. Creates the version without deploying it |
| GET | `/flats/{slug}/versions` | both | Retained versions, `[]` when none |
| GET | `/flats/{slug}/versions/{n}` | both | One version |
| GET | `/flats/{slug}/versions/{n}/files/{path}` | both | One file of a version (thumbnails), served sandboxed |
| DELETE | `/flats/{slug}/versions/{n}` | both | Non-live version: agents get a 202 `delete_version` request; the console deletes directly (200) |
| POST | `/flats/{slug}/deploy` | both | `{version}` (`version > 0`): 202 `activate` request for an existing version |
| POST | `/flats/{slug}/rollback` | both | `{version, restore_data}` (0 = previous live): 202 `rollback` request; data is kept unless `restore_data` |
| GET | `/flats/{slug}/deployments` | both | Deployment history |
| POST | `/flats/{slug}/previews` | both | `{target: "draft", version: 0}` or `{version: n}`: 201 Private preview, or 409 while public instance mode is on. There is no Public Draft route |
| GET | `/flats/{slug}/previews` | both | Open previews |
| DELETE | `/previews/{host}` | both | Close a preview |
| POST | `/flats/{slug}/visibility` | both | `{visibility, access?, reason}`: 202 `set_visibility` request in either direction; `access` is `view` (default for Public) or `edit` (boards and documents only, anyone can edit: [boards](spec/board-public-edit.md), [documents](spec/docs-public-edit.md)); the same visibility and level answers 200 `status: "done"`, `visibility unchanged`; Public for an unpublished flat is 409 |
| POST | `/flats/{slug}/rename` | both | `{slug}` changes the slug; the old one redirects |
| DELETE | `/flats/{slug}` | both | `?reason=`: agents get a 202 `delete` request; the console deletes directly (200) |
| GET | `/flats/{slug}/logs` | both | Events; `?kind=&after=&limit=` |
| GET | `/flats/{slug}/env` | both | `{env: [{name, value, updated_at}], note}`; ordinary values only |
| PUT, DELETE | `/flats/{slug}/env/{name}` | both | `{value}` (any string, including empty); applies at the next activation |
| GET | `/flats/{slug}/network` | both | `{origins, updated_at, note}`: server HTTP(S) origin grants |
| PUT | `/flats/{slug}/network` | both | `{origins: [...]}`, `[]` clears. Console, or the CLI on loopback; 403 otherwise |
| GET | `/flats/{slug}/secrets` | both | Secret names and update times, and `inject: {origin, header}` for an injected secret; values are never returned |
| PUT, DELETE | `/flats/{slug}/secrets/{name}` | both | `{value, inject?: {origin, header}}`. `inject` makes an injected secret, which the host adds as `header` to each `fetch` to `origin` and keeps out of `env`; a value without `inject` keeps a stored binding. 409 for a binding on a readable secret, another binding, or a binding that another secret has. Console, or the CLI on loopback; 403 otherwise |
| GET | `/flats/{slug}/stats` | both | `?days=` (1–365, default 30): daily page views, top paths and `usage` (below) |
| GET | `/flats/{slug}/snapshots` | both | Data snapshots taken before deploys |
| POST | `/flats/{slug}/providers` | both | `{provider, permitted}`: per-flat network permission. Console only: other surfaces get 403 |
| GET | `/flats/{slug}/signin` | both | The [Portal sign-in](networking.md#portal-sign-in) of the flat with its allowlist: `{provider, issuer, client_id, allow, client_secret, hosts, callback_urls, seq}`. `client_secret` is `{name, issuer, client_id, updated_at}`, the binding of a stored OIDC client secret and never its value, or `null`; `hosts` are the Portal host names, and `callback_urls` their OIDC callback URLs for `oidc`. The console, or a caller on loopback; 403 for a remote caller |
| POST | `/flats/{slug}/signin` | both | `{provider: "oidc", issuer, client_id, allow, reason?}`, `{provider: "credential", allow, reason?}` or `{provider: "", reason?}` (off): 202 `set_signin` request, which only the operator decides in the console; the stored setting answers 200 `status: "done"`, `sign-in unchanged`. A member that the provider does not take, a missing member and a value outside the rules are 400. The console, or a caller on loopback; 403 for a remote caller. Under `/api` the approval in the answer has its settings without their entries |
| PUT, DELETE | `/flats/{slug}/signin/secret` | api | PUT `{value, issuer, client_id}` stores the OIDC client secret of sign-in, bound to that issuer and client ID; DELETE removes it, and answers 404 when there is none. Both apply at once without approval. The CLI on loopback only; 403 otherwise, and the console has no route |
| POST | `/flats/{slug}/signin/links` | both | `{subject, expires?}`: 201 `{url, subject, host, expires_at}`, an access link of a `credential` sign-in for one subject of the allowlist, which only this answer holds. `expires` is an RFC 3339 time from 1 minute to 90 days away, 7 days when missing or empty. 409 for another provider, for a flat without a Portal route with a ready relay, and for a Portal route without a host name that only the flat can hold, which is every route today ([Portal sign-in](spec/portal-sign-in.md#current-state)). Console only: `/api` callers get 403 |
| POST | `/flats/{slug}/signin/revoke` | both | Gives the Portal identity of the flat a new token secret, which ends every sign-in session and access link; `done` with `no Portal identity` when the flat has no identity file. No approval. The console, or a caller on loopback; 403 for a remote caller |
| GET | `/approvals` | both | `?status=pending\|approved\|rejected\|failed`. Under `/api` a `set_signin` approval shows its settings with the number of entries, never an entry |
| GET | `/approvals/{id}` | both | Poll one approval, with a `set_signin` approval as above |
| POST | `/approvals/{id}/approve`, `/approvals/{id}/reject` | console | Decide. Answers the approval with `decided_by` |
| POST | `/flats/{slug}/name` | console | `{name}`: display name |
| PUT | `/flats/{slug}/listing` | console | `{listing}`: `default`, `hidden` or `listed` relay listing of the Portal route |
| GET, PUT | `/flats/{slug}/version-quota` | console | GET is the flat view; PUT `{version_quota: n\|null}` (null follows the host) |
| GET, PUT | `/flats/{slug}/revision-quota` | console | Documents, designs, boards, notebooks and sheets: `{revision_quota, pin_quota}` overrides (`n\|null`) with the host defaults and pin count |
| GET | `/flats/{slug}/public-edit` | console | Boards and documents: whether anyone-can-edit can take effect now: `{problems, disk_quota, revision_quota, pin_quota, pins, safe_point, safe_point_pinned, listed}` |
| GET | `/providers` | console | Host providers: grant, backend status, hosts and provider settings. Both reverse proxy kinds also carry `address` (the bound listener, or `proxy.addr` while none is bound), `template` and, after a failed bind at start, `bind_error` |
| PUT | `/providers/{id}` | console | `{enabled}` with the settings ETag in `If-Match` |
| PUT, DELETE | `/providers/zrok/account` | console | `{token}` connects or replaces the zrok account; DELETE disconnects (`?force=1` removes a stale environment locally) |
| GET | `/keys` | console | Operator keys: state, source, time and identity, never values |
| PUT, DELETE | `/keys/tailscale`, `/keys/netbird` | console | `{key}` stores, replaces or removes the Tailscale auth key or NetBird setup key |
| DELETE | `/keys/netbird/legacy-peer` | console | Dismiss the notice about an earlier version's shared NetBird peer |
| GET | `/console-domains` | console | Per provider: domains, retiring names, whether the network is on, pin; plus the domain the request came through, whether it came over loopback, pending approvals, the preferred console (`preferred`, `preferred_state`, `link_url`) and the ETag |
| POST | `/console-domains` | console | `{provider, name}` (provider defaults to `tailscale`) with `If-Match` |
| DELETE | `/console-domains/{provider}/{name}` | console | With `If-Match`; answers `{etag, redirect}` |
| PUT | `/console-domains/preferred` | console | `{preferred}`: `local`, `tailscale:NAME`, `netbird:NAME` or `""` for none, with `If-Match`; answers `{etag}` |
| GET, PUT | `/settings` | console | Read or save `config.json` settings (below) |
| POST | `/settings/impact` | console | What the next pruning would remove with the candidate settings; writes nothing |
| GET | `/experiments/autopilot` | console | The Autopilot settings ([Experiments routes](#experiments-routes)) |
| PUT | `/experiments/autopilot` | console | `{enabled: true, confirmed_allowed: [...]}` turns Autopilot on with the operations the confirmation listed; `{enabled: false}` turns it off |
| PUT | `/experiments/autopilot/operations/{op}` | console | `{allowed}` allows or disallows one operation |
| PUT | `/experiments/autopilot/guide` | console | `{guide}` saves the operation guide |
| GET | `/experiments/public-instance` | console | Public instance status, including the default public network and the number of Private flats ([Experiments routes](#experiments-routes)) |
| PUT | `/experiments/public-instance` | console | `{enabled: true, confirmed_network: "<provider ID>"}` turns the mode on; `{enabled: false}` turns it off |

Approval outcomes, frozen parameters and the `result_data` enums are defined in
the [lifecycle core contract](lifecycle-core-contract.md). Version creation,
activation, rollback, visibility in both directions, deletion and version
deletion requested by an agent wait for a console decision, or, while
Autopilot allows the operation, for an agent decision
([Autopilot tools](#autopilot-tools)). The console does
not skip the approval request: for those same actions it creates the request
and approves it at once (its confirm dialog is the decision), except flat
deletion and version deletion, which it applies directly. A change of the Portal sign-in of a flat
waits for a console decision only; no agent decides it. Previews, provider
permissions, the Portal listing, and the client secret, the access links and
the revocation of Portal sign-in take effect immediately.

### Response details

- **Flat view.** Adds to the stored flat `publication`, `live_version`,
  nullable `draft`, `providers`, `connection_state`, `endpoints` (see
  [Network contract](lifecycle-core-contract.md#network-contract)),
  `private_url`, `public_url`, `versions`, `version_quota` (override),
  `effective_version_quota`, `version_count`, `next_version`, `latest_version`,
  `latest_deployed`, `disk_bytes`, `running` and `portal_listing` /
  `portal_hidden` (the listing Flats asks the relays for, not what they show).
  While Portal sign-in is on, it adds `sign_in`: `{provider, issuer,
  client_id, allow_count, client_secret?: {name}}`, with the number of
  allowlist entries and never an entry. It protects the Portal URL only.
  Visibility outputs are `private` or `public`; legacy listed/unlisted inputs
  are stored as public. URLs are never authorization or proof of publication.
  A flat created by public instance mode carries
  `created_public_instance: true` for its lifetime, omitted otherwise. While public instance mode is
  on, the view adds `private_links_off: true`,
  returns an empty `private_url`, clears `private_state` and `private_detail`
  and lists only public endpoints. The flag is absent while off. A Private
  flat reports `connection_state: "unavailable"`; a Public flat reports only
  its public connection state, never a private fallback. A never-deployed
  website or page can be Public and Unpublished, with `live_version` 0, an
  empty `public_url` and `connection_state: "unavailable"`. Preview results
  also clear their URLs. Stored grants and old event texts do not change.
- **Draft saves.** The receipt describes the exact saved content: `type`,
  `flat`, `revision`, `hash`, `size`, `files`, `kind`, git metadata, `message`,
  `saved_at`. GET `draft` reads the current Draft with `base_version`,
  `dirty`, `created_at` and `updated_at`. A stale `expected_revision` is 409
  and leaves the Draft unchanged; an invalid archive is 422 with problems and
  also keeps the Draft. A `deploy` query parameter on a save is refused.
- **Version deletion.** Can answer `status: "cleanup_pending"` and
  `cleanup_pending: true` (also in an approved deletion's `result_data`) when
  the version is already deleted but storage cleanup is incomplete. Do not
  repeat the deletion: repair the reported storage issue and restart the host.
  Guarded storage changes are blocked while the `.version-delete-N` staging
  folder remains; a repeated cleanup failure can prevent host startup.
- **Stats.** Besides `page_views` and `top_pages`, `stats` returns `usage`
  for the same `?days=` window ([Metrics](spec/metrics.md#flat-usage)):
  - `days`: one entry per UTC day with usage (days without it are omitted):
    `day`, `requests`, `status` (counts by `1xx` … `5xx` and `closed`),
    `rate_limited`, `cpu_seconds` and `memory_peak_bytes`.
  - `totals` for the period: `requests`, `errors` (`5xx` only),
    `error_rate` (`null` with no requests), `p50_ms` and `p95_ms`
    (interpolated from the response-time histogram, `null` when no request
    was timed; days recorded before the histogram's buckets changed give no
    percentiles), `cpu_seconds` and `memory_peak_bytes`. In `days` and
    `totals`, `cpu_seconds` and `memory_peak_bytes` are omitted where that
    figure is not measured, never reported as zero.
  - `now`: `cpu` and `memory` are `measured`, `not_separate` (websites,
    pages, designs, boards, notebooks and sheets, which run inside the host process; the other `now`
    fields are then omitted) or `unsupported` (memory on hosts other than
    Linux). With a worker: `state` (`running`, `starting`, `quiescing`,
    `sleeping`, `backoff` or `stopped`; diagnostic only, `running` in the
    flat view keeps its meaning), `workers`, and with measured memory
    `memory_bytes`, `memory_sampled_at` and `memory_stale` (no sample for 60
    seconds).

  A `closed` request is one whose visitor left before the response was sent;
  it is not an error. WebSocket connections and event streams count with
  their status but are left out of response times. Reading `stats` never
  wakes a sleeping document and never writes usage; it includes usage not yet
  persisted. When usage cannot be read, `stats` omits `usage` and still
  returns page views.
- **Settings.** `GET settings` returns the settings, defaults,
  `apply_on_restart`, `pending_restart` (sorted editable restart-only settings
  whose saved value currently differs from the running host, `[]` when none),
  `apply_on_provider_start` (the Portal relay and name settings while Portal
  has not started in this process yet, `[]` afterwards) and `config` (mode,
  ETag, `changed_on_disk`, read-only host, network, `proxy.addr` and credential
  values without paths, per-key sources and flag pins). `proxy_url_template` is
  one of the settings, so only the console can change it, and so are
  `portal_hide` and `portal_require_auth`, which apply at once, and
  `portal_name_suffix`, which is in `apply_on_restart`. `PUT settings` saves to
  `config.json` and returns `applied`, `restart_required`, `pending_restart`
  and `apply_on_provider_start` (all JSON arrays). A changed restart-only
  setting enters `restart_required` only when it is in `pending_restart` after
  the save; reverting a restart-only setting to the running host's value, or
  saving Portal relay and name settings before Portal first starts in this
  process, puts the key in `applied` instead. Changes send `If-Match`; 412
  means `config.json` changed or the page is stale, and 409 means a flag of a
  service started without `--config` pins the key.

### Experiments routes

Experiments routes exist only under
`/console/api` (`/api/experiments/...` is 404) and pass the console guard, so
the CLI, API clients and requests without `X-Flats-Console` get 403. MCP has
no tool for them. The four `/experiments/autopilot` routes read and change
the [Autopilot](design.md#autopilot) settings. Each answers those settings:

```json
{"autopilot": {
  "enabled": true,
  "allowed": ["create_version", "deploy"],
  "guide": "Approve deploys of PR preview flats only.",
  "guide_max": 4000,
  "updated_at": "2026-10-24T09:00:00Z"
}}
```

`allowed` lists operation IDs in bit order, `[]` when none; `updated_at` is
omitted until the first change. The GET reads the database, not a cached copy.
Bodies refuse unknown fields. A missing `enabled`, `allowed` or `guide`,
`confirmed_allowed` missing when turning on or present when turning off, an
unknown operation ID, or a guide over 4,000 code points is 400 `invalid`.
Turning on with a `confirmed_allowed` that differs from the stored operations
is 409 `conflict` and changes nothing. A change takes effect for the next MCP
request, and Flats writes it to the host log without the guide text.

`GET` and `PUT /experiments/public-instance` read and change
[public instance mode](design.md#public-instance-mode). Both answer:

```json
{"public_instance": {
  "enabled": true,
  "network": "portal",
  "usable": true,
  "reason": "",
  "private_flats": 2,
  "updated_at": "2026-10-24T09:00:00Z"
}}
```

`network` is the default public provider ID, or an empty string. `usable`
means it is a public provider permitted by the host, not that a route is
ready. When false, `reason` explains why. `private_flats` counts flats that
would have no working link while the mode is on. `updated_at` is omitted
until the first change. GET reads the stored row, current network settings
and the flat count, not the cached mode alone.

PUT requires a single JSON object with `enabled`. Turning on also requires
the string `confirmed_network`; turning off refuses that member. Missing,
null, wrong-typed or unknown fields are 400 `invalid`. An unusable network
or a confirmed ID that no longer matches the default is 409 `conflict`,
without a change. Successful changes take effect before PUT returns and
write a host-log line with the actor and time. A repeated unchanged state
writes and logs nothing. Neither route changes Autopilot.

## CLI

`flats <command>` calls the HTTP API (the CLI sends `X-Flats-Client: cli`).
`flats serve` runs the host itself (`flats worker` is the process it starts
for server flats); `flats config`, `flats key`, and
`flats secret restore-key`, `rotate-key` and `reset` edit the host while it is stopped, and `flats audit ls` and
`flats audit export` read its audit log and approval records
([Configuration and storage](configuration.md)).

| Command | Effect |
| --- | --- |
| `save-draft <slug> <dir\|archive> [--expected-revision n] [--message m]` | Save complete output as the Private Draft |
| `draft <slug> [<dir\|archive>] …` | Read Draft metadata, or save like `save-draft` |
| `get-draft <slug>` | Read Draft metadata |
| `save-document <slug> <dir\|archive> [--message m]` | Replace a whole live docs bundle |
| `board get <slug> [--outline] [--revision n]` | Read every page of a board's elements, or of an earlier revision |
| `board apply <slug> <ops.json> [--message m]` | Send an `update_board` body to a board, creating it when missing; a body without `op_id` gets a random one |
| `board import <slug> <file.zip> [--replace] [--op-id id]` | Import a board data file; adds with new ids unless `--replace`. Prints the operation id it used (random unless `--op-id`); resending with the same `--op-id` imports once |
| `notebook get <slug> [--page id\|--row id\|--database id] [--view id\|--sort json --filter json] [--today day\|--time-zone name] [--format structured\|markdown] [--limit n] [--revision n]` | Read a notebook's page tree, one page, one row with its blocks or one database, following every continuation; `--cursor c [--op-id id]` reads one continuation or a write's mapping |
| `notebook apply <slug> <ops.json> [--message m] [--op-id id]` | Send an `update_notebook` body to a notebook, creating it when missing; a body without `op_id` gets a random one, and resending with the same `--op-id` applies once |
| `sheet get <slug> [--tab name] [--range A1:D9] [--format json\|csv] [--include shown,formats,widths] [--revision n] [--limit n] [--output file]` | Read a sheet's tab list or the cells of a tab, following every continuation and printing one result. With `--format csv` it writes a CSV file that starts with the byte order mark, to standard output or to `--output` |
| `sheet apply <slug> <ops.json> [--state s] [--op-id id] [--message m]` | Send an `update_sheet` body `{state, guard, ops}` to a sheet, creating it when missing; the flags override the file's `state`, `op_id` and `message`. A body without `op_id` gets a random one, and resending with the same `--op-id` applies once |
| `create-version <slug> [--revision n] [--hash h]` | Request a new version from the Draft |
| `deploy --flat <slug> --version <n>` | Request activation of a saved version; a directory argument is refused with guidance to save and create a version first |
| `rollback <slug> [--to n] [--restore-data]` | Request activation of an earlier version |
| `delete-version <slug> --version n` | Request deletion of a non-live version |
| `versions`, `list`, `info`, `logs [--follow]` | Read |
| `preview <slug> [--version n]` | Open a Private preview; 0 (default) is the current Draft |
| `visibility <slug> private\|public [--access view\|edit] [--reason r]` | Request a visibility change; `--access edit` lets anyone edit a Public board |
| `rename <slug> <new-slug>`, `delete <slug> [--reason r]` | Rename; request deletion |
| `env`, `network`, `secret` | Manage server settings; changing `network` origins or `secret` values works only from the host itself (loopback). `secret set <slug> <NAME> --origin URL --header NAME` makes an injected secret, and `secret ls` shows its binding in the column `INJECTED` ([Calling external APIs](external-api.md)). `secret backup-key`, `restore-key [--out file]`, `rotate-key [--out file] [--password-file path] [--yes]` and `reset` work on the data directory and never call the host. They find the key at `host.secret_key_path` when it is set, and `restore-key --out` writes the recovered key to a new file instead ([Recovering a lost secret.key](configuration.md#recovering-a-lost-secretkey), [Keeping the key outside the data directory](configuration.md#keeping-the-key-outside-the-data-directory)). `rotate-key` makes a new key and seals every flat secret and operator key value again under it while the host is stopped, and `rotate-key --out` writes the new key to a new file when it cannot write the key file ([Rotating the key](configuration.md#rotating-the-key)) |
| `signin show <slug> [--json]`, `signin set <slug> oidc --issuer URL --client-id ID --allow ENTRY [--allow ENTRY ...]`, `signin set <slug> credential --allow SUBJECT [--allow SUBJECT ...]`, `signin off <slug>` (`set` and `off` take `[--reason r]`), `signin secret set <slug> --issuer URL --client-id ID`, `signin secret rm <slug>`, `signin revoke <slug>` | The [Portal sign-in](networking.md#portal-sign-in) of a flat. `show` prints the setting with its entries, the binding of the client secret, the Portal host names and the callback URLs, and `--json` the API response. `set` and `off` request a change that only the console approves (exit 3). `secret set` reads the OIDC client secret as `secret set` does and binds it to the issuer and the client ID. `secret set`, `secret rm` and `revoke` apply at once without approval, and they work only from the host itself (loopback). No command issues an access link. A missing flag, a flag that the provider does not take and an extra argument are usage errors; an older host gets a message that it is older than the command |
| `audit ls [--since time] [--kind kind] [--flat slug] [--flat-id id] [--limit n] [--json] [--config path\|--data dir]` | List the audit log of secret and key operations, oldest first. Works on the data directory, with the host running or stopped, and never calls the host ([Audit log](configuration.md#audit-log)) |
| `audit export [--since time] [--config path\|--data dir]` | Write the audit log and the approval records as JSON lines, oldest first, up to 30 seconds before now, and print that time on standard error for the next `--since` ([Audit export](configuration.md#audit-export)) |
| `backup --out path [--exclude-secret-key] [--config path\|--data dir]`, `backup --verify path` | Copy the data directory of a running or stopped host into a new folder with a manifest, or check such a copy. With `host.secret_key_path` the key is outside the copy. Works on the data directory and never calls the host ([What to back up](configuration.md#what-to-back-up)) |
| `approvals [--status s]` | List approvals (read-only) |
| `status`, `install`, `uninstall`, `connect`, `mcp`, `mcp-config` | Host and client setup ([Connecting agents](agents.md)). `connect` chooses the host the CLI and `mcp` use, and with `--token-stdin`, or at a prompt when the host asks for one, saves a client token with it; `mcp-config` prints the agent setup commands, and for a host that is not at a loopback address how each client sends a client token. A command that calls the API of the host sends `FLATS_TOKEN`, else the local credential when the URL is the loopback address and port of the host's `cli.credential`, else the token saved for the same origin. `mcp` sends `FLATS_TOKEN` or the saved token and never the local credential, and `connect` sends only the token that it saves. While `portal.require_auth` is on, `status` adds a note line that names the flats that Portal does not serve (at most 10) |
| `agent-setup docs [--agent a] [--scope user\|project] [--dry-run] [--yes] [--undo]` | Make Flats the document tool of Claude Code, Codex, Cursor or Antigravity (`agy` alias). It prints a plan and changes files on this machine only after you confirm; `--undo` reverses it ([Use Flats for documents](agents.md#use-flats-for-documents)) |
| `client check`, `update`, `skill sync`, `version` | Client freshness ([Updating a client](release.md#updating-a-client)) |

`flats help` lists the commands, then names `status` and `mcp-config` before the
exit codes. `flats help <command>` prints the usage line, the synopsis and, for
`connect`, `mcp`, `mcp-config`, `client`, `agent-setup`, `signin`, `auth` and
`token`, a longer description. `flats <command> -h` prints the same for commands that take flags,
then lists the flags. Subcommand groups such as `board`, `notebook`, `sheet`, `config`,
`env`, `key`, `network` and `secret`, and `serve`, handle `-h` themselves.

Exit codes: 0 success, 1 error, 2 usage, 3 pending approval, 78 configuration
the operator must fix. Every request that waits for approval exits 3 in text
and JSON modes, with the approval URL, its status and how to poll it. A pending
Private-to-Public request says that internet access begins only after approval;
it never describes the flat as already Public. For a flat with Portal sign-in
on, it prints the pending notice of the host, which says that the flat becomes
Public behind sign-in. The CLI has no approve, reject,
provider-permission, key, access-link or Experiments command against a running host.
While public instance mode is on, text output uses the public URL with its
notice, or reports `no link yet (<connection_state>)`; it never prints a
private link. Preview creation is refused, and successful creation still
exits 0 when the flat was saved but its public exposure failed.

## MCP

Tools (names are the registered `Name` values):

| Group | Tools |
| --- | --- |
| Client | `check_client`, `get_client_skill`, `guide` |
| Read | `list_flats`, `get_flat`, `list_versions`, `get_draft`, `get_logs`, `get_approval`, `get_network`, `list_env`, `list_secrets` |
| Websites and pages | `create_flat`, `save_draft`, `save_draft_from_dir` (callers on the host's loopback only), `save_page`, `create_version`, `deploy`, `rollback`, `delete_version`, `open_preview` |
| Documents | `save_document`, `get_document`, `update_document` |
| Designs | `save_design`, `get_design` |
| Boards | `get_board`, `update_board`, `get_board_share`, `import_board` |
| Notebooks | `get_notebook`, `update_notebook` |
| Sheets | `get_sheet`, `update_sheet` |
| Revisions (documents, designs, boards, notebooks and sheets) | `list_revisions`, `get_revision`, `pin_revision`, `rollback_revision` |
| Flat settings | `set_visibility`, `delete_flat`, `set_env`, `delete_env` |
| References | `get_runtime_reference`, `get_content_types` (also resources `flats://docs/runtime-api/v1` and `flats://docs/content-types/v1`) |
| Autopilot, only while it is on | `approve_request`, `reject_request` ([Autopilot tools](#autopilot-tools)) |

Saves contain complete inline files or validated host build-directory content.
Typed output names Draft content only as `draft`; there is no version 0.
Document saves return `flat` without a Draft or version. Version operations use
positive numbers and return the pending approval, its status and link. There is
no provider-permission, settings or key tool, no decision tool except the
Autopilot tools while Autopilot is on, and the MCP handler never gains console
authority. No tool changes the Portal sign-in of a flat, sets its client
secret, issues an access link or ends its sessions. With public instance mode off, the server instructions describe
Private URLs as Local loopback or explicitly permitted Tailscale, NetBird or
reverse proxy routes, and pending visibility notices use the future tense. Removed tools (`save_version`,
`save_version_from_dir`, `publish`) have no aliases.

Portal sign-in in MCP texts: `get_flat` and `list_flats` carry `sign_in` while
it is on, with `allow_count` and never an entry of the allowlist, and their
descriptions, the `sign_in` schema and a line of the `get_flat` text say that
it protects the Portal URL only. Every output that holds an approval
(`get_approval`, the Autopilot tools and the pending results) shows a
`set_signin` approval with the provider, the issuer, the client ID and the
number of entries of each setting. For a flat with sign-in on, the notices say
that only the visitors that its sign-in allows can open it on its Portal
address, and the texts that say who can edit a Public flat name the visitors
who pass its sign-in ([Portal sign-in](spec/portal-sign-in.md), rule 61). The
server instructions say that a Public route behind Portal sign-in is the
exception to "Public is NOT access control".

Revision management of documents, designs, boards, notebooks and sheets also happens inside the
flat's own Private route while private links are enabled; see
[Revision store](revision-store.md). While public instance mode is on, those
browser routes are disabled, but MCP revision operations keep working.
`rollback_revision` on a board, notebook or sheet answers `{status, revision}`, or `{status,
warning}` without a revision when the restore applied but its revision is not
recorded yet (import pending, or already deleted by retention); it must not be
resent.

### MCP mode variants

MCP caches four server variants for each upload limit, keyed by Autopilot and
public instance on/off. An upload-limit change clears the cache. Each HTTP
request reads both modes once, gets the matching server and uses the same
copy for its guide pages, guide revision, `check_client`, `get_client_skill`
and `get_approval` texts. Switches and the
operation guide, and the public instance network ID and label, are read per
request, so changing them rebuilds no server. The server instructions name no
network. Autopilot replacements apply before public instance replacements.
With both modes off, instructions, tools/list schemas and texts, guide pages
and the guide revision are byte-identical to a host without these modes.
Each instruction variant is limited to 2,300 bytes.

### Autopilot tools

With Autopilot off, every tool, schema, instruction, guide page and result
keeps the behavior of a host without Autopilot. Public instance mode applies
its own independent text changes when on.

While Autopilot is on, the server adds two tools:

| Tool | Input | Result |
| --- | --- | --- |
| `approve_request` | `id` (the approval ID), `agent` (the agent's own name, 1 to 100 characters, recorded as given and not verified) | The approval as `get_approval` returns it, after it applied as a console approval would |
| `reject_request` | The same | The rejected approval; nothing is applied |

Both are idempotent; `approve_request` is marked destructive. They decide
only approvals whose operations the operator allows
([Autopilot](design.md#autopilot)). An approval that the decision claimed but
whose operation failed is a normal result with `status: "failed"`, and its
text names the `failure_code`. A failure that wraps a conflict is the
exception: as in the console, the call is a tool error with its category (for
example `stale_approval`, `public_edit_blocked` or `public_stop_unconfirmed`),
and the approval is recorded `failed`. Other refusals are tool errors with category
`invalid`, `not_found`, `conflict`, `autopilot_off`,
`autopilot_not_allowed` or `autopilot_self_decision`, which refuses a decision
by the client token that requested the approval. Every network that serves
`/mcp` reaches the tools; there is no loopback check. MCP keeps no sessions: a
client sees a changed tool list when it lists tools again. If a call reaches the
on server after Autopilot was turned off, the host refuses it as
`autopilot_off`. The off server answers `approve_request` as an unknown tool.

The other texts change only while Autopilot is on:

- The server instructions, the descriptions of `deploy`, `create_version`,
  `delete_version`, `rollback` (with its `restore_data` field), `set_visibility`,
  `delete_flat` and `guide`, and guide topics `approvals`, `rollback-data`,
  `index`, `board`, `docs`, `static` and `client-update` drop the sentences
  that say only the operator decides, that MCP has no approval tool or that
  agents ask the user first. Each change is an exact replacement of a
  substring of the off text; a test requires each substring to occur exactly
  once, and another fails if an on text keeps an operator-only phrase. The six
  request tools also say that an agent may decide them with
  `approve_request`. `topic.instructions` shows the on instructions.
- `guide` serves `topic.autopilot`, listed after `topic.approvals`, and the
  refusal pages `refusal.autopilot_off` and `refusal.autopilot_not_allowed`.
  Their source is `docs/agent/autopilot.md`, outside the topic directory, so
  the off guide and the generated references never contain them.
  `topic.autopilot` holds the rules, the operations allowed now and the
  operation guide in a fence one backtick longer than the guide's longest
  backtick run. It says that its rules take precedence over the runtime
  reference, the content types reference and `llms.txt`, which keep their
  text.
- The guide revision is a hash of the off revision, the Autopilot page and
  replacements, the allowed operation IDs and the operation guide. `guide`,
  `check_client`, `get_client_skill` and `GET /client` report it, so changing
  a switch or the guide while on makes clients see `guide_status:
  refresh_required`, and turning Autopilot off returns them to the off
  revision.
- `check_client` adds an `autopilot` member, `{enabled, allowed, read: "guide
  topic.autopilot"}`; every other field keeps its name, type and meaning.
- `get_approval` on a pending approval whose operations are all allowed says
  that the operator or an agent with `approve_request` or `reject_request` can
  decide it. On an `applying` approval decided by an agent it names the agent
  decider. Other texts and the structured output do not change.

### Public instance texts

Public instance mode adds no creation, approval or settings tool. While on,
it changes the server instructions and the descriptions of `create_flat`,
`save_draft`, `save_draft_from_dir`, `save_page`, `save_document`,
`save_design`, `update_board`, `import_board`, `open_preview` and
`set_visibility`. These texts say that new flats start Public with view-only
access on the default public network and that private links and previews are
disabled. Saving a Public website or page created by the mode publishes the
next numbered version without approval. Flats created before the mode keep
approved version creation and deployment, as do marked flats saved while
Private or while the mode is off. A `create_flat` page starter is not
published. Shared input-field descriptions keep their off text.

`guide` adds `topic.public-instance`, whose network ID and label are rendered
per request, and a refusal page for `open_preview` while the mode is on.
Those pages and the refusal category are absent on off servers. Public
replacements also update topics `approvals`, `index`, `docs`, `board`,
`canvas`, `page`, `static`, `preview-verify` and `preview-check` wherever they
promise Private creation, Private links or previews. `topic.instructions`
shows the selected instructions. The guide revision includes public instance
content and the network only while on. Turning the mode off returns to the
revision for the remaining Autopilot state.

`check_client` adds `public_instance` only while on, with `enabled: true`,
`network` and `read: "guide topic.public-instance"`. With both modes on, it
reports both that member and `autopilot`. Address-bearing tool results use
the public URL with `public_notice`, or say that the public link is not open
yet and name the connection state and detail. Exposure failure does not make
a successful creation a tool error. A published save reports its version
number and public link with `public_notice`, or the not-open state, instead
of instructions to request version/deploy approvals. Publication failure is
a failed save: API uses the cause's error status, MCP returns a tool error
and CLI exits non-zero. Each reports the saved Draft revision and cause;
the live version and previous version list are unchanged. Mode-off and
ineligible-flat save texts keep their original wording. `open_preview` is
refused with a conflict
explaining that previews are private links and public instance mode is on.
Making a flat Private still uses its approval and can leave it with no
working link.

The runtime reference, content types reference and `llms.txt` documents stay
fixed. `topic.public-instance` states that its rules take precedence over
them. While the mode is off, none of its instruction, tool, result or guide
text changes apply. With both modes on, both sets of texts apply and every
approval other than initial Public creation and publication on save remains
necessary. Publishing on save is independent of Autopilot switches; explicit
version creation and deployment still request approvals.

### Board tools

| Tool | Input | Result |
| --- | --- | --- |
| `create_flat {type: "board"}` | `slug`, `name` | An empty board (revision 1, `created`), Private by default or Public with view-only access while public instance mode is on |
| `get_board` | `slug`, `revision?`, `frame?`, `rect?`, `ids?`, `format?` (`full` or `outline`), `cursor?`, `limit?` | `{seq, revision, pending, elements, next?}`; each element carries `ver` for guards |
| `update_board` | `slug`, `op_id`, `ops`, `assets?` (`[{ref, content}]`, `content` in base64; image elements give the ref as `asset`; images of about one `upload_max_bytes` in total per call, as the request is at most `upload_max_bytes × 1.5` plus 1 MiB), `layout?`, `if_seq?`, `message?`, `replace?` | `{revision, seq, ids, layout, results, assets}`; all operations apply or none, as one revision. `revision` is null with a `warning` while its import is pending |
| `get_board_share` | `slug`, `n?` | One selection a person sent to the agent, or the recent list; deleted elements are `missing` |
| `import_board` | `slug`, `op_id`, `archive` (base64, at most `upload_max_bytes`), `mode` (`add` or `replace`) | `{revision, seq, ids}`; creates a missing board |

Board writes and imports apply at once without approval. Board tools refuse
other types (`not_board`); version tools refuse a board (`invalid`). A guard
mismatch, a missing or locked target, an expired read cursor or a reused
`op_id` with a different request is `conflict`; the per-flat disk quota is
`board_capacity`. A write or import that brings new images is checked
against the quota before its images are stored, so a refused call stores
none. `get_revision` on a board returns its file list; read an
earlier board's elements with `get_board {revision}`. The agent guide is
`topic.board`.

### Board routes inside the flat

A board serves its canvas on its own routes. The board trusts only the
access level core decides for the route; a missing or unknown one counts as
Public. Every POST and WebSocket upgrade needs `Sec-Fetch-Site: same-origin`
(or, without it, an `Origin` equal to the request's scheme and host), and
POST also needs `X-Flats-Board: 1`.

| Route | Access | Use |
| --- | --- | --- |
| `GET /` | everyone | Canvas app |
| `GET /_board/app/<file>` | everyone | Built-in app files |
| `GET /_board/ws` | everyone; writes, presence and sharing are Private | Live updates |
| `GET /_board/a/<hash>` | Private: any asset of the board or a retained revision; Public: only assets a current element uses | Images |
| `POST /_board/api/assets` | Private | Image upload, answers `{hash, w, h}` |
| `GET /_board/api/revisions[/{n}]`, `POST …/{n}/pin`, `POST …/{n}/rollback` | Private | History |
| `GET /_board/api/revisions/{n}/elements` | Private | Elements of an earlier revision, for element recovery |
| `POST /_board/api/recover` | Private | Copy elements of an earlier revision into the board with new ids |
| `GET /_board/export.zip` | everyone | Data file of the current board; Public gets the public projection |
| `POST /_board/api/import` | Private | Import a data or recovery file |

A Public route receives only the current board: no cursors, names,
selections, shares, history or past-only assets. Open Public connections
close when the board becomes Private, its route stops, or it is renamed or
deleted. Every frame a board socket sends counts toward its send queue cap;
a socket over it is closed with 1008 and the canvas reconnects.

### Notebook tools

| Tool | Input | Result |
| --- | --- | --- |
| `create_flat {type: "notebook"}` | `slug`, `name` | A Private notebook with one empty top-level page (revision 1, `created`) |
| `get_notebook` | `slug` and one of: nothing (the page tree), `page` or `row` (with `format?`: `structured` or `markdown`), `database` (with `view?` or `sort?` and `filter?`, and `today?` or `time_zone?` for a filter relative to today), `cursor` alone (the next part), `op_id` with `cursor` (a write's mapping); `revision?`, `limit?` | `{state, pending, complete, next?, …}`; every item carries `ref` and `ver` for writes and guards. All parts of one read come from the same state |
| `update_notebook` | `slug`, `op_id`, `ops`, `guards?` (`state` or `items`), `message?`, `assets?` (`[{ref, data}]`, `data` in base64) | `{state, revision, revision_pending, replay, created, refs?, mapping, applied, warnings}`; all operations apply or none, as one revision. `revision` is null with `revision_pending` while its import is pending |

Notebook writes apply at once without approval. Notebook tools refuse other
types (`not_notebook`); version tools refuse a notebook (`invalid`). A guard
mismatch, a stale reference, an expired read cursor or a reused `op_id` with a
different request is `conflict`. A write over a content limit (reason
`item_limit`) or the per-flat disk quota (reason `disk_quota`) is
`notebook_capacity`. `get_revision` on a notebook also takes `page`, `row` or
`database` and reads that part of the earlier revision as `get_notebook`
does. `list_revisions` lists the pages each revision changed. The agent guide
is `topic.notebook`.

### Notebook routes inside the flat

A notebook serves its editor on its own routes. The notebook trusts only the
access level core decides for the route; a missing or unknown one counts as
Public. Every POST and WebSocket upgrade must be same-origin, and POST also
needs `X-Flats-Notebook: 1`.

| Route | Access | Use |
| --- | --- | --- |
| `GET /` | everyone | Editor; a page opens at `/#/<page id>` |
| `GET /_notebook/app/…` | everyone | Built-in app files |
| `GET /_notebook/ws` | everyone; edits and presence are Private | Live updates |
| `GET /_notebook/a/<hash>.<ext>` | Private: images of the notebook or a retained revision; Public: only images current content uses | Images |
| `POST /_notebook/api/assets`, `…/paste`, `…/conversion-preview` | Private | Image upload, paste conversion, preview of a property type change |
| `GET /_notebook/api/revisions[/{n}]`, `POST /_notebook/api/pin`, `POST /_notebook/api/rollback` | Private | History: revisions with their changed pages, an earlier revision's tree, page or database, pin and rollback |
| `POST /_notebook/api/recover` | Private | Bring back a page and its subpages from an earlier revision |

A Public route receives a read-only projection of the current notebook: no
sessions, names, presence, history or images that only a revision still
references. Anyone-can-edit does not apply to notebooks. Open Public
connections close when the notebook becomes Private, its route stops, or it
is renamed or deleted.

### Sheet tools

| Tool | Input | Result |
| --- | --- | --- |
| `create_flat {type: "sheet"}` | `slug`, `name` | A Private sheet with one empty tab named `Sheet1` (revision 1, `created`) |
| `get_sheet` | `slug` and either nothing (the tab list), `tab` with `range?`, `format?` (`json` or `csv`), `include?` (`shown`, `formats`, `widths`) and `limit?`, or `cursor` alone (the next page) | `{state, date, tabs}`, or `{state, date, tab, range, start, rows or csv, shown?, formats?, widths?, next?}`. A formula reads as `{formula, value}` or `{formula, error}`. All pages of one read come from the same state |
| `update_sheet` | `slug`, `state`, `ops`, `op_id?`, `message?`, `guard?` (`unchanged` or `ranges`) | `{state, revision, revision_pending?, cells_written, formulas_written, formula_errors, errors, created?, replay?}`; all operations apply or none, as one revision. `revision` is null with `revision_pending` while its import is pending |

Sheet writes apply at once without approval. Sheet tools refuse other types
(`not_sheet`); version tools refuse a sheet (`invalid`). A call is `conflict`
when it names no state or a state the sheet no longer keeps, when a tab or
structure changed since that state, when a guard fails, when a read cursor
expired, or when it reuses an `op_id` with a different request. A write over
a sheet limit (the error names `limit`, `max` and `value`) or the per-flat
disk quota (reason `disk_quota`) is `sheet_capacity`. `get_revision` on a
sheet also takes `tab`, `range`, `format`, `include`, `limit` and `cursor`
and returns the `get_sheet` shapes under `sheet`, calculated with the date
the revision closed with. `list_revisions` lists the tabs each revision
changed. One MCP request may carry 8 MiB of `update_sheet` JSON plus 1 MiB.
The agent guide is `topic.sheet`.

### Sheet routes inside the flat

A sheet serves its editor on its own routes. The sheet trusts only the
access level core decides for the route; a missing or unknown one counts as
Public. Every POST and WebSocket upgrade must be same-origin, and POST also
needs `X-Flats-Sheet: 1`.

| Route | Access | Use |
| --- | --- | --- |
| `GET /` | everyone | Editor; a tab opens at `/#/<tab id>` |
| `GET /_sheet/app/<version>/…` | everyone | Built-in app files and the function list |
| `GET /_sheet/ws` | everyone; edits and presence are Private | Live updates |
| `GET /_sheet/csv?tab=<id>` | everyone; on a Public route within the [Public share and pace](configuration.md#where-data-lives) | CSV download of one tab |
| `GET /_sheet/api/revisions[/{n}[/tabs/{id}]]`, `POST /_sheet/api/pin`, `POST /_sheet/api/rollback` | Private | History: revisions with their changed tabs, an earlier revision's tab list and tabs, pin and rollback |
| `POST /_sheet/api/recover` | Private | Bring back one tab from an earlier revision |

A Public route receives a read-only projection of the current sheet: the
tab list, cells, calculated values and CSV, without sessions, names,
presence or history. Anyone-can-edit does not apply to sheets. Open Public
connections close when the sheet becomes Private, its route stops, or it is
renamed or deleted. While the workbook of an idle sheet is unloaded, the
first request loads it again.

## Console

### Words

The console uses two words for the two approved steps of websites and pages.
**Save** turns the Draft into a new numbered version and puts nothing live
(`Save as vN`, approval action `create_version`). **Publish** puts one saved
version live (`Publish vN`, approval action `activate`); publishing an earlier
version again is `Roll back to vN`. Save buttons are drawn quieter than Publish
buttons. Documents, designs, boards, notebooks and sheets have no Draft, versions or
publishing: they run once saved.

### Screens

- **List.** Rows show `Live vN`, `Not published`, `vN saved, not published`
  (the newest saved version was never live, `latest_deployed` false) and
  `unsaved draft changes`; documents, designs, boards, notebooks and sheets show `Running` or
  `Not running`. `Save as vN` appears for flats with Draft changes, otherwise
  `Publish vN` when the newest saved version was never live. A row's menu holds
  the open links, Share, Deployments (Overview for documents, designs,
  boards, notebooks and sheets), Analytics, Settings and, last under a divider, a red Delete.
  Choosing Delete keeps the menu open and turns the item into a slide control
  in its own box; dragging the handle to the end (or ten Right presses)
  deletes the flat directly, as Settings does
  ([Delete from the flat list](spec/console-row-delete.md)). Each row has its
  type's label and icon (Flat, Document, Page, Design, Board, Notebook, Sheet); a running board's open link goes to
  its canvas, and a running notebook's or sheet's to its editor. Rows do not repeat a public-access banner. Both
  visibility badges of a Public flat with Portal sign-in on add ` · Sign-in` to its level, as in
  `Public · Sign-in` or `Public, view only · Sign-in`.
- **Flat page.** Tabs: Deployments (Overview for documents, designs, boards, notebooks and sheets) at
  `/flats/{slug}`, Analytics, Database (server flats only) and Settings.
  Deployments shows the addresses and live state, the Versions table, open
  previews and logs; the Versions table starts with a Draft row (Preview,
  `Save as vN`) while `draft.dirty` is true, and each version has a `Live`,
  `Previously live` or `Not published` badge with `Publish vN` above the live
  version and `Roll back to vN` below it. The Overview of a document, design,
  board, notebook or sheet has the addresses, running state and logs, and no Versions or
  previews. Database lists data snapshots. Settings holds the name, slug,
  sharing, sign-in, networks, version history quota (websites and pages), revision
  quotas (documents, designs, boards, notebooks and sheets), environment variables,
  secrets, server HTTP(S) permissions and deletion. A notebook or a sheet has no
  database, environment variable, secret or server network settings, and its
  sharing offers no anyone-can-edit level.
- **Networks** on a flat's Settings: Local (always on), Tailscale, NetBird
  and Reverse proxy under Private; Tailscale Funnel, Portal, zrok, Cloudflare
  Quick Tunnel, NetBird Expose and Reverse proxy (public) under Public. An
  allowed reverse proxy row shows the flat's address on the proxy with the
  note that Flats cannot check the proxy; the Deployments addresses show the
  same note next to a proxy address. A provider that is off for the host
  cannot be newly allowed. A flat that allows Portal also has its relay
  listing choice (follow the host setting, hidden or listed), described as the
  listing requested from the relays, which follow at their next lease renewal,
  and not as access control. While the flat has Portal sign-in on, the switches
  of Tailscale Funnel, zrok, Cloudflare Quick Tunnel, NetBird Expose and
  Reverse proxy (public) are disabled, each with `Off while Portal sign-in is
  on`, and a paragraph above them says why and that sign-in goes off only with
  `flats signin off <slug>` and an approval. The Portal row also shows the
  state and the detail of a Portal route that is not ready: with
  `portal.require_auth` on, a flat without sign-in shows `unavailable` and
  the next step.
- **Sign-in** on a flat's Settings, below Sharing ([Portal sign-in](networking.md#portal-sign-in)):
  the provider (`OpenID Connect · <host of the issuer>`, `Access links` or
  `Off`), for `oidc` the issuer, the client ID and the callback URLs, the
  allowlist with its number of entries, and whether a client secret is stored
  and for which issuer and client ID, never its value. A stored secret whose
  binding differs from the `oidc` setting gets a warning with the
  `flats signin secret set` command. Two texts say that sign-in protects the
  Portal address only and that `flats signin set` on the host changes it. For
  `credential` the row has **Issue a link…**: a subject of the allowlist and
  an expiry as a number and a unit, 7 days unless changed. The dialog shows
  the link once as text, with Copy and the sentence of who can open the flat
  until when, and empties itself when it closes. The host issues no link
  today, and the dialog shows the reason that the host gives
  ([Portal sign-in](spec/portal-sign-in.md#current-state)). Every row has **End all
  sessions and links**, which asks for confirmation. A pending `set_signin`
  shows below as `Waiting for approval` with View request.
- **Share.** Private or Public, with Visit and Copy link. Making a flat Public
  is refused in the console until it has a live version and allows a public
  network; with Portal sign-in on, until it allows Portal (`Allow Portal
  first`). The public URL is `public_url`, or the URL of a current public
  endpoint. With sign-in on, the Share texts and the warning before Public say
  that only the visitors that its sign-in allows can open the Portal link.
- **Settings.** Five pages behind a left nav. Networks: the defaults for new
  flats, then Private and Public providers, each opening its own page with
  Turn on / Turn off, its key (Tailscale auth key, NetBird setup key, zrok
  account token: state and source, never the value), its hosts, its own
  settings and the flats that allow it. Both reverse proxy pages hold the same
  section instead of Turn on / Turn off: the address template, the read-only
  listener address, the kind (Off, Private or Public, which turns `proxy` or
  `proxy-public` on or off), the Private kind's access warning and a listener
  error from start. A template change while a kind is on, and every kind
  change, asks for confirmation and says that pending approvals become stale.
  The Portal page holds the relay settings and three switches: `Add a random
  suffix to Portal names` (`portal.name_suffix`, which applies when the Portal
  backend starts), hide public flats from relay listings, and `Serve flats on Portal
  only with sign-in` (`portal.require_auth`, which applies at once). Console: the console's addresses on
  every network, the address for links, external reverse-proxy origins and the
  read-only host values. Limits:
  storage, history and traffic. Agents: setup for Claude Code, Codex, Cursor and
  Antigravity (the plugin, or the MCP address registered directly), the CLI, how
  to check the connection, and what the agent tools cannot do (the console itself
  is not
  authenticated yet); while Autopilot is on, an "Autopilot on" pill, an
  introduction that names the exception, a "What agents can decide" group with
  the allowed operations and a link to Experiments, and "Decide other requests"
  in place of "Approve requests". A "Change Experiments" row says in both states
  that no agent tool changes Experiments. Experiments: described below. Fields
  stage changes.
  Console has separate inline Save/Discard controls for Links and Reverse proxy,
  always visible and disabled until that section changes; saving one preserves
  edits in the other. Other settings pages use one floating save bar. Each
  form counts its changes, blocks invalid values and asks again before a save
  that removes data. Removing the external origin currently in use also asks
  for confirmation because that address stops accepting new requests;
  buttons act at once. A disabled action shows its reason next to it or on
  hover and keyboard focus.
- **Experiments.** Features whose behavior and names may still change,
  Autopilot followed by Public instance. A warning at the top says that only
  people change this page and that Flats cannot enforce it. Each section
  loads and redraws independently, so a public instance change preserves an
  unsaved Autopilot guide. While Autopilot is off, its section shows only its
  On/Off row with Turn on. Turn on opens a confirmation
  that lists the operations allowed now (or says none is), says that anyone
  on the internet can open a Public flat and that Flats does not enforce the
  operation guide, and sends the listed operations as `confirmed_allowed`;
  any failure, including a 409, opens a dialog and reloads the page. Turn off
  acts at once. While it is on, the page adds nine operation switches under
  "Versions and deployments" (Create versions, Deploy, Roll back, Delete
  versions), "Visibility" (Make Public, Make Private, Public editing) and
  "Data and deletion" (Roll back with data restore, tagged "replaces data";
  Delete flats, tagged "permanent"). Each switch sends its change at once,
  one request at a time in the order the switches changed, and toasts the
  result; a failed change returns the switch to the stored value and reads
  the settings again. The operation guide has a counter of code points out
  of 4,000 and its own Save guide and Discard buttons; Save is enabled while
  the text differs and fits. Unsaved text is dropped when the page is left.
  Public instance has one On/Off row. Turn on is disabled with a reason and
  a link to Networks while no usable default public network exists. Its
  confirmation names that network, explains immediate public access for new
  documents, designs and boards and publication without approval on each save
  of a new website or page, warns that private links, previews, browser design
  editing and browser history stop working, and counts existing Private flats that will
  have no working link. It sends `confirmed_network`; Turn off acts at once
  without a dialog. While on with an unusable default, the section warns
  that creation is refused.
- **Approvals.** A top-bar item with the number of pending requests opens the
  queue.
- **Approval page.** Names version creation (including legacy `publish`
  requests), version deletion, activation, rollback, data restore, visibility
  changes, deletion and sign-in changes, so requests made by agents can be reviewed and decided
  there. A `set_signin` approval reads `Turn on sign-in for <slug>`,
  `Change the sign-in of <slug>` or `Turn off sign-in for <slug>: anyone can
  open its Portal address`. While `portal.require_auth` is on, the last title
  reads `Turn off sign-in for <slug>: its Portal address stops serving it`.
  Its page shows the setting when requested, the
  requested one, and the added and the removed entries. It warns when the
  change widens access (sign-in goes off, an entry is added, or the provider,
  the issuer or the client ID changes), and when the stored client secret
  belongs to another issuer or client ID, so that the Portal route would stop.
  With `portal.require_auth` on, turning sign-in off widens nothing: the page
  warns instead that the Portal address stops serving the flat, and the result
  says that its Portal route is stopped.
  A request whose sign-in changed since can only be dismissed. A decided
  approval shows "Decided by": "the console", the tailnet
  login or "NetBird peer <name>" as recorded, or for an agent decision
  `Autopilot: agent "<name>" via <network>` with a note that Flats did not
  verify the name. Other values, including an unreadable `autopilot:` value,
  are shown as stored, always as text. The approvals list does not show it.

Legacy `public-listed` and `public-unlisted` values are shown as Public.
While `private_links_off` is true, list and flat pages hide private open
buttons, Local addresses, previews and Open History. A note replaces the
Private URL line, and Private flats say that they have no working link.
Share uses public links, and its "People on your networks" row says private
links are turned off. Make Private and its approval page warn that the flat
will have no working link while the mode is on. These texts and actions
return to their usual behavior when it is off.
Permission for a network does not publish a flat or change its visibility, and
Tailscale being connected does not permit Funnel. Removing a public network
while the flat is Public is refused (`provider_in_use`) and the console shows
that error.

### Labels

Labels match the data the server returns:

- Limits uses the shared labels **Revisions to keep** and **Pinned revisions
  allowed** for the revision and pin quotas of documents, designs, boards, notebooks and sheets, and
  **Version quota** for websites and pages.
- Analytics shows **Page Views** (requests for pages), with the note that
  unique visitors are not tracked, and under it **Usage** (every request to
  the live route): **Requests**, **Error rate**, **Median response time**,
  **p95 response time**, **CPU time** and **Peak memory** for the period; a
  "Now" line with the worker state (**Running**, **Starting**, **Going to
  sleep**, **Sleeping**, **Restarting**, **Stopped**) and current memory,
  with the sample age when the sample is stale; and daily requests stacked by
  status class (2xx, 3xx, 4xx, 5xx, Closed, and 1xx when there were
  upgrades). A missing value is shown as an em dash, never as zero.
- For websites, pages, designs, boards, notebooks and sheets the CPU and memory tiles are replaced by the
  note "CPU and memory are not measured separately for this type; it runs
  inside the Flats process." On a host that does not measure worker memory
  (not Linux), Peak memory says "Memory is not measured on this system." A
  server that returns no `usage` shows no Usage section.
- For documents, designs, boards, notebooks and sheets, Analytics hides the Versions count and shows disk
  usage as a plain byte value. Websites, pages and an unknown type show the
  Versions count and the disk value with its "(versions, data and previews)"
  description.

### Console addresses

Approval links, their event messages and `console_url` / `mcp_url` in
`flats status` follow the request: the console domain the request came
through while it is still listed and served. Otherwise (the loopback
listener, or a domain being deleted) they use the preferred console,
`console.preferred_host`, once its node is ready, else the first served Tailscale
domain, then the first served NetBird domain, then the loopback address
([Preferred console](configuration.md#preferred-console)). Unset, the
preference changes nothing. A Host matching an operator-declared external origin
uses that origin and scheme; any other Host never selects an external link. MCP
requests carry the same context, so an agent's approval links use the domain
it connected to. `console_urls` lists every served domain, Tailscale first,
whatever the preference. The agent discovery documents (`/llms.txt`,
`/llms-full.txt`, `/docs/agent-guide.md`) do not follow this rule: they name
the MCP endpoint at the address the agent fetched them from (a Host the
listener accepts), which is the address that agent can reach.

Console domains are managed in Settings → Console
([Console domains](configuration.md#console-domains)). At the surface:

- Adding needs the settings ETag, a lowercase DNS label not already used by a
  flat, preview, redirect or another console domain of the same network, and
  the network turned on. The same name may serve the console on both
  Tailscale and NetBird. A domain pinned by `--console-host` cannot be changed
  here.
- Deleting saves the list first, then retires the node. A console reached
  through a console domain refuses to delete the last domain of both lists;
  only the console on the loopback listener (judged by the connection's local
  address) can empty them.
- Deleting the domain the page is open on needs another console domain that is
  ready (Tailscale first). The response names it in `redirect` and is sent
  before the node is retired, a couple of seconds later, because retiring it
  closes the connection.
- Turning Tailscale or NetBird off is refused while that network still has
  console domains.
- The preferred console is `local` or a listed domain, set with the settings
  ETag; a NAME not in its list is refused (400 `invalid`), and deleting the
  preferred domain unsets it in the same change. The view reports it as
  `preferred`, with `preferred_state` (`served` while links use it,
  `starting` while its node is not ready yet, `not_served`, or `unlisted`
  for a file edit naming a domain that is not listed) and `link_url`, where
  links go when they cannot follow the request.

### Data-model and client links

Version-model rules: [Lifecycle core contract](lifecycle-core-contract.md).
Default provider grants of new flats: [Operator authority](lifecycle-core-contract.md#operator-authority-and-frozen-approvals).
Upgrading pre-lifecycle grants: [Private and public access](networking.md#upgrading-provider-grants-from-an-older-host).
Client and bootstrap revisions: [Updating a client](release.md#updating-a-client).
