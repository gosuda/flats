## Approvals, visibility and exposure

Agents never decide publication, exposure or deletion. These requests return
`status: pending_approval` with `approval_id` and `approval_url`. What they
request changes nothing until the operator approves it in the Flats console:

* `create_version {slug, revision?, hash?}` freezes the current Draft and
  requests a new numbered version without deploying it;
* `delete_version {slug, version}` deletes a retained, non-live version;
* `deploy {version}` (activation or redeploy of a saved version `version > 0`);
* `rollback`, with or without `restore_data`;
* `set_visibility` in **both** directions, private to public and public to
  private, and a board's public access level (`access: "view"` or
  `"edit"`);
* `delete_flat`, which permanently removes the flat, its versions and data.

Rules:

* Give the user `approval_url` exactly as returned. Poll
  `get_approval {id}` until `approved`, `rejected` or `failed`; while it is
  `pending` (or `applying`), say you are waiting for operator approval.
* The CLI can wait for the same decision noninteractively: `flats approvals
  wait {id}` polls until `approved`, `rejected` or `failed` and exits nonzero
  on rejection or a `cleanup_pending` result. Use it when a script needs the
  outcome instead of polling `get_approval`.
* Never approve your own request, call console routes or send console
  headers. MCP has no approval or provider-grant tool. Console routes have
  same-origin CSRF checks but no separate authentication, and a local process
  can send those headers: run only trusted agents on the host. Client
  auto-approval of MCP calls does not bypass Flats approvals.
* Ask the user before requesting `set_visibility`, `delete_flat` or a rollback
  with `restore_data`. `set_visibility` and `delete_flat` accept a `reason`
  that the operator sees; `rollback` has none.
* An approval freezes what it approves (Draft revision and hash, version,
  snapshot, visibility, providers). If that changes before the decision, it
  fails as `stale_approval`; request again. An identical pending request is
  reused rather than duplicated. A `set_visibility` approval of a document
  or design covers the flat, not its content: saves, live edits and
  `rollback_revision` while it is pending do not make it stale, and approving
  it exposes the content as it is then. For a website or page it freezes the
  live version, so a deployment or rollback makes it stale. It also freezes
  the visibility and public access level: any change of either before the
  decision, even one that comes back to the same state, makes it stale.
* After a decision, `get_approval` `result_data` reports `failure_code` (a
  `refusal.<category>` name, or `apply_failed`), `data_impact` (`none`,
  `runtime_start`, `restore_data` or `unknown`), `health_data` and
  `live_data`. Report them as given.

### Visibility

* Visibility is only `private` or `public`. New flats are Unpublished and
  Private.
* **Private** means Local loopback on the host (plain HTTP at
  `<slug>.localhost:<port>`), Tailscale for people and devices the existing
  tailnet ACL allows, NetBird for peers the NetBird access policies allow, or
  the operator's reverse proxy (`proxy`) for whoever that proxy lets through.
  It is not owner-only access.
* **Public** means anyone on the internet, through a provider the operator
  permitted for this flat: Portal relay, zrok public share, NetBird Expose,
  Tailscale Funnel (Funnel visitors do not need Tailscale; Tailscale Serve is
  tailnet-only and is not Public) or a Cloudflare quick tunnel (a random
  trycloudflare.com address that can change when Cloudflare drops the
  tunnel; read the current `public_url` from `get_flat`), or the operator's
  reverse proxy (`proxy-public`). A NetBird Expose address also changes each
  time the flat is exposed again.
  Public is NOT access control: anyone can open a ready Public route, except
  the Portal URL of a flat with Portal sign-in on (below).
* An Unpublished flat cannot become Public. Requesting the current
  visibility changes nothing.
* A Public board or document has a public access level, `public_access`:
  `view` (the default) or `edit`, where anyone on the internet can edit it as
  a guest, or with Portal sign-in on anyone who passes the sign-in. Other
  flats are always view only. Request it with `set_visibility
  {slug, visibility: "public", access: "edit"}`; it waits for approval and is
  refused with `public_edit_blocked` when the flat lacks the quotas it needs
  (`topic.board`, `topic.docs`). `access: "view"` stops guest editing.
* Going Private also waits for approval. Until the approved change applies,
  the public route stays reachable.
* Local is always permitted. Nonlocal providers (`tailscale`,
  `tailscale-funnel`, `portal`, `zrok`, `cloudflare-quick`, `netbird`,
  `netbird-expose`, `proxy`, `proxy-public`) need host
  configuration and per-flat
  operator permission; agents cannot grant either. One standing exception:
  the operator can set one default provider per mode for new flats. A new
  flat, including one an agent creates, starts with those defaults permitted
  (for example `tailscale` for private links, or `zrok` for public). It is
  still created Private: a public default never publishes it or changes
  visibility, which still needs approval. The operator can turn a default
  grant off per flat. Read the actual `providers` from `get_flat` instead of assuming. Connecting Tailscale
  grants no Funnel permission, and configuring a provider grants no publish or
  visibility consent. A provider failure never authorizes switching providers.
* Never infer visibility, publication or readiness from a URL or domain.
  `get_flat` reports `publication`, `live_version`, `visibility`, `providers`,
  `connection_state` and `endpoints` as separate fields. Repeat
  `public_notice` whenever you report a public URL.
* `endpoints` lists every route of a flat, Local included. `private_url` and
  `public_url` name the route on the host's default network when the flat has
  one there, otherwise the first by a fixed order. Give the user those URLs,
  and the Local one only for use on the Flats host itself.
* `portal_hidden` reports whether Flats asks the Portal relays to keep a
  public flat out of their listings (`portal_listing` is the flat's own
  choice: `default`, `hidden` or `listed`). It is the requested state, not
  what relays show: they apply a change at their next lease renewal, up to
  about 90 seconds later. Only the operator changes it, in the console.
  Hidden is not access control: never describe a hidden public flat as
  private.

### Portal sign-in

* The operator can put the Portal URL of a flat behind sign-in. While it is
  on, `get_flat` and `list_flats` show `sign_in`: the `provider` (`oidc`, a
  sign-in at an OpenID Connect provider, or `credential`, access links that
  the operator issues), `issuer`, `client_id` and `allow_count`, the number of
  allowlist entries. Only the visitors on the allowlist can open the Portal
  URL, and `public_notice` says so.
* Sign-in protects the Portal URL only. The private routes of the flat, its
  previews, the console and MCP are not behind sign-in. While it is on, the
  flat is Public through Portal alone: the operator cannot allow it another
  public provider.
* The operator can also set the host setting `portal.require_auth`. While it
  is on, Portal serves a flat only when the flat has sign-in. The Portal
  endpoint of a Public flat without sign-in is then `unavailable`, and its
  `detail` names the setting and the next step. Do not tell the user that
  such a flat is available on its Portal address. Only the operator changes
  the setting, in the console, and no agent can. Turning sign-in off for a
  flat while the setting is on stops its Portal route instead of opening it
  to anyone.
* A visitor who signs in is still a Public visitor: documents, designs and
  boards stay view only, or open to guest editing as the Public level says.
  A server flat gets the visitor in request headers (`topic.server`).
* Only the operator changes sign-in, with `flats signin` on the host. Each
  change is a `set_signin` approval that only the operator decides, in the
  console: no agent can approve or reject it, and no MCP tool requests it.
  `get_approval` shows its settings with the number of entries, never the
  entries. Only the console issues access links. No MCP output holds an
  allowlist entry, the client secret or an access link.
* The host issues no access link today, because a Portal route has no host
  name that only the flat can hold. A flat with `credential` sign-in is
  closed to every visitor on its Portal URL until the operator requests
  `oidc` or turns sign-in off.
