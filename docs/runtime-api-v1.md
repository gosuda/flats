# Flats runtime API reference v1

Contract version: `1`. MCP resource: `flats://docs/runtime-api/v1`.
Read-only fallback tool: `get_runtime_reference` (no arguments).
This document ships inside the host binary; no checkout, source access, plugin,
or installed skill is needed. The tool returns `documentation_version`,
`uri`, `markdown`, `host_version` and the current `upload_limit_bytes`.
The version identifies the documented contract, separately from the host build.
Changes to this contract require a new reference version; corrections that do
not change behavior may revise v1. Record the document hash with gate evidence.

The sections below are also served one at a time by the read-only MCP tool
`guide` (for example `guide {"items":["topic.server","topic.server.db"]}`);
`topic.index` routes by task. TypeScript declarations of the server runtime
(`flats-runtime-v1.d.ts`) are in the "Server flat types" section and
`topic.server.types`.

Non-website content types are described in `flats://docs/content-types/v1`.
Built-in app host internals (`runtimeGeneration`, `ws.setSendLimits` and
`__flats_docsCodec`) are explicitly outside runtime API v1.

## Connect from an MCP client

Connect using Streamable HTTP to the operator's console URL plus `/mcp`
(loopback default `http://127.0.0.1:7878/mcp`). Discover tools, then read this
resource with `resources/read`, call `get_runtime_reference` with `{}`, or call
`guide`. The management endpoint is privileged; use it only on a trusted
host/tailnet. See the README for installation and host/client setup.

## Static sites

A static flat serves the uploaded files as they are. Build first, then upload
the build output (`dist/`, `out/`, `build/`), never sources or `node_modules`.
Before writing pages, read `topic.design`: the page contract (title,
viewport, icon, both color schemes, phone width), design defaults and the
asset policy (bundle by default; CDN only with an exact version).

* The entry defaults to `index.html` at the bundle root. One wrapping
  directory such as `dist/` is stripped.
* `spa: true` serves the entry for unknown paths (client-side routers);
  `not_found: "404.html"` serves that file with status 404 (`topic.manifest`).
* Each flat is its own origin (`<slug>` host), so root-relative asset paths
  work. Static flats need no runtime and also work on hosts started with
  `--runtime=false`.

### Save

Keep the source in a durable repository or archive outside the upload. Set
`git_sha` and `git_dirty` when you save. In `message`, name the source
location and the build command without credentials. For example:
`https://example.org/team/site, pnpm build`. Tell the user where to find the
source when you report a deployment. Read `get_flat.live_build` for the
serving version or `list_versions` for earlier builds. Flats does not fetch or
verify these notes.

`save_draft` accepts `slug`, `files: [{path, content,
encoding}]`, optional `expected_revision`, `message`, `git_sha` and `git_dirty`. Send the **complete** build every time: the
Draft is replaced, not patched. Use `utf8` for text and RFC 4648 `base64` for
binary files. A missing flat is created on the first save. A minimal call:

```json
{"slug":"hello","files":[{"path":"index.html","content":"<h1>Hello</h1>","encoding":"utf8"}]}
```

Saving never creates a version or approval. Call `create_version {slug,
revision, hash}` separately to request approval to freeze the Draft as a numbered
version (`v1`, `v2`, ...). After approval creates `vN`, call `deploy {slug,
version: N}` and obtain another approval to make it live (`topic.approvals`). `expected_revision` is the Draft revision you
expect (0 when no Draft exists); a mismatch is refused as `conflict` and
overwrites nothing. Read `get_draft`, reconcile, then save again.

A successful save may return `warnings: [{path, message, fix}]`: a missing
title or viewport, an unpinned external script, a reference to a file that is
not in the upload, a large image, no favicon or screenshot. They never block
the save; fix them and save again (`topic.design` lists every check).

On the Flats host itself, `save_draft_from_dir {slug, dir}` uploads an
absolute build directory (loopback callers only; it also skips
`node_modules`). Remote agents send files inline. The CLI flow is
`flats save-draft <slug> <dir>`, then `flats create-version <slug>` and its
approval, then `flats deploy --flat <slug> --version <n>` and another approval.
`deploy` never uploads or creates a version; directory arguments are refused.

### Upload limits

Upload size is operator-configurable (default **20 MiB** uncompressed; the
current value is in the MCP instructions and `get_runtime_reference`); max
**20,000 upload files**, no symlinks, special files or paths outside the root.
`.git` and `.DS_Store` are skipped. Every validation problem is reported at
once with its path and a fix (`refusal.invalid`). Upload encoding is separate
from the text encoding of `env.FILES`.

### Version retention and quotas

Versions are never deleted automatically, including after lowering a quota.
Each flat follows the host's version quota (default 20), unless the operator
sets an override in the console; 0 means unlimited. `get_flat` reports
`version_count`, `version_quota` (null follows the host) and
`effective_version_quota`. A full quota refuses creation both when requested
and when approved; delete older versions or raise the quota. Existing pruned
records are unavailable and do not count. Disk quota is separate and never
causes automatic deletion.

`delete_version {slug, version}` requests operator approval; share its
`approval_url` and wait. The live version cannot be deleted and is checked
again at approval. Deletion closes its previews first, removes its files and
frees one quota slot. It keeps the flat's data snapshots. Operators may delete
directly in the console. Version numbers only increase and are never reused.

A save returns `draft` metadata of that exact save: `revision` and `hash` are
the authoritative target for `create_version`, even if another editor saves
later. `saved_at` is this save's time. It has no `version` or `deploy` object.
`get_draft` reads the current working copy, which additionally reports mutable
`dirty`, `base_version`, `created_at` and `updated_at` metadata. Reconcile
concurrent edits before saving again; a changed Draft makes an old creation
request stale.

An upgraded host's explicit old `keep_versions: N` becomes a quota of N total
available versions, including live, rather than N historical versions plus
live. Existing versions stay; a full quota refuses creation until space is
made or the operator raises it. Quota 1 therefore blocks creating a replacement
for a live version.

A deletion receipt may report `cleanup_pending: true` (with direct status
`cleanup_pending` or in an approved request's `result_data`). The version has
already been deleted, but durable storage cleanup is incomplete. While its
`.version-delete-N` staging folder remains, guarded storage changes are blocked.
A pending receipt alone is not a universal lock: if no staged files remain after
a sync failure, actions such as renaming, deleting the flat or reusing its slug may
still be admitted. Report its message; do not retry the version deletion.
The operator must repair the storage issue and restart Flats for recovery.
If recovery still fails, host startup may fail rather than discard data.

## Manifest (`flats.json`)

`flats.json` is optional and sits at the bundle root. Unknown fields are
rejected; every problem is reported at once with a fix.

```json
{ "type": "flat", "name": "My blog", "kind": "static", "entry": "index.html",
  "spa": false, "not_found": "404.html", "health": "/", "screenshot": "screenshot.png" }
```

| Field | Meaning |
|---|---|
| `type` | `flat` (default, a website), `page` (one static HTML page, `topic.page`) or `docs` (Markdown documents, `topic.docs`) |
| `name` | display name |
| `kind` | `static` (default) or `server` (`topic.server`) |
| `entry` | static: default `index.html`; server: first of `server.js`, `index.js`, `main.wasm`, `server.wasm` |
| `spa` | static only: serve the entry for unknown paths |
| `not_found` | static only: file served with status 404 |
| `health` | URL path checked before activation, default `/`; use a side-effect-free path such as `/healthz` |
| `screenshot` | image path shown as the thumbnail in the operator's console |

An upload with no manifest `type`, no `kind`, no `index.html` and no server
entry, but with a Markdown entry candidate, is a `docs` upload. `type: "docs"`
has its own rules for `entry`, `name`, `kind`, `spa`, `not_found` and `health`
(`topic.docs`). A page is never detected: only `"type": "page"` makes one, and
it refuses `kind` other than `static`, `spa`, `not_found` and `health`
(`topic.page`).

## Server flats

A server flat runs your JavaScript ES module (QuickJS on WebAssembly) or a
WASI `.wasm` command on the Flats host. Set `"kind": "server"` in
`flats.json` (`topic.manifest`); entry inference tries `server.js`,
`index.js`, `main.wasm`, `server.wasm`. Save and publish it like a static
site (`topic.static`), with every file in the same complete upload.

Keep the source and build instructions outside the bundle, especially for
WASI binaries. A handler can expose bundled files. Save the source commit in
`git_sha`, set `git_dirty`, and put the repository or archive location and
rebuild command in `message` without credentials. Report that location with
the deployment. See `topic.static` for how to find it later.

```js
export default {
  async fetch(request, env) {
    if (new URL(request.url).pathname === "/healthz") return new Response("ok");
    env.DB.exec("CREATE TABLE IF NOT EXISTS hits (n INTEGER)");
    env.DB.exec("INSERT INTO hits VALUES (?)", [1]);
    const [{ n }] = env.DB.query("SELECT count(*) AS n FROM hits");
    env.FILES.put("last.txt", String(n));
    return Response.json({ hits: n, last: env.FILES.get("last.txt") });
  }
};
```

Set manifest `health: "/healthz"` for a side-effect-free check. Server handlers
own routing and must explicitly serve their UI/assets; uploading index.html with
a server does not automatically serve it. Pages the handler returns follow the
page contract in `topic.design`; saves check uploaded HTML documents for a
title, viewport and pinned external assets.

Related topics: `topic.server.types` (TypeScript declarations of the whole
runtime API), `topic.server.db` (`env.DB` SQLite), `topic.server.files`
(`env.FILES` text storage), `topic.server.fetch` (outbound HTTP),
`topic.server.limits` (sandbox, globals and limits), `topic.env-secrets`
(`env.NAME` settings) and `topic.rollback-data` (what happens to live data).

### Activation and health

After approval, Flats health-checks GET at the manifest health path on an
isolated copy of the live DB/FILES: 2xx/3xx within 15 seconds. Runtime request
deadline is separately 10 seconds. A failed check or start leaves the previous
**code** live and is reported as `health_check_failed` or
`runtime_start_failed`. Starting the live runtime itself can write live data,
even when activation then fails, and those writes are not undone: keep
startup and health paths free of destructive mutations. Use `get_logs` for
validation, health and runtime errors, and `get_approval` `result_data` for
the reported data impact.

### Handler, request and response

Default ES module export `{ async fetch(request, env) { ... } }` (sync fetch
also works). Uploaded relative module imports are read-only; bundle any
libraries that need npm/Node resolution. Four request VMs by default may run
concurrently and are reused; module globals are neither durable nor shared
across all requests. Store state in DB/FILES. Do not block top-level loading.

`request.method` (as the client sent it), absolute `request.url`,
`request.headers` (lowercase string keys plus get/has/forEach/entries/keys/iterator helpers), and `request.body`
(string or null) are provided. Duplicate header values are joined with comma
and space; Cookie uses semicolon and space. `await request.text()` returns
body or empty string; `await request.json()` parses it and throws for invalid
or empty JSON. Body is buffered text, not a ReadableStream: arbitrary binary
requests are not losslessly represented. `await request.arrayBuffer()` UTF-8
encodes this buffered text; it does not recover original binary request bytes.
No multipart/formData or clone API. Incoming body max **10 MiB** (413 if exceeded).
A body must keep arriving at 16 KiB/s on average after its first 30 seconds
(else 408). One flat buffers at most 80 MiB of request bodies at once; a body
beyond that gets 503 with Retry-After. Requests without a body are not limited.

A flat whose Portal URL is behind Portal sign-in (`sign_in` in `get_flat`)
gets the visitor who signed in on that URL as three request headers:
`x-flats-visitor-provider` (`oidc` or `credential`), `x-flats-visitor-subject`
(the principal that the allowlist let in: the verified email, also for an
`@domain` entry, `sub:<subject>`, or the subject of an access link) and
`x-flats-visitor-email` (the verified email, only when the provider vouched
for one). Without a sign-in, on the private routes and in previews, the three
are absent. The host removes every client copy of them, and of
`x-portal-user`, `x-portal-auth`, `x-portal-proof` and
`x-portal-access-credential`, on every route, so a value is always the
host's. A visitor who signed in is still a Public visitor
(`x-flats-access: public`). The operator sets up sign-in; flat code cannot.

Return `new Response(body, {status, headers})`, `Response.json(value, init)`,
`Response.redirect(url, status = 302)`, a string, or `{status, headers, body}`.
Strings use UTF-8; Response string bodies default to text/plain;charset=UTF-8;
Response.json sets application/json. Plain-object response bodies that are
objects/arrays are JSON-serialized; use Response.json for that behavior with
a Response instance. Null body is empty; ArrayBuffer/typed-array response bodies
are binary and preserve bytes. Plain headers may include arrays for repeated
values (including Set-Cookie). Headers supports append/set/get/getSetCookie/
has/delete/forEach/entries/keys/values/iterator. These are minimal web helpers,
not full browser Fetch implementations; Response has text/json/arrayBuffer,
ok/status/statusText/headers/body/url/redirected, no streaming/clone/blob API.
Body reads are reusable and there is no bodyUsed property.

HTTP status defaults to 200 (serialized zero also becomes 200); final statuses
must be 200–599. HEAD emits no body. Decoded response max **32 MiB**. Invalid
header names, CR/LF/NUL values and hop-by-hop/framing headers are discarded.
Unhandled exception/invalid response/memory exhaustion becomes generic 500;
deadline exceeded becomes 504; details go to runtime logs via get_logs. An
error does not undo already committed DB/FILES writes. console log/info/debug/
trace/warn/error is supported; lines truncate at 8 KiB after secret values
are redacted, and a line over 64 KiB is replaced by a note with its size; rate
limit 20/s with burst 100. Do not log secrets.

### WebSocket

Optional export `websocket: {open(ws, env), message(ws, data, env), close(ws, env)}`
accepts incoming WebSockets. Callbacks may be async, run serially in a separate
VM and share its module state. ws has id/url/headers/readyState; send(data)
converts to text; close(code=1000, reason="") sends a Close frame after the
queued messages and keeps the connection up to 2 seconds for the visitor's
Close frame; message() still runs, with readyState 2, for messages the host
had already read before close(), but not for data it reads after close(),
even data that had arrived; close callback gets closeCode
(1005 when the peer sent none, 1006 when the connection dropped) and
closeReason (undefined when empty). Incoming text/binary messages are
delivered as strings (not a lossless arbitrary binary API), max **1 MiB**. No extensions/subprotocols;
send queue 256 messages, and at most **4 MiB** per connection and **16 MiB**
across the worker's connections queued or still being written; a send over
any of these throws and closes that connection (code 1008). At most **256**
connections per running version, counting handshakes and closing sockets;
further upgrades get 503. The server pings every 30 seconds; a peer that sends
nothing, not even the pong browsers send automatically, for 2 minutes is
closed with code 1001. Redeploy closes connections.

### WASI

WASI `.wasm` is a fresh preview1 command per request: stdin JSON
`{method,url,headers,body}`; stdout JSON `{status,headers,body}`, optional
`body_base64: true` for base64-encoded binary response. Environment receives
only the flat's configured environment variables and readable secrets; clocks and CSPRNG
are available separately. There is no inherited host environment.
It has **no DB/FILES host ABI**,
filesystem mounts, outbound network, JS Web Crypto or WebSocket callbacks.
Use JavaScript for persistent DB/FILES APIs.

## JavaScript env.FILES

A per-flat **local-disk string key/value store**, not S3-compatible storage.
It has no buckets, credentials, remote object URLs, metadata/options objects,
streaming, byte retrieval API, or automatic HTTP serving. All four methods
are **synchronous** (ordinary values, not Promises); errors throw JS exceptions.

| Method | Arguments and result | Missing behavior |
|---|---|---|
| `env.FILES.get(key)` | key coerced with `String(key)`; returns stored string | `null` for absent key/store or directory key |
| `env.FILES.put(key, data)` | key coerced to string; replaces entire value atomically; returns `undefined` | creates key and parent directories |
| `env.FILES.delete(key)` | key coerced to string; returns boolean | `false` if absent or not a regular file; `true` if removed |
| `env.FILES.list(prefix = "")` | string-coerced literal prefix; returns sorted array of full relative keys | `[]` if store absent/no matches |

`put` stores text: strings unchanged, null/undefined as empty string, other
nonbinary values via `String(data)` (objects become `[object Object]`, so use
`JSON.stringify`). ArrayBuffer/typed-array views are decoded as UTF-8 where
possible, otherwise converted to a character string; this is **not** a raw
binary round trip. Values travel through JSON and UTF-8 disk bytes. For binary,
store an application-encoded base64 ASCII string and decode it yourself:

```js
const bytes = new Uint8Array([0, 128, 255]);
const encoded = btoa(Array.from(bytes, b => String.fromCharCode(b)).join(""));
env.FILES.put("attachments/demo.b64", encoded);
const value = env.FILES.get("attachments/demo.b64");
const decoded = value === null ? null : Uint8Array.from(atob(value), c => c.charCodeAt(0));
const keys = env.FILES.list("attachments/");
const removed = env.FILES.delete("attachments/demo.b64");
```

Keys for get/put/delete: nonempty valid UTF-8, at most **512 UTF-8 bytes**,
relative slash-separated paths. No leading/trailing slash, empty segments,
`.` or `..` segments, backslash, U+0000–U+001F or U+007F. Each segment must
not start `.flats-tmp-` (reserved for atomic writes).
Key identity follows the host filesystem. Typical Linux ext4 is case-sensitive;
default macOS APFS is case-insensitive and Unicode-normalization-insensitive.
On such APFS volumes, keys differing only by case or NFC/NFD form name the same
value: put can overwrite it, and get/delete can resolve either spelling. List
returns the spelling stored by the filesystem (on default APFS, the first-created
spelling), and matches its prefix literally: get("CASE/a") can find "case/a"
while list("CASE/") is empty. For portable apps use canonical names such as
lowercase ASCII IDs; do not distinguish keys by case or normalization alone.
On a Windows host a key must also be a name Windows can store: it has no device
name such as `NUL`, no `:<>"|?*`, no segment that ends in a dot or a space, and no
segment in the form of a short name such as `LONGFI~1.TXT`. Two keys that differ
only in case name one value there, and the last write sets the spelling.
The 512-byte check is a whole-key validation limit, not a guarantee that the
host filesystem accepts the filename. Each path segment also obeys the host's
name limits: ext4 typically allows **255 UTF-8 bytes** per segment, while APFS
uses different Unicode name semantics (a multibyte segment can exceed 255 bytes).
Overlong segments can make get/put/delete throw filesystem errors even when the
whole key passes validation. Use short segments for portable keys.
A file cannot also be a parent directory: conflicting writes throw disk errors;
get/delete through a regular-file parent (e.g. `a/b` when `a` is a file) also
throw a filesystem "not a directory" error (underlying `ENOTDIR`) instead of
returning null/false; JS error text need not contain the errno name.

List uses a **literal string prefix**, not glob/path normalization: `notes`
matches `notes.txt` and `notes/a`; `notes/` matches only descendants. Its prefix
validation is intentionally looser: at most 512 bytes, no backslash or NUL;
empty and trailing slash are allowed. It returns regular files only, excludes
reserved temporary filenames, and stops after **10,000 keys** in filesystem
walk order **before sorting** the collected keys, with no cursor or truncation
flag. This need not select the lexicographically first 10,000 matching keys.
Traversal failures are skipped, so do not treat a list as a
transactional/complete snapshot of concurrently changing storage.

Each value is capped at **10 MiB (10,485,760 bytes)** of stored UTF-8 text;
base64 overhead counts. This explicit size limit does not guarantee a put/get
will fit in the **48 MiB JS heap**: strings and serialization copies compete
with other live allocations, so operations near 10 MiB can exhaust the heap
and produce a generic 500 even with a value within the limit.
Per-flat FILES total is **1 GiB (1,073,741,824 bytes)** and
**20,000 objects**: stored keys plus the directories their parent paths
create (`a/b/c` uses three), so empty values count too. Overwriting charges
the new size minus old size and adds no object; deletion releases space and
the parent directories it empties. A store already over the object limit
keeps working for get, overwrite and delete, but puts of new keys throw.
Quota checks/mutations are serialized within a worker; individual put publishes
by rename. Multi-call sequences are not transactions and have no compare/swap.
There is no FILES TTL or versioning. Invalid keys/prefixes, value/quota overflow,
permissions, disk-full and incompatible file/directory paths throw; catch errors
and choose an HTTP response. Error wording can contain the key/OS details;
do not depend on exact text or expose it blindly. Failed atomic put keeps the
old value, but may leave newly created empty parent directories. get/put/delete
can all throw I/O errors; null/false apply only to the missing/directory cases
above, not to arbitrary failures to resolve a path.

Live DB/FILES belong to the flat, shared by its serving request VMs, and survive
successful redeploy, ordinary rollback and host restart on the same data dir.
Deleting the flat deletes its data. Preview uses its own copy. Activation
snapshots capture DB and FILES together (`topic.rollback-data`); versions are
code, not storage backups.

## JavaScript env.DB

Per-flat local SQLite. `env.DB.query(sql, ...params)` and
`env.DB.exec(sql, ...params)` are **synchronous** and throw on SQL, parameter,
storage or runtime-limit errors. SQL is string-coerced. Pass positional `?`
parameters as separate arguments or one array, e.g. `query("SELECT ? AS x", [7])`.
Do not interpolate untrusted input. No prepared-statement object or ORM API.

`query` returns an array of objects keyed by column names; no rows returns
`[]`. Alias columns uniquely. SQL NULL becomes null; numbers become JS numbers
(large integers can lose precision), text becomes strings, BLOB results become
text through JSON/UTF-8 rather than typed arrays. Use SQL/application encoding
for binary. Text in a column declared DATE, DATETIME or TIMESTAMP that parses
as a time comes back reformatted as RFC 3339 (`2024-01-02 03:04:05` becomes
`2024-01-02T03:04:05Z`); declare the column TEXT to read stored text
unchanged. `exec` returns `{changes, last_insert_id}` numbers from SQLite
RowsAffected/LastInsertId (not meaningful new insert IDs for every statement).

Parameters: null, string, number; booleans become 1/0; objects/arrays become
JSON text (a single array argument is treated as the parameter list, so nest
an array to store one). The JS-to-host JSON transport converts undefined array
entries to null and rejects BigInt/cyclic objects. The Go host then reserializes
compound values with `encoding/json`: object keys are sorted and `<`, `>` and
`&` are escaped as `\u003c`, `\u003e` and `\u0026` (U+2028/U+2029 are also
escaped). Stored text need not equal the original `JSON.stringify` text;
parse it as JSON instead of relying on textual identity. Parameters are not BLOBs.
`CREATE TABLE IF NOT EXISTS` is useful for idempotent setup.

One SQLite connection per JS VM keeps concurrent request transactions apart.
Use `exec("BEGIN")`, parameterized statements, `exec("COMMIT")`, and rollback
on errors within one handler invocation. Any transaction left open at the end
of a handler/callback is rolled back; never span requests with a transaction.
WAL, foreign keys and 5-second busy timeout are enabled. Query result cap is
**16 MiB** while accumulating serialized rows (the closing bracket is added
afterward; add LIMIT); SQL value/row length cap **32 MiB**;
SQLite allocation ceiling **256 MiB**. Runtime deadline also bounds queries.
ATTACH and VACUUM INTO and directory-changing pragmas are blocked; the
`journal_mode`, `page_size`, `max_page_count` and `temp_store` pragmas can be
read but not changed. The database file is capped at **1 GiB
(1,073,741,824 bytes)**: a write that needs more pages throws a "database is
full" error, while deleting rows frees pages for reuse (the file does not
shrink). A database that was already larger keeps working but cannot grow.
The write-ahead log is capped at 1 GiB as well: while other invocations hold
reads open, the log cannot restart, and once it is over the cap commits throw
a "write-ahead log" error and are rolled back; retry after the reads finish.
DB and FILES do not participate in a shared transaction.

## JavaScript outbound HTTP

Global `fetch(urlOrRequest, options)` returns a Promise for a buffered Response.
The supported options are `method`, `headers`, `body` and `redirect`; other
options, including `signal`, are rejected. Methods are GET, HEAD, POST, PUT,
PATCH, DELETE and OPTIONS. Bodies are strings, URLSearchParams, ArrayBuffers or
typed-array views; GET/HEAD cannot have a body. Response readers `text()`,
`json()` and `arrayBuffer()` are reusable; response metadata includes `status`,
`ok`, `url`, `redirected`, `headers` and an empty `statusText`. There are no
streams, cookie jar or automatic decompression. `Accept-Encoding`, host,
hop-by-hop, proxy and security headers cannot be supplied. Host I/O blocks its
VM while completing even though the result is a Promise; Promise.all does not
parallelize calls within a VM. Calls outside a request/WebSocket callback fail.

Server fetch defaults to denied. Only an operator can grant up to **32 exact
origins**, through the console or local `flats network set <flat> <origins...>`.
`flats network ls` and MCP `get_network {slug}` read desired grants; `flats
network clear <flat>` clears them. Only HTTP port 80 and HTTPS port 443 are
supported, with no wildcards, URL credentials or arbitrary ports. Private,
loopback, link-local, metadata and other non-public targets are blocked. All
resolved addresses must pass validation; connections use pinned addresses and
the original TLS hostname. Ambient proxy settings are ignored. Redirects
default to an error; `redirect: "manual"` returns the response without following.

An **injected secret** is bound to one exact HTTPS origin and one header name
(`list_secrets` shows its `inject` binding). It is not in `env`: the host adds
that header with the value to each `fetch` to that origin, also from a WebSocket
callback, and to no other origin. Call `fetch` there without the header. A call
that supplies the bound header to the bound origin fails with "outbound header
<Name> is set by the host for this origin". The binding gives no network
access: the origin also needs a grant. An origin that copies request headers
into its response gives the value to your code, so never return or log such a
response.

Limits: **8 KiB URL**, **16 KiB supplied request headers**, **1 MiB request
body**, **16 KiB response headers** and **4 MiB response body**. Supplied
request headers allow at most **128 header names** and **128 values per name**;
empty value arrays are rejected. Header accounting
counts UTF-8 bytes(name) + bytes(value) + 4 for each value, repeating the name; response header
parsing is also bounded by the HTTP transport. Each call has a **5-second
deadline** within the existing handler deadline. At most **16 calls per
invocation**, **five concurrent calls per worker**, and **20 calls/second with
burst 20** are allowed. Budgets belong to each worker; live and preview
workers have independent allowances. Client disconnect cancels outbound I/O
without immediately terminating the VM; the handler may catch it and continues
under its deadline. Worker shutdown cancels outbound I/O. Host
errors omit request URLs, credentials and upstream bodies.

Grants are captured with env/secrets at approved deploy/redeploy, rollback,
data restoration, host restart and new preview. Health checks and live startup
share the capture. Automatic worker replacement keeps it. Changes and
revocations require activation to affect a running worker: redeploy after
clearing grants. Health checks/previews can call external services, so keep
health paths local and avoid external mutations during checks. WASI still has
no outbound network API. Browser fetch uses its own CORS/CSP/mixed-content
rules, independent of server grants. Never put server secrets in frontend code.

## Server runtime and limits

QuickJS on WebAssembly, default **10-second wall-clock deadline**, **64 MiB
wasm memory per VM**, with JS heap limited below that (48 MiB), four request
VMs plus a separate WebSocket VM when used. These are host runtime settings,
not arbitrary manifest fields. Standard JS language/JSON/typed arrays,
minimal URL/URLSearchParams, btoa/atob, console, Web Crypto randomness
`crypto.getRandomValues` (integer typed arrays, max 65,536 bytes per call)
and `crypto.randomUUID` are available. `TextEncoder`, `TextDecoder`,
`structuredClone`, `Blob`, `AbortController` and `WebAssembly` globals
are absent; the host UTF-8 encodes response strings. QuickJS exposes sandboxed
`os`/`std` helpers, but these have no supported Flats API contract. The capability
list is not an exhaustive inventory of engine globals.
No general Node.js process/fs/require,
subprocesses, host environment, general filesystem access,
TCP/UDP/client WebSocket, browser DOM or Web Crypto subtle API contract.
`setTimeout`, `setInterval`, their clear functions and `queueMicrotask` come
from the engine: they fire only while the current invocation awaits, within
its deadline, and are not background jobs. Extra timer arguments are not
passed to the callback; clear pending timers before returning. Other engine
extras such as `performance` and `navigator` have no contract;
`topic.server.types` lists them. Global `fetch` provides buffered HTTP(S)
requests to exact operator-granted origins, with public-address enforcement, pinned DNS, no proxy inheritance and
no automatic redirects. Requests default to denied (`topic.server.fetch`).
Browser network APIs retain real CORS, CSP and mixed-content protections;
server secrets never enter static frontend assets automatically.

Server deploys need the host runtime enabled; a host started with
`--runtime=false` refuses them as `runtime_unavailable`.

| Resource | Limit | Topic |
|---|---|---|
| Request body / decoded response | 10 MiB / 32 MiB | `topic.server` |
| Request bodies buffered per flat / upload rate | 80 MiB (503) / 16 KiB/s after 30 s (408) | `topic.server` |
| WebSocket connections | 256 per running version; closed after 2 min without any frame from the peer (server pings every 30 s) | `topic.server` |
| WebSocket message / outgoing queue | 1 MiB incoming; 256 sends and 4 MiB per connection, 16 MiB per running version | `topic.server` |
| FILES value / per-flat total / objects / list | 10 MiB / 1 GiB / 20,000 / 10,000 keys | `topic.server.files` |
| DB query result / value or row / allocation / file | 16 MiB / 32 MiB / 256 MiB / 1 GiB | `topic.server.db` |
| Outbound fetch | 5 s, 16 calls per invocation, 4 MiB response | `topic.server.fetch` |
| Upload | operator setting (default 20 MiB), 20,000 files | `topic.static` |
| Environment value | 64 KiB, names up to 64 characters | `topic.env-secrets` |

Built-in host internals such as `runtimeGeneration`, `ws.setSendLimits` and
`__flats_docsCodec` serve the built-in docs app; they are explicitly outside
runtime API v1 and are not supported APIs for agent-authored server flats.

## Server flat types

`flats-runtime-v1.d.ts` below is the typed contract of runtime API v1 for
JavaScript server flats: the default export, the request and response
objects, `env.DB`, `env.FILES`, ordinary variables and secrets, outbound
`fetch`, and the other globals the runtime provides. Where prose topics and
these declarations disagree, the declarations win. Host tests check them
against the real runtime. A comment at the top lists globals that are absent.

How to use it:

- Save the block as `flats-runtime-v1.d.ts` in your project. Type-check
  with `"lib": ["ES2022"]` and `"types": []`, without the DOM library. Its
  Request, Response, Headers, URL and fetch are smaller than the browser ones.
- Name your environment variables and secrets in the module type, e.g.
  `Flats.ServerModule<Flats.Env<"API_KEY" | "MODE">>`; each is
  `string | undefined`. Without names, only `env.DB` and `env.FILES` type-check.
- In JavaScript, add `// @ts-check` and
  `/** @type {Flats.ServerModule<Flats.Env<"API_KEY">>} */` above
  `export default {...}`. In TypeScript, write
  `export default {...} satisfies Flats.ServerModule<Flats.Env<"API_KEY">>`.
- Upload only compiled JavaScript ES modules. The declaration file itself is
  not needed on the host.

Behavior and limits are explained in `topic.server`, `topic.server.db`,
`topic.server.files`, `topic.server.fetch` and `topic.server.limits`.

```ts
// Flats server runtime API v1: TypeScript declarations.
//
// The JavaScript server-flat runtime (QuickJS on WebAssembly) provides exactly
// the globals and bindings declared here. These declarations are the
// authoritative contract; where prose and this file disagree, this file wins.
// Host tests check them against the real runtime.
//
// Use as an ambient script without the DOM library. Its Request, Response,
// Headers, URL and fetch are smaller than the browser ones:
//   tsconfig: "lib": ["ES2022"], "types": [], with this file in "include".
// Upload compiled JavaScript ES modules, never TypeScript source.
// All environment bindings are synchronous; none of them returns a Promise.
// Parameters are typed with the supported input types only. Where the runtime
// converts other values with String() or similar, that conversion is not part
// of the contract; pass the declared type.
//
// Not in v1 and absent at runtime (`typeof name === "undefined"`):
// @absent TextEncoder TextDecoder structuredClone Blob File FormData ReadableStream WritableStream TransformStream AbortController AbortSignal Event EventTarget WebAssembly WebSocket XMLHttpRequest EventSource require process Buffer module exports window document self setImmediate
// crypto.subtle is absent too.
//
// Engine extras that exist at runtime but have no Flats contract (do not use):
// @unsupported os std bjson print scriptArgs gc performance navigator DOMException QJS_PROXY_VALUE
// Built-in app internals outside v1: runtimeGeneration, ws.setSendLimits,
// __flats_docsCodec and other __flats_* names.

declare namespace Flats {
  /** The default export of a server flat's entry module. */
  interface ServerModule<E extends Env = Env> {
    /**
     * Handles one HTTP request. May be sync or async. Runs in one of four
     * pooled request VMs (by default) within a 10-second deadline; module
     * globals are neither durable nor shared by every request.
     */
    fetch(request: IncomingRequest, env: E): HandlerResult | Promise<HandlerResult>;
    /** Optional WebSocket callbacks; they run serially in a separate VM. */
    websocket?: WebSocketHandlers<E>;
  }

  /**
   * What a handler may return. A string is a 200 text/plain;charset=UTF-8
   * body. A plain object is serialized like a Response.
   */
  type HandlerResult = Response | string | PlainResponse;

  /** A plain-object response. */
  interface PlainResponse {
    /** Defaults to 200; coerced with `| 0`, and 0 becomes 200. Final statuses must be 200–599. */
    status?: number;
    /** Arrays give repeated values, e.g. several Set-Cookie headers. */
    headers?: HeadersInit;
    /**
     * Objects and arrays (other than binary or URLSearchParams) are
     * JSON-serialized and default to application/json. Binary bodies keep
     * their bytes; null or undefined is an empty body.
     */
    body?: BodyInit | object | number | boolean | null;
  }

  /** Buffered body types. Binary bodies are ArrayBuffer or typed-array views. */
  type BodyInit = string | ArrayBuffer | ArrayBufferView | URLSearchParams;

  /** Object values that are arrays give repeated values; undefined values are skipped. */
  type HeadersInit =
    | Headers
    | Iterable<readonly [string, string]>
    | Record<string, string | readonly string[] | undefined>;

  /**
   * The request passed to `fetch(request, env)`. It is a Request instance, but
   * its headers and body differ from an outbound Request.
   */
  interface IncomingRequest {
    /** The method as the client sent it (normally uppercase). */
    readonly method: string;
    /** Absolute URL, including the scheme and host the visitor used. */
    readonly url: string;
    readonly headers: IncomingHeaders;
    /**
     * The buffered body as text, or null when there is none. At most 10 MiB
     * (larger requests get 413). Not a stream and not lossless for binary.
     */
    readonly body: string | null;
    readonly redirect: "error";
    /** The body, or "" when there is none. */
    text(): Promise<string>;
    /** JSON.parse of the body; rejects for invalid or empty JSON. */
    json(): Promise<unknown>;
    /** UTF-8 encoding of the buffered text, not the original request bytes. */
    arrayBuffer(): Promise<ArrayBuffer>;
  }

  /**
   * Incoming request and WebSocket headers: every header is an own property
   * under its lowercase name (`headers["content-type"]`), plus non-enumerable
   * helpers. Duplicate values are joined with ", " (Cookie with "; "). There
   * is no append/set/delete/values.
   */
  type IncomingHeaders = IncomingHeaderHelpers & {
    readonly [lowercaseName: string]: string | undefined;
  };

  /** The helper methods of IncomingHeaders. */
  interface IncomingHeaderHelpers {
    /** The value, or null when absent. Names are case-insensitive. */
    get(name: string): string | null;
    has(name: string): boolean;
    forEach(callback: (value: string, name: string, headers: IncomingHeaders) => void, thisArg?: unknown): void;
    /** [lowercase name, value] pairs in arrival order. */
    entries(): IterableIterator<[string, string]>;
    keys(): IterableIterator<string>;
    [Symbol.iterator](): IterableIterator<[string, string]>;
  }

  /**
   * The handler's `env`: a frozen object. DB and FILES are host bindings. Every
   * other property is an ordinary environment variable or a readable secret, as a
   * string, captured when the worker starts. Missing names are undefined. An
   * injected secret is never here: the host adds it as its header to `fetch`.
   * Declare your names: `Flats.Env<"API_KEY" | "MODE">`.
   */
  type Env<Names extends string = never> = {
    readonly DB: Database;
    readonly FILES: Files;
  } & { readonly [K in Names]?: string };

  /** A SQLite value read back from `query`. */
  type SqlValue = string | number | null;

  /**
   * A query parameter. Booleans become 1/0. Objects and arrays become JSON
   * text (keys sorted; `<`, `>`, `&`, U+2028 and U+2029 escaped). NaN and
   * Infinity become NULL; BigInt and cyclic objects throw. Not a BLOB.
   */
  type SqlParam = string | number | boolean | null | object;

  /** One result row, keyed by column name. Alias duplicate column names. */
  type Row = Record<string, SqlValue>;

  /** The result of `exec`, from SQLite RowsAffected and LastInsertId. */
  interface ExecResult {
    changes: number;
    /** Not a meaningful new ID for every statement. */
    last_insert_id: number;
  }

  /**
   * `env.DB`: the flat's own SQLite database. Synchronous; throws on SQL,
   * parameter, storage or limit errors. One connection per VM; a transaction
   * left open at the end of an invocation is rolled back. WAL, foreign keys
   * and a 5-second busy timeout are on. ATTACH, VACUUM INTO and
   * directory-changing pragmas are blocked; journal_mode, page_size,
   * max_page_count and temp_store are read-only. The database file and its
   * write-ahead log are each capped at 1 GiB.
   */
  interface Database {
    /**
     * Runs a statement and returns its rows; no rows is []. Pass positional `?`
     * parameters as separate arguments or as one array (a single array argument
     * is the parameter list, so nest an array to bind one as JSON text).
     *
     * Values: NULL is null; integers and reals are numbers (beyond 2^53 they lose
     * precision); text is a string; BLOBs come back as text through UTF-8.
     * Values of columns declared DATE, DATETIME or TIMESTAMP that parse as times
     * come back reformatted as RFC 3339 strings (e.g. "2024-01-02T03:04:05Z").
     * The serialized result is capped at 16 MiB (add LIMIT); a value or row at
     * 32 MiB. `R` is an unchecked convenience type.
     */
    query<R = Row>(sql: string, params: readonly SqlParam[]): R[];
    query<R = Row>(sql: string, ...params: SqlParam[]): R[];
    /** Runs a statement and returns {changes, last_insert_id}. Same parameters as query. */
    exec(sql: string, params: readonly SqlParam[]): ExecResult;
    exec(sql: string, ...params: SqlParam[]): ExecResult;
  }

  /**
   * `env.FILES`: the flat's local-disk string key/value store. Synchronous;
   * errors (invalid key, size or quota, disk, file/directory conflicts) throw.
   *
   * Keys for get/put/delete: nonempty UTF-8, at most 512 bytes, relative
   * slash-separated paths; no leading or trailing slash, empty, "." or ".."
   * segments, backslash or control characters; no segment starting
   * ".flats-tmp-". The 512 bytes limit the whole key only: each segment must
   * also fit the host filesystem's name limit (ext4: typically 255 bytes), or
   * get/put/delete throw a filesystem error. Keep segments short. A path
   * through a regular-file parent ("a/b" when "a" is a value) also throws,
   * for get and delete too. Key identity follows the host filesystem (case and
   * Unicode normalization may be folded). Values are text, at most 10 MiB
   * each; the flat's total is 1 GiB and 20,000 objects (keys plus the
   * directories their paths create). Calls are not transactions.
   */
  interface Files {
    /** The stored text, or null for an absent key, absent store or directory key; other failures throw. */
    get(key: string): string | null;
    /**
     * Replaces the whole value atomically, creating parent directories.
     * Values are text only: JSON.stringify objects and base64-encode binary
     * yourself. Binary input is not stored as bytes.
     */
    put(key: string, value: string): void;
    /** true when a file was removed; false when absent or not a regular file; other failures throw. */
    delete(key: string): boolean;
    /**
     * Sorted full keys that start with the literal prefix (default ""). Regular
     * files only; at most 10,000 keys, cut off in walk order before sorting,
     * with no cursor or truncation flag. Prefix: at most 512 bytes, no
     * backslash or NUL.
     */
    list(prefix?: string): string[];
  }

  /** Optional WebSocket callbacks. Each may be async. */
  interface WebSocketHandlers<E extends Env = Env> {
    open?(ws: WebSocket, env: E): void | Promise<void>;
    /** Text and binary messages both arrive as strings, at most 1 MiB. */
    message?(ws: WebSocket, data: string, env: E): void | Promise<void>;
    /** ws.closeCode and ws.closeReason are set before this runs. */
    close?(ws: WebSocket, env: E): void | Promise<void>;
  }

  /** An accepted incoming WebSocket. No extensions or subprotocols. */
  interface WebSocket {
    readonly id: number;
    /** Absolute URL of the upgrade request. */
    readonly url: string;
    readonly headers: IncomingHeaders;
    /** 1 open, 2 closing (after close()), 3 closed. */
    readonly readyState: number;
    /**
     * Set before the close callback runs: the close code, 1005 when the peer sent
     * none, 1006 when the connection dropped. Undefined before close.
     */
    readonly closeCode?: number;
    /** Set before the close callback runs; undefined when the reason was empty. */
    readonly closeReason?: string;
    /**
     * Sends a text message. There is no binary send: base64-encode binary
     * yourself. Throws when not open. At most 256 queued messages and 4 MiB
     * queued per connection (16 MiB across connections); overflow throws and
     * closes the connection.
     */
    send(data: string): void;
    /**
     * Starts closing: sends the Close frame after queued messages. message()
     * still runs, with readyState 2, for messages the host had already read
     * before close(), but not for data it reads after close(), even data that
     * had arrived. Does nothing when already closing or closed.
     */
    close(code?: number, reason?: string): void;
  }

  /** Outbound fetch options. Any other option (including signal) throws. */
  interface RequestInit {
    /** GET, HEAD, POST, PUT, PATCH, DELETE or OPTIONS (case-insensitive). */
    method?: string;
    headers?: HeadersInit;
    /** At most 1 MiB. GET and HEAD cannot have a body. */
    body?: BodyInit | null;
    /** "error" (default) fails on a redirect; "manual" returns it unfollowed. */
    redirect?: "error" | "manual";
  }

  interface ResponseInit {
    /** Defaults to 200; coerced with `| 0`. */
    status?: number;
    statusText?: string;
    headers?: HeadersInit;
  }

  /** A setTimeout or setInterval handle. */
  type TimerId = number;

  /** Integer typed arrays accepted by crypto.getRandomValues. */
  type IntegerTypedArray =
    | Int8Array | Uint8Array | Uint8ClampedArray | Int16Array | Uint16Array
    | Int32Array | Uint32Array | BigInt64Array | BigUint64Array;

  /** Logs to the flat's runtime log (get_logs). Lines truncate at 8 KiB; a line over 64 KiB becomes a note with its size; 20/s, burst 100. */
  interface Console {
    log(...data: unknown[]): void;
    info(...data: unknown[]): void;
    /** Logged at info level. */
    debug(...data: unknown[]): void;
    /** Logged at info level. */
    trace(...data: unknown[]): void;
    warn(...data: unknown[]): void;
    error(...data: unknown[]): void;
  }

  /** Host randomness only; there is no crypto.subtle. */
  interface Crypto {
    /** Fills an integer typed array (at most 65,536 bytes per call) and returns it. */
    getRandomValues<T extends IntegerTypedArray>(array: T): T;
    /** A random version 4 UUID in lowercase hex. */
    randomUUID(): string;
  }
}

/**
 * A minimal header map. Names are lowercased; get() joins repeated values with
 * ", "; iteration is sorted by name.
 */
declare class Headers {
  constructor(init?: Flats.HeadersInit);
  append(name: string, value: string): void;
  set(name: string, value: string): void;
  get(name: string): string | null;
  /** Every Set-Cookie value, unjoined. */
  getSetCookie(): string[];
  has(name: string): boolean;
  delete(name: string): void;
  forEach(callback: (value: string, name: string, headers: Headers) => void, thisArg?: unknown): void;
  entries(): IterableIterator<[string, string]>;
  keys(): IterableIterator<string>;
  values(): IterableIterator<string>;
  [Symbol.iterator](): IterableIterator<[string, string]>;
}

/**
 * A buffered response. Not a stream: no clone(), blob(), formData() or
 * bodyUsed, and body readers may be called repeatedly. HEAD responses send no
 * body; the decoded response is capped at 32 MiB.
 */
declare class Response {
  /** A string body defaults to text/plain;charset=UTF-8, URLSearchParams to form encoding. */
  constructor(body?: Flats.BodyInit | null, init?: Flats.ResponseInit);
  status: number;
  /** "" unless set; responses from fetch() always have "". */
  statusText: string;
  /** "" unless the response came from fetch(). */
  url: string;
  redirected: boolean;
  headers: Headers;
  /** The body as given; a Uint8Array for responses from fetch(). */
  body: Flats.BodyInit | null;
  /** status is 200–299. */
  readonly ok: boolean;
  /** Binary bodies are decoded as UTF-8 with replacement characters. */
  text(): Promise<string>;
  json(): Promise<unknown>;
  arrayBuffer(): Promise<ArrayBuffer>;
  /** JSON.stringify(data) with content-type application/json unless set. */
  static json(data: unknown, init?: Flats.ResponseInit): Response;
  static redirect(url: string | URL, status?: number): Response;
}

/**
 * An outbound request for fetch(). Passing a Request or the incoming request
 * copies its method, URL and body, and its headers into a new Headers; init
 * overrides them. The source request is not changed.
 */
declare class Request {
  constructor(input: string | URL | Request | Flats.IncomingRequest, init?: Flats.RequestInit);
  url: string;
  /** Uppercased. */
  method: string;
  headers: Headers;
  body: Flats.BodyInit | null;
  redirect: "error" | "manual";
  text(): Promise<string>;
  json(): Promise<unknown>;
  arrayBuffer(): Promise<ArrayBuffer>;
}

/**
 * Buffered outbound HTTP(S), denied unless the operator granted the exact
 * origin (ports 80 and 443 only, public addresses only). Only inside a request
 * or WebSocket callback. It blocks this VM while it runs, so Promise.all does
 * not parallelize calls. Limits: 8 KiB URL, 1 MiB request body, 4 MiB response
 * body, 5 seconds per call, 16 calls per invocation. No cookie jar, streams or
 * automatic decompression.
 */
declare function fetch(input: string | URL | Request | Flats.IncomingRequest, init?: Flats.RequestInit): Promise<Response>;

/**
 * A minimal URL parser: lowercases scheme and host, resolves "." and ".."
 * segments, drops credentials, and re-serializes the query through
 * URLSearchParams (spaces as "+"). No IDNA or percent normalization.
 */
declare class URL {
  constructor(url: string | URL, base?: string | URL);
  /** With the trailing colon, e.g. "https:". */
  protocol: string;
  hostname: string;
  /** "" when the URL has no explicit port. */
  port: string;
  pathname: string;
  /** With the leading "#", or "". */
  hash: string;
  /** Always "": credentials are dropped. */
  username: string;
  /** Always "": credentials are dropped. */
  password: string;
  readonly searchParams: URLSearchParams;
  /** With the leading "?", or "". */
  readonly search: string;
  readonly host: string;
  readonly origin: string;
  readonly href: string;
  toString(): string;
  toJSON(): string;
}

declare class URLSearchParams {
  constructor(init?: string | URLSearchParams | readonly (readonly [string, string])[] | Record<string, string>);
  get(name: string): string | null;
  getAll(name: string): string[];
  has(name: string): boolean;
  append(name: string, value: string): void;
  set(name: string, value: string): void;
  delete(name: string): void;
  forEach(callback: (value: string, name: string, params: URLSearchParams) => void, thisArg?: unknown): void;
  entries(): IterableIterator<[string, string]>;
  keys(): IterableIterator<string>;
  values(): IterableIterator<string>;
  [Symbol.iterator](): IterableIterator<[string, string]>;
  readonly size: number;
  toString(): string;
}

/** Base64-encodes a string of characters U+0000–U+00FF; throws otherwise. */
declare function btoa(data: string): string;
/**
 * Decodes base64 to a string of characters U+0000–U+00FF. Whitespace and every
 * "=" are removed first; other characters outside the base64 alphabet throw.
 * Padding and length are not validated (atob("Y=Q==") is "a"), so validate
 * untrusted input yourself.
 */
declare function atob(data: string): string;

declare var console: Flats.Console;
declare var crypto: Flats.Crypto;

/**
 * Engine timers. They fire only while the current invocation is awaiting and
 * within its deadline; they are not background jobs. Extra arguments are not
 * passed to the callback. Clear timers before returning: one left pending may
 * run during a later invocation on the same VM, or never.
 */
declare function setTimeout(callback: () => void, delay?: number): Flats.TimerId;
declare function clearTimeout(id: Flats.TimerId | undefined): void;
declare function setInterval(callback: () => void, delay?: number): Flats.TimerId;
declare function clearInterval(id: Flats.TimerId | undefined): void;
declare function queueMicrotask(callback: () => void): void;
```

## Environment variables and secrets

Ordinary app environment variables and operator-managed secrets are strings
given to the flat as `env.NAME` when the worker starts, except an injected secret (below). `env` is frozen; `env.DB` and
`env.FILES` are reserved host bindings. New variable and secret writes require names matching
`[A-Z_][A-Z0-9_]*`, at most 64 characters; `DB`, `FILES`, `__PROTO__`, `PROTOTYPE` and `CONSTRUCTOR` are rejected for new writes.
New values are at most 64 KiB and must be valid UTF-8 without NUL; empty strings are supported.
A name cannot exist in both namespaces. Missing properties are undefined.
Historical secrets remain stored and keep their runtime behavior: JavaScript
`DB`/`FILES` host bindings take precedence over historical secrets with those
names, while WASI receives their stored strings. Other historical names and
values are preserved, including WASI rejecting NUL values as before. Replacing
a historical secret must pass the current write validation.

Manage ordinary values with MCP `list_env {slug}`, `set_env {slug, name, value}`
and `delete_env {slug, name}`, the CLI `flats env set <slug> <name> <value>`,
`flats env ls <slug>` and `flats env rm <slug> <name>`, or the console Settings
page. `list_env` returns ordinary names, values and update times. Ordinary
values are readable by management clients and stored without secret
encryption: use secrets for credentials. An ordinary variable cannot share a
secret's name; remove the old kind before changing kinds.

Changes leave running handlers and previews on their startup snapshot. Approved
deployment, redeployment, rollback or standalone data snapshot restoration captures current variables and secrets
when activation begins; the health check and live worker share that snapshot.
Settings are not pinned to the approval request or code version. Writes after
capture apply at the next activation. New previews and a Flats host restart load
current settings; automatic worker restarts reuse the captured snapshot. Redeploy
through the existing approval flow to apply changes. Neither
ordinary variables nor secrets enter frontend bundles, static files or build
substitution. There is no inherited host environment.

`list_secrets {slug}` shows names, update times and the `inject` binding of an
injected secret, never values. Agent MCP cannot set/read secret values;
operators use the console or `flats secret set`.

An injected secret (`flats secret set <slug> <NAME> --origin <https origin>
--header <Name>`) is not in `env` or in the WASI environment: `env.NAME` is
undefined. The host adds the header with the value to each JavaScript `fetch`
to that origin when the origin is also granted (`topic.server.fetch`). Write the
code without that header; supplying it to that origin fails. Use an injected
secret for a credential that only goes in one header to one API, so the handler
never holds it. The binding stays until the secret is removed; a new value
keeps it.

Secrets are
encrypted on disk with local secret.key, but anyone with data-dir access can
recover them; trust your handler, which can itself return readable secrets. Never log
secret values or put credentials in ordinary variables.

To apply changed settings deliberately, redeploy the live version with
`deploy {slug, version: <live>}` and wait for approval (`topic.approvals`), or
ask the user to use **Redeploy (apply environment)** in the console.

## Preview and verify

### Preview

Before previewing, read the `warnings` of the save result (`topic.design`);
they are cheap static checks, not a render.

`open_preview {slug, version: 0}` serves the current Private Draft; a positive
`version` previews that published version. Live is unchanged. Documents have
no previews: they run at once, so open their private URL instead. Server
flats get an isolated copy of the live DB/FILES: preview writes never reach
live. New previews capture current environment variables, secrets and network
grants. At most **5 open previews per flat**; a preview closes on the next
activation of that flat, or after the operator setting `preview_ttl_seconds`
(default **24 hours**) without visits. Previews are Private (loopback, the
existing tailnet ACL or the operator's reverse proxy) and never use Public
providers.

### Readiness

A URL can exist before it answers. `get_flat` reports `private_state` and each
preview's `state`: `ready`, or `starting` while a tailnet node joins or waits
for its HTTPS certificate (often 1-2 minutes for a new flat or preview). Check
`get_flat` again before fetching; a TLS error while `starting` is not a failed
deploy. Local mode serves plain HTTP at `<slug>.localhost:<local-port>`. To
verify a local-mode URL from another network namespace, connect to the host's
address and port with the returned URL's Host header; that is not public
exposure.

Give the user the URLs that `get_flat` and `open_preview` return; never build
one from a pattern. A Local link (`*.localhost`) opens on the machine where it
is clicked, so it reaches the flat only from the Flats host itself. On a host
whose private backend is Tailscale, new flats and Draft previews use the
tailnet address, which other allowed devices can open.

A reverse proxy route (`proxy` or `proxy-public`) reports `ready` as soon as
Flats serves it, with a detail saying that Flats cannot check the proxy.
Fetch its URL before you report it as reachable.

For a page, check the Draft preview once in your own browser at desktop
and phone width, in light and dark, with the check script
(`topic.preview-check`); fix what you find in one pass, then publish
(`topic.design`). Do not repeat the look in a loop. Flats itself does not
render pages.

### Verify

Report a version as live only after `get_approval` says `approved`, `get_flat`
shows it as `live_version` with a ready endpoint, and you fetched the URL and
checked the behavior. A save result or a pending request never means live.
Report the verified version, address and observed health. Use
`get_logs {slug, kind?, after?, limit?}` for validation, health, runtime and
approval events (page with `next_after`). For Public flats, repeat the public
notice and recheck shared links over time.

## Rollback and live data

### Live data

Server and docs flats keep live data: `env.DB` and `env.FILES` for server
flats, the collaborative document state for docs flats (which Flats does not
snapshot). Live data belongs to
the flat and survives successful redeploy, ordinary rollback and host restart.
Deleting the flat deletes its data. Previews work on isolated copies. Versions
are code, not data backups.

Before activating a version of a flat that has data, Flats snapshots the live
data: the database and FILES together. It keeps a bounded number of snapshots
per flat (10, plus 3 from failed deploys).

### Rollback

`rollback {slug, version?}` requests approval to activate an earlier
published version (default: the one live before the current one). Code only
by default: live DB and FILES stay as they are.

`restore_data: true` also replaces the live data with the snapshot taken
before the current live version was deployed. Current data is first backed up
as a new snapshot, and the target version is health-checked on a copy of the
snapshot before anything changes. Snapshots from current hosts capture DB and
FILES, and restoring them replaces both; legacy DB-only snapshots from older
releases restore the database and preserve current FILES. Writes made since
the snapshot stop being live. Nothing is restored before operator approval.
Ask the user before requesting it, then poll `get_approval` and report its
`result_data` (`data_impact`, `health_data`, `live_data`).

A rollback to the version that is already live, or with nothing live yet, is
refused (`refusal.conflict`, `refusal.not_deployed`). Restoring a named
snapshot without changing code is an operator console action.

Documents have no versions or data snapshots, so they have no rollback or
data restore (`refusal.invalid`). To
undo a change, apply the reverse edit with `update_document` or save the
earlier text with `save_document` (`topic.docs`).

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
