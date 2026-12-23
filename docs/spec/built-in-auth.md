# Built-in authentication

Status: partly implemented. The first pull request of the [Delivery](#delivery) is in: schema 31 (rule 77); the
sign-in setting and its client secret as stored data (rules 12 to 15, and rule 17 without the end of sessions); the
forms of rule 16 except `loopback`, `sessions revoke` and `link`; client tokens as stored data with their commands
(rules 34 to 38, and the columns of rule 44); the local credential (rules 48 to 53); the routes under `/api/auth` and
`/api/tokens`, which answer only a loopback request (the test of rule 1) with the local credential (rules 49, 66 and
67); and the audit kinds of rule 73 for them. The second is in too: the check of a credential that a request sends to
`/api`, `/mcp` and `/metrics`, with the scopes and the refusals of a token (rules 6, 8, 9, 11, 39 to 42, 44 to 47, 49
to 52, 54, 62, 66 and 67); the MCP read variant (rule 41); the requester of an approval and the token of an Autopilot
decision (rule 59, and rule 61 without its need of a token); and the CLI and the MCP relay as clients (rules 68, 69, 71
and 72). Nothing checks a session or requires a credential yet, and a request without one works as [Current
state](#current-state) describes the host before this spec.

## Summary

The management server of Flats (the console, `/console/api`, `/api`, `/mcp` and `/metrics`) checks request headers and
network position, never a credential. Whoever can reach it can act as the operator, also decide approvals. This spec
adds authentication to it.

- A person signs in to the console at an OpenID Connect provider of the operator. Only the people on a host allowlist
  are operators. The console API needs an operator session.
- A program uses a named client token with the scope `agent` or `read`. A token works on `/api`, `/mcp` and `/metrics`,
  never on the console API, and never decides an approval in the console.
- The `flats` command on the host reads a local credential from the data directory.
- A request on the loopback address stays open by default. Every other request always needs a credential. A host setting
  makes loopback strict too.
- An upgraded host refuses remote access until the operator sets sign-in up from the host.

The request is issue #139 (step 10 of #237). The operator decided its five design questions on 2026-12-09
([Decisions](#decisions)). The operator vault (#227) builds on the identity of this spec and has its own spec later.

## Current state

- One management mux serves `/api/`, `/console/api/`, `/mcp`, the discovery documents (`/llms.txt`, `/llms-full.txt`,
  `/docs/...`), `/metrics` and the console page under `/` (`internal/app/serve.go`). The management listener
  (`host.console_addr`, `127.0.0.1:7878` by default) and every console domain (Tailscale and NetBird) serve that mux
  (`internal/app/consoledomains.go`). Flat content is served on other listeners and never reaches it.
- The guards check headers and network position (`internal/api/guard.go`): `HostGuard` (the `Host` and any `Origin` name
  the listener or a declared external origin), `agentRequest` on `/api`, `consoleRequest` on `/console/api`, and
  `RefuseCrossSite` on `/metrics`. [Surfaces](../surfaces.md#request-guards) says: "These checks are CSRF protection,
  not authentication: a local process that sends the same headers to the loopback listener can act as the console,
  including deciding approvals."
- Three functions decide whether a caller is on loopback, and they differ. `isLoopback` (`internal/api/api.go`) reads
  the source address only. `fromLoopback` (`internal/mcpx/mcpx.go`) needs a loopback source and destination and no
  `Forwarded`, `X-Forwarded-For`, `X-Real-Ip` or `Tailscale-User-Login` header. `requestOnLoopback`
  (`internal/app/consoledomains.go`) reads the destination only, refuses a request on a console domain, and counts a
  request without a local address in its context as loopback. All three refuse a request through a declared external
  origin. `isLoopback` gates secret values and network origins (the console, or a loopback caller with
  `X-Flats-Client: cli`), the Portal sign-in setting and its revocation (the console, or any loopback caller), and the
  sign-in client secret (a loopback caller with the CLI header only). `fromLoopback` gates `save_draft_from_dir`.
- No production code reads `Authorization` or sets a cookie on the management listener. No route limits attempts. The
  console page's fetch wrapper (`internal/console/static/assets/js/api.js`) sends `X-Flats-Console: 1` and has no branch
  for 401 or 403. The page has a strict content security policy (`script-src 'self'`).
- An approval records its requester as a surface (`via`) and a free-text reason, nothing more. Its decider
  (`decided_by`) is `console` on the loopback listener and through an external origin, the tailnet login on a Tailscale
  console domain, `netbird:<peer>` on a NetBird console domain, and `autopilot:{...}` for an agent under
  [Autopilot](autopilot.md). Nothing compares the decider with the requester (`DecideAsAgent` and `decide` in
  `internal/core`).
- [Portal sign-in](portal-sign-in.md) signs visitors in to a flat with the gate of the Portal SDK (`sdk/appauth`). The
  gate keeps no session on the server: a session is a signed cookie that lives 15 minutes to 24 hours, and only a new
  token secret of the Portal identity ends it. The gate answers only under `/_portal/auth/`, with the callback
  `https://<host>/_portal/auth/callback`, and needs a Portal identity. The SDK checks ID tokens with
  `github.com/go-jose/go-jose/v4`. `github.com/coreos/go-oidc/v3` and `golang.org/x/oauth2` are in the module graph as
  indirect dependencies.
- Operator keys are sealed rows of `host_keys` (AES-256-GCM under `secret.key`, AAD `host-key\x00<id>`). The table has a
  `CHECK` on `id`, so a new kind of key needs a rebuild of the table, as schema 26 did for the webhook keys. Key
  rotation, key recovery, `flats secret reset` and `flats backup --verify` enumerate `secrets` and `host_keys` and no
  other table.
- `flats backup` copies every file at the top of the data directory except `logs`, `cache`, `run`, `runtime`, `backups`,
  `flats.lock`, SQLite sidecars and pending key files (`internal/backup/layout.go`).
- The audit log (`audit_events`) has no kind for sign-in, tokens or sessions. The webhook has five event types.
- The container image runs `flats serve` on the default `127.0.0.1:7878` (`Dockerfile`). `compose.yaml` and the
  published-ports recipe of [Running Flats in a container](../container.md#choose-a-network-mode) bind `0.0.0.0`, so
  their clients arrive from a bridge address, never loopback; with host networking the container shares the host's
  loopback. Its health check runs `flats status --json` inside the container, which calls `GET /api/status` on
  `127.0.0.1` (`Dockerfile`). No route answers liveness without host data.
- A Tailscale console domain serves HTTPS on port 443, with a redirect from port 80, when the tailnet issues
  certificates, and plain HTTP on port 80 otherwise (`listen` in `internal/expose/tsnet/tsnet.go`). A NetBird console
  domain serves plain HTTP on port 80. `console.external_origins` accepts `http://` and `https://` origins.
- The CLI picks the host from `--url`, then `FLATS_URL`, then `connection.json`, then `http://127.0.0.1:7878`.
  `flats connect` saves a URL only after `GET /api/status` answers. The CLI sends `X-Flats-Client: cli` and no
  credential. `flats mcp` relays to `/mcp` and sends neither.
- Commit `fddbeef` (#23, 2026-10-05) removed an earlier operator credential "pending a better design": a secret that the
  installer wrote to a file, typed into the console to get an 8-hour `SameSite=Strict` cookie kept in memory, required
  for console mutations on HTTPS or loopback. The key `credentials.operator_file` is still accepted and ignored with a
  warning.
- Of the MCP clients that matter, Claude Code, claude.ai custom connectors, Codex and VS Code can send a fixed
  `Authorization: Bearer` header. ChatGPT connectors offer OAuth or no authentication only. The [MCP authorization
  specification](https://modelcontextprotocol.io/specification) makes authorization optional for HTTP servers.

## Scope

In scope: who needs which credential on which route (the access matrix), the sign-in setting and its host commands,
console sign-in and operator sessions, client tokens, the local credential of the CLI, console links for a strict
loopback, the strict loopback setting, the records of approvals and Autopilot decisions, the upgrade, the audit kinds,
the webhook event, the CLI and MCP relay as token clients, the discovery documents, a liveness route, schema 31, and the
docs.

Out of scope:

- An OAuth authorization server for MCP clients (OAuth 2.1 with client registration). Clients that offer only OAuth,
  such as ChatGPT connectors, cannot connect to a remote host ([Known limits](#known-limits)).
- Passkeys, passphrases or any login that Flats verifies itself.
- Roles. Every operator has the same rights.
- Tokens limited to a flat or an operation.
- An identity taken from a header of a reverse proxy.
- Console sign-in on a plain-HTTP address: a NetBird console domain, an `http://` external origin, a Tailscale console
  domain without HTTPS certificates, or a non-loopback bind of the management listener.
- Logout at the provider, and the end of a provider session ending a Flats session.
- The operator vault (#227).

## Decisions

The operator decided these points on 2026-12-09:

| # | Question | Decision |
| --- | --- | --- |
| 1 | Human login and operators | An external OpenID Connect provider. |
| 1a | Who is an operator | A host allowlist of verified emails or `sub:` IDs, as Portal sign-in has. An empty list refuses everyone. Audit and approvals name that identity. |
| 1b | The provider is down or misconfigured | Loopback and the host CLI only. The console stays reachable on loopback and through `flats` on the host, a container through `docker exec`. No second secret. |
| 2 | Credentials of MCP and API clients | Named bearer tokens with the scopes `agent` and `read`, shown once and stored as a hash, never valid on `/console/api`, never deciding an approval, no self-approval under Autopilot. The host CLI reads a local credential from the data directory. |
| 3 | Access matrix | The matrix of the decision brief, with `/console/api` behind an operator session from OIDC sign-in. |
| 4 | Unauthenticated local mode | Loopback open by default. Every other path always needs authentication. An opt-in setting makes loopback strict. |
| 5 | Migration | Remote access fails closed on upgrade until the provider and the allowlist are set from the host. Loopback is unchanged. A breaking change that leads the release notes. |
| 6 | A container's console on its published plain-HTTP port | HTTPS only: the console needs a Tailscale console domain or an HTTPS reverse proxy. Set-up runs through `docker exec`. |
| 7 | A reverse proxy on the host that sends a loopback `Host` and no forwarding header | A stated limit. The open loopback stays the default; the release notes and docs tell such operators to declare the external origin or turn the strict loopback on. |
| 8 | Tokens over plain HTTP | Accepted on every remote path, `http://` external origins included, with a warning at start and in `flats auth status` for each plain-HTTP remote path outside Tailscale and NetBird. |
| 9 | Approvals for changes of sign-in | None. A host command applies at once, with an audit row and the webhook. |
| 10 | The decider in a console-link session | `host`. |

The operator decided 6 to 10 after the first design review.

The author of this spec decided these points, and each can change in review:

- **A new OIDC client, not the Portal gate.** Decision 1 needs sessions that logout and revocation end at once, so a
  session lives in `flats.db`. The Portal gate keeps no session on the server, answers only under `/_portal/auth/`, and
  needs a Portal identity. The implementation design picks the libraries of the client (`go-oidc/v3`, `x/oauth2` and
  `go-jose/v4` are in the module graph); rules 24 and 25 hold whatever it picks. The client follows the rules of Portal
  sign-in for the issuer, the allowlist and the client secret (rules 12 to 18).
- **The setting lives in `flats.db` and only the host changes it.** Set-up is an act on the host (decision 5). The
  console shows the setting and has no form for it. `config.json` would give two more ways in, the Settings page and a
  file edit, and no audit row.
- **No `@domain` entries.** Decision 1a names emails and `sub:` IDs. A domain entry makes every account of a domain an
  operator.
- **The open loopback never grants remote access.** Creating a token, changing the sign-in setting and issuing a console
  link need the local credential, or an operator session for tokens. A program that can only send headers on loopback
  keeps the power it has today and cannot turn it into a credential that works from elsewhere.
- **Two session carriers.** A session from OIDC sign-in is a `__Host-` cookie on an HTTPS address. A session from a
  console link on loopback is a value the console page keeps in `localStorage` and sends in a header. A browser sends a
  cookie of `127.0.0.1` to every port of that address, so a dev server that the operator opens on another port would get
  it.
- **Sessions last 12 hours.** The host checks the allowlist on every request, so removing an entry ends its sessions at
  once.
- **Tokens have no expiry unless the operator sets one.** At most 100 exist. A token that expires silently breaks an
  agent, so revocation and the last-use time are the controls.
- **The local credential is new at each start.** It is valid only on loopback `/api`, and backups leave it out.
- **A sign-in in progress lives in a sealed cookie.** The host keeps no state for a sign-in that has not finished, so a
  flood of sign-in starts holds no memory and pushes out no person's sign-in.
- **The local credential names its port.** The CLI sends it only to the port of the host that wrote it, so a second host
  or a tunnel on another loopback port never receives a credential it does not know.
- **A console link is printed, not opened.** A browser started with the link would carry the code in its arguments,
  where another user of the machine can read it.
- **Settings warns about plain-HTTP remote paths too.** The console shows the warning that decision 8 puts in the start
  log and in `flats auth status`, because the operator reads Settings more often than either.
- **The strict setting is its own row in `flats.db`.** `flats auth loopback` changes it on the host, for the same reason
  as the sign-in setting.
- **The open loopback keeps its rules for host-local operations.** On the open loopback the operations that take a
  loopback caller today keep that rule; on the strict loopback they need the local credential. Decision 4 keeps loopback
  unchanged by default.
- **Console links for the strict loopback.** Decision 1b keeps the console reachable on loopback while the provider is
  down. On the strict loopback a person needs a session, and console sign-in runs only on HTTPS. A one-time link that
  the host CLI makes with the local credential gives that session. It adds no second secret: whoever can read the data
  directory can already act as the host CLI.
- **A `read` token sees only read tools.** Its MCP `tools/list` lists only those.
- **An approval records the token that requested it.** Autopilot can then refuse a token that decides its own request.
- **One new webhook type, `access.changed`.** The operator learns of a new token or a change of who can sign in without
  reading the audit log.
- **The OIDC client secret is an operator key** with the ID `console-oidc`. Schema 31 rebuilds `host_keys` for it, so
  rotation, recovery, reset and backup checks treat it with no new code path.

## Terms

1. A **loopback request** reaches the management listener with a loopback source address and a loopback destination
   address, carries none of the headers `Forwarded`, `X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto`,
   `X-Real-Ip` and `Tailscale-User-Login`, and neither names a declared external origin nor arrived on a console domain.
   Every other request is a **remote request**: every request on a console domain, through an external origin, from
   another address on a non-loopback bind, or with one of those headers. One function makes this test, and `isLoopback`,
   `fromLoopback` and `requestOnLoopback` use it (rule 79).
2. An **HTTPS console address** is a Tailscale console domain whose node serves HTTPS, at its MagicDNS name on port 443,
   or a declared `https://` external origin. A Tailscale console domain that serves plain HTTP (detail
   `HTTPSUnavailable`), a NetBird console domain, an `http://` external origin and the management listener itself are
   not HTTPS console addresses.
3. An **operator** is a person who signed in at the provider of the sign-in setting and whose principal is on its
   allowlist. A **principal** names an operator in records: the verified email in lower case when the ID token has one,
   else `sub:<subject>` with the `sub` claim of the ID token.
4. A **credential** is one of: an operator session (rules 19 to 33, and rules 55 to 57 for a session from a console
   link), a client token (rules 34 to 47), the local credential (rules 48 to 53).
5. The **open loopback** is the default: a loopback request needs no credential. The **strict loopback** (rule 58) makes
   loopback requests need one as remote requests do, with the local credential and console links as the way in on the
   host.

## Where authentication applies

6. The checks run in this order on every request of the management mux: `HostGuard`, then the guard of the surface
   (`agentRequest`, `consoleRequest`, `RefuseCrossSite`), then the credential check of this spec, then the checks in the
   handler (CLI-only, console-only, loopback-only). A request that a guard refuses today gets the same answer, and a
   credential never lifts a guard. One exception: `/metrics` checks `metrics.expose_on` before the credential, so a path
   that is not exposed for the arrival answers 404 as today.
7. The access matrix:

   | Path | Loopback, open (default) | Loopback, strict | Remote |
   | --- | --- | --- | --- |
   | Console page files under `/` | no credential | no credential | no credential |
   | `/console/auth/...` (rules 22 to 30) | no credential | no credential | no credential |
   | `/console/api/...` | no credential | operator session | operator session; refused on any address that is not an HTTPS console address (rule 10) |
   | `/api/...` | no credential; a credential that is sent is checked | client token or local credential | client token |
   | `/api/auth/...`, `/api/tokens...` (host commands) | local credential | local credential | 403 |
   | `/mcp` | no credential; a token that is sent is checked | client token | client token |
   | `/metrics` (after `metrics.expose_on`) | no credential | client token | client token |
   | `/llms.txt`, `/llms-full.txt`, `/docs/...` | no credential | no credential | no credential |
   | `/healthz` (rule 64) | no credential | no credential | no credential |

   Published flat content, previews and public providers are on other listeners. This spec does not change them.
8. A session authenticates `/console/api` only. A client token and the local credential authenticate `/api`, `/mcp` and
   `/metrics` only. The host never reads a cookie on `/api`, `/mcp` or `/metrics`, so a cross-site page cannot use a
   session there.
9. A credential that a request sends is always checked, also where none is needed. A malformed, unknown, expired or
   revoked one gets 401 (rule 66). The host never falls back to the open loopback for a request that sent a bad
   credential, and a valid one limits the request to its own rights: a `read` token on the open loopback cannot write.
10. `/console/api` answers 401 to a remote request without a session. On an address that is not an HTTPS console address
    the body says that the console cannot sign in on this address and to open it at an HTTPS console address, or on the
    host. On an HTTPS console address it carries the sign-in route (rule 22), or, while the host has no sign-in setting,
    says to set it up on the host with `flats auth oidc set`.
11. A request to `/console/api` that carries `Authorization` gets 403 with the category `forbidden` and the message
    `A client token never opens the console API.` Whether the token is valid makes no difference.

## The sign-in setting

12. The sign-in setting has an issuer, a client ID, an allowlist and a sequence. The host stores at most one. With none
    stored, sign-in is off, and a remote console request gets the set-up answer of rule 10. The host stores the loopback
    mode (rule 58) apart from it: `oidc off`, a change of the issuer and `secret rm` leave the loopback mode as it is.
13. The issuer is an `https` URL with a host name and without user information, query or fragment, of at most 2048
    bytes. The host removes spaces at the ends and a trailing `/`, and stores that form. The host refuses an `http`
    issuer, also on a loopback host. The client ID has 1 to 256 bytes of visible ASCII. These are rule 2 of [Portal
    sign-in](portal-sign-in.md).
14. Each allowlist entry is an email address or `sub:<subject>`. An email has one `@` with text on both sides and is
    stored in lower case. The host keeps a subject byte for byte, and a subject has 1 to 256 bytes. An entry has only
    visible ASCII characters. The host refuses an entry that starts with `@`, with a message that domain entries are not
    supported. A list has 1 to 100 entries. The host removes duplicates, stores the list in byte order and refuses an
    empty list.
15. The client secret is optional. Without it the host signs in as a public client with PKCE. A value has 1 to 4096
    bytes of visible ASCII without a space. The host stores it as the operator key `console-oidc`, sealed as every
    operator key, and stores beside the setting the issuer and the client ID it is bound to. The host sends the value
    only in a token request to the token endpoint of the issuer it is bound to, and only while the setting has that
    issuer and client ID. With another binding, sign-in fails with a message that names the binding and says to set the
    secret again (Portal sign-in, rule 27). No output, log line, audit row, webhook body or event holds the value.
    `flats key ls` lists `console-oidc`; `flats key set` and `flats key rm` refuse it and name
    `flats auth oidc secret set` and `rm`, so every stored value has a binding. A binding without a value, as
    `flats secret reset` leaves it, counts as no secret, and `flats auth status` says that the secret is gone and how to
    set it again.
16. The host commands:

    ```text
    flats auth status [--json]
    flats auth oidc set --issuer URL --client-id ID --allow ENTRY [--allow ENTRY ...]
    flats auth oidc allow add ENTRY [ENTRY ...]
    flats auth oidc allow rm ENTRY [ENTRY ...]
    flats auth oidc off
    flats auth oidc secret set --issuer URL --client-id ID
    flats auth oidc secret rm
    flats auth loopback open|strict
    flats auth sessions revoke
    flats auth link
    ```

    Each calls a route under `/api/auth/` with the local credential (rule 50), so each needs a running host and a user
    who can read the data directory. `oidc set` replaces the whole setting. `allow add` and `allow rm` change the list
    and refuse a result with no entry. `secret set` reads the value as `flats secret set` does: from a terminal without
    echo, or from a pipe with one trailing newline removed. A missing flag and an extra argument are usage errors (exit
    2). `flats help auth` names each form and says that every form works only on the host.
17. Each change that the host stores raises the sequence by 1 and writes an audit row (rule 73). A change of the issuer
    or the client ID, and `oidc off`, end every session. Removing an entry ends every session that no entry matches any
    more (rule 28). Adding an entry ends none. `oidc off` keeps no sequence, so the next `oidc set` starts it at 1, and
    the `auth.oidc.off` row carries the number that the change would have given.
18. After `oidc set`, the host fetches the discovery document of the issuer (rule 24) with a limit of 15 seconds and
    reports the result in the answer. A failure is a warning, and the host stores the setting anyway, because a provider
    can be down for a while. `flats auth status` shows the last check, its time and its error.

## Console sign-in and sessions

19. Console sign-in happens on an HTTPS console address only. The callback URL is
    `https://<address>/console/auth/callback`, where `<address>` is the host name of the HTTPS console address, with its
    port when it is not 443. The operator registers one callback URL for each HTTPS console address at the provider.
    `flats auth status` and the console list the callback URLs of every HTTPS console address the host serves now.
20. A Tailscale console domain is reached by its MagicDNS name, its configured name and that name's first label
    (`HostGuard`). Only its MagicDNS name has a certificate, so sign-in uses that name. A request for another name gets
    the answer of rule 10 with the MagicDNS name to open.
21. The client asks for the scopes `openid` and `email`, uses the authorization code flow with PKCE (`S256`), a `state`
    and a `nonce`, and the response mode `query`.
22. `GET /console/auth/login?return=PATH` starts a sign-in. It refuses with a page, not a redirect, when the request is
    not on an HTTPS console address, or the host has no sign-in setting. Otherwise it makes a random `state`, `nonce`
    and PKCE verifier of 32 bytes each, sets the cookie `__Host-flats_login` (`Secure`, `HttpOnly`, `SameSite=Lax`,
    `Path=/`, `Max-Age=600`) to a sealed record of them with the return path, the address and the time, and answers 303
    to the authorization endpoint. The host seals the record with AES-256-GCM under a key that it makes at each start
    and keeps in memory, so it holds no state for a sign-in in progress, and a restart ends every sign-in in progress.
    The key seals this cookie and nothing else, and each seal uses its own random nonce. A cookie that does not open
    gets the page that the sign-in expired, with a button that starts it again. A new sign-in in the same browser
    replaces the cookie, so only the latest one can finish. A return path has at most 1024 bytes of visible ASCII other
    than `\`, and starts with `/` but not with `//`. The host uses `/` for any other value. After sign-in the host sends
    `Location` as an absolute URL of the address the sign-in was made on (rule 27), so no return path leads to another
    origin.
23. `GET /console/auth/callback` accepts a sign-in only when the cookie `__Host-flats_login` opens under the key of this
    start, its `state` equals the `state` parameter, it is at most 10 minutes old, and it was made on the same address.
    It exchanges the code at the token endpoint with the PKCE verifier and, when one is bound (rule 15), the client
    secret. It follows no redirect of the token endpoint. It clears the cookie whatever the outcome. The provider takes
    a code once, and the PKCE verifier exists only in the sealed cookie, so a code or a `state` taken from a URL is of
    no use without the browser's cookie. An `error` parameter from the provider ends the sign-in with a page that shows
    the value when it is an error code of OAuth 2.0 or OpenID Connect, and `other` for any other value. The page shows
    no other text of the request.
24. The host fetches the discovery document at `<issuer>/.well-known/openid-configuration`. Its `issuer` must equal the
    stored issuer after both lose a trailing `/`, and its `authorization_endpoint`, `token_endpoint` and `jwks_uri` must
    be `https` URLs. The host caches the document and the signing keys for 15 minutes, fetches the keys again for an
    unknown key ID at most once a minute, limits each response to 1 MiB and each request to 10 seconds, and follows no
    redirect. It reads no address restriction: an issuer on a private network is reachable, as for Portal sign-in. At
    most one fetch of the document or of the keys runs at a time, and the requests that need it wait for that fetch. The
    host remembers a failed fetch for 30 seconds, and a sign-in start in that time gets the page that the provider
    cannot be reached, with no fetch.
25. The host accepts the ID token only when its signature verifies with a key of `jwks_uri` under an asymmetric
    algorithm (RS, PS, ES or EdDSA; never `none` or HS); `iss` equals the `issuer` of the discovery document byte for
    byte, so a provider whose issuer ends in `/` signs in; `aud` contains the client ID, and when `aud` has more than
    one value, `azp` equals the client ID; `exp` is in the future and `iat` is not in the future, each with 60 seconds
    of skew; and `nonce` equals the nonce of the sealed cookie.
26. An ID token matches an email entry only when `email_verified` is `true` (or the string `"true"`) and the lower-cased
    `email` equals the entry. It matches a `sub:` entry when `sub` equals the subject. An ID token that matches no entry
    gets a page that says the account is not an operator of this host, with no session; the host writes the audit row
    `operator.refused` (rule 73).
27. A matched sign-in creates a session: a random value of 32 bytes, of which `flats.db` stores the SHA-256 hash, with
    the `sub`, the email when verified, the principal, the issuer, the client ID, the address, the creation time and an
    expiry 12 hours later. The answer sets the cookie `__Host-flats_session` to the value (`Secure`, `HttpOnly`,
    `SameSite=Strict`, `Path=/`, `Max-Age=43200`), sets `Referrer-Policy: no-referrer`, and answers 303 to the absolute
    URL of the address and the return path. At most 1000 sessions exist; a new one past the limit ends the oldest.
28. A request to `/console/api` with a session cookie passes only when the session exists, has not expired, was made on
    the same address, has the stored issuer and client ID, and the allowlist holds its `sub:` entry or, when it has one,
    its verified email. Otherwise the answer is 401 as in rule 10, and the host removes a session that failed for any
    reason but its address. A session made on one address never works on another.
29. `POST /console/auth/logout` passes the console guard (`X-Flats-Console`, same-origin), removes the session of its
    cookie or header, clears the cookie with `Max-Age=0`, and answers 204. A request without a session also gets 204.
30. `GET /console/auth/state` tells the console page what to show, with no data of the host:

    ```text
    {"signed_in": bool, "operator": PRINCIPAL or null, "expires_at": TIME or null,
     "via": "oidc" | "link" | "open" | null,
     "sign_in": "available" | "not_set_up" | "needs_https" | "loopback_open" | "loopback_link"}
    ```

    On the open loopback `signed_in` is true, `via` is `open` and `operator` is null, because the console works there
    without a session. It never names the issuer, the client ID, an entry or another address.
31. Every answer of `/console/auth/` and every 401 carries `Cache-Control: no-store`. Every page of `/console/auth/`
    carries the console's `Content-Security-Policy` (`console.CSP`, with `frame-ancestors 'none'`),
    `Referrer-Policy: no-referrer` and `X-Content-Type-Options: nosniff`.
32. The host removes expired sessions at each start and once an hour. `flats auth sessions revoke` and the console
    action "End all sessions" remove every session. Neither needs an approval, because each narrows access.
33. The console shows the signed-in operator in its header, with a Sign out button, and on an HTTPS console address
    without a session shows a sign-in screen with one button. While the host has no sign-in setting, or on an address
    that cannot sign in, it shows the text of rule 10 instead.

## Client tokens

34. A client token has a name, a scope (`agent` or `read`), a creation time, its creator, an optional expiry and a
    last-use time. Its value is `flats_tk_` followed by 32 random bytes in unpadded base64url. `flats.db` stores the
    SHA-256 hash of the whole value and never the value.
35. A name has 1 to 64 characters from `a` to `z`, `0` to `9`, `.`, `_` and `-`, starts with a letter or a digit, and is
    unique among the tokens that exist. The host keeps at most 100 tokens and refuses a new one past that.
36. An expiry is a time from 1 hour to 2 years away. Without one the token lasts until it is revoked. An expired token
    gets 401 and stays listed as expired until the operator revokes it, so its name stays taken and it counts toward the
    100.
37. The host shows a token's value once, in the answer of its creation. No other output, log line, audit row, webhook
    body or event holds it.
38. The host commands for tokens:

    ```text
    flats token create NAME --scope agent|read [--expires DURATION|TIME] [--json]
    flats token ls [--json]
    flats token revoke NAME
    ```

    These call `/api/tokens` with the local credential. The console makes and revokes tokens too (rule 75). Making a
    token needs the local credential or an operator session from OIDC sign-in or a console link; the open loopback
    console can list and revoke tokens, and it cannot make one (the author decision on the open loopback). A client
    token can neither make, list nor revoke tokens.
39. A client sends a token as `Authorization: Bearer <value>`. The host compares the SHA-256 hash of the value with the
    stored hashes and finds at most one. A value without the prefix `flats_tk_` or `flats_lc_` (rule 48) is a malformed
    credential (rule 9).
40. The scope `agent` allows on `/api` and `/mcp` what those surfaces allow today, except the host commands (rule 7),
    the host-local operations (rule 54), and anything of the console. The scope `read` allows `GET` and `HEAD` on
    `/api`, the read tools of MCP, and `/metrics`. `agent` also allows `/metrics`. A `read` token causes the work that a
    read causes today, such as starting a flat's worker and loading its live state for `get_document`, and calls no
    route or tool that changes a flat, a draft, a setting or an approval. It reads what those reads show today,
    including logs, drafts and the values of env variables.
41. MCP read tools are `check_client`, `get_client_skill`, `guide`, `list_flats`, `get_flat`, `list_versions`,
    `get_draft`, `get_logs`, `get_approval`, `get_network`, `list_env`, `list_secrets`, `get_document`, `get_design`,
    `get_board`, `get_board_share`, `get_notebook`, `get_sheet`, `list_revisions`, `get_revision`,
    `get_runtime_reference` and `get_content_types`, and the MCP resources. For a `read` token the server's `tools/list`
    holds only these, and a call of another tool fails with the category `forbidden` and a message that names the scope.
    The server instructions for a `read` token say that it can only read.
42. `/api` answers a `read` token's request with another method 403 `forbidden`, with the message
    `This token has the read scope.`
43. A token works on every address where its path needs one, plain HTTP included (decision 8). A **plain-HTTP remote
    path** is an `http://` external origin or a non-loopback bind of the management listener, as a container's published
    port is. A token sent there crosses the network in clear text. The start log line (rule 63), `flats auth status` and
    the Settings page warn about each such path, with the fix to put HTTPS in front. A Tailscale console domain without
    HTTPS and a NetBird console domain carry their traffic inside WireGuard and get no warning.
44. The host records the last use of a token with the time and the arrival (`local`, `tailscale`, `netbird`, `external`,
    `listener`), at most once a minute per token.
45. A request that a token authenticates names the token in its records: the audit actor `token "<name>"`, the requester
    of an approval (rule 59), the decider of an Autopilot decision (rule 61) and the flat events that name a surface.
46. Revoking a token removes it at once. A request that it authenticated and that still runs finishes. Approvals it
    requested stay, with its name.
47. The host serves no OAuth metadata document, so `/.well-known/oauth-protected-resource` and
    `/.well-known/oauth-authorization-server` answer 404. An MCP client that asks for OAuth finds no authorization
    server and must be given a token.

## The local credential

48. At each start, before it serves, the host writes a new local credential to `<data dir>/cli.credential`: the text
    `flats_lc_` followed by 32 random bytes in unpadded base64url and, on a second line, the port of the management
    listener as it is bound (also when the system chose it), written atomically with mode 0600 (on Windows the access
    list of `privatedir`). It keeps the value in memory, and removes the file when it stops. A start that cannot write
    the file stops with an error that names the path.
49. The host accepts the local credential only on `/api` and only from a loopback request, and compares it in constant
    time with the value it holds. On a remote request it gets 403 `forbidden` with the message that the local credential
    works only on the host. On `/mcp` and `/metrics` it is refused with 403 everywhere.
50. The `flats` command reads the file from the data directory that it finds as `flats audit ls` does (`--data`,
    `--config`, or the default). It sends the local credential only when no token was given (`FLATS_TOKEN`, rule 71) and
    the host's URL is at the loopback address of the file: its scheme is `http`, its host is an IP address in
    `127.0.0.0/8`, the address `::1` or the name `localhost` (compared as parsed, not as a prefix of the text), and its
    port is the port of the file, a URL without a port having the default port of its scheme. A host on another port
    gets no local credential and keeps its own open loopback. When it cannot read the file, it sends none, and a host
    command (rule 16) fails with a message that says to run it as the user of the host, for example with `sudo -u` or
    `docker exec`.
51. A request with the local credential acts as the CLI on the host: it may call the host commands, the host-local
    operations (rule 54), and every route of `/api`. It never decides an approval: `/api` has no route that decides one.
52. The audit actor of such a request is `the host CLI`, with the via `cli`.
53. `flats backup` leaves `cli.credential` out of the copy (it is rebuilt at each start), and `flats backup --verify`
    accepts a copy without it. [Host backup](host-backup.md) rule 3 names it.

## The strict loopback and console links

54. The **host-local operations** are those that take a loopback caller today: setting and removing secret values and
    setting network origins (a loopback caller with `X-Flats-Client: cli`), reading and requesting the Portal sign-in
    setting and ending its sessions (any loopback caller), and setting the Portal sign-in client secret (a loopback
    caller with the CLI header). On the open loopback each keeps its rule today, for a request that sends no token. On
    the strict loopback each takes the local credential in place of the loopback position. A client token never calls
    them. The console calls those it calls today, with a session where rule 7 needs one. `save_draft_from_dir` keeps
    needing a loopback request, with a token where rule 7 needs one, because it reads the host's disk.
55. `flats auth link` asks the host for a console link: a one-time code of 32 random bytes that the host keeps in memory
    for 5 minutes, and the link `http://<loopback address>/console/auth/link#code=<code>`. The command prints the link
    and starts no program with the link in its arguments, so another user of the machine cannot read the code from a
    process list; the person opens the printed link. The code is in the fragment, so it reaches no server log and no
    history of a proxy, and the link page removes the fragment from the address bar once it has read it.
56. The console page at `/console/auth/link` posts the code to `POST /console/auth/link` with the console headers. The
    host accepts it only on a loopback request, only once, and only within its 5 minutes. It creates a session as in
    rule 27 with the principal `host`, the via `link` and no issuer, and returns the session value in the body. The page
    keeps the value in `localStorage` and sends it as `X-Flats-Session` on each `/console/api` request.
57. A request with a session from a link passes only when the session exists, has not expired, and the request is a
    loopback request to the address the link was made on, with the value in `X-Flats-Session`. A session from OIDC
    sign-in works only in its cookie. The host refuses a session value in the wrong carrier as an unknown session.
58. `flats auth loopback strict` turns the strict loopback on, and `flats auth loopback open` turns it off. The setting
    applies to the next request, needs no restart and writes an audit row. `flats auth status`, the console and
    `flats status` show it, and the host stores it in `flats.db`. Turning it on ends nothing; requests without a
    credential then get 401. Under the strict loopback a local MCP client needs a token, and `flats mcp` sends the token
    of rule 69.

## Approvals and Autopilot

59. An approval records who requested it: schema 31 adds `requested_token_id` (the token's ID or null) and
    `requested_by` to `approvals`. `requested_by` is `token:<name>` for a token, `cli` for the local credential, the
    decider form of rule 60 for a console request, and empty for a request without a credential. A revoked token's name
    stays. A repeated request that returns an approval that is already open keeps its first requester.
60. A console decision records the decider as `decided_by`: `oidc:<principal>` for a session from OIDC sign-in, `host`
    for a session from a console link, and `console` on the open loopback as today. On a Tailscale console domain the
    audit actor adds the tailnet login after the principal.
61. An Autopilot decision through `approve_request` or `reject_request` needs a token of scope `agent` on remote and
    strict loopback requests. Its `decided_by` adds `"token": "<name>"` to the Autopilot record. The host refuses with
    the category `autopilot_self_decision` a decision whose token requested the approval, and says that another agent or
    the operator must decide it. Without a token (the open loopback), the decision is recorded as today and nothing
    compares the decider with the requester ([Known limits](#known-limits)).
62. `/api` and MCP keep no route that decides an approval except the Autopilot tools while Autopilot is on. A token
    never reaches the console's approve and reject routes (rules 8 and 11).

## The upgrade

63. An upgraded host has no sign-in setting and no token. So after the upgrade:
    - a remote request to `/console/api` gets the set-up answer of rule 10, and the console page on a remote address
      shows the set-up screen: run `flats auth oidc set ...` on the host;
    - a remote request to `/api` or `/mcp` gets 401 with the fix
      `On the host, run flats token create NAME --scope agent, then send the token as Authorization: Bearer`;
    - a remote request to `/metrics` that `metrics.expose_on` allows gets 401;
    - every loopback request behaves as before (the open loopback), also one that a reverse proxy on the host sends with
      a loopback `Host` and no forwarding header (decision 7). The release notes tell operators with such a proxy to
      declare it as an external origin, which keeps its public `Host`, or to run `flats auth loopback strict`, before
      they upgrade;
    - at each start the host writes one log line with the state of remote access: whether sign-in is set up, the number
      of tokens, whether the loopback is strict, and each plain-HTTP remote path (rule 43).
64. `GET /healthz` and `HEAD /healthz` answer 200 with `ok` and no other data, on the management listener and every
    console domain, to any request that passes `HostGuard`. Other methods get 405. It is for a reverse proxy or a
    monitor outside the host. The container image keeps its health check: `flats status --json` inside the container is
    a loopback request and works on the open loopback, and with the local credential on the strict one (rule 71).
65. The discovery documents (`/llms.txt`, `/llms-full.txt`, `/docs/...`) stay open. They hold static documentation, the
    address they were fetched from, the version, the upload limit and how to authenticate, and no other data of the
    host. A test fetches each through the listener, a console domain and an external origin, and fails when one holds
    the slug or name of a flat, a token name, an allowlist entry or an address other than the one it was fetched from.

## Errors

66. 401 has the category `unauthenticated`. Its message says which credential the path needs, and its fix names the
    command or the screen that gives one. On `/api`, `/mcp` and `/metrics` it carries
    `WWW-Authenticate: Bearer realm="flats"`, with `error="invalid_token"` when a token was sent. 403 for a valid
    credential that the path does not take has the category `forbidden`. A path that no credential opens for the arrival
    (a host command on a remote request, rule 7) answers 403 before any credential check. Both are JSON as every error
    of `/api` (`{"error", "category", "problems"}`), and `/console/api` uses the same shape. `docs/agent/refusals.md`
    gets a section for `unauthenticated` and one for `autopilot_self_decision`.
67. No answer says whether a token that was refused exists, has expired or was revoked: each gets the same 401.

## Routes

The routes of this spec, after `HostGuard` and the guard of their surface:

| Method | Path | Credential | Answer |
| --- | --- | --- | --- |
| GET | `/api/auth` | local credential | the setting with its entries, the binding of the client secret, the callback URLs, the last check, the loopback mode, and the number of sessions and tokens |
| PUT | `/api/auth/oidc` | local credential | `{issuer, client_id, allow}` replaces the setting |
| PATCH | `/api/auth/oidc` | local credential | `{add, remove}` changes the allowlist |
| DELETE | `/api/auth/oidc` | local credential | sign-in off |
| PUT, DELETE | `/api/auth/oidc/secret` | local credential | PUT `{value, issuer, client_id}` sets the client secret; DELETE removes it |
| PUT | `/api/auth/loopback` | local credential | `{mode: "open" \| "strict"}` |
| DELETE | `/api/auth/sessions` | local credential | ends every session, answers `{count}` |
| POST | `/api/auth/link` | local credential | 201 `{url, expires_at}`, a console link (rule 55) |
| GET, POST | `/api/tokens` | local credential | the tokens without values; POST `{name, scope, expires?}` answers 201 with the value once |
| DELETE | `/api/tokens/{name}` | local credential | revokes |
| GET | `/console/api/access` | the console | the Access tab (rule 75): the setting with its entries, the sessions and the tokens without values |
| DELETE | `/console/api/sessions` | the console | ends every session |
| POST | `/console/api/tokens` | an operator session | `{name, scope, expires?}`, 201 with the value once |
| DELETE | `/console/api/tokens/{name}` | the console | revokes |
| GET | `/console/auth/login`, `/console/auth/callback`, `/console/auth/state` | none | rules 22, 23 and 30 |
| GET | `/console/auth/link` | none | the console page that redeems a link |
| POST | `/console/auth/link`, `/console/auth/logout` | the console guard | rules 56 and 29 |
| GET, HEAD | `/healthz` | none | rule 64 |

"The console" means what rule 7 asks of `/console/api` for the arrival: nothing on the open loopback, a session
elsewhere.

## The CLI and MCP relay as clients

68. `flats connect URL` checks the host with `GET /api/status` as today. When the host answers 401 with
    `WWW-Authenticate: Bearer`, the command asks for a token (from a terminal without echo, or with `--token-stdin` from
    standard input) and checks again with it. It saves the token with the URL in `connection.json`, written with mode
    0600. `flats connect --clear` removes both. `flats connect` alone shows whether a token is saved, never the token.
69. `flats mcp` relays with `FLATS_TOKEN` when set, else the saved token. It never sends the local credential, so the
    records name the agent's token and not the host CLI.
70. `flats status` and `GET /api/status` show the state of remote access: whether sign-in is set up and with how many
    entries, the number of tokens, and whether the loopback is strict. They name no entry and no token.
71. The CLI picks one credential per request: `FLATS_TOKEN` when set; else the local credential when rule 50 allows it;
    else the saved token of `connection.json` when the request's origin (scheme, host and port, a missing port being the
    default port of the scheme) equals the origin of the saved URL; else none. The CLI never sends a saved token to
    another origin. A credential goes only to the origin it was chosen for: the CLI follows a redirect to another
    scheme, host or port without it.
72. `flats mcp-config` prints, for a host that is not at a loopback address, the header form of each client (Claude Code
    `--header`, Codex `bearer_token_env_var`, Cursor and VS Code `headers`) with a placeholder, never a token.

## Audit and the webhook

73. `audit_events` gets these kinds, each with `via` `cli` (local credential) or `console` (session), and the actor of
    rules 45, 52 and 60:

    | Kind | When | `data` |
    | --- | --- | --- |
    | `auth.oidc.set` | `oidc set`, `allow add`, `allow rm` | `{"issuer", "client_id", "count", "added", "removed", "seq"}` |
    | `auth.oidc.off` | `oidc off` | `{"seq"}` |
    | `auth.loopback.set` | `loopback open\|strict` | `{"mode"}` |
    | `auth.sessions.revoke` | `sessions revoke`, "End all sessions" | `{"count"}` |
    | `auth.link` | a console link was issued | `{}` |
    | `operator.signin` | a session was created | `{"principal", "via", "address"}` |
    | `operator.refused` | rule 26 refused a signed-in account | `{"principal"}` |
    | `token.create` | a token was made | `{"name", "scope", "expires_at"}` |
    | `token.revoke` | a token was revoked | `{"name", "scope"}` |

    The client secret writes `key.set` and `key.delete` with the ID `console-oidc` and `{"issuer", "client_id"}`, as
    every operator key does. A row never holds a token, a session value, a code or the client secret.
74. The webhook gets the type `access.changed` with the operations `token_created`, `token_revoked`, `signin_set`,
    `signin_off`, `loopback_set` and `sessions_revoked`, and `change` `{"name", "scope"}` for tokens, `{"count"}` for
    the allowlist and sessions, and `{"mode"}` for the loopback. No body holds an allowlist entry, a principal, a token,
    a session or the client secret ([Event webhook](event-webhook.md), rule 5).

## The console

75. A new Access tab under Settings shows:
    - Sign-in: the issuer, the client ID, the allowlist, the binding of the client secret, the callback URLs of rule 19,
      the last check of rule 18, and the strict loopback. It has no form: each value names the host command that changes
      it.
    - Sessions: the principal, the via, the address, the creation time and the expiry of each session, with "End all
      sessions".
    - Tokens: the name, the scope, the creator, the creation time, the expiry and the last use of each token, with
      Revoke on each row (a `confirmDialog`), and Create (name, scope, expiry), which shows the value once with a copy
      button and the warning that it is not shown again. On the open loopback console, Create is disabled with the text
      `Run flats token create on the host, or sign in.`
76. Approval pages, the flat view and Settings show the decider of rule 60. Settings warns when the preferred console
    address cannot sign in, because approval links lead there.

## Compatibility

77. Schema 31 adds the tables `operator_signin` (at most one row, none while sign-in is off: issuer, client ID,
    allowlist, sequence, secret binding, last check), `loopback_mode` (one row, `open` after the migration),
    `operator_sessions` and `client_tokens`, adds `requested_token_id` and `requested_by` to `approvals`, and rebuilds
    `host_keys` with `console-oidc` in its `CHECK`. The migration runs in the transaction of the version bump, after the
    backup that every migration makes. An older release refuses a database of schema 31. The tests that name schema 30
    as the latest change with it.
78. `config.json` does not change and its schema stays 5. No key changes its default. The remote refusal is a breaking
    change of the release, and the release notes start with it and with the two commands that restore remote access.
79. The one loopback test of rule 1 replaces three. A request with a loopback source that `isLoopback` took as a
    loopback caller becomes a remote request when its destination is not loopback or it carries a forwarding header, for
    example a reverse proxy on the host that forwards to the listener without being declared as an external origin. Such
    a request loses the host-local operations, as an MCP request already does, and needs a credential. The console's
    check for deleting the last console domain reads the same test. A proxy that sends a loopback `Host` and no
    forwarding header stays a loopback request (decision 7).
80. `credentials.operator_file` stays accepted and ignored with its warning.
81. An older CLI sends no token. On the open loopback it works as before; a remote host refuses it with 401, and its
    message names `flats connect`. A newer CLI talking to an older host sends a token that the older host ignores.
82. A container runs in one of the network modes of [Running Flats in a
    container](../container.md#choose-a-network-mode):
    - With host networking it shares the host's loopback, and access is as on a host without a container.
    - With published loopback ports it binds `0.0.0.0`, and every client is remote. The console does not sign in on the
      published plain-HTTP port (decision 6) and needs an HTTPS console address. `/api` and `/mcp` take tokens there,
      with the warning of rule 43.
    - With Tailscale its console domain is an HTTPS console address when the tailnet issues certificates.

    In every mode `docker exec <container> flats auth ...` and `flats token ...` set access up. The image sets
    `FLATS_DATA=/data`, so the command finds the local credential, and the health check is a loopback request inside the
    container.

## Changes to other specs

83. These specs change with the implementation:
    - [Surfaces](../surfaces.md): the request guards and their sentence that they are not authentication, the routes of
      `/api/auth`, `/api/tokens`, `/console/auth` and `/healthz`, a new 401 row of the status table, the decider values,
      the CLI rows of `auth`, `token` and `connect`, the MCP read variant and the console screens;
    - [design.md](../design.md): Approvals ("There are no accounts" and "Not enforced" become the rules of this spec)
      and Secrets (the CLI header as the way the host knows the CLI);
    - [Operator keys and console domains](console-settings.md): rules 10 and 19 and the open questions on console
      authentication and on changing keys from a running host's command line;
    - [Portal sign-in](portal-sign-in.md): rules 13, 25, 54, 56 and 67 name a loopback caller, which becomes a loopback
      request of rule 1, with the local credential on the strict loopback (rule 54); its Known limits, that any local
      process with the CLI header can call the loopback API, hold on the open loopback only;
    - [NetBird peers](netbird-peers.md): rule 20, because a NetBird console domain no longer serves the console API
      (rule 10);
    - [Autopilot](autopilot.md): the token in the record and rule 61;
    - [Audit events](audit-events.md) and [Event webhook](event-webhook.md): rules 73 and 74, and the notes of Audit
      events that leave the actor of `cli` to #139;
    - [Host backup](host-backup.md): rule 53;
    - [Metrics](metrics.md): `/metrics` needs a token on remote and strict loopback requests;
    - [Flats behind a reverse proxy](reverse-proxy-sites.md): its pointer to #139 under Out of scope becomes a link to
      this spec;
    - `docs/spec/README.md`: the row of this spec.

## Docs

84. These docs change: `docs/configuration.md` (the data directory file `cli.credential`, kept as private as
    `secret.key`; the audit kinds, the webhook type, the upgrade; external origins, and its pointer to #139),
    `docs/networking.md` (console sign-in, callback URLs, tokens on each address and the warning of rule 43, no other
    service on another port of the console's host name, and the proxy of decision 7), `docs/container.md` (the modes of
    rule 82, set-up with `docker exec`, `/healthz`), `docs/external-api.md` (who can set network grants),
    `docs/agents.md` (connecting a remote client with a token), the agent topics and `docs/instructions.go` (how to
    authenticate, the read scope, and the sentences in `docs/agent/topics/approvals.md` and `internal/mcpx/llms.go` that
    the console has no separate authentication), the generated `docs/runtime-api-v1.md`, the CLI help, and the release
    notes.

## Known limits

- The open loopback is the default. A program that can send HTTP to the loopback listener can act as the console, also
  decide approvals, as today. The strict loopback closes that for programs that cannot read the data directory.
- A program that can read the data directory has every power of the host CLI through the local credential. It can point
  sign-in at a provider it controls and put its own account on the allowlist, which gives it remote operator access that
  outlasts its access to the directory until the operator sets sign-in again. It can turn the strict loopback off, make
  tokens and console links, decide approvals in the console with a link session, and read `flats.db` and `secret.key`.
  None of these needs an approval (decision 9): an approval would not stop it, because it can decide approvals too. Each
  writes an audit row, and the changes of sign-in, the loopback and tokens send `access.changed`. An agent that runs as
  the same user as the host can read the directory. The strict loopback does not protect against such an agent. It
  protects against programs of other OS users and of other machines that cannot read the directory.
- A reverse proxy on the host that forwards to the listener with a loopback `Host` and no forwarding header cannot be
  told from a local client (decision 7). Its clients get the open loopback. The operator declares such a proxy as an
  external origin or turns the strict loopback on.
- On the open loopback an Autopilot decision has no token, so nothing stops an agent deciding its own request there.
- A remote console needs the provider. While the provider is down, remote operators cannot sign in. Sessions that exist
  keep working until they expire, and tokens keep working. The console on loopback and the host CLI stay available
  (decision 1b).
- A container with published ports needs an HTTPS console address and the provider for its console. The published port
  is plain HTTP and cannot sign in (decision 6).
- A token sent on a plain-HTTP remote path outside Tailscale and NetBird can be read by anyone on the path (decision 8).
- Flats does not learn of a logout or a disabled account at the provider. A session lasts its 12 hours unless the
  allowlist loses its principal or the operator ends it.
- A provider that sends no `email_verified` matches only `sub:` entries.
- A `sub:` entry is unique only within one issuer. Changing the issuer ends every session, and the operator should
  review the list.
- A token without an expiry lasts until it is revoked. The last-use time and the webhook show its use.
- A browser sends a cookie of an HTTPS external origin to every port of its host name. A service on another port of that
  name receives `__Host-flats_session` and can use it as an operator session for its 12 hours, so the console's host
  name serves no other service.
- MCP clients that support only OAuth, such as ChatGPT connectors, cannot connect to a remote host.
- No route limits attempts. Tokens and session values have 256 bits, and sign-in attempts happen at the provider. A
  sign-in in progress lives in the browser's cookie (rule 22), so a flood of sign-in starts uses no memory of the host
  and ends no person's sign-in. The host keeps no record that a `state` was used. A second callback with the same URL
  and the same cookie fails because the provider takes a code once (rule 23).
- A backup holds the hashes of tokens and sessions, which open nothing, and the sealed client secret, which the host key
  opens.

## Completion criteria

Test seams: an OIDC provider on a loopback `https` test server (a test certificate the test client trusts), whose
discovery document, keys and token endpoint the test controls; a clock the test sets; a fake loopback arrival and a fake
remote arrival for each kind of address (listener, Tailscale console domain with and without HTTPS, NetBird console
domain, `http://` and `https://` external origin). No test needs the network.

- The matrix: each cell of rule 7, for each kind of address, with no credential, a session, an `agent` token, a `read`
  token and the local credential; a refused guard still answers as today with any credential (rule 6); a bad credential
  on the open loopback gets 401 (rule 9); a cookie on `/api` and `/mcp` authenticates nothing (rule 8); a token on
  `/console/api` gets the 403 of rule 11, valid or not; a token with `X-Flats-Client: cli` on the open loopback calls no
  host-local operation (rule 54); a `read` token on `GET /api/auth` and `GET /api/tokens` gets 403; a remote request to
  a host command gets 403 with and without a credential (rule 66); the local credential on `/metrics` gets 403.
- CSRF on `/console/api` with a valid session in each carrier: a request without `X-Flats-Console`, a cross-site request
  (`Origin`, `Sec-Fetch-Site`) and a link session value sent as a cookie are each refused.
- The loopback test of rule 1: a loopback source with each of its six headers, a loopback source with a non-loopback
  destination, `::1` and `::ffff:127.0.0.1`, a request on a console domain, through an external origin and without a
  local address in its context. Through a real reverse proxy on loopback: a declared origin is remote, an undeclared
  proxy that sends `X-Forwarded-For` is remote, an undeclared proxy that sends a loopback `Host` and no forwarding
  header gets the open loopback (decision 7), MCP initialization works and host-local operations are refused. Deleting
  the last console domain reads the same test.
- The setting: each limit and normalization of rules 13 and 14, `@domain` refused, an `http` issuer refused; the
  commands of rule 16 with the local credential, refused without it and on a remote request; usage errors; rule 17's
  session ends; the check of rule 18 stores and warns; `oidc off`, an issuer change and `secret rm` keep the loopback
  mode (rule 12).
- The client secret: bound use; another binding fails with the message; a distinctive value appears in no output, log
  line, audit row, webhook body or event; rotation, recovery, reset and backup checks treat `console-oidc`;
  `flats key set` and `flats key rm` refuse `console-oidc`; a binding without a value after `flats secret reset` signs
  in as a public client and `flats auth status` says so.
- Sign-in: the flow on an HTTPS address; refusal on each other address; each check of rules 23 to 26 failing alone (a
  `state` without its cookie, a cookie sealed under another start's key, a cookie older than 10 minutes, another
  address, a wrong issuer in discovery, an `http` endpoint, `alg` `none` and HS256, a wrong `iss`, `aud`, `nonce`, `azp`
  with several audiences and with one, an expired token, `iat` in the future, `exp` and `iat` on each side of the 60
  seconds, an unverified email, a principal not on the list); an issuer with a trailing `/` signs in; a second sign-in
  in the same browser replaces the first; the discovery limits (a response over 1 MiB, a fetch past 10 seconds, a
  redirect of the document, the keys and the token endpoint, the 15-minute cache, one key fetch a minute for an unknown
  key ID, one fetch at a time and the 30 seconds after a failure); a refused account writes `operator.refused` and gets
  no session; return paths with a TAB, a newline, another control character, a `\` anywhere, a leading `//` and more
  than 1024 bytes each give `Location` `https://<address>/`, and `/%09/` gives `https://<address>/%09/`; a second
  callback with the same URL and cookie, against a test provider that takes a code once, makes no second session; a
  cookie sealed in an earlier start gets the expired page; an `error` value outside the fixed set shows `other`; the
  cookie attributes and the headers of rule 31; the limit of 1000 sessions.
- Sessions: each condition of rule 28 failing alone; removal of an entry ends that principal's sessions at the next
  request; an issuer change ends all; logout; expiry; "End all sessions"; a session from one address refused on another;
  a cookie session refused in the header and a link session refused in a cookie (rule 57); a person whose `sub:` entry
  stays after their email entry is removed keeps the session, and the other way round.
- Tokens: creation shows the value once and stores a hash; the name and count limits; expiry; revocation; the `read`
  scope on `/api` and its MCP `tools/list` and call refusal, and `get_document` with a `read` token; acceptance on an
  `http://` external origin and a non-loopback bind with the warning of rule 43 in the start log, in `flats auth status`
  and in Settings, and on NetBird without it; last-use writes at most once a minute; the 401 of `/mcp` with
  `WWW-Authenticate`; no OAuth metadata document; equal answers for unknown, expired and revoked tokens; a distinctive
  value appears in no output but its creation answer.
- The local credential: a new value at each start, the bound port in the file, the file removed at stop; mode 0600;
  refusal on a remote request and on `/mcp`; the CLI's choice of rule 71; the CLI sends no local credential to another
  loopback port (whose host stays open), to `http://127.0.0.1.example.test` or to `https://localhost`; the message of
  rule 50 when the file cannot be read; left out of a backup, and a backup without it verifies.
- The strict loopback: each cell of its column; the CLI-only operations need the local credential (rule 54); a console
  link works once, within 5 minutes, on loopback only, and its session only in the header; a restart drops a link;
  `flats auth link` starts no process with the code in its arguments; the link page removes the fragment from the
  address bar.
- Approvals: `requested_token_id` and `requested_by` for each surface; `decided_by` for each kind of session; an
  Autopilot decision by the requesting token is refused with `autopilot_self_decision`, and one by another token passes;
  a `read` token sees no Autopilot tool.
- The upgrade: a database of schema 30 migrates with no session and no token; each remote answer of rule 63; loopback
  unchanged; the start log line; `/healthz`; the discovery test of rule 65.
- Audit and webhook: each row of rule 73 and each operation of rule 74 with its fields, and no secret value in any.
- The CLI: `flats connect` with a token and the file mode; the saved token goes to no other origin (another `--url`,
  another `FLATS_URL`, `http://` of an `https://` saved host); a redirect to another scheme and to another port of the
  same host name carries no credential; `flats mcp` sends the saved token and never the local credential; `mcp-config`
  prints no token; `auth` and `token` usage and help.
- The console: the UI test shows the sign-in screen, the set-up screen, the needs-HTTPS screen, the operator and Sign
  out, the Access tab with its three parts, Create disabled on the open loopback, the value shown once, and the link
  page that stores the session. A real browser against a disposable host shows each changed screen. A headless browser
  that trusts the test certificate completes sign-in at an HTTPS console address of a disposable host against the test
  provider: the session cookie is set and sent after the provider's redirects, and the console loads signed in. It also
  redeems a console link on loopback.
- The docs: the doc checks pass, and the generated references match their sources; the release notes and
  `docs/networking.md` carry the operator action of rule 63 for a proxy that sends a loopback `Host`.

## Delivery

About five pull requests, each one reviewed and tested before the next, none of which makes remote access fail until the
fourth:

1. Storage and host commands: schema 31, the local credential, `flats auth` and `flats token`, the routes under
   `/api/auth` and `/api/tokens`, the audit kinds. Nothing is enforced yet.
2. Tokens in use: `Authorization` on `/api`, `/mcp` and `/metrics`, the scopes, the MCP read variant, the approval
   records and Autopilot's self-decision check, `flats connect`, `flats mcp` and `mcp-config`. The host checks a token
   that a request sends and requires none yet.
3. Console sign-in: discovery, the flow, sessions, logout, console links, the console screens and the Access tab.
4. Enforcement: the matrix for remote and strict loopback requests, the upgrade answers and log line, `/healthz`, the
   discovery test, the webhook type. The release with this change leads its notes with it.
5. Docs and agent guidance.

A human review of the session and token handling comes before the release that ships the fourth pull request.

## Open questions

None. The operator answered the questions of the first design review on 2026-12-09 (decisions 6 to 10).
