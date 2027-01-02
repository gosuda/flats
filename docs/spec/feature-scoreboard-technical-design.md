# Feature scoreboard technical design

Status: partly implemented

How the [feature scoreboard](feature-scoreboard.md) is built. Rule numbers
refer to that page.

## Files

| Path | Holds | Written by |
| --- | --- | --- |
| `docs/scoreboard/features/<table>.json` | Rows: `notebook`, `sheet`, `design`, `board`, `docs`, `site`, `platform` | people and agents |
| `docs/scoreboard/unscored.json` | Shipped files, pages, sections, rules and statements without a row, each with a reason | people and agents |
| `docs/scoreboard/generated.json` | Generated shipped files: their sources, and the features that stand for them (rule 30) | people and agents |
| `docs/scoreboard/reference.json` | Chip, core count and memory of the reference machine | maintainer |
| `docs/scoreboard/results/<feature id>.json` | Last reference times and last comparison of one feature | the tool |
| `docs/scoreboard/README.md`, one page for each area, `map.md` | Tables and map | the tool |
| `internal/scoreboard`, `internal/scoreboard/cmd/scoreboard` | Rows, scores, checks, measuring, page generation | |
| `scripts/scoreboard/<table>/` | Scenarios | |
| `scripts/scoreboard/run.mjs` | Loads a scenario and answers the runner | |
| `scripts/lib/` | Helpers that scenarios share with each other and with `scripts/board-perf` | |
| `benchdata/` in the package of an app, with `cmd/benchdata` | Generator of its reference data, as Board has one today | |

One result file for each feature keeps pull requests apart: two of them
conflict only when both changed the same feature, and then the merged source
has to be measured again anyway. The generated area pages can conflict more
often; running the generator resolves that.

`cmd/flats` and `netbird/cmd/flats` do not import `internal/scoreboard`. The
package uses the standard library and `internal/doccheck`, and adds no module to
`go.mod`.

## Rows

```json
{
  "id": "notebook.databases",
  "name": "Inline databases",
  "what": "A person or agent keeps typed rows in a table inside a page.",
  "paths": ["internal/notebook/db*.go"],
  "requirements": [
    {
      "id": "property-types",
      "page": "docs/spec/notebook.md", "under": "Databases", "rule": "24", "starts": "Every property has",
      "checks": [{"go": "./internal/notebook", "tests": ["TestDatabaseValues"]}]
    },
    {
      "id": "keyboard",
      "page": "docs/spec/notebook.md", "under": "Databases", "rule": "31", "starts": "The keyboard alone",
      "checks": [{"go": "./internal/notebook", "tests": ["TestWebClient"]}],
      "missing": "No check moves between cells with the keyboard."
    }
  ],
  "speed": [
    {
      "id": "change-cell",
      "action": "Change a cell",
      "statistic": "p95",
      "target_ms": 200,
      "source": "docs/spec/feature-scoreboard.md",
      "scenario": "scripts/scoreboard/notebook/change-cell.mjs",
      "data": "internal/notebook/benchdata"
    }
  ],
  "links": [{"to": "platform.revisions", "kind": "calls", "file": "internal/notebook/revisions.go"}]
}
```

The texts in this example are invented.

- A requirement has `page` and `starts`, and one of `under` with `rule`,
  `criterion`, or `under` alone for a statement of a contract page. `under` is
  the path of headings below the page title, such as `Behavior > Records`.
  `starts` is compared with the text of the rule or statement after Markdown
  marks are removed; the text of a table row is its cells joined by ` | `. A
  requirement with `missing` is not proven. One with `not_built` is left out of
  the score; its value has to occur in the page's "Current state" and be at
  least four words long, so that it says something about the requirement.
- A requirement keeps its `id` for good. The gate compares ids and items, not
  counts, so a new proof cannot hide a lost one (25.4). A proven requirement of
  `main` has to be there in the merge under its id, proven, and has to name the
  same item. It may move to a feature that did not have the id, when the words
  of the item stay the same. A new id for a proven requirement is a finding;
  putting the old one back clears it.
- The gate looks for the item on the merged pages: at its place (page, heading
  and number) with the same words, then where those words moved to on the page,
  then at its place with the same first words, then where the words moved to on
  another page. The words are the text that `starts` is compared with, to the
  end of its first paragraph. What stands below that, up to the next item or
  heading, does not decide which item it is. When it changed, the report lists
  the requirement (rule 26). That covers lines that are indented so that they
  belong to the item, and code blocks. A change of white space, of a link target
  or of a bold mark does not show. An item that said the same words on `main`,
  at the same place, is another one. When it does not say them there any more,
  the gate cannot tell which of the two moved. So when the item is at a new
  place and another item of `main` with the same words is not where it was, that
  needs an acceptance, too. After a move on its own page, only the items of that
  page count. Only items that need a row or a reason (rule 5) count. The copy of
  a guide topic in the generated reference does not, and neither do new copies.
  When the old words are at none of these places, the item was dropped or
  rewritten. It counts as rewritten when `main` did not have the item that the
  requirement names now as another one: `main` did not say its words, no
  requirement that named another item goes on with it, and it does not have the
  place of another item that went on nowhere else. A rule that is rewritten into
  one of these cases looks the same as a dropped one, so it needs an acceptance.
  So does making one rule out of two proven ones.
- The report lists each proven requirement whose words changed, and the reviewer
  compares those lines. A dropped rule whose id and checks go to a new rule, or
  to one that was never proven and gets new words, looks the same there as a
  rewritten one.
- The same rule may be a requirement of several features. Each row then names
  the checks for its own part, so the proof of one does not replace that of
  another.
- A row without `speed` has `no_speed` with the reason, and `scored_by` with the
  features that measure its speed, if there are any (rule 27). An action without
  `scenario` has `not_measured` with the reason.
- `statistic` is `p95`, `median` or `max`. The score applies it to all samples
  of the five reference runs together.
- `data` names the generator of the scenario's reference data, when it has one.
  Both sides of a comparison get the same data, made by the pull request's
  generator.
- An entry of `unscored.json` has a `reason` and one of: `path`; `page`; `page`
  and `under`, for a whole section; or a single rule, criterion or statement,
  named as in a requirement and with `starts` too, so that a renumbered page
  cannot move an exemption to another rule.

`Load` rejects unknown fields, duplicate ids, a glob that matches nothing, an
unknown rule, test, file or link target, words that do not match the page, a row
without `requirements` or with neither `speed` nor `no_speed`, a requirement
with neither `checks` nor `missing` nor `not_built`, a scenario that imports a
file outside `scripts/scoreboard/` and `scripts/lib/`, and a file under
`features/` or `results/` whose name belongs to no table or feature. It reports
every problem in one run, sorted by file.

The rows on `main` may have been written for another version of the tool. In
them `gate` ignores fields that it does not know, so a pull request can remove
one. A file on `main` that cannot be read is one finding of 25.4, for the
content that the pull request gives it. So is a file with a row that lacks what
every row has: `requirements`, `speed` or `no_speed`, one of `checks`, `missing`
and `not_built`, and one of `scenario` and `not_measured`. The field may have
got another name since. A maintainer can accept these, so rows that broke on
`main` can be repaired. A new name for a field that a row may leave out, such as
`scored_by`, shows only in the notice about changes of the tool (rule 33).

### Rules and criteria of a page

The rules of a page are its top-level numbered list items (`12.`, `21a.`)
outside code blocks, with up to three spaces before them as in Markdown, named
by the headings above them and their number. No page repeats a number under one
heading; `check` fails when one does. The criteria are the rows of the table
under "Success criteria", named by their first cell.

At `56cbfb0`, the 38 pages of rule 5 hold 1,260 such items outside "Open
questions", and 66 criteria. Two groups go on the unscored list. The 50 rules of
[the development workflow](dev-workflow.md) describe no Flats feature and are
listed as one page. At that commit, 27 sections with 112 items only explain or
plan, as rule 5 says, and are listed one by one: principles, decisions, terms,
users and scenarios, verification, changes to other specs, documentation notes
and one list of pull requests. `check -list` prints all items; the numbers
follow when the entries of `unscored.json` are taken away. 1,098 rules and 66
criteria remain. The spec page of the scoreboard itself becomes
`partly implemented` with the first delivery and is listed as a page from then
on; this page is exempt as a technical design.

A statement of a contract page is one paragraph, one top-level list item with
everything nested in it, or one table row without the header, outside code
blocks and directly under the named heading. Subsections are sections of their
own. `check` looks at every section that a row or an entry of the unscored list
names. The 24 features without a spec page start with 38 sections that hold 337
statements.

### Forms of check

| Form | Means | How the scoreboard sees that it ran |
| --- | --- | --- |
| `{"go": pkg, "tests": [...]}` | Go tests, or subtests written as `TestX/case`, with their spaces or with the underscores that `go test` reports for them | A pass event in the recorded results. A skipped subtest of a named test fails, unless the check lists it under `skips` with a reason |
| `{"node": file, "tests": [...], "via": {"go": pkg, "test": name}}` | Node cases that a Go test starts | The Go test has a pass event, the file holds each case, and the file cannot skip |
| `{"node": file, "tests": [...], "via": {"job": "docs-web"}}` | Node cases of the document editor | That job passed, the file matches the `node --test` pattern in `package.json`, holds each case and cannot skip |
| `{"script": file, "prints": [...], "job": name}` | Steps of a shell or Python check that a CI job runs | The job passed, and its recorded output holds each line of `prints`, in this order |
| `{"manual": command, "tests": [...]}` | A hand-run suite | It cannot, so it never proves anything (rule 9). The report lists it (rule 26) |

`go` names the directory of a package. Its import path in the results follows
from the `go.mod` above it, so tests of the `netbird` module are found too.

A Go check may name a `job`. Then only the results of that job count for it.
Without `job`, one job is enough in which the test and all its subtests passed
without a skip that the check does not list. The browser suites of the sheet,
for example, skip in one job and run in another. A failure in any job still
fails the check. A test that proves something about one system therefore names
the job of that system. Windows tests name `windows`; the large notebook memory
cases name `notebook-memory`, which runs on `main` only, and a pull request that
runs the small size of the same test proves nothing for them.

The smoke scripts already print a heading before each step and one line at the
end, and stop at the first failure. A check names the heading of its step and
the next line that is printed after it, so a step that was removed, or a branch
that was not taken, leaves the line out. A script that CI only checks for syntax
has no recorded output.

"Holds each case" and "cannot skip" are decided by reading the file. A case is a
call `test('title', …)` or `it('title', …)` that starts a line outside block
comments, or follows a `for` loop on that line. After the title comes its
function, or first an options object that is written out there. A title in a
comment, in a string of several lines or in other data is no case. The file
cannot skip when it holds no `skip`, `todo` or `only` of the Node test runner
outside comments and regular expressions:

- as a member of `test`, `it`, `describe`, `suite`, or of a test context named
  `t`, `ctx` or `context`, called or handed on under another name;
- as an option after the title of a case or a group, when the title is one
  string literal and the option stands before any inner object. A group needs
  such a title and then its function, or first an options object that is written
  out there without inner objects. Outside quoted strings, the names `describe`
  and `suite` stand only in such calls and before a comma or a closing brace, as
  in a list of imported names;
- as a name taken out of `node:test` or `test`.

The same words elsewhere, such as the block kind `todo`, mean nothing. Reading
cannot see whether the lines run. Examples are a condition around a call, a loop
without a round, a wrapper that nobody calls, a function that returns early, a
test context with another name, a `describe` that is handed on as a value, a
word that is written with escapes, and a `test` imported from a helper that does
not start it. The reading tells a regular expression from a division by what
stands before the slash, without parsing the file, so unusual code can still be
misread. Such a change stands in the diff of the test file or of a file that it
imports, and the reviewer of the pull request has to notice it there (rule 9).
Two files can skip today (`internal/board/web/testdata/geom.test.mjs` and
`internal/sheet/web/testdata/structure.test.mjs`). Their cases count only when
the Go test that starts them checks the condition itself, or they stay unproven.

Go test names are found by parsing the `_test.go` files with `go/parser`, so
the check needs no build and sees tests behind build tags.

### Shipped files

The set is found without a build, for all release platforms:

- For each of the five platforms in `scripts/build-release.sh`, imports are
  followed from `cmd/flats` and `netbird/cmd/flats` to every package of the
  repository with `go/build`'s `ImportDir`, without cgo as in the release
  builds. It applies build tags and file name suffixes and lists the embed
  patterns. The `.go` files that a platform
  compiles are shipped. A test compares the platform list with the script.
- So is every tracked file that an embed pattern of such a package matches,
  wherever the package lies. This covers `internal/qjs/qjs.wasm`, the topics
  under `docs/agent/`, the deploy skill under `plugins/` and the client bundles.
  `internal/doccheck` already matches embed patterns with files; it exports that
  function for this use.
- So are the sources that `generated.json` lists for a generated file, without
  their tests. An entry has `files`, `sources`, `pins`, `records` and
  `stands_for`. `pins` are the files that fix its dependencies and its build.
  `records` are files among `files` that hold only a hash of the inputs:
  `internal/apps/docs/dist/BUILD-INPUTS.sha256`, which also changes when only a
  unit test of the editor does. The features of `stands_for` own the files and
  the pins. There are two entries:

  | Files | Sources | Pins |
  | --- | --- | --- |
  | `internal/apps/docs/dist/**` | `internal/apps/docs/_web/src/**`, `internal/design/web/wheel.js` | `package.json`, `package-lock.json` and `build.mjs` of `internal/apps/docs/_web/` |
  | `internal/qjs/qjs.wasm` | `internal/qjs/qjswasm/*` | `scripts/build-qjs-wasm.sh`, which names the upstream commit |

  A pull request changes the features of `stands_for` when it changes a pin, or
  the files without a source (rule 30). A change of `records` alone does not
  count.

At `56cbfb0` these are 687 files. 657 have an owner in the rows. 5 are pins and
bundles that `stands_for` covers. 25 are guide texts under `docs/agent/` that
change no behavior of a feature. The patterns `docs/agent/*.md` and
`docs/agent/topics/*.md` put them on the unscored list. A script, a type file or
a reference beside them needs an owner.

`paths` of a row may also match files that are not shipped, such as
`install.sh`. Rules 4 and 25 look at the shipped ones. An owner wins over a
pattern on the unscored list, and a pattern there that matches no file without
an owner fails.

## Command

`go run ./internal/scoreboard/cmd/scoreboard <command>`:

| Command | Does | Exit |
| --- | --- | --- |
| `check [-list]` | 25.1 and 25.2 for the working tree; `-list` prints every shipped file, rule, criterion and statement it found, before the unscored list is applied | 0, 1 with findings, 2 on error |
| `generate` | Writes the pages | 0, 2 |
| `affected -base REF` | Lists changed and linked features and the comparisons still needed | 0, 2 |
| `record [-v] -o FILE` | Reads `go test -json` on standard input, prints what `go test` would print, or `go test -v` with `-v`, except as below, and writes one line for each test and subtest | 0, 2 |
| `evidence -lanes pr\|main DIR` | 25.3 from the recorded results and the results of the jobs | 0, 1, 2 |
| `accepted -o FILE` | Reads the event and the token of GitHub Actions and writes the codes that people with write access commented, one on each line. Lines that start with `# ` are notes for the report, such as why nothing could be read | 0, 2 only when the file cannot be written. The job then ends without a report, and nothing is accepted |
| `gate -main REF -head REF [-accepted FILE]` | 25.1, 25.2, 25.4 to 25.8 and the report | 0, 1, 2 |
| `measure [-base REF] [-all] [feature ...]` | Runs scenarios and writes result files. Without features it takes the comparisons that `affected` still lists, and with `-all` every scenario that has none for the same `content`. A call that stopped can therefore go on where it ended. Without `-base` the old side is the merge base with `origin/main`; before a release it is the tag of the previous one | 0, 1 when an action became slower, 2 |
| `trial [-o FILE] SCENARIO` | Rule 42 for each action of a scenario, with the binary and the scenario of the work tree, committed or not. `-o` writes the raw times | 0, 1 when an action does not pass, 2 |

`check -list` prints one item on each line. The fields are separated by tabs,
headings and cells are written as in the source of the page, the last field of
an item of a page is the line it starts on, and the lines are sorted by bytes:

```text
file       <path>
rule       <page> <headings> <number> <line>
criterion  <page> <first cell> <line>
statement  <page> <headings> <line>
```

The output of `record` differs from that of `go test` in three ways. Because
`go test -json` reports a subtest when it ends, a failed subtest stands with its
log before its parent, not indented below it, and with `-v` the result of a
subtest stands where it ended. The last line of a failed run, a single `FAIL`,
is missing. When a test runs more than once, as with `-count=2`, its last result
decides whether its logs are printed. CI runs every test once. The panic of a
timeout with its stacks and the report of a data race are printed for a package
that fails, whatever test they are reported under.

`make scoreboard` runs `generate`. `make docs-check` also runs
`scoreboard check`, so the documentation job of spec-only pull requests covers
25.1 and 25.2. A Go test runs the same check, as `doccheck` does.

## CI

### Recorded results

The steps that run Go tests in the jobs `test`, `sheet-browser`, `netbird` and
`windows` add `-json` and pipe the output into `scoreboard record` under
`pipefail`, so a failing test still fails the job. `scripts/ci-test.sh` already
passes extra arguments on and does not change, because the release and
commit-image workflows run it on older source. `notebook-memory` records too,
on `main` only. Each of these jobs builds the `scoreboard` binary in a step
before its tests, so that compiling it does not disturb tests with a time
budget. The steps that run a smoke script (`container`, `install-macos`,
`windows`) copy its output to a file with `tee`, also under `pipefail`. The
smoke step of `windows` changes from `shell: pwsh` to the job's bash and starts
the script with `pwsh -NoProfile -File`, which returns the script's exit status
and writes `Write-Host` lines to standard output.

Each job uploads one small artifact for each lane, named
`scoreboard.<job>.<lane>` or `scoreboard.<job>`, with `overwrite: true`, so that
a lane that runs again replaces its earlier files. It holds one `.jsonl` file
for each run of `go test` and one `<script>.log` for each smoke script.

`scoreboard-evidence` in `ci.yml` runs under the condition of the full test
jobs. It needs `changes` and every job that records, that a `script` check names
or that a Node check runs in: `docs-web`, `test`, `netbird`, `sheet-browser`,
`windows`, `install-macos`, `container` and `notebook-memory`. It downloads the
files, writes the results of these jobs (`toJSON(needs)`) to `jobs.json` beside
them and runs `evidence`. That fails when a job did not succeed, with two
exceptions: the result of `changes` does not matter, and `notebook-memory` may
be skipped on a pull request, where it never runs. `evidence` runs with
`-lanes pr` on a pull request and with `-lanes main` on every other event.

Two tests pin the shape of `ci.yml` and change with it:
`scripts/test_ci_changes.py` lets a job other than those with a condition of
their own need only `changes`, and `scripts/test_ci_shards.py` knows every step
of the `test` job that reads the matrix. `scoreboard-evidence` joins the first
group with a test of its own condition and its list of jobs. The upload step is
classified as a step of every lane. Both files also read the `go test` commands
of the `windows` job, which keep their package lists and `-run` patterns and
gain `-json` and the pipe.

### The gate

`scoreboard.yml` is a new workflow on `pull_request`, with `contents: read`,
`pull-requests: read` and no secrets. It is separate from `ci.yml` so that an
acceptance does not repeat the test suite. A newer push to the same pull request
replaces its running job, as in `ci.yml`.

It checks out the merge of the pull request into `main`, which is what
`pull_request` checks out by default, with full history. The tool therefore
exists even when the branch is older than the scoreboard. `gate` compares the
rows at `main` (the first parent) with those of the merge for 25.1, 25.2, 25.4
and 25.6 to 25.8. Which files the pull request changes is the difference between
its merge base and its head (the second parent). A `main` without
`docs/scoreboard/` (the first pull request) has no earlier rows.

The report goes to the job summary. It starts with a notice when the pull
request changes `internal/scoreboard/`, `internal/doccheck/`, which the tool
uses, `scripts/scoreboard/`, `scripts/lib/`, a `data` directory,
`docs/scoreboard/unscored.json`, `docs/scoreboard/generated.json`, either
workflow, `.github/actions/`, or the scripts `scripts/ci-*` that choose and run
the tests of CI (rule 33). A change of `go.mod` can change the Go version that
builds the tool. It gives no notice, because dependency updates change that file
too and the report lists it already (rule 30). The test and smoke scripts that
checks name give none either: they are what is judged.

Before `gate`, a step runs `accepted`. It reads the comments of the pull request
through the API and keeps only lines that match `/scoreboard accept ` and 32
hexadecimal digits, with the login and the account type of the author. Such a
line counts anywhere in a comment, also in a fenced code block, but only when
nothing stands before the command, not even a space. For accounts of
type `User` it asks the API for that login's permission on the repository, and
writes the codes of people with `write`, `maintain` or `admin` to the file for
`-accepted`. After any error in this step the file holds no code, and the report
says so. On a pull request from a fork the step asks nothing, and the report
says so. No comment text reaches a shell or the report. Reading comments when
the job runs, not from the event, makes a repeated run see the present state.

The code is the first 32 digits (128 bits) of the SHA-256 of the sorted
findings, each with the rule, the file, the feature, the requirement or action,
the message, and:

| Finding | Also in the code |
| --- | --- |
| 25.4 lost proof | The old requirement as it stands in the row at `main` |
| 25.4 file on `main` that cannot be read | The content of that file in the merge |
| 25.5 comparison missing or out of date | `content` of the pull request |
| 25.6 slower | `content` and the recorded pairs |
| 25.6 worse row (rule 19) | Old and new target, statistic, scenario, `not_measured` and `scored_by` |
| 25.8 action without times | `content` and the reason in the row |

## Results

```json
{
  "feature": "notebook.databases",
  "actions": {
    "change-cell": {
      "reference": {
        "built_on": "<commit of main>", "source": "sha256:...", "date": "2027-01-05",
        "environment": {"chip": "...", "cores": 14, "memory_gb": 36, "os": "...", "browser": "...", "display_hz": 120, "power": "ac", "load": [1.9, 2.3]},
        "samples_ms": [[40.8, 41.2], [43.0, 40.9]]
      },
      "comparison": {
        "content": "sha256:...", "environment": {},
        "pairs_ms": [[40.8, 41.0]], "old_scenario": false
      }
    }
  }
}
```

- Every action has its own `reference` and `comparison`, because a call can end
  after some of them. An action that was not measured again keeps its old
  values, date and commit, and its `source` still decides the mark "older
  source". The gate looks at each action too: one without a comparison for the
  present `content` is a finding of 25.5, whatever the others have.
- `content` is the SHA-256 of the sorted list of path, old blob and new blob of
  every shipped file, every file under `scripts/scoreboard/` and `scripts/lib/`,
  and every file under a `data` directory that the pull request changes, without
  the `records` of `generated.json`. `gate` recomputes it from Git. When nothing
  of that changed, it is empty and no comparison is for it: times that somebody
  takes on an unchanged `main` only serve as `reference`.
- `source` is the SHA-256 of the sorted list of path and blob of the files the
  feature owns. It decides the mark "older source".
- `built_on` is the commit of `main` that the measured source is based on. The
  pull request's own commits disappear when it is squashed.
- No score and no verdict is stored. `generate` applies the statistic to
  `samples_ms`, which holds every sample of the first five runs of the new side,
  rounded to 0.1 ms. A second round of rule 35 adds none, so that every
  reference has the same number of runs. `pairs_ms` is rounded to 0.01 ms, and
  the runner judges the rounded times, so that the gate comes to the same
  verdict. `gate` applies rule 35 to `pairs_ms`. For an action of rule 40,
  `samples_ms` holds what the display showed and `pairs_ms` the work of the main
  thread.
- `measure` appends pairs when `content` is unchanged (rule 38) and starts a new
  list when it changed. Pairs without an old time, of an action that the old
  commit has, come from a call in which the old build failed. They do not count
  as a comparison, and the next call in which the old build runs replaces them.
- `browser` and `display_hz` are there for scenarios that use a page. The rest
  of `environment` names a kind of machine: no host, person or path.
- When the pull request is measured on the reference machine, the new side also
  becomes the action's `reference`, once the branch is based on a commit of
  `main`.

## Measuring

`measure` needs Go, Node 22 or later and, for scenarios that use a page,
Google Chrome.

1. It refuses when the one-minute load is above half the core count, on battery
   power, or when a shipped file or scenario is changed but not committed. It
   knows how to read the load and the power source on macOS and Linux only, so
   it refuses on other systems. On macOS it also refuses when its own priority
   is 4 or lower. Everything started from an app that macOS put in the
   background has that priority and gets the efficiency cores only. The same
   actions then took 2 to 7 times as long, at a load of 3 to 6.
2. It exports both commits into a temporary directory with `git archive` and
   builds `./cmd/flats` for each. Building can occupy every core, so it then
   waits until the load is a fifth below the limit of step 1, because the runs
   add some load themselves. After five minutes the limit itself is enough, and
   above it the tool gives up without a result. The build can download modules
   and a Go toolchain that are not on the machine yet; rule 48 is about the
   hosts and what is measured on them.
3. For each scenario it starts one host for each side with `--network local` and
   its own absolute `--data`, `--listen` and `--local-addr` on free loopback
   ports. `flats serve` uses the installed host's data without `--data`, so the
   runner builds the command line in one place, and a test asserts that all four
   flags are there and that the data directory lies under the temporary
   directory. The environment of the host holds `PATH`, and a home and a
   temporary directory below the same one. So settings in
   the environment of the caller, such as `FLATS_CONFIG`, do not reach it. That
   directory lies in `/tmp`, because the path of a socket can have about 100
   characters only and the hosts keep the sockets of their workers in it.
4. The scenario prepares its reference data once for each side through the
   public API and warms up with one run that does not count. The runner then
   alternates the sides, and the side that goes first alternates too. Before
   each pair and after the last one it repeats the checks of step 1 on load,
   power and priority. When one fails, the call stops. The pairs of this
   scenario are dropped, and the results already written for others stay. A
   disturbance that comes and goes within one pair stays unseen.
5. It computes the number of each run, applies rule 35, measures the five
   further pairs when needed, writes the results of the scenario's actions and
   stops both hosts. After the last scenario it removes the directories.

`measure` and `trial` also stop the hosts, the Node processes and the proxies
and remove their directory when they end early: after any error, and when they
get SIGINT, SIGTERM or SIGHUP. Nothing can clean up after a tool that is killed.
Its hosts then keep running, on loopback and with their own data. They are the
processes whose `--data` lies in `/tmp/scoreboard-*`; end them and delete that
directory. Later calls use directories and ports of their own, so what is left
does not reach them, but its load can make them refuse.

A scenario is a Node module that exports `prepare(host)` and `run(host)`; `run`
returns the times of one run in milliseconds for each action that names this
scenario, by the name `<feature id>/<action id>`. It gets the addresses of its
host and the paths of the binary and the data directory, and drives the host
from outside: HTTP, WebSocket, the CLI or a page in Chrome. It uses the data
directory for what an operator does there: read the credential of the CLI, and
change `config.json` while the host is stopped. The same script therefore
measures old and new code, and a change inside the code cannot change what is
measured. A scenario that needs an approval gives it on its own temporary host,
by the console request that `scripts/approval-gate.sh` sends.

Each side has one Node process, which runs `scripts/scoreboard/run.mjs` with the
path of the scenario. The runner writes one command on a line of its standard
input, `prepare` or `run`, and reads one line of JSON from its standard output:
the times or an error. While a command runs, the scenario can ask on the same
lines for its host to be stopped or started, which the scenario that measures
the start of a host needs. So only the runner starts hosts, and it ends them
when a scenario fails, takes longer than two minutes for one command or is
interrupted. Then the scenario gives no result (rule 45), and neither do the
actions after it. The Node process has the environment of its host and
`FLATS_URL` with the address of that host, so a CLI command that talks to a host
talks to that one. The commands `install`, `uninstall` and `update` do not: they
change the login service of the user, whatever the environment says. No scenario
may start them, and a review of a new scenario checks that.

When `prepare` or the first run of the new scenario fails on the old build, the
old side starts again with an empty data directory and the scenario that the
rows of the old commit name for the first of these actions, taken from that
commit with its helpers (rule 39). The driver and the runner are always the new
ones. An action that only the new scenario knows then has pairs without an old
time. When the old commit has no scenario for any of them, or the old one fails
too, every pair is without one. The gate accepts that for new actions only.

### Slowing a side on purpose

The trial needs no slower product code. The slowed side runs the same build, and
the runner puts a delay where the action waits. The current runner implements
only one slowing mechanism: a loopback proxy that holds each answer, for HTTP
and WebSocket actions. It has no busy loop in a page for key presses or frames.

The proxy does not parse an answer into requests, chunks, messages or pages.
Every nonempty part it reads from the host becomes due the configured delay
after that read. Parts already due go on in read order. The end-to-end effect
of a delay need not equal it or grow linearly with it, so the trial measures
that effect. The size that rule 42 needs comes from the pooled median of the
complete times of both sides of the 20 undisturbed pairs of the same trial.

The probe delay is the intended slowdown or the undisturbed median, whichever
is longer, capped at 500 ms. Three probe pairs measure it. When the effect is
not positive, calibration is impossible and the probe delay is the fallback.
The final sequence still runs once. When the effect is positive, the first
candidate is proportional to the measured effect and is clamped only to 0.1 ms
and 500 ms. At most three calibration rounds of three pairs follow. A round
stops when its effect is within 10% of the intended slowdown. Otherwise the
next candidate is the geometric mean of the current delay and the proportional
correction, or twice the current delay after a non-positive effect. These
later candidates first stay between half and twice the current delay; only the
result is bounded by 0.1 ms and 500 ms. Selection of the 500 ms cap ends
calibration. The final candidate
after a third miss is still used. Exactly one final sequence of 10 slowed
pairs decides the action. Probe and calibration pairs never count in it.

The proxy sleeps until at most 1 ms before a part is due and spins only during
that precision window. When a sleep wakes early, it sleeps again while more
than 1 ms remains. It never sleeps for a negative duration. Kernel preemption
can still extend any wall-clock section; the limit is on the programmed spin,
not a real-time guarantee. This scheduling change does not alter byte order,
buffering, connection lifecycle or the per-read due-time rule.

Both sides of a trial go through a proxy, so that the proxy itself is in both.
It listens on `[::1]`, on the port on which the host listens on `127.0.0.1`. The
host refuses requests whose `Host` header names another port than its own, which
protects the console against pages that rebind a name, and accepts both
addresses. `measure` uses no proxy. A scenario with several actions runs its
probe, calibration and final pairs once for each of them, in sorted action
order, with the delay sized for that action, and only that action is judged on
them. The 20 undisturbed pairs serve all.

Every trial pair belongs to one global sequence in execution order. Its start
is immediately before its rule-41 calm check, and its end immediately after
the second side returns. The raw record writes these boundaries in
`pair_walls_ms`, so the gaps for proxy reconfiguration, logging and scheduling
count as well. Before a pair the runner derives one deadline from the earlier
of two limits: 60 seconds after the start of the first pair of its five-pair
window and ten minutes after the trial start. The same context governs both
sides of the pair. The runner checks it before the calm check and again before
the first side, and checks the measured end after the pair. A stop prints the
matching row-ready sentence: `A reliable measurement needs longer than the
five-pair comparison wall time.` or `A reliable measurement needs longer than
the trial wall time.` The trial command does not edit rows. The measurement
workflow copies that sentence into `not_measured` for every newly unmeasured
action of the scenario.

An action that does not pass keeps `scenario` in its row and gets
`not_measured` with the reason, and `run` leaves it out; a later trial of the
scenario then skips it, and ends with an error when no action is left. The
gate asks for no comparison of an action that is `not_measured` at `main` and
in the merge. One that was measured at `main` and is `not_measured` in the
merge got worse (rule 19).

A sound scenario passes the trial nearly always when its runs vary by about 5%,
and only about half the time at 10% (simulation during the design review). A
scenario that varies more needs more samples in each run.

### Frames and key presses

The time between frames comes from animation-frame timestamps in a window,
because headless Chrome paces its own frames. `display_hz` is part of the
result, and below 100 Hz the tool records no reference value. The work for each
frame is the main thread's task time during the run, from Chrome's performance
counters, divided by the number of frames. It leaves out painting on other
threads; the report says so. The trial of the first Board scenario decides
whether this number is steady enough. If it is not, frame actions stay "not
measured" until a design change is reviewed. Typing is measured the same way:
the time from the key press to the next frame that shows the character, and the
task time between the two for the comparison.

## Generated pages

- `README.md`: how to read the scores and their conditions (rule 17), then one
  line for each area with the number of features, proven and stated
  requirements, features that meet every target, features that miss one,
  features not fully measured, and features without a speed score. A feature
  that misses a target counts as missed, also when other actions are not
  measured.
- Area pages: a table with feature, correctness, speed, the slowest action
  with its time and target, and links; then for each feature the requirements
  that are not proven. Design and Board share a page with two tables.
- `map.md`: a Mermaid graph of the areas with the number of links, one graph
  for each area, and a table of links between areas.

Pages hold no generation date, so the same input always gives the same bytes.

### Scenarios of Websites and pages and of the Shared platform

They use no page and no generated data. A scenario of the Shared platform first
puts 100 small websites live (rule 20), so that a start has something to restore
and a list has addresses to show. "Request" is one HTTP request on a connection
that stays open, from sending it to the last byte of the answer. A scenario
that sends many requests to one flat raises the limit of requests per second
and flat, which would otherwise end it.
A run gives p95 or the maximum of its samples, or their median when it has fewer
than 20 (rule 35).

| Scenario | Action | What is timed | Samples in a run |
| --- | --- | --- | --- |
| `site/static.mjs` | `site.static/upload-to-live` | Save a Draft of 10 MB of random bytes, request its version and approve, request its deployment and approve, until the address answers with the new page | 3 |
| | `site.static/rollback` | Request a rollback to the version before and approve, until the address answers with the old page | 4 |
| `site/pages.mjs` | `site.pages/read-page` | Request for a page of 1 MiB | 100 |
| `site/runtime.mjs` | `site.runtime/small-request` | Request that an app answers with a short text | 200 |
| `site/runtime-db.mjs` | `read-row`, `write-row` of `site.runtime-db` | Request in which an app reads one of 1,000 rows by its key, or adds a row | 200 each |
| `site/runtime-files.mjs` | `read-file`, `write-file` of `site.runtime-files` | Request in which an app reads or writes one file of 10 KiB | 200 each |
| `site/runtime-websocket.mjs` | `site.runtime-websocket/echo-message` | One message of 100 bytes to an app and back on an open connection | 200 |
| `site/runtime-wasi.mjs` | `site.runtime-wasi/small-request` | Request that a WASI program of less than 1 KiB answers with a short text | 200 |
| `site/runtime-cold-start.mjs` | `site.runtime-cold-start/cold-start` | Open a preview of a small app whose live version runs, until the preview answered its first request | 4 |
| `platform/visibility.mjs` | `platform.visibility/approve-until-reachable` | Approve that a Private flat becomes Public, until its Public address answers | 20 |
| `platform/sign-in.mjs` | `platform.sign-in/request-with-token` | Request for the status of the host with a client token | 200 |
| `platform/cli.mjs` | `platform.cli/list-100-flats` | `flats list`, from its start to its end | 40 |
| `platform/mcp.mjs` | `platform.mcp/get-flat` | Request with one `get_flat` call | 200 |
| `platform/config.mjs` | `platform.config/apply-setting` | Save another upload limit in the console, until the status of the host names it, 20 ms after the previous one | 60 |
| `platform/store.mjs` | `platform.store/start-host` | Start the host with 100 websites, until its status and the last website answer | 5 |

- A preview starts a worker of its own and needs no approval, so it shows a cold
  start from outside. The host has a pre-started worker again about one second
  after the last one was used ([Fast worker cold start](worker-cold-start.md)).
  The scenario therefore waits 1.6 seconds between two previews, outside the
  timed part. That allows four samples in a run and 20 in the reference. The
  host keeps such a worker only while an app runs, so the scenario has a live
  one beside the Draft. Opening the preview also copies the live data and sets
  up an address, so the time is a little longer than the start that the target
  of [Fast worker cold start](worker-cold-start.md) is about. Nothing outside
  the host shows whether the worker was ready. A sample that had to do without
  one counts like the others.
- A host without a network provider cannot make a flat Public. The scenario of
  `platform.visibility` uses the `proxy-public` provider, whose listener and
  address it sets in `config.json`. The listener is on loopback, and the address
  under `example.org` is only sent as `Host` header. No request leaves the
  machine.
- Each run of `site/static.mjs` uses a new flat and deletes it afterwards,
  because a flat keeps at most 20 versions.
- `site.runtime-fetch/fetch-host-part` stays "not measured". The host refuses
  calls of an app to a private or loopback address, and no setting allows one,
  so the only call that could be timed goes through the internet.
- The console actions `open-cold` and `open-warm` of `platform.console` and
  `approve-until-shown` of `platform.approvals` need a page and come with
  delivery 6.

A Go test runs every scenario twice on its own host, without judging the times,
so that a change of the API that breaks a scenario fails in the pull request
that makes it. It skips when Node is missing, like the tests of the web clients.

## Delivery

1. Rows for all areas, pages, map, every command except `measure` and `trial`,
   the gate without 25.5 and the slower part of 25.6, both CI jobs, and the
   workflow instructions that tell agents to add the row first.
2. `measure`, `trial`, results, the rest of the gate, and the scenarios of
   Websites and pages and of the Shared platform actions that need no browser.
3. Scenarios of Board, and with them what the first scenario of a page needs:
   reference data from a generator (`data`), Chrome, the fields `browser` and
   `display_hz`, the two numbers of rule 40 and the slowing inside a page. Until
   then `measure` and `trial` refuse an action with `data`. The scenarios use
   the generator in `internal/board/benchdata`. Page helpers of
   `scripts/board-perf/lib.mjs` that they need move to `scripts/lib/`, and
   `board-perf` imports them from there. The measuring code is written anew,
   because `board-perf` prints a report on one host and does not return the
   times of one run.
4. Scenarios of Notebook.
5. Scenarios of Sheet.
6. Scenarios of Design, Documents and the operator console.

Between these deliveries, an action whose area has no scenarios yet says so in
`not_measured`. The rows of the first pull request have no earlier rows to be
compared with; after it, a new action without times needs an acceptance (25.8).
The speed rules apply to a feature from the moment it, or a feature it names
under `scored_by`, has a scenario. `scored_by` is read from the row at `main`
and from the merged one, and the features of both count.

Each delivery updates the "Current state" of the spec page. The first one sets
the status of both pages to `partly implemented`. Deliveries 3 to 6 each add a
section to this page on their scenarios: what each one does, its reference data,
its samples for each run and how it is slowed for the trial. The last one sets
the spec page to `implemented`, moves what this page says about files, formats
and measuring to `docs/internal/scoreboard.md`, and removes this page, as the
index of the specs asks.

## Verification

| What | How |
| --- | --- |
| Row validation | Table tests with one broken row for each rejection |
| Scores | Expected scores worked out by hand for rows with proven, partly proven, not built and unproven requirements, and for actions at, below, above and far from their target, unmeasured and partly measured |
| Messages and report | The expected text for each finding, compared as a whole; the notice for each place that judges a pull request |
| Output of the recorder | Recorded `go test -json` output of a timeout and of a data race, next to what `go test` prints for them |
| Each part of rule 25 | A test repository made in a temporary directory, with one commit for each case, and `gate` run on it: missing owner, missing rule, the same number under another heading, stale page, proof swapped for another, a contract page section that no row names any more, a proven rule that was dropped, reworded, renumbered or moved to another page, with and without its proof, rows of `main` that cannot be read or that have a field under another name, scenario removed, target raised, statistic changed, owner changed to a feature without a scenario, a feature taken out of `scored_by`, a comparison for only one of two actions, a measured action marked `not_measured`, an action that already was `not_measured` at `main` and needs no comparison, file changed after measuring, action renamed without old times, new feature without proof, new action whose trial failed |
| Changed features | The same repository: a source and its generated file, the generated file alone, a package lock file with the generated file, a unit test of the editor with the recorded hash, the same change after measuring, a shared helper of the scenarios, a generator of reference data, a feature that is scored by another |
| Acceptance | The same repository: accepted finding; the same after one more finding, after more changes to an unmeasured feature, after a second raise of the target, and after the action of an accepted raise is also marked `not_measured`; a code for a finding that cannot be accepted. The permission filter has a test with recorded API answers for a writer, a reader, an app and an error, and with a pull request from a fork. In the draft pull request, the workflow's own token looks up the access of the author once, and the answer replaces the recorded one of the writer, with an invented login |
| Forms of check | For each form that counts, one removed and one skipped check, on real `go test -json` output and real script output; a test skipped in one job and passed in another, with and without `job`; a job that failed, and one that was skipped with and without a right to be; a script that CI only checks for syntax; a test that runs large on `main` and small on a pull request |
| Failing jobs stay red, and a lane that runs again replaces its results | Commits in the draft pull request that skip and then break one test of `internal/config`, which runs on Linux and on Windows, and break one step of the Windows smoke script, on purpose; undone by revert commits before review |
| Windows smoke output | The recorded file of the draft pull request holds the `==` lines and the final `PASS` line |
| Older branches | `gate` on a merge whose second parent predates `docs/scoreboard/` |
| Old build with the old scenario (rule 39) | A new scenario that the old build cannot run: the old side is measured with the old scenario, the result says so, and an action that existed before still fails without times for the old side |
| Refusal (rule 41) | The runner with recorded load and power readings: busy, on battery and run as background work, each at the start, before the third pair of the second of two scenarios and after the last pair of one; still busy five minutes after the builds. Only a scenario that ended before writes a result |
| What the host and the scenario inherit | With `FLATS_CONFIG`, `FLATS_DATA` and `FLATS_TOKEN` set for the caller, the host gets exactly the variables named above, and the Node process only `FLATS_URL` besides |
| An early end | A call that is cancelled during a command leaves no host and no Node process. `trial` on the reference machine, ended with each of the three signals in the middle of a pair: no process of the call runs and its directory is gone |
| The tool's own load | On the reference machine, a comparison of two scenarios that starts with an empty Go build cache ends with results, in the task report |
| Private data | A run whose user name, host name, home directory and temporary path are planted as marker words. The result files hold no marker, and no field outside the fixed list of the section "Results" |
| Slowing | The proxy with a host that answers in one part and in several: every answer is late once by the delay, a connection that the host closes is closed for the client, and nothing is left running |
| Scenarios keep working | The Go test that runs each scenario twice |
| Rule 35 | Table tests with recorded pairs at 1%, 8% and 50% of the target, ties, one slow outlier, a missing side, and five pairs added to five |
| From measuring to the gate | In a temporary clone that is never pushed: one commit that changes the code of a request without slowing it, and a second one that adds a wait of the size of rule 42 to it. `measure` and `gate` run on each. The first passes. The second fails with 25.6 for that action |
| Scenarios | The trial of rule 42, with its raw times in the task report. Table tests with recorded pairs of a scenario of two actions, of which one passes |
| Cost | The time of the comparison that the success criterion names, in the task report |
| Pages | `generate` twice gives the same bytes; a feature of which one action was measured again later shows two dates; `make docs-verify` |
| Rows match the specs and the tests | An independent reviewer samples every table: from the spec rule to the row, and from the row to the test |
