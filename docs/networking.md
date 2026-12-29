# Private and public access

This page is for operators: which networks a Flats host serves on, how to turn
on Tailscale, Tailscale Funnel, Portal, zrok, Cloudflare quick tunnels,
NetBird and your own reverse proxy, how visibility works, and how to put the
Portal URL of a flat behind sign-in. The
provider state machine is in [Network provider lifecycle](network-provider-lifecycle.md).

## Providers

| Provider | Group | Reaches |
| --- | --- | --- |
| Local | Private | `*.localhost` origins on the Flats machine. Always on. |
| Tailscale | Private | Devices your tailnet ACLs allow |
| NetBird | Private | Peers your NetBird access policies allow |
| Reverse proxy (`proxy`) | Private | Whoever your own reverse proxy lets through, at the addresses of `proxy.url_template` |
| Tailscale Funnel | Public | Anyone on the internet |
| Portal | Public | Anyone on the internet, through a Portal relay. With [Portal sign-in](#portal-sign-in) on, only the visitors that the sign-in of the flat allows |
| zrok | Public | Anyone on the internet, through a zrok public share on your zrok account |
| Cloudflare quick tunnel | Public | Anyone on the internet, through an anonymous Cloudflare quick tunnel on a random `trycloudflare.com` address |
| NetBird Expose | Public | Anyone on the internet, through NetBird's reverse proxy |
| Reverse proxy (public) (`proxy-public`) | Public | Anyone on the internet who reaches your own reverse proxy |

The default network is Local; every other provider is off. A provider serves a
flat only when both of these are on:

1. **Host permission.** Turn the provider on in **Settings → Networks**.
   This saves `network.permitted` in `config.json` and starts the
   provider's backend without a restart. Turning a provider off is refused
   while a flat still allows it.
2. **Flat permission.** Allow the provider under **Networks** on the flat's
   Settings tab.

Permitting Tailscale does not permit Funnel, and permitting NetBird does not
permit NetBird Expose. While `proxy-public.addr` is unset the two reverse
proxy kinds share one listener, so the host turns on at most one of them;
with it set, each kind has its own listener and both can be on. Neither
permission publishes a version or changes visibility.

On a running Public flat, allowing another public provider starts its route
immediately, while existing addresses keep serving. Its endpoint shows
connecting, ready or the provider's error without a redeploy or restart.
If startup fails, the permission stays allowed; allowing it again retries.
On a Private flat or one without live content running, allowing a public provider
only records the permission. It never makes the flat Public.

Each mode has a **default for new flats** in Settings → Networks. A
new flat normally starts allowed on Local plus the private and public defaults
only, even when more providers are on for the host, and it is created Private.
While [public instance mode](#public-instance-mode) is on, it starts Public
with view-only access and gets only the public default besides Local; every
private link is disabled. Allow more providers on a flat to serve it on
several networks. With private links enabled, the console shows a private
open button (lock icon) and, while the flat is public, a
public one (globe icon); a button lists every address when its kind has
several.

**Which address a flat reports.** A flat's `endpoints` list every route it
has, Local included. `private_url` is the route on the host's private
default (`network.default_private`, or Tailscale when that is empty and
`network.private_backend` is `tailscale`) if the flat allows it and the route
has an address. Otherwise it is the first of Tailscale, NetBird, reverse proxy
and Local. A private default of Local means no preference. Readiness does not
matter for this choice. `public_url` is the ready route on the host's public
default if the flat has one, otherwise the first ready public route. Previews
follow the same rule over the routes that serve previews: Local, Tailscale and
the Private reverse proxy. While public instance mode is on, flat results
report no private URL or private endpoints, and preview results report no
URL. A Public flat's connection state comes only from public routes; a
Private flat's is `unavailable`.

**Rename redirects.** After a rename, a request to the old address is
redirected to the new flat's address on the network the request arrived on.
Only when the new flat has no route there does it go to `private_url` (for a
Private route) or `public_url` (for a Public route). A visitor on the Flats
host who follows an old `*.localhost` link stays on Local, and one who comes
through the reverse proxy stays on the proxy.

## Public instance mode

For a host whose new flats should be open to anyone with the link, turn on
**Public instance** under **Settings › Experiments**. It is off by default
and only the console changes it; there is no configuration key, environment
variable, CLI command or MCP tool for it. Choose a default public network in
Settings › Networks and turn that provider on first. Turn on asks you to
confirm the named network and warns how many existing Private flats will
have no working link.

While on, every new flat starts Public with view-only access, without a
visibility approval. It is allowed on the default public network and Local,
not on the private default or any other provider. Documents, designs and
boards run at creation. Websites and pages start Public and Unpublished,
with no public link until a version is created and deployed through their
approvals. A public route that fails to open leaves creation successful and
the flat Public, with the provider's state or error reported. Allowing that
provider again, a restart or a key change can recover it. If the default
public network is cleared or no longer turned on, creation is refused with a
conflict and creates nothing. There is no Private or provider fallback.

Every private link answers 403 with a page saying that private links are
turned off on this host. This covers Local on the Flats machine, Tailscale,
NetBird and the Private reverse proxy, including Draft and version previews
and rename redirects. Tailscale's plain-HTTP port still redirects to the same
host over HTTPS before Flats handles it; that redirect serves no content and
the HTTPS address answers 403. Private links do not redirect to public ones.
Turning on closes private editing connections and design event streams.
Flats stops showing private links and refuses `open_preview`. Browser design
editing and browser revision history are unavailable; agent edits, revision
operations, health checks and data snapshots keep working. Console addresses,
MCP and approval links do not change.

Existing flats keep their visibility, public access level and grants. Later
visibility changes, public editing and every other approval keep their rules.
You can still make a flat Private through its approval to take it off the
internet, but it then has no working link while the mode is on. Public is not
access control, and public link results keep their notice. Routes, grants,
previews and redirects are retained; previews still expire normally. Turn off
acts at once without a confirmation and lets retained private links serve
again. Flats created Public stay Public. Old event entries keep their text,
even if it names a private link that now answers 403.

The [spec](spec/public-instance.md) gives the product rules, and the
[architecture](design.md#public-instance-mode) describes request ordering and
the gate shared by private links.

## Running the console on Tailscale

The console runs on your tailnet under one or more console domains. Turn
Tailscale on (Settings → Networks) and add a name under Settings →
Console; it is served at `https://NAME.<tailnet>.ts.net`. On a new
remote server, whose console is not reachable yet, set it up while the host
is stopped:

```sh
flats config set network.permitted tailscale
flats config set tailscale.console_hosts flats
flats key set tailscale < tailscale-authkey    # optional: or follow the login links
```

Enable MagicDNS and HTTPS certificates in your tailnet. Without an auth key,
each new node shows a login link in the console and the log. Other ways to
give the key are under [Operator keys](configuration.md#operator-keys);
adding, renaming and deleting console names is under
[Console domains](configuration.md#console-domains).

To also put new flats' private routes on the tailnet, set the private backend
while the host is stopped:

```sh
flats config set network.private_backend tailscale
```

With the private backend on Tailscale and no other private default chosen
(`network.default_private` empty), a new flat is allowed on Tailscale from the
start, so its private and preview links use the tailnet:

- Choosing that backend is your standing permission for the Private Tailscale
  routes of every flat created afterwards, including flats an agent creates,
  except while public instance mode is on, which skips private-default grants.
- Each grant is logged as a `provider` event. Turn it off under the flat's
  Networks to keep a flat on the host only.
- It never allows Funnel, Portal, zrok, quick tunnels or NetBird Expose. Flats created earlier keep their
  providers.

Flats embeds tsnet. Permitted flat and preview routes, and each console
domain, use separate nodes, so each flat and preview gets its own
origin. Tailnet ACLs decide which devices can reach those origins. Code and
data stay on your machine.

Local loopback also binds in Tailscale mode: concurrent hosts need distinct
`host.console_addr`, `host.local_addr` and data directories.

## Serving the console behind a reverse proxy

An existing reverse proxy can forward to the management listener while
preserving the public `Host`, for example `flats.example.org`. Declare
`https://flats.example.org` in Settings → Console → External origins first.
Flats then accepts that authority and generates HTTPS approval, status and
agent-discovery links even when the upstream connection is HTTP. Preserve
browser `Origin` headers; do not rewrite them to bypass CSRF checks.
Forwarded scheme/host headers do not affect URL selection. Configure the proxy
to preserve the external Host explicitly (for example, nginx defaults to the
upstream host). Rewriting it to loopback hides the external-origin boundary
and can make forwarded callers look like local clients; do not use that setup.

The origin setting does not provide TLS, DNS, tunneling or authentication.
Configure those at the proxy, require authentication (or restrict access to
a trusted network), and prevent direct untrusted access to the upstream.
All management routes are exposed, including approvals and settings; `/metrics`
requires `external` in `metrics.expose_on`.
There is no agent-only mode. See [external-origin configuration](configuration.md#external-origins-behind-a-reverse-proxy)
for validation and live-update behavior. The default empty list preserves
existing loopback and provider-domain behavior.

## Serving flats behind a reverse proxy

The reverse proxy providers serve flats through a reverse proxy you run, under
a domain of yours. `proxy` is a Private provider for a proxy that controls who
gets in; `proxy-public` is a Public provider for a proxy open to the internet.
While `proxy-public.addr` is unset, both kinds share `proxy.addr` (default
`127.0.0.1:7880`) and `proxy.url_template`, so only one of them is on at a
time. With `proxy-public.addr` set offline while Flats is stopped,
`proxy-public` has its own listener at that address and its own
`proxy-public.url_template`, and both kinds can be on at once. The console,
the management API, MCP and `/metrics` are never served on either listener.

To set it up:

1. Point a wildcard DNS name, such as `*.site.example.org`, at your proxy, and
   give the proxy a certificate for it. Each flat is one DNS label under it,
   so a single-label wildcard certificate covers every flat, preview and
   rename redirect.
2. Have the proxy forward each name to its kind's listener (`proxy.addr` for
   Private, `proxy-public.addr` for Public in split mode) with the original
   `Host`.
3. Under **Settings → Networks → Reverse proxy**, save the Private address
   template, for example `https://{host}.site.example.org`, and, in split
   mode, save the Public template separately. Choose each kind independently;
   in shared mode keep the single Private-or-Public choice.
4. Allow **Reverse proxy** (or **Reverse proxy (public)**) on each flat that
   should use it, under Networks on the flat's Settings tab. A flat created
   while `network.default_private` is `proxy` (or `network.default_public` is
   `proxy-public`) starts allowed on it; existing flats do not gain it.

Caddy keeps the original `Host` by default:

```caddy
*.site.example.org {
	tls /etc/ssl/site.example.org/fullchain.pem /etc/ssl/site.example.org/privkey.pem
	reverse_proxy 127.0.0.1:7880
}
```

nginx needs the `Host` set explicitly, and the upgrade headers so that live
editing of documents, designs and boards works over WebSockets:

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl;
    server_name *.site.example.org;
    ssl_certificate     /etc/ssl/site.example.org/fullchain.pem;
    ssl_certificate_key /etc/ssl/site.example.org/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:7880;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
    }
}
```

**Who gets in.** With the Private kind, whoever the proxy lets through has
Private access: they can open Drafts through previews and edit documents,
designs and boards, as on Local or Tailscale. Flats does not check who the
visitor is. Flats authenticates nobody on either listener; any sign-in is the
operator proxy's own. Your proxy's authentication or network restrictions are
the only access control, so set one up before you turn on `proxy`. With the
Public kind, the listener serves only Public flats allowing `proxy-public`,
with their public access level and notice, and never a Draft, a preview or a
Private flat. Keep each set proxy address on loopback (`proxy.addr`, and
`proxy-public.addr` when set): a direct client skips the proxy, and Flats
warns at start for a non-loopback address.

**Routing.** The listener accepts a request only when its `Host`, compared
without case and without a port or trailing dot, is one label followed by the
template's domain, and that label is a route the listener serves: a flat's
slug, a preview's name or an old slug that redirects. Any other request gets
404 with a fixed body that does not repeat the `Host`. Flats then replaces the
request's `Host` with the address from the template, including the template's
port, and `X-Forwarded-Proto` with the template's scheme, whatever the proxy
or client sent. So editing works through a proxy that terminates TLS or drops
the port, and a server flat sees the address the browser used. The listener
also strips `Tailscale-User-*` headers. Flats does not use forwarded headers to pick a
route or build an address.

**Reported addresses.** Each route on the proxy appears in the flat's
`endpoints` next to its Local route, and `private_url` or `public_url` may
name it (see [Which address a flat reports](#providers)). Flats cannot see
whether the proxy, its DNS or its certificate work, so a registered proxy
route reports `ready` with the detail "Served through your reverse proxy.
Flats cannot check that the proxy reaches it." Check the address yourself.

**Changes.**

- A kind's template change applies at once to that kind's routing and to every
  reported address; the old addresses get 404 from then on, and Flats does not
  redirect them. In split mode each template is changed and confirmed
  separately. While a kind is on, changing its template or the kind makes
  every pending approval stale, including version deployments and visibility
  changes, because an approval shows the addresses it was granted for. The
  console asks before either change.
- `proxy.addr` and `proxy-public.addr` change only with
  `flats config set proxy.addr` or `flats config set proxy-public.addr`
  respectively, while Flats is stopped (offline only). Each applies the next
  time its listener binds: at start, or when its kind is turned on — for
  `proxy-public.addr`, when the public listener next binds. Neither affects
  pending approvals.
- Turning a kind on checks that kind's template (and, only in shared mode,
  that the other kind is off), binds that kind's listener and then saves. A
  taken address refuses the change and saves nothing. Flats refuses to turn a
  kind off while a flat allows it; once no flat does, Flats saves the change
  and closes that kind's listener.
- At start, each permitted kind binds its own listener before flats are
  served. If a kind's address is taken, the host still starts, a bind error
  names that kind's address, every proxy route for that kind reports `error`
  with the bind error, and Settings shows it. A restart retries.
- In shared mode, to switch kinds, remove the current kind from every flat,
  turn it off, turn the other kind on and allow it per flat. In split mode,
  remove and turn off only the kind being switched. A Public flat that allows
  `proxy-public` needs an approved change to Private before you can remove it.

**Cookies.** Flats under one parent domain, such as `*.site.example.org`,
share a registrable domain unless that domain is on the Public Suffix List. A
flat can then set cookies that its sibling flats receive. Use a dedicated
domain for flats, apart from the console and other sites.

**Moving from a shim in front of the Local listener.** If your proxy rewrote
`Host` to `<slug>.localhost` and rewrote the responses, point it at
`proxy.addr` instead, forward the original `Host`, allow the reverse proxy on
the flats it should serve and remove the rewriting.

On Windows, the firewall blocks inbound connections to a background process
without a prompt. A listener on a non-loopback address, such as `proxy.addr`,
`host.console_addr` or `host.local_addr`, needs an inbound rule for `flats.exe`.
Adding that rule needs administrator rights.

## Scraping metrics

The host serves [`/metrics`](design.md#metrics) in the Prometheus text format
on the management listener by default. A scraper on the host uses
`http://127.0.0.1:7878/metrics` (`host.console_addr`). `localhost` in
`metrics.expose_on` names that listener; it does not restrict a console
address deliberately bound beyond loopback or filter the client's source IP.

For a scraper on another machine, add `console` to `metrics.expose_on` and use
a managed console domain, such as `https://NAME.<tailnet>.ts.net/metrics` or
`http://NAME.<NetBird domain>/metrics`. For a reverse proxy's declared external
origin, add `external` instead. A proxy connection over loopback still counts
as external. Change these [configuration keys](configuration.md#prometheus-metrics)
offline and restart the host. For example, after selecting `console`:

```yaml
scrape_configs:
  - job_name: flats
    scheme: https
    static_configs:
      - targets: ["flats.example-tailnet.ts.net"]
```

The request's `Host` must be that console domain (scrapers send the target's
name by default); a flat's address, a preview or a public route does not serve
`/metrics`. Exposure selection adds no authentication. Tailnet ACLs, NetBird
access policies or proxy authentication must restrict access to trusted
scrapers. Flats asks for no credential and retains its Host, Origin and
cross-site browser guards. Admitted requests through an unselected access
point, or with `metrics.enabled: false`, return 404.

Per-flat request, worker and storage series are on by default, including
Private and unpublished flat slugs. Set `metrics.per_flat: false` to omit
them; host and aggregate metrics remain available.
Analytics and the stats API keep collecting and returning usage with either
setting. These defaults apply to upgrades too; the
[configuration reference](configuration.md#prometheus-metrics) shows how to
retain the previous exposure or opt out of per-flat series.

An example Grafana dashboard for these metrics, with import steps, is in
[examples/grafana](../examples/grafana/README.md).

## Removing a permission

Removing a flat's Tailscale, NetBird or Private reverse proxy permission stops
its current, preview and redirect routes on that network before saving the
revocation. Local stays registered, but answers 403 while public instance
mode is on. A separately permitted Public Tailscale Funnel route stays up.
An unconfirmed stop keeps the permission allowed so the operator can retry.

A currently Public flat must complete an approved change to Private before its
Public provider can be revoked.

## Local links from another device

A Local link (`*.localhost`) opens on the machine where you click it. When you
open the console from another device, such as over the tailnet, it does not
show Local addresses, because they would open that device rather than the
Flats host: open buttons, menus, the flat's address lines and its Private URL
offer only the other networks, and when one private address remains the lock
opens it directly. A flat whose only private address is Local shows "Local
address" marked "server only", with a note that says how to open it from
other devices. While a reverse proxy kind is on, that note names the proxy as
another way to open a flat from other devices. Reverse proxy addresses are
ordinary links.
While public instance mode is on, the console shows none of these private or
Local links, even on the Flats machine.

## Publishing through zrok

zrok serves public flats as zrok public shares on your zrok account.

**Connecting the account.** Under **Settings → Networks → zrok**,
paste your zrok account token and choose **Connect**. The token is on
myzrok.io: open the zrok API console and copy it from the getting-started
wizard. Flats registers this machine as an environment of the account, as
`zrok2 enable` would, and keeps the token and identity in
`zrok-environment/` in its data directory (mode 0600); no zrok CLI is needed.
The token is never shown again, logged or written to `config.json`: the panel
shows only the environment ID and zrok service. **Turn on** then makes zrok
available; allow it on a flat to use it. With `zrok` permitted and no account
connected, the host still starts and zrok stays unconfigured. A token can
also be given at start or with `flats key set zrok`; see
[Operator keys](configuration.md#operator-keys).

- **Replacing** (under **Replace with a new account token**, for example
  after regenerating it) stages the new environment beside the current one,
  so a refused token keeps the current account. It is refused while a flat is
  public through zrok. A new token of the same account unregisters the old
  environment, and name records the new account holds move to it.
- **Disconnect account** unregisters the environment and deletes the token;
  turn zrok off first. If zrok refuses the stored token, the console says so
  and offers to forget the account on this machine; remove the environment it
  names in the zrok console.
- To use an environment managed with the zrok CLI instead, set
  `zrok.environment` to its directory; the console then cannot connect or
  disconnect it. The zrok client also honors its own `ZROK2_*` environment
  variables, such as `ZROK2_API_ENDPOINT` for a self-hosted zrok instance.

**Names.** Each flat served through zrok reserves its slug as a name in
`zrok.namespace` (default `public`), so its URL survives restarts and
Private↔Public changes; the share itself exists only while the flat is public
and the host runs. `zrok/` in the data directory records every name the host
reserved:

- Deleting a flat, or the expiry of a rename redirect, releases its name,
  also when the flat went Private or lost its zrok permission earlier.
  Deleting such a flat while zrok is turned off is refused until zrok is on
  again.
- Flats uses, removes and releases only names and shares it created. A name
  already reserved in your account by the zrok CLI or another Flats host is
  refused (release it with `zrok2 delete name` or rename the flat), and a
  share you run under a name Flats reserved is left alone. A name another
  zrok account owns cannot be used; rename the flat. When the account's name
  limit is reached, the route reports the zrok controller's reason.
- Switching `zrok.environment` to another account keeps the old account's
  records: flats using them report the conflict until you switch back or
  remove the record in `zrok/`. zrok identifies an account only by its
  token, so after switching to a regenerated token of the same account,
  release such names with `zrok2 delete name` and remove their records.

On the free zrok plan, a visitor's browser first sees a zrok warning page
with a **Visit Share** button, once per visitor; programs can skip it with a
`skip_zrok_interstitial` request header.

## Publishing through a Cloudflare quick tunnel

A Cloudflare quick tunnel needs no Cloudflare account, no domain and no token.
Under **Settings → Networks → Cloudflare Quick Tunnel**, choose
**Turn on**, then allow it on a flat. While the flat is public, Flats opens an
anonymous tunnel for it through Cloudflare's own quick-tunnel service
(`api.trycloudflare.com`) and serves the flat at a random
`https://<words>.trycloudflare.com` address. The tunnel runs inside the Flats
process; no `cloudflared` binary is needed.

- **The address is random and can change.** Flats keeps each flat's tunnel
  credentials in `cloudflare-quick/<slug>.json` (mode 0600), so a restart or
  a later Public transition reuses the same tunnel and address while
  Cloudflare still has it. Cloudflare removes idle quick tunnels; when the
  tunnel is gone, Flats opens a new one and the flat gets a new address. Read
  the current address from the console or `get_flat`, not from a bookmark.
- **It is meant for testing and development.** Cloudflare gives quick tunnels
  no uptime guarantee, allows up to 200 concurrent requests per tunnel
  (further requests get `429`) and does not support server-sent events.
- **Cloudflare terminates TLS**, so it sees the traffic in clear text, as with
  any reverse proxy in front of the flat.
- Going Private closes the tunnel and keeps its credentials. Deleting the flat
  closes the tunnel and deletes them, even with the provider turned off.
- Flats sends no network-error reports to the mint service and ignores
  `LIBTUNNEL_*` environment variables.

## Serving through NetBird

The release archives, and so `install.sh` and the container images, include
NetBird. `go install` does not: NetBird's client needs `replace` directives
that Go rejects for `go install …@version`, so NetBird lives in a separate Go
module (`netbird/`) with its own entry point, and `build-release.sh` builds the
release binary from it. To build the same binary from a checkout:

```sh
git clone https://github.com/gosuda/flats && cd flats/netbird
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o flats ./cmd/flats
```

Including NetBird makes the binary noticeably larger, and NetBird's `replace`
directives apply to that binary too. A build without NetBird (`go install`, or
`go build ./cmd/flats` at the repository root) shows NetBird under Settings → Networks with a
note that this build does not include it, and it cannot connect a peer or turn
NetBird on.

NetBird gives Flats two providers: **NetBird** (Private) and **NetBird
Expose** (Public). Like Tailscale, every flat runs on its own NetBird peer,
named after its slug, and the console can have NetBird domains of its own
(Settings → Console). The embedded client runs in userspace,
so Flats needs no root rights or tunnel interface.

**Setup key.** A setup key is a UUID. In the NetBird dashboard, open Setup
Keys and create a key with
**Allow extra DNS labels** on: Flats asks NetBird for each flat's name as an
extra DNS label, and NetBird refuses the registration otherwise. Make it also

- **reusable**: every flat and console domain registers a peer with it;
- **ephemeral**: NetBird removes a peer about ten minutes after it goes
  offline, so peers of deleted flats do not pile up in the dashboard;
- assigned to an **auto group** your access policies use, because peers come
  and go;
- without an expiry or usage limit, because Flats registers a peer again with
  it when NetBird has removed it.

Register the key under **Settings → Networks → NetBird**; the other ways are under
[Operator keys](configuration.md#operator-keys). Flats keeps it in `flats.db`,
encrypted, like the Tailscale auth key, and never shows it again. Peers talk
to the management server in `netbird.management_url` (default NetBird Cloud).
**Turn on** NetBird and/or NetBird Expose, then allow them on a flat. Without a
key, NetBird routes report that one is missing; registering one opens them and
the unserved NetBird console domains in the background, without a restart.

- **NetBird (Private)** serves a flat as plain HTTP on port 80 of its own peer,
  at `http://SLUG.<NetBird domain>/` (for NetBird Cloud, `netbird.cloud`), to
  the peers your NetBird access policies allow. Previews and drafts do not use
  NetBird. NetBird gives each peer a primary name of its own as well (for an
  ephemeral peer it carries the overlay IP, such as `blog-12-34`); Flats uses
  the extra label. NetBird does not keep extra labels unique: if a peer it
  still lists asks for the same name, for example a flat deleted and created
  again within ten minutes, both answer it until NetBird removes the old one.
- **NetBird Expose (Public)** exposes a public flat through NetBird's reverse
  proxy from the flat's own peer; the proxy must be enabled on your NetBird
  account or server. Flats asks for an expose named after the slug and keeps
  the session alive; the URL NetBird returns is the flat's public URL. If
  NetBird ends the session Flats exposes again, and the URL changes: NetBird
  adds a random suffix to each expose, so a flat that goes Private and Public
  again, or whose session is exposed again, gets a new address (read the current
  one from the console or `get_flat`). Public is not access control: Flats sets
  no PIN or password, and anyone with the URL can open the flat.

**HTTP only.** NetBird issues no certificates for peer names, so NetBird routes
and NetBird console domains are plain HTTP. Traffic between peers is encrypted
by WireGuard, but browsers treat the page as not secure: clipboard writes,
`crypto.subtle`, service workers and `Secure` cookies do not work there. The
console accepts changes over HTTP only on its NetBird domains, and only from
its own page: the request must carry the console's own header and a
same-origin `http` `Origin`, and a `Sec-Fetch-Site` header, when sent, must be
`same-origin`. A page on another origin, including another flat on the same
NetBird domain, cannot pass that check. On the loopback listener and tailnet
console domains a change also needs `Sec-Fetch-Site: same-origin`.

**Lifecycle.** Each peer keeps its identity in `netbird/peers/<name>/` (mode
0600) and logs in with it after a restart. When NetBird has removed it (an
ephemeral peer offline for ten minutes, or one deleted in the dashboard), Flats
registers it again with the stored key, asking for the same name. Removing
NetBird from a flat stops its peer and keeps its identity; deleting the flat
deletes it. A renamed flat's old peer serves the redirect until it expires.
Flats cannot delete a peer in NetBird: an ephemeral one disappears by itself,
a non-ephemeral one stays in the dashboard until you delete it there.
Replacing the key affects peers that register afterwards; removing it keeps
running peers but stops new ones from registering. Peers start one at a time,
so an unreachable management server delays every peer start behind it.

## Visibility

Visibility is Private or Public, independently of publication and connection
state.

- **Private** routes use Local, or permitted Tailscale or NetBird with the
  existing tailnet ACLs or NetBird access policies, or a permitted Private
  reverse proxy with the proxy's own access control.
- **Public** routes use explicitly permitted Portal, zrok, Tailscale Funnel,
  Cloudflare quick tunnels, NetBird Expose or a Public reverse proxy.
  Public is not access control: anyone with the URL can open the flat. The
  one exception is the Portal URL of a flat with
  [Portal sign-in](#portal-sign-in) on, which opens only for the visitors
  that its sign-in allows.

Configuration alone never publishes a version or changes an existing flat's
visibility. With public instance mode off, Public requires an approved
transition with a registered, configured and permitted public route. While
the mode is on, new flats start Public without a visibility approval.
Websites and pages still need an approved deployment before serving public
content; documents, designs and boards run at creation. Later changes in both
directions, Private to Public and Public to Private, still wait for approval.

A visibility approval of a website or page freezes the live version it was
requested for: a deployment or rollback while it is pending makes it stale,
and it has to be requested again. A visibility approval of a document or
design covers the flat, not its content: saves, live edits and revision
rollbacks while it is pending do not make it stale, and approving it exposes
the content as it is when the change applies. Both kinds still freeze the
source visibility and provider permissions.

A route may still be Connecting after approval; open its link only after it
reports ready. Legacy listed/unlisted inputs map to Public. Relay availability
and Tailscale connectivity are external dependencies.

Portal relay listing (whether a Public flat appears in relay listings) is a
separate setting, described under Exposure in the
[design document](design.md#exposure).

## Portal sign-in

A Public flat that Portal serves is open to anyone who has its Portal URL.
Sign-in puts that URL behind the sign-in gate of the Portal SDK, so that only
the visitors on an allowlist that you approve can open it. The product rules
are in the [spec](spec/portal-sign-in.md).

**What it protects.** Sign-in protects the Portal URL of the flat only. It
does not protect the private routes of the flat (Local, Tailscale, NetBird
and the Private reverse proxy), its previews, the console, MCP or the API. A
visitor on a private route keeps the rights of a private visitor, also on a
`proxy` route that your reverse proxy opens to many people. A visitor who
signed in is a Public visitor: documents, designs, boards and notebooks stay
read-only, or open to guest editing as the Public level says, and their
history stays private.

While sign-in is on, the flat is Public through Portal alone. The host
refuses to allow it Tailscale Funnel, zrok, a Cloudflare quick tunnel, NetBird
Expose or the public reverse proxy. It also refuses to make the flat Public,
or to turn sign-in on, while one of those is allowed. Each refusal names the
next step, and the Networks list of the flat in the console disables their
switches. You can turn sign-in on while the flat is
Private: the gate is in place when the flat becomes Public on Portal.

**Turning it on.** Choose a provider:

- `oidc`: a visitor signs in at your OpenID Connect provider. The issuer is
  an `https` URL, which the host stores without a trailing `/`. An entry of
  the allowlist is a verified email address, `@domain` for the verified
  addresses of a domain, or `sub:<subject>`.
- `credential`: a visitor opens an access link that the console issued for
  one subject of the allowlist. The host issues no access link in this
  release (see **Access links** below), so `credential` lets no visitor in.
  Use `oidc`.

```sh
flats signin set blog oidc --issuer https://login.example.com --client-id flats-blog \
  --allow ann@example.com --allow @example.org
flats signin set blog credential --allow reviewer --allow partner
flats signin off blog
flats signin show blog
```

An allowlist has 1 to 100 entries. `set` and `off` only request the change:
nothing changes until you approve it in the console, and the command exits
with status 3 and the link of the approval. An agent cannot approve or reject
it, also with Autopilot on, and MCP has no tool that requests it. The page of
the approval shows the added and the removed entries, and it warns when the
change widens access: sign-in goes off, an entry is added, or the provider,
the issuer or the client ID changes. An applied change ends the open
connections of the public routes of the flat, so a visitor who holds a
WebSocket comes back through the new gate. `flats signin show` prints the
setting, the Portal host names and the callback URLs; the Sign-in row on the
Settings tab of the flat in the console shows the same.

**Client secret.** Without a client secret, the gate signs in at the provider
as a public client with PKCE. When your provider gives the client a secret,
store it on the host:

```sh
flats signin secret set blog --issuer https://login.example.com --client-id flats-blog < client-secret.txt
flats signin secret rm blog
```

The command reads the value from the terminal without echo, or from a pipe,
and binds it to the issuer and the client ID that you name. It needs no
approval and works only from the host itself. The value is sealed in
`flats.db` like the other secrets and never shown again. `flats secret ls`
does not list it, and no worker gets it. The gate sends it only to the issuer
that it is bound to: while the stored secret is bound to another issuer or
client ID than the `oidc` setting, the Portal route of the flat stays
stopped, and `flats signin show` and the console say which command sets it
again. So an approved change of the issuer never sends the old secret to the
new issuer.

**Callback URLs.** For `oidc`, register
`https://<host>/_portal/auth/callback` at your provider for each Portal host
name of the flat. `flats signin show` lists them once the flat has a Portal
route. A relay grants the alias `<slug>.<relay>` or, with the suffix on,
`<slug>-<suffix>.<relay>`. The host names change when discovery replaces a relay, when a pinned
relay moves, when a relay gives the name to another Portal user, when the flat
is renamed, and when `portal.name_suffix` changes
([configuration](configuration.md#configjson)). Until you register the new
callback URL, nobody can sign in on that host name. Explicit relays
(`portal.relays`) keep the host names stable.

**Sessions.** A session lasts at most 24 hours. It ends earlier when the
relay registers the flat again as a new holder of its alias, which a clean
restart of the host causes: the visitor signs in again. A redeploy and a
rollback keep the sessions.

**Access links.** The host issues no access link in this release. A link
must name a host name that only the flat can hold, because the link works on
that host name for up to 90 days. A Portal route has only its alias, with
or without a suffix. The relay can give it to another Portal user while the
flat is offline, and a page of that user could then read the link. **Issue a
link…** on the Sign-in row of a `credential` flat answers with that reason.
Links that an earlier release issued name a host name that Portal no longer
serves, so they open nothing. `flats signin revoke` ends every link for
good. A flat with `credential` sign-in stays closed on Portal until you
request `oidc` or turn sign-in off.

When the host can issue links again, the form works as follows. Pick a
subject of the allowlist and an expiry from 1 minute to 90 days; it is 7 days
unless you change it. The flat must be Public on Portal with a ready relay.
The console shows the link once, with a Copy button, and no log line, event,
audit row or webhook holds it. Whoever holds the link is that subject until
the link expires, the subject leaves the allowlist, or you end every link. A
subject that comes back on the allowlist makes its earlier links work again.
A program can send the credential of a link in the header
`X-Portal-Access-Credential` instead of a session. Only the console issues
links: the CLI, the API and MCP cannot.

**Ending sessions and links.** `flats signin revoke blog`, or **End all
sessions and links** on the Sign-in row, gives the Portal identity of the flat
a new token secret. Every session and every access link of the flat ends,
also the links of an earlier `credential` setting, and the host names stay. It
needs no approval. One link cannot be ended alone. After you remove a subject
from the allowlist, run `flats signin revoke` to end its links for good:
without it, they work again when the subject comes back. A rename and the
deletion of a flat give its Portal identity a new token secret too. When the
public routes of the flat do not open again after a revocation, the message
says so: the Portal route is stopped, with the reason on its endpoint, until a
deploy, a grant, a restart or a sign-in change serves it again.

**Visitor headers.** A server flat gets the visitor who signed in through the
headers `X-Flats-Visitor-Provider`, `X-Flats-Visitor-Subject` and
`X-Flats-Visitor-Email` ([Server flats](design.md#server-flats-handler-abi)).
A static flat cannot read them. A guest name on a board or a document is
still the name that the visitor types.

**Limits.**

- The token secret in `portal/<slug>.json` signs every session and every
  access link. The host key does not seal it, `flats secret rotate-key` does
  not change it, and `flats backup` copies it. Whoever can read the file can
  make a session or a link without Flats. A restore of an older backup brings
  back the links that a later `flats signin revoke` ended.
- A relay holds the certificate key of its host names. A relay that misuses
  it can end the TLS itself and read sessions, links and content. Flats only
  logs the warnings of the self-checks of the SDK. Use explicit relays that
  you trust for a flat with sign-in on.
- The gate answers the paths under `/_portal/auth/` that it serves, so the
  flat cannot serve them on its Portal URL. Analytics does not count the
  requests that the gate answers.
- The host checks an `oidc` provider in the background after it builds the
  gate. A failed check is a warning on the Portal endpoint of the flat, and a
  provider that fails later shows only to the visitor who signs in.
- The console has no form that turns sign-in off. When your provider fails,
  you can make the flat Private in the console, but turning sign-in off needs
  `flats signin off` on the host.

**Requiring sign-in for the whole host.** One missed flat setting can open a
page to the internet. The host setting
[`portal.require_auth`](configuration.md#configjson) closes that gap for
Portal: while it is on, Portal serves a flat only when the flat has sign-in
(the [spec](spec/portal-require-auth.md) has the rules). A Public flat
without sign-in gets no Portal route, and a Portal route that serves such a
flat stops when you turn the setting on. The endpoint of the refused route
has the state `unavailable` and a detail that names the next step, and
`flats status` lists the refused flats. The setting covers Portal only: a
flat can still be Public on another public provider without sign-in, so turn
those providers off for the whole host with `network.permitted`. The private
routes of a refused flat stay. Turning sign-in off for a flat while the
setting is on stops its Portal route instead of opening it to anyone. Only
the operator changes the setting, from the console, in `config.json` or with
`flats config set`, and agents cannot.

**Changes for a flat without sign-in.** Client copies of `X-Flats-Visitor-*`,
`X-Portal-User`, `X-Portal-Auth`, `X-Portal-Proof` and
`X-Portal-Access-Credential` no longer reach flat code on any route. A rename
and a deletion give the Portal identity of the flat a new token secret, and
when the identity file cannot be written, they fail, change nothing and name
the file. When one fails after that write, the flat stays as it was, but its
sessions and access links ended: the audit log, the logs of the flat and the
message say so. The upgrade to `flats.db` schema 29 needs a backup with
[`flats backup`](configuration.md#what-to-back-up) first
([Audit log](configuration.md#audit-log)).

## Upgrading provider grants from an older host

Historical network configuration does not create provider permissions. An
existing Public policy can remain Public while its route is unavailable; do
not report a link as reachable until its endpoint is ready and has been
checked. [Configuration and storage](configuration.md#moving-an-existing-installation)
describes how the first start of a new release moves the old serve flags into
`config.json`.

Restore intended host grants explicitly:

- `--network tailscale` grants Tailscale.
- `--portal=true` grants Portal.
- `--permit tailscale,tailscale-funnel,portal` records only the listed grants.
- `--portal=false` disables Portal even if its stored grant remains.

A Tailscale grant does not grant Funnel. Configure the relevant backend and
allow each desired provider separately under Networks on each flat's page.

### Pre-lifecycle flats

Database schema 5 (`flats.db` `user_version` 5, not the `config.json`
`schema_version`) records pre-lifecycle flats as eligible for a one-time Private
Tailscale choice:

- An old default-Tailscale host with historical tsnet state must explicitly
  choose `--network tailscale` to preserve eligible flats' Private Tailscale
  opt-in, or `--network local` to consume eligibility as Local-only. An
  ambiguous startup stops before networking.
- An already persisted explicit Tailscale backend or grant also preserves
  eligible flats once.
- Hosts with neither historical tsnet state nor a persisted Tailscale choice
  consume eligibility as Local-only on their first upgraded startup; a later
  host Tailscale grant never opts those flats in.

Existing explicit denials win; new flats and later revocations are never opted
in by restart. Neither choice grants Funnel, Portal, zrok, quick tunnels or NetBird.
