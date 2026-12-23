# Antigravity plugin

Status: implemented

Flats previously shipped a plugin under `plugins/flats/` for Claude Code, Codex
and Cursor only. Antigravity loads plugins from `plugin.json` or
`.antigravity-plugin/plugin.json` and reads bundled MCP servers from
`mcp_config.json`. Without those two files, `agy plugin validate plugins/flats`
failed, workspace or global directory installs did not load the plugin, and
`agy plugin install https://github.com/gosuda/flats` fell back to converting
the Claude Code manifest (reporting `source: "claude-code"` and dropping
presentation metadata).

This spec defines the native Antigravity plugin files in `plugins/flats/` and
Antigravity setup across the CLI, console, `/llms.txt` and documentation.

## Requirements

1. **Plugin manifest.** Add `plugins/flats/.antigravity-plugin/plugin.json`
   matching Antigravity's plugin schema
   (`https://antigravity.google/schemas/v1/plugin.json`, checked 2026-12-01).
   Use `.antigravity-plugin/plugin.json` rather than a root `plugin.json` because
   `plugins/flats/` is a multi-provider plugin directory alongside
   `.claude-plugin/`, `.codex-plugin/` and `.cursor-plugin/`.

   The manifest sets:
   - `"$schema": "https://antigravity.google/schemas/v1/plugin.json"`
   - `"name": "flats"` (lowercase kebab-case, matching `^[a-z0-9]+(-[a-z0-9]+)*$`)
   - `"displayName": "Flats"`
   - `"version"` matching the plugin release paired with `BootstrapRevision`
     (`0.6.0` for revision 4)
   - `"description"`, `"author": { "name": "oesni" }`, `"license": "MIT"` and
     `"keywords"` matching the existing plugin manifests
   - `"suggestedPrompts"` matching `.codex-plugin/plugin.json`'s `defaultPrompt`
     (three non-blank starter prompts)
   - `"homepage": "https://github.com/gosuda/flats"` and
     `"repository": "https://github.com/gosuda/flats"`

   Omit `"skills"` so Antigravity loads the default `skills/` directory
   (`plugins/flats/skills/flats-deploy/SKILL.md`), and omit `"logo"` (no other
   Flats plugin manifest ships a logo, `docs/assets/flats-logo.png` is non-square
   1145x1374 and 802 KB, `README.md` marks its logo block `PROTECTED BRANDING`,
   and Antigravity treats a missing logo as an informational note only). Do not
   set deprecated keys (`source`, `sourcePath`, `source_path`).

2. **Bundled MCP configuration.** Add `plugins/flats/mcp_config.json` declaring
   one stdio MCP server:

   ```json
   {
     "mcpServers": {
       "flats": { "command": "flats", "args": ["mcp"] }
     }
   }
   ```

   Keep `plugins/flats/.mcp.json` unchanged for Claude Code, Codex and Cursor.
   Antigravity loads `mcp_config.json` and ignores `.mcp.json` (documented at
   `https://antigravity.google/docs/build-plugins.md`, checked 2026-12-01, and
   checked with `agy plugin validate`). Claude Code compatibility with the
   added files is checked with `claude plugin validate`; Codex and Cursor
   manifests explicitly point `mcpServers` at `./.mcp.json` (runtime Codex and
   Cursor loaders are not re-run in this change and are disclosed as such).

3. **Shared bootstrap skill and version contract.** Leave
   `plugins/flats/skills/flats-deploy/SKILL.md` unchanged, so `BootstrapRevision`
   stays 4 and plugin versions stay `0.6.0`. Development skills stay in
   `.agents/skills/` with `.claude/skills/` and `.cursor/skills/` symlinks; add
   no new symlink directory because Antigravity documents workspace skill
   discovery in `.agents/skills/` (`https://antigravity.google/docs/customization-discovery.md`,
   checked 2026-12-01); Verification 3 checks this in a checkout `agy` session.

4. **Existing catalogs unchanged.** Leave `.claude-plugin/marketplace.json`,
   `.cursor-plugin/marketplace.json` and `.agents/plugins/marketplace.json`
   unchanged. `.agents/plugins/marketplace.json` is Codex's catalog
   (`TestMarketplaceReleaseContract`). `agy plugin validate
   .agents/plugins/marketplace.json` fails on Codex's local source syntax
   (`source has no url`), while `agy plugin install` discovers `plugins/flats/`
   through the repository's `plugins/` folder. Documentation never uses a
   `flats@...` marketplace reference for Antigravity. Check in an `agy` session
   inside the repository checkout whether `.agents/plugins/marketplace.json`
   causes any workspace loader error, and disclose the observed result.

5. **CLI `flats mcp-config` and help text.**
   - Update `connect`, `mcp` and `mcp-config` help synopses and descriptions in
     `internal/cli/cli.go`, and the leading `mcpBridge` comment in
     `internal/cli/mcpbridge.go`, to list Claude Code, Codex, Cursor and
     Antigravity. Keep `agent-setup` help text scoped to Claude Code, Codex and
     Cursor (superseded by [Agent document routing](agent-document-routing.md)
     requirement 13).
   - Update `flats mcp-config` text output (`internal/cli/ops.go`) to include:
     - Direct Antigravity registration: `agy mcp add flats <endpoint>`, plus the
       `~/.gemini/config/mcp_config.json` / `.agents/mcp_config.json` JSON
       snippet using `"serverUrl"` (both paths documented at
       `https://antigravity.google/docs/mcp.md`, checked 2026-12-01).
     - Plugin install line: `agy plugin install https://github.com/gosuda/flats`.
     - A note that the plugin and direct registration are alternatives (following
       both registers `flats_flats` from the plugin and `flats` directly).
   - Update `flats mcp-config --json` to add an `"antigravity"` top-level key
     while keeping `"url"`, `"claude"`, `"codex"` and `"cursor"` unchanged and
     keeping plugin commands out of `--json` (the serialized JSON must contain no
     `"plugin"` substring):
     - Top-level keys: `antigravity`, `claude`, `codex`, `cursor`, `url`.
     - `antigravity` keys:
       - `command`: `"agy mcp add flats <endpoint>"`
       - `file`: `"~/.gemini/config/mcp_config.json (global) or .agents/mcp_config.json (workspace)"`
       - `json`: an embedded JSON object (`json.RawMessage`, like `cursor.json`)
         with shape `{"mcpServers":{"flats":{"serverUrl":"<endpoint>"}}}`.
   - Keep the existing `2026-10-03` `scripts/agent-gate.sh` comment in
     `internal/cli/ops.go` scoped strictly to Claude Code, Codex and Cursor; add
     a separate factual comment recording what was verified with `agy`.

6. **Console Settings > Agents and empty state.**
   - In `internal/console/static/assets/js/settings.js`, add an `Antigravity` tab
     between `Cursor` and `CLI` (tab order: `Claude Code`, `Codex`, `Cursor`,
     `Antigravity`, `CLI`).
   - The `Antigravity` tab has two blocks with separate Copy buttons and
     distinct `aria-labelledby` titles:
     - Plugin block: title `pluginTitle`, copy label `'plugin commands'`, text
       `${chooseHost}agy plugin install https://github.com/gosuda/flats`.
     - Direct block: title `'Without the plugin: register the MCP address'`,
       copy label `'MCP registration'`, text `agy mcp add flats ${url}`.
   - Both blocks are shell commands and obey all existing shell-paste
     invariants: no apostrophes, no `#` lines in either block, and
     `flats connect <origin>\n` prepended to the plugin block whenever
     `location.origin` is not `http://127.0.0.1:7878`.
   - In `internal/console/static/assets/js/list.js`, update the empty-state copy
     to name Antigravity alongside Claude Code, Codex and Cursor.

7. **Agent discovery text (`/llms.txt`).**
   - In `internal/mcpx/llms.go`, add `- Antigravity: ` `` `agy mcp add flats <endpoint>` ``
     under the Streamable HTTP connection list.

8. **Documentation.**
   - Update `README.md`, `docs/agents.md` and `docs/surfaces.md` to cover
     Antigravity plugin installation (`agy plugin install
     https://github.com/gosuda/flats`, local checkout `agy plugin install
     plugins/flats`), plugin updates (re-running `agy plugin install` replaces
     the installed plugin in place), direct MCP setup (`agy mcp add flats ...`
     and `mcp_config.json` with `serverUrl`), the alternative-route note
     (`flats_flats` vs `flats`), and `.agents/skills/` direct discovery.
   - Disclose in `docs/agents.md` and `docs/spec/agent-document-routing.md` that
     `flats agent-setup docs` has no Antigravity target (superseded by
     [Agent document routing](agent-document-routing.md)). Note only the specific
     case where a project-scope Codex setup writes its block into `<project>/AGENTS.md`
     (not when it writes `AGENTS.override.md` or refuses for size): because
     Antigravity's rules documentation (`https://antigravity.google/docs/rules`,
     checked 2026-12-01) states that Antigravity loads `<dir>/AGENTS.md`, a
     block placed there may also apply to Antigravity (not runtime-verified by
     `agent-setup docs`).
   - Do not add `plugins/flats/README.md` without linking it from repository
     docs; omitting it keeps `make docs-audit` free of orphan Markdown files.

9. **Automated tests.**
   - `plugins/skill_test.go`:
     - Add `flats/.antigravity-plugin/plugin.json` to `TestBootstrapReleaseContract`.
     - Add `TestAntigravityPluginContract` verifying:
       - Allowed top-level keys match the 20 keys of
         `https://antigravity.google/schemas/v1/plugin.json` (checked 2026-12-01:
         `$schema`, `name`, `displayName`, `display_name`, `description`,
         `version`, `disabled`, `logo`, `suggestedPrompts`, `suggested_prompts`,
         `skills`, `author`, `homepage`, `repository`, `license`, `keywords`,
         `extensions`, `source`, `sourcePath`, `source_path`), and none of the
         deprecated keys (`source`, `sourcePath`, `source_path`) are set.
       - `name` is `"flats"` and matches `^[a-z0-9]+(-[a-z0-9]+)*$`; `displayName`
         and `description` are non-empty; `suggestedPrompts` has 1 to 3 non-blank
         entries; `skills` is unset or resolves inside `plugins/flats/`.
       - Metadata parity: `description`, `author.name`, `license`, `keywords`
         match `.codex-plugin/plugin.json`, and `suggestedPrompts` matches
         `.codex-plugin/plugin.json`'s `defaultPrompt`.
       - `flats/mcp_config.json` defines the same `mcpServers.flats` (`command`
         and `args`) as `flats/.mcp.json`.
     - Note that `agy plugin validate` is the authoritative runtime loader check;
       the Go test guards offline regressions in CI where `agy` is unavailable.
   - `internal/cli/cli_test.go` and `internal/cli/help_test.go`:
     - Assert the Antigravity CLI text lines (`agy mcp add flats ...`,
       `mcp_config.json`, `serverUrl`, `agy plugin install https://github.com/gosuda/flats`,
       and the `flats_flats` alternative-route note).
     - Assert `flats mcp-config --json` top-level keys (`antigravity`, `claude`,
       `codex`, `cursor`, `url`), `antigravity` keys (`command`, `file`, `json`),
       no `"plugin"` substring, and decode `antigravity.json.mcpServers.flats.serverUrl`
       as an embedded JSON object equal to `url` (and `antigravity.command` equal
       to `"agy mcp add flats " + url`).
     - Update the `flats help mcp` check for the updated client list.
   - `internal/mcpx/llms_test.go`:
     - Assert `- Antigravity: ` `` `agy mcp add flats <url>/mcp` `` in `/llms.txt`.
   - `internal/console/testdata/ui_test.mjs`:
     - Assert tab order `['Claude Code', 'Codex', 'Cursor', 'Antigravity', 'CLI']`
       (Antigravity at index 3, CLI at index 4) and total tab count 5.
     - Assert Antigravity tab has two blocks with distinct `aria-labelledby`
       titles (`Plugin...` and `Without the plugin...`), two Copy buttons, the
       exact plugin and direct commands, no apostrophes, and no `#` lines in
       either block (extend the `#` check to both shell blocks on Antigravity and
       Claude Code).
     - Assert `flats connect <origin>\n` prefixes the Antigravity plugin block
       for non-default origins (`https://flats.example.org`,
       `http://127.0.0.1:17878`, `http://localhost:7878`) and is absent on
       `http://127.0.0.1:7878`.
     - Assert the empty-state text in `list.js` includes `Antigravity`.

## Verification

Every criterion below must pass before completion; record exact tool versions
(`agy`, `claude`, `go`, `node`, browser) and evidence locations in the task
report and PR summary:

1. **Static plugin validation (`agy` and `claude`).**
   - Build `flats` into a temporary directory on `PATH` and run `agy plugin
     validate --json plugins/flats`: exits 0 with 0 errors,
     `manifest: ".antigravity-plugin/plugin.json"`, `components.skills == 1`,
     `components.mcpServers == 1`, and 0 warnings outside Claude Code's
     `.mcp.json`. Record `agy plugin validate --strict plugins/flats` output to
     confirm `.mcp.json` is the sole warning when `flats` is on `PATH`.
   - Run `claude plugin validate plugins/flats` and confirm it passes and
     registers only the single `flats` MCP server from `.mcp.json` (ignoring
     `mcp_config.json` and `.antigravity-plugin/`).
2. **Native install and update on a full candidate tree.** Against a disposable
   copy of the full repository tree (including `.agents/plugins/marketplace.json`,
   `.claude-plugin/marketplace.json`, `.cursor-plugin/marketplace.json` and
   `plugins/flats/`), run in an isolated `HOME`:
   - `agy plugin install <repo-copy>` and `agy plugin install
     <repo-copy>/plugins/flats`: both succeed and `agy plugin list --json`
     reports `"name": "flats"`, `"version": "0.6.0"`, `"source": "antigravity"`,
     `"skills": ["flats-deploy"]`, `"mcpServers": ["flats"]`.
   - Re-run `agy plugin install` with a temporary version bump (`0.7.0`) in the
     disposable copy and confirm `agy` replaces the installation in place and
     reports `"version": "0.7.0"`.
   - After pushing the PR branch, also verify remote GitHub install from the
     pushed commit or branch subpath with
     `agy plugin install https://github.com/gosuda/flats/tree/<ref>/plugins/flats`
     (using the pushed head commit SHA when a branch name contains `/`, and
     recording the exact URL tested) in an isolated `HOME`. Disclose explicitly
     that the default-branch URL `https://github.com/gosuda/flats` points at
     `main` and is verified against `main` only after merge.
3. **Live Antigravity MCP verification on both routes.** Against a disposable
   `flats serve` host on a temporary port (with a freshly built `flats` binary
   on `PATH` and an isolated `XDG_CONFIG_HOME` / `HOME` config dir):
   - **Direct route (`agy mcp add` and workspace `.agents/mcp_config.json`):**
     Run the exact `antigravity.command` string printed by
     `flats mcp-config --json --url <disposable-host>` against the real `agy`
     binary in an isolated `HOME` (symlinking only the read-only OAuth token if
     needed for `agy -p`). Record which file `agy mcp add` writes
     (`~/.gemini/config/mcp_config.json`) and confirm its `mcpServers.flats`
     entry matches `antigravity.json` (`serverUrl` equal to `<endpoint>`, no
     `command`). Start a real `agy -p` session in a clean workspace under that
     `HOME` (confirming `agy` reads that global `mcp_config.json` path), list
     Flats tools and call `check_client`. In a second clean workspace with no
     global `mcp_config.json` entry, write `antigravity.json` to
     `.agents/mcp_config.json`, start `agy -p`, and confirm `agy` loads the
     workspace config and lists Flats tools.
   - **Plugin route (`flats connect` + installed plugin):** In a separate
     isolated `HOME`, install the candidate plugin via `agy plugin install` and
     save the disposable host via `flats connect <disposable-host>` (recording
     the saved `connection.json` path). Start a real `agy -p` session with
     `flats` on `PATH` and no `FLATS_URL` env override, confirm it connects via
     `flats_flats`, lists Flats tools and calls `check_client` reporting
     `bootstrap_revision: 4` and the running `flats mcp` bridge identity.
   - **Checkout discovery check (`.agents/skills/` and `.agents/plugins/marketplace.json`):**
     Start a read-only `agy -p` check in the candidate checkout to verify that
     `.agents/skills/` development skills are discovered without a symlink
     directory and record whether `.agents/plugins/marketplace.json` produces
     any loader error or warning.
4. **Unit, CLI, UI, browser, shell-paste and docs checks.**
   - `go vet ./...`
   - `go test -count=1 ./plugins/... ./internal/cli/... ./internal/console/... ./internal/mcpx/... ./docs/... ./internal/doccheck/...`
   - `make docs-verify` and `make docs-audit` (0 errors, 0 new unreachable docs)
   - Real headless Chrome check against a disposable `flats serve` host showing
     the `Antigravity` tab on Settings > Agents (default and non-default origin)
     and the updated empty state on `/`.
   - Interactive `zsh -fi` and `bash -i` paste check of the copied Antigravity
     plugin and direct MCP commands (default and non-default origin) with
     stubbed `agy` and `flats` commands.

## Non-goals

- Adding Antigravity to `flats agent-setup docs` (`internal/agentsetup/`;
  implemented separately in [Agent document routing](agent-document-routing.md)).
- Shipping a plugin logo asset or modifying `docs/assets/flats-logo.png`.
- Submitting the plugin to the hosted Antigravity Marketplace partner catalog or
  adding `antigravity://` deep links.
- Modifying `scripts/agent-gate.sh` or historical Phase 1 entries in
  `docs/gates.md`.
- Changing `plugins/flats/skills/flats-deploy/SKILL.md` or bumping
  `BootstrapRevision`.
