# Portal name suffix

Status: partly implemented. The request is issue #319.

## Summary

Flats registers each Public flat on Portal under the name of its Portal identity, which is the slug of the flat. A
relay then grants the alias `<slug>.<relay host>`. Anyone can guess that name. Another Portal identity can also hold
it on a shared relay. Then the flat gets no alias, or no route at all (see "Before this change").

This spec adds the host key `portal.name_suffix` (default `false`). While it is on, Flats registers a flat on Portal
as `<slug>-<suffix>`. The suffix is 8 random characters that Flats draws one time for each slug and stores in the
Portal directory.

The suffix is not access control. [Portal sign-in](portal-sign-in.md) and
[`portal.require_auth`](portal-require-auth.md) control who can open a flat. The suffix makes a name hard to guess
and makes it improbable that another identity holds the name.

## Current state

Every rule of this spec is implemented, and each completion criterion except C11 has a test that passes. C11 is not
met. Its test `TestE2ENameSuffix` is in the tree, but no test publishes through a public relay while `go.mod` pins
portal-tunnel v2.7.4 (see "Known limits"). After pull request #308 moves the pin, C11 must pass against a relay.
Then the status becomes `implemented`.

## SDK version

This spec is written for portal-tunnel v2.7.4, which `go.mod` pins. The rules name the two places where another
version changes a fact: the source of the base name (rule 6) and the answer of a relay to a name that another
identity holds ("Before this change"). The rules do not depend on which URL a relay reports. If the relay grants an
alias, Flats shows it. If not, Flats shows the canonical URL that a v2.7.4 relay reports (`displayURL`). A v2.8
relay reports no canonical URL for an HTTP registration, so a flat without the alias has no URL there.

The public relays run portal-tunnel v2.8.0, and the v2.7.4 SDK cannot register with them. The registration fails
with `relay did not return canonical hostname`. Pull request #308 moves the pin. Until it lands, no test of Flats
can publish through a public relay, with this key or without it (see "Known limits").

## Before this change

- `loadIdentity` calls `identity.LoadOrCreate(slug, path, "")` (`internal/expose/portal/portal.go`). A new identity
  gets the slug as its name. With v2.7.4, an identity file that exists is parsed as it is, so the name in the file is
  the name of the identity.
- A relay grants the alias `<name>.<relay host>` only while no other identity holds that name.
- With v2.7.4, a relay that cannot grant the alias registers the flat without it. The SDK sends
  `AllowCanonicalFallback`, and the relay clears the alias (`portal/lease.go`). Flats then shows the canonical URL
  `<name>-<address>.<relay host>`. No error and no hint appear.
- With v2.7.4, only one case gives the answer `hostname_conflict`: another identity holds the same canonical host
  name. The status detail then shows `ConflictHint`, which tells the operator to rename the flat.
- With v2.8.0, an HTTP registration has only the alias. If another identity holds the name, the relay answers
  `hostname_conflict` (`checkRegisterHostnameLocked` in `portal/lease.go` of v2.8.0). The flat then has no route on
  that relay.
- An alias that Flats showed can go to another identity, for example while the flat was offline. A link to it then
  opens the other service. Flats remembers each alias that it showed. If a ready relay no longer grants it, Flats
  warns (`aliasLostHint`).
- The Portal directory `portal/` in the data directory holds three files for a slug. `<slug>.json` is the identity.
  `<slug>.relay` is the pinned relay. `<slug>.alias` is the memory of the alias that Flats showed.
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
4. A change applies at a restart, like `portal.relays`.
5. With the key off again, Flats registers the name without the suffix and keeps the stored suffix.
6. Agents cannot change the key.
7. The conflict hint names the key.

The author of this spec decided these points. The first three differ from the text of issue #319.

- The suffix belongs to the slug, as the identity file does. Issue #319 said that a rename keeps the suffix and that
  a deletion removes it. That does not fit the rules of the identity file. A renamed flat already uses the identity
  of its new slug and gets new host names, so the old suffix keeps no URL. The redirect route of the old slug needs
  the old name. So each slug has its own suffix (rule 16).
- A deletion leaves the suffix file. A deletion that fails after it removed the file moves the URL of a flat that
  stays. The identity file also stays (sign-in rule 42), so the canonical host name of the slug stays in any case.
  The cost is that a later flat with the same slug gets the URL of the deleted flat (see "Known limits").
- Issue #319 said that a relay rejects a name that another identity holds, and that a rename is the only fix. With
  v2.7.4 that is false, as "Before this change" says. This spec states the benefit of the key for each version.
- The name of the identity as the SDK loads it stays the base of the name (rule 6). With the key off, the name is
  then the same as before this change for every identity file, also for a file that an operator edited.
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
     as it reads the saved relay keys (`currentPortalOptions`).
   - A backend keeps one value until the host stops, so a running backend never changes a name. A turn-off of
     Portal does not stop the backend. So a later turn-on in the same run does not read the key again. The same
     holds after a turn-on that started the backend and then failed to save the grant.
   - The approval policy token of the host (`ExposurePolicy`) includes the key while it is on, as it includes the
     relay keys. The token takes the value that the Portal backend runs with. Before the first turn-on, no backend
     runs, and the token holds the value of the host start. The first turn-on puts the key and the relay keys that
     it read into the token, and it leaves the parts of the other providers as they are. An approval that an agent
     requested while a backend ran with the other value is then stale. With the key off and without a turn-on, the
     token is the same as before this change.
5. A save does not reach a running backend. The console save answers with the key in `restart_required`, as it does
   for the relay keys. The note of that answer becomes the text below, which also names the start of rule 4 that
   needs no restart. The console shows the key with the tag of a key that applies after a restart. A SIGHUP reload
   logs it as a key that awaits a restart. A reload that also turns Portal on for the first time logs the same
   line, although the backend that it started applied the key. The relay keys have that log line too.

   ```text
   Portal relay and name settings are saved to config.json and apply after `flats serve` restarts, or when Portal is first turned on in a run that started without it
   ```

## The name

6. The base name of a slug is the name of the identity that `identity.LoadOrCreate(slug, path, "")` returns. With
   v2.7.4 that is the name in the identity file, which is the slug for every file that Flats made. With an SDK that
   stores no name in the file, as pull request #308 says of v2.8, it is the slug that Flats passes. With the key
   off, Flats registers the base name, as before this change.
7. With the key on, Flats registers `<base name>-<suffix>`. A relay then grants the alias
   `<base name>-<suffix>.<relay host>`.
8. An identity without a base name stays without a name, with the key on or off. For such an identity Flats does not
   read, write or check the suffix file. Only an identity file that an operator edited has no name.
9. The suffix has 8 characters. Each character is one of `abcdefghijklmnopqrstuvwxyz0123456789`. Flats draws it
   with `slug.Random(slug.RandomLen)`. The default alphabet of nanoid is not used, because it has uppercase letters
   and `_`, which a DNS label does not allow.
10. A slug has at most 54 characters, so the name has at most `54 + 1 + 8 = 63` characters. That is the limit of a
    DNS label, which the Portal SDK enforces (`utils.NormalizeDNSLabel`). If the SDK refuses the name with the
    suffix, the open of the Portal route fails. The error names the name and the reason, and Flats registers
    nothing. Only a base name of more than 54 characters, from an identity file that an operator edited, has that
    result.
11. For identity files that Flats made, two slugs of one host never get the same name through the key. Their base
    names are the two slugs. The last 9 characters of a name are the hyphen and the suffix. So two equal names have
    equal parts before those characters, and those parts are the slugs.

## The suffix file

12. The suffix of a slug is in `portal/<slug>.suffix` in the data directory. The file holds the 8 characters and a
    line feed. With the key on, each open of the Portal route of a slug with a base name reads the file. A file that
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
17. The identity file never holds the suffix. Each write of the identity file stores the identity as the SDK
    loaded it, without the suffix (sign-in rules 36, 41, 42 and 54). With v2.7.4 the file then holds the base name.
    A renewal of the token secret of a served route keeps the name that the route registered. The sign-in gate
    and the access links of a route use the identity with the registered name, because the SDK derives their keys
    from the name and the address of the identity. So a restart that keeps the suffix keeps the sessions, and a
    change of the key ends them (rule 25).

## The alias memory

18. `portal/<slug>.alias` keeps its rules. After a change of the key it still holds the alias that Flats showed
    before, which is the old name.
    - If a relay grants the alias of the new name, Flats shows it and stores it in place of the old one. No warning
      appears.
    - If a ready relay does not grant the alias of the new name, the warning of `aliasLostHint` names the old alias.
      The warning is correct. Flats no longer registers the old name, so another identity can hold it.

## What shows

19. Flats reads every Portal URL from what the relays report, through `URL`, `URLs`, `Status` and `PortalHosts` of
    the backend. This spec changes none of the code that copies those values. So each place that shows a Portal
    host shows the name that Flats registered:
    - the console, `flats status` and `flats info`,
    - the endpoints of `GET /api/flats/{slug}` and of MCP `get_flat`,
    - the hosts and the callback URLs of `flats signin show`,
    - the access links.

    The description that a relay lists stays `Flats: <slug>`.
20. `ConflictHint` appears only with a `hostname_conflict` answer of a relay. "Before this change" gives the cases.
    The hint depends on the key. With the key on, the hint is the text of `ConflictHint` from before this change,
    which tells the operator to rename the flat. With the key off, the hint adds `, or turn on portal.name_suffix`
    to that text. A relay that registers the flat without the alias shows no hint, as before this change.
21. The console Settings tab gets the toggle `Add a random suffix to Portal names` after `Active relays`. Its hint
    is `Registers each flat on Portal as its name plus 8 random characters, so the address is hard to guess and
    rarely taken. It is not access control. A change moves the Portal address of every flat.` The toggle carries the
    tag of a setting that applies after a restart. It saves as `portal_name_suffix` through
    `PUT /console/api/settings`.
22. `GET /console/api/settings` lists `portal_name_suffix` with the current value and the config key. It also names
    the key in `apply_on_restart`, as it does for `portal_discovery`.

## Compatibility

23. With the key off, three things change: the text of the conflict hint (rule 20), the text of the restart note
    (rule 5), and the approval policy token after the first turn-on of Portal in a run that started without it.
    That token now holds the relay keys that the turn-on read (rule 4). Before this change it held the relay keys
    of the host start. A new host and an upgraded host have the key off. There is no schema change.
24. An older release refuses a `config.json` that holds `portal.name_suffix`, because it parses the file strictly
    ([config reload](config-reload.md), requirement 2). The docs say to run `flats config unset portal.name_suffix`
    before a return to an older release. An older release ignores the suffix files.
25. A change of the key moves every Portal host name of the host at the next start of the Portal backend. The docs
    name the effects:
    - A link to the old name stops working. Flats no longer registers the old name, so another Portal identity can
      hold it.
    - An `oidc` sign-in needs the new callback URLs at the provider ([Portal sign-in](portal-sign-in.md), known
      limits).
    - A session and an access link of the old host names do not work on the new ones.

## Changes to other specs

26. These specs change with the implementation:
    - [config reload](config-reload.md): requirement 8 lists `portal.name_suffix` as a key that applies at the next
      start.
    - [Portal sign-in](portal-sign-in.md): the known limit on host names gains a change of this key. Rule 36 says
      that the file keeps the name that it held (rule 17).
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
  link to the deleted flat then opens the later flat. The same holds for the canonical host name with the key off
  (sign-in rule 42). To give the slug a new suffix, the operator deletes `portal/<slug>.suffix` while the host is
  stopped.
- Another identity can hold exactly a name with a suffix. By accident, the probability is about 2^-40 for each such
  identity on a relay. Someone who knows the full name can also register it on purpose while the flat is offline,
  as someone who knows the slug can with the key off. With v2.7.4 the flat then gets the canonical URL and no
  alias. With v2.8 the relay answers `hostname_conflict`, and the hint of rule 20 tells the operator to rename the
  flat. A new suffix file also gives a new name.
- Flats does not sync the suffix file to the disk, as it does not sync `<slug>.relay`. A power loss directly after
  the first open of a slug can lose the file. The next open then draws a new suffix, and the address changes. The
  power loss can also leave a file that is empty or cut short. Then the open fails with the error of rule 12, and
  the operator deletes the file.
- In one run, only the first turn-on of Portal reads the key (rule 4). An operator who turns Portal off, changes
  the key and turns Portal on again gets the earlier value until a restart.
- For a slug of 14 characters or more, the name with a suffix is longer than 22 characters. With portal-tunnel
  v2.7.4, the canonical host name of such a name starts with a hash instead of the name
  ([design](../design.md#exposure), "Portal hostnames").
- No test of this spec publishes through a public relay while `go.mod` pins v2.7.4 ("SDK version"). `TestE2E` fails
  on the base for the same reason. The variant of `TestE2E` with the key on is in the tree, and it can pass only
  after pull request #308. Until then, a relay never gets the name with the suffix in a test. The tests cover the
  name that Flats hands to the SDK, and what Flats shows for the hosts that a relay reports.

## Completion criteria

Each criterion names how the test controls its result. `drawSuffix` and `writeSuffixFile` are the two points of the
backend that a test replaces. The first pins the suffix, and the second fails the write. The tests use the fake
`exposeFunc` of the Portal tests. It records the identity that the backend hands to the SDK, and the test sets its
relay statuses.

Tests with the key on:

- C1 (rules 7, 9 and 10). The test runs for slugs of 3, 22, 23 and 54 characters. The name that the backend hands
  to the SDK is the slug, a hyphen and the content of the suffix file of that slug. The suffix matches
  `^[0-9a-z]{8}$`, and `utils.NormalizeServiceName` accepts the name. The suffix is the real draw. The test
  compares the name with the file, so no assertion depends on the value.
- C2 (rules 12 to 14). The open writes the file with the pinned suffix and a line feed. On a system with file modes
  the mode is 0600 (`ostest.WrongMode`). A second backend on the same directory registers the same name and does
  not call `drawSuffix`. A file that the test wrote with a valid suffix and white space around it wins.
- C3 (rule 16). The test writes the files of two slugs with different suffixes. Each slug registers the name of its
  own file. That is the redirect route of an old slug beside the route of a new slug. A slug without a file draws
  its own suffix, and the file of the other slug stays as it was.
- C4 (rule 16). After `Stop`, after `RenewPortalIdentity` and after `RenewTokenSecretFile`, the suffix file of the
  slug holds the same bytes. A later open of the slug registers the same name. Those three calls are what a
  deletion and a rename do in the Portal backend.
- C5 (rule 15). Three backends run in turn on one directory, with the key on, off and on. They register the name
  with the suffix, the slug, and the first name again. The backend with the key off leaves the bytes of the file as
  they were.
- C6 (rules 12 and 13). Each of five cases fails the open, the error names the file, and the fake `exposeFunc` gets
  no call. Three cases are files: one with 7 characters, one with an uppercase letter and one that is empty. The
  fourth case is a path that is a directory, which no system reads as a file. The fifth is a `writeSuffixFile` that
  fails.
- C7 (rules 8 and 10). An identity file with a name of 55 characters fails the open with the key on, and the fake
  gets no call. An identity file without a name registers an identity without a name, with the key on. The backend
  then makes no suffix file, and it does not read one that holds an invalid suffix.
- C8 (rule 17). After the token secret is kept (sign-in rule 36) and after it is renewed, the identity file holds
  the base name and not the suffix. The base name in the file is a fact of v2.7.4. A session of a route with the
  key on is accepted after a restart with the key on and refused after a start with the key off. After a renewal
  a new access link works. After a renewal on a served route, the entry still holds the name with the suffix.
- C9 (rules 18 and 19). The test sets a ready relay status whose alias host is the name that the fake recorded.
  `URL`, `URLs`, the host of `Status` and, with sign-in on, `PortalHosts` then give that host, and the alias file
  holds it. The view of the sign-in setting builds each callback URL from `PortalHosts`, as
  `https://<host>/_portal/auth/callback`. A second test runs on a host with the provider manager and the core
  service. It turns `oidc` sign-in on, and it compares the host names and the callback URLs of the sign-in view
  with the hosts of the relay status. A visitor then signs in on each host name. This proves that Flats shows the
  host that a relay reports. A relay derives the host from the name, and only `TestE2E` can prove that.
- C10 (rule 20). A relay status with a `hostname_conflict` error gives the hint with `portal.name_suffix` while the
  key is off, and the hint without it while the key is on.
- C11 (rule 19, env-gated). `TestE2E` (`FLATS_PORTAL_E2E=1`) has a variant with the key on. It publishes a page
  through a real relay. The URL must start with `https://<slug>-<suffix>.`, with the suffix of the file, and the
  page must load from that URL. "Known limits" gives the condition for a pass.

Tests for the default and the key:

- C12 (rules 6 and 15). With the key off, the name is the slug, and the backend makes no suffix file. The Portal
  tests from before this change pass without an edit, except the tests that pin the conflict hint.
- C13 (rule 1). `portal.name_suffix` is a boolean that is off by default. `config.json` accepts `true` and `false`
  and refuses other values. `Set` and `Unset` store and remove it.
- C14 (rules 2 and 4). A host that starts on a `config.json` with the key on has the key in its Portal options. A
  second start on the same data directory has it too. A host that started without Portal has the saved value in the
  options that the turn-on of Portal reads. The approval policy token of a host with the key on differs from the
  token with the key off, and the configuration part of the token with the key off has the text from before this
  change. After a turn-on that read the key as on, the token is the token of a later start with the key on, and it
  differs from the token of a later start with the key off. A save after the turn-on changes neither the value that
  the backend runs with nor the token. The test runs on a host without another provider and on a host that permits
  zrok without a zrok account.
- C15 (rule 5). A settings save that changes the key reports it in `restart_required` with the note of rule 5, and
  not in `applied`. `GET /console/api/settings` names it in `apply_on_restart`. A reload reports it as a key that
  awaits a restart.
- C16 (rules 21 and 22). The console shows the toggle with its restart tag after `Active relays` and saves
  `portal_name_suffix`.

Docs: `make docs-verify` passes, and the docs of rule 27 hold the texts that the rule names.

## Open questions

None.
