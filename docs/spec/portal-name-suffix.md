# Portal name suffix

Status: partly implemented. The request is issue #319.

## Summary

Flats registers each Public flat on Portal under its slug. A relay grants the alias `<slug>.<relay host>` while
no other Portal identity holds that name. Anyone can guess the slug. If someone else holds the name, the flat
gets no route on that relay.

The host key `portal.name_suffix` defaults to `false`. With the key on, Flats registers `<slug>-<suffix>`.
It draws 8 random characters once for each slug and stores them in the Portal directory.

The suffix is not access control. [Portal sign-in](portal-sign-in.md) and
[`portal.require_auth`](portal-require-auth.md) control who can open a flat. The suffix makes a name hard to guess
and makes it improbable that another identity holds the name.

## Current state

Local tests exercise the backend with a fake relay. The [feature scoreboard](../scoreboard/shared-platform.md)
lists what each check proves and what remains unverified. C11 needs a public relay and does not run in CI.

## SDK version

This spec is written for portal-tunnel v2.8, which `go.mod` pins. An HTTP registration has only the friendly alias;
there is no canonical host name bound to the identity address. New identity files store the reusable signing key
without a service name. A legacy identity file can still carry a service name.

## Before this change

- `loadIdentity` calls `identity.LoadOrCreate(slug, path, "")` (`internal/expose/portal/portal.go`). The slug is the
  explicit service name of every registration. A new identity file stores the signing key without a service name.
- A relay grants the alias `<name>.<relay host>` only while no other identity holds that name. If another identity
  holds the name, the relay answers `hostname_conflict`. The flat then has no route on that relay.
- An alias that Flats showed can go to another identity, for example while the flat was offline. A link to it then
  opens the other service.
- The Portal directory `portal/` in the data directory holds two current files for a slug. `<slug>.json` is the
  identity and `<slug>.relay` is the pinned relay. A `<slug>.alias` file is from an older release and is not used.
- These files belong to the slug, not to the flat. A renamed flat uses the identity file of its new slug, because the
  file name is the slug ([Portal sign-in](portal-sign-in.md), rule 41). A deleted flat leaves its identity file, and
  a later flat with the same slug keeps the host name (rule 42).
- The start of the Portal backend applies `portal.relays`, `portal.discovery` and `portal.max_active_relays`
  ([config reload](config-reload.md), requirement 8). `portal.hide` and `portal.require_auth` apply at once. No key
  changes the name.
- `internal/slug` already holds the numbers that this spec needs. `slug.MaxLen` is 54, `slug.RandomLen` is 8, and
  `slug.Random` draws characters of `a-z0-9` from `crypto/rand`. `MaxLen` leaves room for a hyphen and 8 characters
  in one DNS label of 63 bytes.

## Scope

In scope:

- The key, its storage and its change paths.
- The name that Flats registers, and the suffix file.
- The conflict hint and the console switch.
- The amended specs, the docs and the tests.

Out of scope:

- A setting for each flat, like the Portal relay listing of a flat.
- A key for the alphabet or the length of the suffix.
- The other public providers. Their names follow their own rules.
- A redirect from the name without the suffix to the name with it, or back. Flats does not register the other name.
- An audit row and a webhook event for the key. A host key writes neither.
- The move of the SDK pin to v2.8. Pull request #308 does that.

## Decisions

Issue #319 fixes these points:

1. The key is `portal.name_suffix`, a boolean with the default `false`.
2. The name is `<slug>-<suffix>`. The suffix has 8 characters of `0-9a-z` from `crypto/rand`.
3. Flats draws the suffix one time and stores it in the Portal directory. A restart keeps it.
4. A change applies at the next start of the Portal backend, like `portal.relays`.
5. With the key off again, Flats registers the name without the suffix and keeps the stored suffix.
6. Agents cannot change the key.
7. The conflict hint names the key.

The author of this spec decided these points. The first three differ from the text of issue #319.

- The suffix belongs to the slug, as the identity file does. Issue #319 said that a rename keeps the suffix and that
  a deletion removes it. That does not fit the rules of the identity file. A renamed flat already uses the identity
  of its new slug and gets new host names, so the old suffix keeps no URL. The redirect route of the old slug needs
  the old name. So each slug has its own suffix (rule 16).
- A deletion leaves the suffix file. A deletion that fails after it removed the file moves the URL of a flat that
  stays. The identity file also stays (sign-in rule 42), so the signing key of the slug stays in any case.
  The cost is that a later flat with the same slug gets the URL of the deleted flat (see "Known limits").
- Issue #319 said that a relay rejects a name that another identity holds, and that a rename is the only fix. With
  v2.8 that is the behavior of an HTTP registration, as "Before this change" says.
- Flats passes the slug to `identity.LoadOrCreate` just as it did before this change. A legacy service name stays
  in the identity file and cannot change the address of a flat (rule 6).
- Flats never replaces a suffix file that it cannot use (rule 12). A new suffix moves the URL, and the operator must
  see that first.
- The generator is `slug.Random`, which also makes the suffix of a preview name. It takes each byte modulo 36, so 4
  of the 36 characters are more probable than the others (8 of 256 against 7 of 256). The most probable suffix has
  the probability 2^-40. If `crypto/rand` fails, `slug.Random` panics. Go does not let that happen on a supported
  system. The open of a route accepts that, as the creation of a preview does.

## The key

1. The key is `portal.name_suffix` in the section `portal` of `config.json`. It is a boolean with the default
   `false`. The console names it `portal_name_suffix`. `flats config set portal.name_suffix true|false` stores it.
   Flats refuses a value that is not `true` or `false` and names the allowed values.
2. Three paths change it: the console (rule 21), an edit of `config.json` that a SIGHUP reloads
   ([config reload](config-reload.md)), and the offline `flats config set` and `flats config unset`. No service flag
   sets it. `config.json` holds the value, so a restart keeps it.
3. No MCP tool, no `/api` route and no Autopilot operation changes it. The routes that save a host key are on the
   console mux only. The console route refuses a request that carries `X-Flats-Client`, as it does for every key.
4. The start of the Portal backend applies the value that is saved at that moment:
   - The backend starts with the host.
   - In a run that started without Portal, the backend starts at the first turn-on of Portal. A turn-on from the
     console and a turn-on by a SIGHUP reload are the same path (`attachLocked`). That start reads the saved value,
     as it reads the saved relay keys (`BeginPortalAttach` and `portalOptionsFrom`).
   - A backend keeps one value until the host stops, so a running backend never changes a name. A turn-off of
     Portal does not stop the backend. So a later turn-on in the same run does not read the key again. The same
     holds after a turn-on that started the backend and then failed to save the grant.
   - The approval policy token of the host (`ExposurePolicy`) includes the key while it is on, as it includes the
     relay keys. The token takes the value that the Portal backend runs with. Before the first turn-on, no backend
     runs, and the token holds the value of the host start. The first turn-on puts the key and the relay keys that
     it read into the token, and it leaves the parts of the other providers as they are. An approval that an agent
     requested while a backend ran with the other value is then stale. With the key off and without a turn-on, the
     token is the same as before this change.
5. A save does not reach a running backend. The key follows the relay settings
   ([Settings pending restart](settings-pending-restart.md), requirements 1–4).
   - Before Portal first starts, a changed console save lists the key in `applied` and `apply_on_provider_start`.
     It adds no pending restart and returns no restart note. A reload reports `OnProviderStart`, even when that
     reload also starts Portal.
   - After Portal starts, a changed value that differs from the running value enters `restart_required` and
     `pending_restart` on save. The note reads “portal relay and name settings are saved to config.json and apply
     after `flats serve` restarts”. A reload reports `AwaitRestart`.
   - Restoring the running value clears the key from `pending_restart`. The save lists it in `applied` and
     a reload logs no restart for it.

## The name

6. With the key off, Flats registers the slug even if a legacy identity file stores a different service name.
   This keeps the registration name used before this change.
7. With the key on, Flats registers `<slug>-<suffix>`. A relay grants the alias `<slug>-<suffix>.<relay host>`
   while no other identity holds that name.
8. An SDK v2.8 identity file normally has no service name. Opening it uses the slug with or without the suffix
   and leaves the file without a name.
9. The suffix has 8 characters. Each character is one of `abcdefghijklmnopqrstuvwxyz0123456789`. Flats draws it
   with `slug.Random(slug.RandomLen)`. The default alphabet of nanoid is not used, because it has uppercase letters
   and `_`, which a DNS label does not allow.
10. A slug has at most 54 characters, so the name has at most `54 + 1 + 8 = 63` characters. That is the limit of a
    DNS label, which the Portal SDK enforces (`namespace.NormalizeServiceName`). If the SDK refuses the name with the
    suffix, the open of the Portal route fails. The error names the name and the reason, and Flats registers
    nothing. A long service name in a legacy identity file cannot extend the registration name.
11. Two slugs on one host always register different names, even when their suffixes match. Removing the final
    hyphen and 8 characters from either name recovers the slug.

## The suffix file

12. The suffix of a slug is in `portal/<slug>.suffix` in the data directory. The file holds the 8 characters and a
    line feed. With the key on, each new registration for a slug reads the file. A file that
    holds a valid suffix wins. White space around the suffix is ignored. If the file cannot be read, or if it does
    not hold a valid suffix, the open fails and Flats registers nothing. The error names the file and says to delete
    it to draw a new suffix.
13. If the file does not exist, the open draws a suffix and writes the file before it registers with a relay. If the
    write fails, the open fails and Flats registers nothing. A name that Flats cannot store is a name that the next
    start cannot give again.
14. Flats writes the file through a temporary file and a rename, as it writes `<slug>.relay` (`writeFileAtomic`).
    The mode is 0600 on a system that has file modes. The suffix is not a secret, because it is part of the public
    URL. So the file needs no access list on Windows, and it gets none, like `<slug>.relay` and `<slug>.alias`.
15. With the key off, Flats does not read, write or delete the file. So the key on, then off, then on gives the name
    that the first time gave.
16. The file belongs to the slug, as the identity file does:
    - A restart and an upgrade keep the file. `flats backup` copies `portal/` ([host backup](host-backup.md)), so a
      restore brings back the suffix of the time of the backup.
    - A flat that is renamed to a slug without a suffix file draws a new suffix at the first open of the new slug.
    - The old slug keeps its file. Its redirect route registers the old name, so the old URL still redirects.
    - The deletion of a flat leaves the file. The rename and the deletion themselves write no suffix file and
      remove none. The first open of a new slug writes its file (rule 13).
    - A slug that had a flat before keeps the file of that time. A new flat with that slug, and a flat that is
      renamed to that slug, get the name that the earlier flat had.
17. Flats never writes the suffix to the identity file. Saving or renewing a token secret preserves the signing key
    and the stored service name, if any ([Portal sign-in](portal-sign-in.md), rules 36, 41, 42 and 54). On a served
    route, renewal keeps the registered name in memory. The gate uses that name and the identity address.
    A session also depends on the alias lease. A clean restart releases the lease, so a new epoch ends the
    session even when the suffix stays the same (sign-in rule 39). Changing the name also ends it (rule 25).

## The alias

18. Since SDK v2.8 the alias is the only host name of an HTTP registration. A `<slug>.alias` file is from an older
    release and is not read or written. After a change of the key, links to the old alias can reach another Portal
    identity because Flats no longer registers that name.

## What shows

19. Flats reads every Portal URL from what the relays report, through `URL`, `URLs`, `Status` and `PortalHosts` of
    the backend. This spec changes none of the code that copies those values. So each place that shows a Portal
    host shows the name that Flats registered:
    - the console, `flats status` and `flats info`,
    - the endpoints of `GET /api/flats/{slug}` and of MCP `get_flat`,
    - the hosts and the callback URLs of `flats signin show`.

    The description that a relay lists stays `Flats: <slug>`. The alias is transferable and gives the host no
    canonical name for an access link. `IssuePortalCredential` refuses issuance on a served route with
    `ErrNoCanonicalHost` (sign-in rules 50 and 51).
20. `ConflictHint` appears only with a `hostname_conflict` answer of a relay. "Before this change" gives the cases.
    The hint depends on the key. With the key on, the hint is the text of `ConflictHint` from before this change,
    which tells the operator to rename the flat. With the key off, the hint adds `, or turn on portal.name_suffix`
    to that text. A relay that registers the flat without the alias shows no hint, as before this change.
21. The console Settings tab gets the toggle `Add a random suffix to Portal names` after `Active relays`. Its hint
    is `Registers each flat on Portal as its name plus 8 random characters, so the address is hard to guess and
    rarely taken. It is not access control. A change moves the Portal address of every flat.` The tag reads
    `Applies when Portal turns on` before the first start of Portal and `Changes apply after restart` afterwards.
    The toggle saves as `portal_name_suffix` through `PUT /console/api/settings`.
22. `GET /console/api/settings` lists `portal_name_suffix` with the saved value and the config key
    `portal.name_suffix`. It always lists the setting in `apply_on_restart` and also lists it in
    `apply_on_provider_start` until Portal first starts.

## Compatibility

23. New and upgraded hosts default to the key off without a schema change. The slug stays the
    registration name. With the same provider settings, the approval policy token stays unchanged.
    The conflict hint (rule 20) and settings notes (rule 5) mention the name setting. The first turn-on
    already updated the relay keys in the token. Only an enabled suffix adds a field, and attaching
    Portal preserves the other providers' parts of the token (rule 4).
24. An older release refuses a `config.json` that holds `portal.name_suffix`, because it parses the file strictly
    ([config reload](config-reload.md), requirement 2). The docs say to run `flats config unset portal.name_suffix`
    before a return to an older release. An older release ignores the suffix files.
25. A change of the key moves every Portal host name of the host at the next start of the Portal backend. The docs
    name the effects:
    - A link to the old name stops working. Flats no longer registers the old name, so another Portal identity can
      hold it.
    - An `oidc` sign-in needs the new callback URLs at the provider ([Portal sign-in](portal-sign-in.md), known
      limits).
    - A session on the old name does not work on the new one. Links issued by older releases for canonical
      names remain unusable. The host issues no access links for aliases (rule 19).

## Changes to other specs

26. These specs change with the implementation:
    - [config reload](config-reload.md) requirement 8 and [Settings pending restart](settings-pending-restart.md)
      include the key in the settings that apply when the Portal backend starts.
    - [Portal sign-in](portal-sign-in.md): the known limit on host names gains a change of this key. Rule 36 says
      that the file keeps the service name that it held (rule 17).
    - `docs/spec/README.md`: the row of this spec.

## Docs

27. These docs change:
    - `docs/configuration.md`: a row in the `config.json` table, the suffix file in the data directory tree, and a
      paragraph after the `portal.hide` text. The paragraph says what the key does and that it is not access
      control. It gives the moment of rule 4, the effects of rule 25, the suffix file and the downgrade note of
      rule 24.
    - `docs/networking.md`: the Portal sign-in text on host names that change gains this key.
    - `docs/design.md`: the Portal hostnames text gains the name with the suffix and the suffix file.
    - `docs/surfaces.md`: the console toggle.
    - `docs/network-provider-lifecycle.md`: the approval policy token includes the key while it is on.
    - The package comment of `internal/expose/portal/portal.go`: the name with the suffix and the suffix file.

## Known limits

- The suffix does not protect a flat. Anyone who has the URL can open a flat without sign-in. A URL leaks through a
  shared link, a referrer header, a browser history and the list of a relay.
- A relay lists a Public flat with its full name unless `portal.hide` or the listing of the flat hides it.
- A change of the key moves every Portal URL of the host (rule 25). No redirect goes from the old name to the new
  one.
- The key covers every flat of the host. No flat can choose for itself.
- A later flat with the slug of a deleted flat gets the URL of the deleted flat, also with the key on (rule 16). A
  link to the deleted flat then opens the later flat (sign-in rule 42). To give the slug a new suffix, the operator
  deletes `portal/<slug>.suffix` while the host is stopped.
- Another identity can hold exactly a name with a suffix. By accident, the probability is about 2^-40 for each such
  identity on a relay. Someone who knows the full name can also register it on purpose while the flat is offline,
  as someone who knows the slug can with the key off. The relay answers `hostname_conflict`, and the hint of rule 20
  tells the operator to rename the flat. A new suffix file also gives a new name.
- Flats does not sync the suffix file to the disk, as it does not sync `<slug>.relay`. A power loss directly after
  the first open of a slug can lose the file. The next open then draws a new suffix, and the address changes. The
  power loss can also leave a file that is empty or cut short. Then the open fails with the error of rule 12, and
  the operator deletes the file.
- In one run, only the first turn-on of Portal reads the key (rule 4). An operator who turns Portal off, changes
  the key and turns Portal on again gets the earlier value until a restart.
- `TestE2ENameSuffix` needs a reachable compatible public relay. Its result therefore depends on the public
  service, unlike the local tests. The local tests cover the name that Flats hands to the SDK, and what Flats shows
  for the hosts that a relay reports.

## Completion criteria

Each criterion names how the test controls its result. `drawSuffix` and `writeSuffixFile` are the two points of the
backend that a test replaces. The first pins the suffix, and the second fails the write. The tests use the fake
`exposeFunc` of the Portal tests. It records the identity that the backend hands to the SDK, and the test sets its
relay statuses.

Tests with the key on:

- C1 (rules 7, 9 and 10). The test runs for slugs of 3, 22, 23 and 54 characters, with identity files that store no
  service name. The name that the backend hands to the SDK is the slug, a hyphen and the content of the suffix file
  of that slug. The suffix matches
  `^[0-9a-z]{8}$`, and `namespace.NormalizeServiceName` accepts the name. The suffix is the real draw. The test
  compares the name with the file, so no assertion depends on the value.
- C2 (rules 12 to 14). The open writes the file with the pinned suffix and a line feed. On a system with file modes
  the mode is 0600 (`ostest.WrongMode`). A second backend on the same directory registers the same name and does
  not call `drawSuffix`. A file that the test wrote with a valid suffix and white space around it wins.
- C3 (rule 16). The test writes the files of two slugs with different suffixes. Each slug registers the name of its
  own file. This models the old and new slugs side by side. A slug without a file draws
  its own suffix, and the file of the other slug stays as it was.
- C4 (rule 16). After `Stop`, after `RenewPortalIdentity` and after `RenewTokenSecretFile`, the suffix file of the
  slug holds the same bytes. A later open of the slug registers the same name. Those three calls are what a
  deletion and a rename do in the Portal backend.
- C5 (rule 15). Three backends run in turn on one directory, with the key on, off and on. They register the name
  with the suffix, the slug alone, and the first name again. The backend with the key off leaves the bytes of the
  file as they were.
- C6 (rules 12 and 13). A suffix with 7 or 9 characters, an uppercase letter, an empty file, a directory, a
  dangling symlink and a failed write all fail the open before any exposure. The error names the file.
  A dangling link stays in place. For an unusable existing file the error explains how to draw a replacement.
- C7 (rules 6–8, 10 and 11). With the key off and on, an empty stored name, the slug, another name and a
  55-character legacy name all give the same slug-based registration and leave the signing key and file intact.
  Two slugs with the same pinned suffix register different names. A synthetic 55-character route with the suffix
  exceeds the SDK limit. The error names the attempted registration and the reason, and the fake gets no call.
- C8 (rules 17, 19 and 25). The first save of a token secret and both online and offline renewal preserve the
  signing key and the stored name, including case, spaces, an empty string or an absent field. The served entry
  keeps its suffixed name and uses the new secret. The host refuses to issue a link. A test-only credential
  exercises sign-in with a fixed fake alias and epoch. The gate accepts the session after reopening with the
  same name and epoch. Renewal ends it, and switching off the suffix ends the session made with a fresh test
  credential. This does not exercise a real relay restart.
- C9 (rules 18 and 19). The test supplies a ready relay status with an alias built from the recorded name.
  `URL`, `URLs`, `Status` and `PortalHosts` report that alias. The description still uses the plain slug.
  A second test runs a host with the provider manager, the core service and a local OIDC provider. The sign-in
  view lists the reported host and `https://<host>/_portal/auth/callback`. A visitor signs in on that host.
  C11 checks whether a real relay grants the alias.
- C10 (rule 20). A relay status with a `hostname_conflict` error gives the hint with `portal.name_suffix` while the
  key is off, and the hint without it while the key is on.
- C11 (rules 7 and 19, outside CI). `TestE2ENameSuffix` requires `FLATS_PORTAL_E2E=1` and publishes a page
  through a real relay. The URL must start with `https://<slug>-<suffix>.`, with the suffix from the file,
  and the page must load from that URL.

Tests for the default and the key:

- C12 (rules 6 and 15). With the key off, the backend registers the slug, ignores an invalid suffix file and
  creates no suffix file.
- C13 (rule 1). `portal.name_suffix` is a boolean that is off by default. `config.json` accepts `true` and `false`
  and refuses other values. `Set` and `Unset` store and remove it.
- C14 (rules 2 and 4). A host that starts on a `config.json` with the key on has the key in its Portal options. A
  second start on the same data directory has it too. A host that started without Portal has the saved value in the
  options that the turn-on of Portal reads. The approval policy token of a host with the key on differs from the
  token with the key off, and the configuration part of the token with the key off has the text from before this
  change. After a turn-on that read the key as on, the token is the token of a later start with the key on, and it
  differs from the token of a later start with the key off. A save after the turn-on changes neither the value that
  the backend runs with nor the token. The test runs on a host without another provider and on a host that permits
  zrok with a zrok account.
- C15 (rules 5 and 22). GET lists the saved value, config key and `apply_on_restart`. Before first start,
  PUT lists the setting in `applied` and `apply_on_provider_start`. After start, saving a different value reports
  the restart and note of rule 5. Reverting clears the pending restart. A reload that turns Portal on adopts the
  new value and reports `OnProviderStart`. A later edit reports `AwaitRestart` until the running value is restored.
- C16 (rule 21). The console shows the toggle after `Active relays`, changes its tag when Portal first starts
  and saves `portal_name_suffix`.

Docs: `make docs-verify` passes, and the docs of rule 27 hold the texts that the rule names.

## Open questions

None.
