# Settings pending restart

Status: implemented

On Settings › Networks › Portal, the three restart-only Portal relay settings
(`portal_relays`, `portal_discovery`, `portal_max_relays`) always render a solid
warning-colored tag reading `Applies after restart`. Operators read the amber
warning style and label as an active restart requirement that never clears after
restarting Flats. Meanwhile, once a restart-only setting is actually changed,
the one-shot save summary disappears on reload or navigation, leaving no
persistent signal that saved settings differ from the running host.

This spec separates a setting's static role from its live pending-restart state
across `core.SettingsSource`, the host's lazy Portal attach, SIGHUP reload, the
settings HTTP API and the console UI.

Scope: `pending_restart` tracks editable settings in `apply_on_restart`
(`portal_relays`, `portal_discovery`, `portal_max_relays`). Read-only
`config.json` keys reloaded via SIGHUP (`host.*`, `metrics.*`,
`network.private_backend`, `proxy.addr`, etc.) are outside this field and keep
their existing SIGHUP log reporting.

## Requirements

1. **Running baseline and core API (`internal/core`).**
   - `RestartSettings() []string` returns a fresh slice of the canonical editable
     restart-only setting keys in existing order:
     `[]string{SetPortalRelays, SetPortalDiscover, SetPortalMaxRelay}`.
     `internal/api` reuses it for `apply_on_restart`.
   - `SettingsFile` adds `PortalDeferred bool` (default `false`), consumed by
     `NewSettingsSource` at construction time before `core.New` or the console
     listener starts. Standalone `SettingsSource` instances built without
     `PortalDeferred` (including in-memory services and unit tests) treat their
     startup values as active immediately.
   - `SettingsSource` stores `running map[string]string` and
     `portalDeferred bool` under `s.mu`:
     - `NewSettingsSource` initializes `running[k]` directly from the normalized
       startup document strings `s.values[k]` for each key in
       `RestartSettings()`.
     - `PendingRestart` computes the sorted slice of keys in `RestartSettings()`
       whose current saved value `s.values[k]` differs from `s.running[k]`,
       excluding the Portal keys while `s.portalDeferred` is `true`. When none
       differ, it returns an empty non-nil slice (`[]string{}`).
     - `ApplyOnProviderStart` returns `RestartSettings()` while
       `s.portalDeferred` is `true` and an empty non-nil slice (`[]string{}`)
       once `false`.
   - Both console saves (`UpdateSettingsMatch`) and SIGHUP reloads
     (`ReloadConfig`) update `s.values` without mutating `s.running`:
     - At startup and after a restart, `pending_restart` is `[]`.
     - Changing a restart-only setting via the console or SIGHUP (when not
       deferred) adds its key to `pending_restart`.
     - Saving or reloading the running value again removes its key from
       `pending_restart`.
     - Settings pinned by legacy flags (such as `--relays`) continue to reject
       differing values in both `update()` and `reload()` (`checkPins`) and
       therefore never enter `pending_restart`.
   - Single-lock read and update APIs:
     - Add `SettingsSnapshot` (`Settings map[string]string`,
       `Config *ConfigView`, `PendingRestart []string`,
       `ApplyOnProviderStart []string`) and
       `(*Service).SettingsSnapshot() (SettingsSnapshot, error)`.
       `SettingsSource.snapshot()` acquires `s.mu` once, builds `ConfigView`
       when `s.file != nil` (keeping the existing `changedOnDisk()` check under
       `s.mu`), clones `s.values`, and computes `PendingRestart` and
       `ApplyOnProviderStart`. When `s.file == nil` (in-memory settings),
       `Config` is `nil` while `Settings`, `PendingRestart` and
       `ApplyOnProviderStart` are still computed and returned.
     - Extend `SettingsUpdate` with `PendingRestart []string` and
       `ApplyOnProviderStart []string` (both non-nil). `SettingsSource.update()`
       captures `Settings` (`maps.Clone(s.values)`), `Changed`,
       `PendingRestart`, `ApplyOnProviderStart` and `ETag` under the same `s.mu`
       acquisition as `s.commit()`, and `UpdateSettingsMatch` returns that
       snapshot instead of re-reading `s.Settings()` outside the lock.
   - Atomic Portal attach handoff on `Service`:
     - `BeginPortalAttach() (values map[string]string, wasDeferred bool)`
       acquires `s.mu` once, copies the exact normalized saved strings
       `s.values[k]` for `portal_relays`, `portal_discovery` and
       `portal_max_relays` into `s.running[k]`, sets `s.portalDeferred = false`,
       and returns the copied map and previous `portalDeferred` flag. If called
       when `s.portalDeferred` is already `false` (for example on a test host
       built without `PortalDeferred`), it still updates `s.running` to the
       snapshotted values and returns `wasDeferred = false`.
     - `CancelPortalAttach()` acquires `s.mu` once and restores
       `s.portalDeferred = true` when a deferred attach fails before a backend
       is created. It leaves `s.running` as-is (do not restore old `s.running`),
       because `PendingRestart` ignores Portal keys while deferred and the next
       `BeginPortalAttach` snapshots fresh values.

2. **Deferred Portal attach and SIGHUP reload (`internal/app`, `internal/core`).**
   - In `internal/app/serve.go`, when `h.portalNet == nil` at startup, set
     `PortalDeferred: true` on `core.SettingsFile`.
   - In `internal/app/providers.go`, rename `syncZrokConfigurationLocked` to
     `syncProviderConfigurationLocked` (and replace the one-line
     `syncNetbirdConfigurationLocked` alias with direct calls to it) so Portal,
     zrok and NetBird refresh the shared provider configuration token through
     one helper.
   - In `attachLocked(provider.Portal)` (`internal/app/providers.go`, `h.pmu`
     held):
     1. If `h.portalNet != nil`, return `nil`.
     2. If `h.Svc != nil`, call `snap, wasDeferred := h.Svc.BeginPortalAttach()`
        and build `opts` from `snap` (instead of calling `portal.New` first and
        recording afterwards). Because `s.running` stores the saved strings from
        `s.values` rather than strings re-derived from clamped `portal.Config`
        fields, clamping or formatting cannot produce a false pending diff.
     3. Call `portal.New(opts)` outside `s.mu`. Any console `PUT` racing
        `portal.New` sees `portalDeferred == false` and reports
        `restart_required` and `pending_restart` rather than falsely claiming
        `applied`. Tradeoff: if `portal.New` then fails, that racing `PUT`
        reported `restart_required` transiently before `CancelPortalAttach`
        restores deferred state; subsequent `GET` requests return
        `pending_restart: []`. This avoids introducing a third "attaching"
        state.
     4. If `portal.New(opts)` fails and `wasDeferred` was `true`, call
        `h.Svc.CancelPortalAttach()` so subsequent reads return to deferred
        state, then return the error.
     5. On success, assign `h.portalNet = p`, update `h.portalOptions = opts`,
        call `h.Providers.AttachPortal(p)`, and call
        `h.syncProviderConfigurationLocked()`. Updating `h.portalOptions` and
        calling `h.Providers.SetConfiguration(...)` moves the provider policy
        token from the startup Portal options to the actual attached Portal
        options (matching what the next start computes); any stale pending
        approvals built against the older startup options must be re-requested,
        while existing flats' granted provider permissions in `flats.db` are
        unchanged.
   - If saving `network.permitted` fails after `attachLocked(provider.Portal)`
     succeeds (for example on an `If-Match` conflict), `h.portalNet` remains
     allocated for the process lifetime and `s.running` stays synced to it.
   - Turning Portal off after `h.portalNet` was created does not destroy
     `h.portalNet` and does not re-defer tracking, because turning Portal back
     on reuses `h.portalNet`.
   - SIGHUP reload (`internal/core/reload.go`, `internal/app/reload.go`,
     `docs/spec/config-reload.md`):
     - Add `OnProviderStart []string` to `ConfigReload`.
     - Keep `portal.relays`, `portal.discovery` and `portal.max_active_relays`
       in `restartKeys`, so the changed-settings switch in
       `SettingsSource.reload` continues to exclude them from `rep.Applied`,
       and the `heldBy` run-override skip in the same function applies
       equally to `OnProviderStart`.
     - While `s.portalDeferred` is `true`, changed Portal keys in `restartKeys`
       (not skipped by `heldBy`) go into `rep.OnProviderStart` instead of
       `rep.AwaitRestart`, and `Host.logReload` logs
       `config reload: applying when its provider turns on (or at the next
       start): ...`.
     - Once `s.portalDeferred` is `false`, changed Portal keys go into
       `rep.AwaitRestart` only when the adopted value differs from `s.running`
       (reverting a key back to `s.running` via SIGHUP leaves `AwaitRestart`
       empty and clears it from `PendingRestart`).
     - If one SIGHUP reload both changes `portal.relays` and adds `portal` to
       `network.permitted`, `reconcileProviders` calls
       `attachLocked(provider.Portal)`, which adopts the newly reloaded values
       via `BeginPortalAttach` and leaves `pending_restart: []`.

3. **Settings HTTP API (`GET` and `PUT /console/api/settings`).**
   - `GET /console/api/settings` calls `s.Svc.SettingsSnapshot()` (one lock
     acquisition) and returns:
     - `settings` (map),
     - `defaults` (map),
     - `apply_on_restart` (static `core.RestartSettings()`),
     - `pending_restart` (always a JSON array `[]`, sorted by setting key),
     - `apply_on_provider_start` (always a JSON array `[]`: the Portal relay
       keys while deferred, `[]` once Portal has started),
     - `note` (existing `restartNote` when `apply_on_provider_start` is empty;
       `"portal relay settings are saved to config.json and apply when Portal
       turns on, or after `flats serve` restarts once Portal has started"` while
       deferred),
     - `config` (`*ConfigView`, or `null` for in-memory settings).
   - `PUT /console/api/settings` returns:
     - `settings` (from `u.Settings`),
     - `applied` (always JSON `[]`),
     - `restart_required` (always JSON `[]`),
     - `pending_restart` (from `u.PendingRestart`, always JSON `[]`, sorted),
     - `apply_on_provider_start` (from `u.ApplyOnProviderStart`, always JSON
       `[]`),
     - `etag` (when file-backed),
     - `note` (`restartNote`, included only when `len(restart_required) > 0`).
   - Deliberate `restart_required` refinement: a changed key from
     `core.RestartSettings()` enters `restart_required` only when it is in
     `u.PendingRestart` after the commit. If a save reverts a restart-only
     setting back to the running value, or saves it while Portal start is
     deferred (`u.ApplyOnProviderStart` includes it), the key enters `applied`
     instead of `restart_required`, and `note` is omitted when
     `restart_required` is empty. Existing tests
     (`TestSettingsReportRestartRequired` in `api_test.go`,
     `TestSettingsIfMatch` in `settings_test.go`) construct services with
     `PortalDeferred: false` (default), so their existing assertions remain
     valid; new tests cover the deferred and revert cases, and
     `docs/surfaces.md` documents this behavior.
   - If a `PUT` changes only other settings (or re-submits an unchanged
     restart-only value), `restart_required` is `[]`, while `pending_restart`
     continues to list any earlier restart-only settings awaiting a restart.

4. **Console UI grammar and notices (`settings.js`, `app.css`).**
   - Follow the settings grammar (`settings.js`: `pill` reports live state;
     `tag` describes a setting's role. They never swap.):
     - Remove the warning-colored `.tag-restart` rule from `app.css`.
     - Static role tag (always stays in `.s-row-title` beside the label):
       - If the field's key is in `apply_on_provider_start`:
         `tag('Applies when Portal turns on')` (neutral muted dashed `.tag`).
       - Else if `f.restart` or the key is in `apply_on_restart`:
         `tag('Changes apply after restart')` (neutral muted dashed `.tag`).
     - Live state pill (rendered beside the role tag only when the key is in
       `pending_restart`, never replacing the role tag):
       - `pill('Pending restart', 'busy')` (amber `.pill-busy` with dot).
     - Immediate settings (`portal_hide`, `portal_require_auth`, limits,
       defaults, etc.) show neither unless listed in `apply_on_restart`,
       `apply_on_provider_start` or `pending_restart`.
   - One-shot `savedSummary(res, data)`:
     - Resolve deferred keys from `res.apply_on_provider_start` when present
       (`Array.isArray(res.apply_on_provider_start)`), falling back to
       `data.apply_on_provider_start` only when absent (older server), so a
       stale `data` from before Portal turned on cannot mislabel a subsequent
       save.
     - Moving a reverted or deferred key from `restart_required` into `applied`
       keeps staged-key clearing (in the `done` callback of `load`, iterating
       both `applied` and `restart_required`) and `scopeSaved` filtering (in
       `stagedForm`) working without changes.
     - For each key `k` in `applied`:
       - If `k` is in the resolved `apply_on_provider_start` set:
         `${label}: saved, applies when Portal turns on.`
       - Else if `k` is in `data.apply_on_restart` or has `restart: true`:
         `${label}: saved, matches the running host.`
       - Else:
         `${label}: saved, applied now.`
     - For each key `k` in `restart_required`:
       - `${label}: saved, applies after Flats restarts.`
   - Turning Portal on or off on the Portal page already invokes
     `after = () => reload()` (in `providerPage`), which re-runs `loadAll` and
     refetches `GET /console/api/settings`, so the static tags transition
     immediately from `Applies when Portal turns on` to `Changes apply after
     restart` without a manual reload.
   - Persistent top notices (`page.notice`):
     - Put `role="status"` once on the `page.notice` container (`h('div', {
       role: 'status' })`) and omit nested `role="status"` on the individual
       alert boxes inside it so assistive tech receives one live region.
     - Extract `settingsNotices(data)` returning `[changedNotice(data.config),
       pendingRestartNotice(data)]`, and use it at both `loadAll`
       and the 409/412 error refresh in `stagedForm`.
       (`fill()` in `ui.js` flattens arrays and skips null entries.)
     - `pendingRestartNotice(data)` returns `null` when `data.pending_restart`
       is empty or omitted (including against older servers). Otherwise it
       renders `.alert.alert-warn#pending-restart-notice`:
       - Heading: `Settings pending restart`
       - Body when `changed_on_disk` is false:
         `Saved changes to <labels> apply after Flats restarts.` (labels joined
         with `andList`).
       - Body when `changed_on_disk` is also true:
         `Saved changes to <labels> also await a Flats restart.`
     - `#pending-restart-notice` and the per-row `Pending restart` pills persist
       across reloads and across Settings pages that call `loadAll` (Networks,
       provider detail pages including Portal, Console, Limits) until Flats
       restarts, Portal attaches for the first time, or the running values are
       saved again.

5. **Documentation.**
   - Update `docs/surfaces.md` (`GET settings` and `PUT settings`) to document
     `pending_restart`, `apply_on_provider_start`, and the deliberate change to
     `restart_required` for reverted and deferred Portal saves.
   - Update `docs/configuration.md` (`portal.relays`, `portal.discovery`,
     `portal.max_active_relays` Applies column) to note `restart once Portal has
     started, or when Portal is turned on from the console`.
   - Update `docs/spec/config-reload.md` (requirement 8) so the SIGHUP reload
     spec matches `OnProviderStart` when Portal has not started yet.
   - Update `docs/spec/README.md` with this spec's status.

## Verification plan

- **Go unit and integration tests:**
  - `internal/core`:
    - `SettingsSnapshot` on both file-backed and in-memory (`Config == nil`)
      services: startup `PendingRestart` is empty; console update adds and
      revert clears; SIGHUP reload adds and revert clears; `PortalDeferred`
      returns `ApplyOnProviderStart` and keeps `PendingRestart` empty until
      `BeginPortalAttach`, after which changes against the attached values enter
      `PendingRestart`; `CancelPortalAttach` restores deferred state; SIGHUP
      while deferred puts `portal.*` in `OnProviderStart` rather than
      `AwaitRestart`; pinned legacy `--relays` refuses changes in both
      `update()` and `reload()`.
  - `internal/api`:
    - `GET` and `PUT /console/api/settings` assert raw JSON contains `[]` (never
      `null`) for `pending_restart`, `apply_on_provider_start`, `applied` and
      `restart_required`; editing `portal_relays` sets `restart_required` and
      `pending_restart` with `note`; editing an unrelated setting keeps
      `restart_required: []` while preserving `pending_restart`; reverting puts
      the key in `applied`, clears `restart_required` and `pending_restart`, and
      omits `note`; deferred mode puts Portal edits in `applied` with empty
      `restart_required` and `pending_restart`.
  - `internal/app`:
    - Host started with Portal on: clean start has empty `pending_restart`;
      editing a Portal relay setting populates `pending_restart`; reverting
      clears it; editing and restarting a fresh host clears it.
    - Host started with Portal off (`PortalDeferred: true`): editing Portal
      settings before attaching keeps `pending_restart: []` and
      `apply_on_provider_start` populated; turning Portal on attaches with the
      saved settings (including `portal_max_relays` at `MaxInt32` boundary),
      updates `h.portalOptions` and the provider policy token
      (`h.Providers.PolicyToken()` / `Configuration` changes to match the
      attached Portal options while existing flat permissions stay intact), and
      clears `apply_on_provider_start` with `pending_restart: []`; subsequent
      edits populate `pending_restart` even after turning Portal off and back
      on; failed `portal.New` calls `CancelPortalAttach`, leaves
      `pending_restart: []` and restores `apply_on_provider_start`;
      deterministic save-vs-attach race test pauses `portal.New` while a
      concurrent `PUT` saves a new relay, verifying the `PUT` reports
      `restart_required` and `pending_restart` (never falsely `applied`).
    - SIGHUP reload on a live host: reload changing `portal.relays` while
      deferred leaves `pending_restart: []`; reload changing `portal.relays`
      after attach populates `pending_restart` (and reverting via SIGHUP clears
      it); reload simultaneously changing `portal.relays` and adding `portal` to
      `network.permitted` attaches with the new relay and leaves
      `pending_restart: []`.
    - Legacy `--relays` host never reports `portal_relays` in `pending_restart`.
- **Console UI tests (`internal/console/testdata/ui_test.mjs`):**
  - Update `settingsRoute` and existing assertions for
    `'Changes apply after restart'`.
  - Clean load (Portal started): neutral `tag('Changes apply after restart')`,
    no `Pending restart` pill, no `#pending-restart-notice`, and
    `portal_require_auth` has neither tag nor pill.
  - Deferred load (`apply_on_provider_start` populated): neutral
    `tag('Applies when Portal turns on')`, save summary reads
    `saved, applies when Portal turns on.`, no `#pending-restart-notice`.
  - Non-empty `pending_restart`: affected Portal row keeps neutral role tag AND
    renders `pill('Pending restart', 'busy')`; unaffected restart-only rows keep
    only the neutral role tag; `#pending-restart-notice` renders on Portal,
    Networks, Console and Limits pages; reverting shows
    `saved, matches the running host.` and clears pill and banner.
  - Coexistence with `changed_on_disk` (including after a 412 save error
    refreshing `page.notice`) keeps both alerts inside the single
    `role="status"` notice container with non-redundant copy.
  - Backward compatibility: an older server response omitting `pending_restart`
    and `apply_on_provider_start` renders cleanly with no warning banner or
    error.
- **Real browser verification:**
  - Build a disposable `flats` binary, launch against a temporary data directory
    and non-default loopback ports (both with Portal on and with Portal off),
    and verify in Chrome: clean startup shows calm neutral tag and no warning
    banner; saving a Portal relay change shows the `Pending restart` pill beside
    the neutral tag plus `#pending-restart-notice`, and both survive a full
    browser reload; reverting clears both without restart; saving again and
    restarting the disposable server clears both after reload; with Portal off
    initially, saving a relay shows `Applies when Portal turns on`, and turning
    Portal on transitions to `Changes apply after restart` with no pending
    warning.
- **Repository gates:**
  - `CGO_ENABLED=0 go vet ./...`, Go + Console JS test suites,
    `CGO_ENABLED=0 make docs-verify`, `CGO_ENABLED=0 make docs-audit`.

## Open questions

None.
