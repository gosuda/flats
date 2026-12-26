# Feature scoreboard

Status: partly implemented

## Summary

The scoreboard is a table of every Flats feature with two numbers: how many of
the rules its spec states are proven by automatic checks, and how fast it is
against its targets. A feature map records which features depend on each other.
Both live in the repository. A pull request that adds a feature adds its row
first. A pull request that breaks a check, loses a proof or makes a feature
slower does not pass.

The maintainers use it to choose what to improve. It is development tooling:
the `flats` binary does not contain it, and it says nothing about a running
host.

## Words used here

- **Feature**: something a user, an agent or an operator would name, such as
  "Inline databases". Not a Go file or a layer.
- **Row**: the entry of one feature.
- **Requirement**: one numbered rule or one success criterion of a spec page.
  Where a feature has no spec page, one statement of a contract page: a
  paragraph, a list item or a table row. Rule 5 says what is exempt.
- **Measured action**: one action of a feature that someone waits for, with a
  target time.
- **Scenario**: the script that performs one or more measured actions against a
  built `flats` binary and reports their times, with the generator of its
  reference data.
- **Shipped file**: a file that is compiled into or embedded in a release
  binary, or a source from which such a file is generated.
- **Changed feature**: a feature that owns a shipped file the pull request
  changes, before or after the change, or whose scenario it changes. Rule 30
  covers generated files.
- **Linked feature**: a feature that a changed feature depends on, or that
  depends on it, by one direct link.
- **Reference machine**: the one machine whose times fill the tables.

## Areas

1. Every feature belongs to one area: Notebook, Sheet, Design and Board,
   Documents, Websites and pages, or Shared platform. Design and Board is one
   area with a table for each.
2. The first version covers every area.

## Rows

3. A row holds the feature's id, name, one sentence on what a person or agent
   can do with it, the shipped files it owns, its requirements, its measured
   actions or the reason it has none, and its links. An id never changes
   meaning and is never reused.
4. At least one feature owns every shipped file, or the file is on the list of
   unscored files with a reason. A file may have several owners.
5. Every numbered rule and every success criterion of a page in `docs/spec/`
   whose status is `implemented` or `partly implemented` is a requirement of at
   least one row, or is on the unscored list with a reason. Technical design
   pages, `planned` and `proposed` pages and sections headed "Open questions"
   are exempt. No other heading exempts anything. A section that only explains
   or plans is on the unscored list by its page and heading, and only when the
   rules state everything it promises. Such sections give principles, decisions,
   definitions, examples of use, how a change was verified, which other pages it
   changes, or its delivery steps. A page about development tooling, such as
   this one, is on that list as a whole.

   A feature without a spec page takes its requirements from named sections of
   contract pages. Every statement directly under such a heading is then a
   requirement, or is on the unscored list with a reason.
6. A requirement names its page, the heading it stands under, its rule number or
   criterion, and the first words of its text. Many pages start counting again
   under a new heading, so the number alone is not enough. The check compares
   the words with the page, so renumbering a page cannot silently move a proof
   to another rule. A statement of a contract page has no number: its first
   words must fit exactly one statement under the heading. Rows never name line
   numbers.

## Correctness score

7. A requirement is **proven** when automatic checks named by the row cover
   everything it states. When they cover a part, the row says what is missing,
   and the requirement counts as not proven. A rule that is not built yet is
   shown as "not built" and left out of the score. The row then quotes the words
   of the page's "Current state" that say so, and the check looks for them.
8. The correctness score is the number of proven requirements divided by the
   number of requirements, in percent, rounded down. The table shows both
   counts, and the area page lists what is not proven and why. A feature whose
   row holds no requirement shows "no requirements listed" instead of a score.
9. A check counts only when CI runs it without a person and the scoreboard can
   see that it ran and passed. A check that a person starts by hand proves
   nothing here. Neither does a check whose skipping nobody would notice. For a
   Node test, the scoreboard sees that the Go test or the job which the row
   names for its file passed. In the source it reads that the file holds the
   case and none of the usual ways to skip one. That the Go test starts this
   file, and that nothing else keeps the case from running, is for the reviewer
   to notice.
10. On a pull request, a named check fails the pull request when it failed in
    any job, or when no job ran it without skipping it. A row marks a check that
    proves something only in one job, or that CI runs only on `main`. Then only
    that job's results count for it, and a check that runs only on `main` is
    held to this rule in the run of `main`.
11. A stated limit that is not a speed (memory, size, count, a timeout, a
    deliberate wait, a budget for worst-case input) is a requirement, not a
    measured action.
12. The score says how much of the written specs is proven. It cannot say
    whether the specs promise the right things, or whether a named check is a
    good one. A reviewer judges the second when a row changes.

## Speed score

13. The score of one measured action is target divided by measured time, in
    percent, rounded down, and at most 100.
14. The speed score of a feature is the lowest score among its measured
    actions. When only some are measured, the table says how many.
15. An action without a result shows "not measured". It is never 0, never 100
    and never part of an average. A feature that nobody waits on shows "no
    speed score" and the reason.
16. The tables show times from the reference machine only, each with its date
    and the commit of `main` it was built on. An action that a later run did not
    measure keeps its earlier time with that date and commit. A result older
    than the feature's present source is marked "older source".
17. The scoreboard measures on its own conditions: one reference machine,
    desktop Chrome in a 1440×900 window, and a loopback connection, with
    emulated 50 ms round trips and 50 Mbps for opening a page. Specs name other
    conditions, such as a slower laptop or a tailnet. A score of 100 therefore
    means "target met under the scoreboard's conditions". It does not replace
    the criterion of the spec, and every page of the scoreboard says so.

### Targets

18. A target comes from the feature's own spec when it states one, or else from
    the limit that a test or a gate of the feature already holds. Otherwise the
    kind of action decides:

    | Kind of action | Target |
    | --- | --- |
    | Moving things on screen (pan, zoom, scroll, drag) | p95 frame time of 16.7 ms or less |
    | Typing | p95 of 16.7 ms or less from the key press to the character |
    | Opening | 1.5 s or less with a warm cache, 3 s or less with a cold one |
    | Your own action shows its result | p95 of 200 ms or less |
    | Someone else's change shows on your screen | p95 of 200 ms or less |
    | An occasional larger action, such as restoring an old revision | p95 of 1 s or less |
    | Exporting or importing a whole reference file | 3 s or less |
    | One small read or write by an agent, the API or the CLI | p95 of 200 ms or less |
    | Unsaved edits are saved after the connection is back | 1 s or less from the new connection |
    | A page or app request, measured at the host | p95 of 50 ms or less |

    Where a spec states a time without a statistic, the statistic is that of its
    kind in this table, or the median when the kind names none. When the spec
    sets a limit that has to hold every time, the statistic is the maximum,
    whatever the kind. A limit from a test or a gate keeps the statistic that
    the test applies, which is the maximum when every single run has to meet it.
    Such a limit can be looser than the table. A spec that states a time
    replaces it. One list of all measured actions, their statistics and targets
    is part of the rows.

19. Raising a target, changing a statistic, removing a measured action or its
    scenario, marking an action "not measured" that was measured before, or
    taking a feature off a list of rule 27 counts as getting worse (rule 25.6).
20. Reference data: the board, notebook and sheet are measured on the data
    their specs define. A document is 100 KiB of Markdown. A design has 30
    artboards of 1440×900, 20 notes and 10 MiB of assets. The shared platform
    is measured on a host with 100 flats.

## Feature map

21. A link says that one feature calls another, or shares its store, its
    protocol or its interface. A link names the file that shows it.
22. The map shows how the areas depend on each other, and for each area which
    features are linked. It is generated from the rows.
23. Only direct links count when a pull request is checked. Nearly every
    feature reaches nearly every other one through indirect links.

## What a pull request must show

24. The check looks at the result of merging the pull request into `main`, and
    compares it with `main`. Which features are changed follows from the files
    the pull request itself changes.
25. It fails when:
    1. a shipped file has no owner, a rule, criterion or statement of rule 5
       has no row and no reason, or a row names a file, test, rule or feature
       that does not exist;
    2. the generated tables or the map do not match the rows and results;
    3. a check named by any row failed, was skipped or did not run;
    4. a requirement that was proven on `main` is not proven any more, left the
       rows or names another item. It keeps its id for good, also when its item
       moves or gets new words. New words need checks that prove them. It may
       move to a feature that did not have the id when the words of its item
       stay the same. Dropping a proven item needs an acceptance (rule 31), also
       when another item says the same. So can a change that looks like a drop:
       new words that `main` already had in another item, new words with the
       number of an item that is gone, a move that turns a rule, a criterion or
       a statement into another of the three, a move to another page while
       another item that said the same moves, changes or goes, and a move on a
       page while another item of that page does. When the id and the checks of a
       dropped item go to an item that is new, or that had no proof and gets new
       words, the drop looks like a rewording. The report lists it, and the
       reviewer decides (rule 26). A requirement that was never proven may move
       to the unscored list, but may not leave both while a page still states
       its item. Rows on `main` that cannot be read fall under this rule, too;
    5. a measured action of a changed feature has a scenario but no speed
       comparison that belongs to the pull request's present content. An action
       that its row marks "not measured", on `main` and in the merge, needs
       none. A new action with that mark falls under 25.8 only;
    6. a measured action became slower, or got worse as in rule 19;
    7. a new feature has no proven requirement;
    8. a new measured action has no times. A result from any machine will do.
       When it cannot be measured yet, because its scenario failed the trial or
       its area has no scenarios so far, the row says so, and a maintainer
       decides (rule 31).
26. Checks run for the whole repository, so linked features are always included.
    The report names the changed and the linked features, their scores before
    and after, and the hand-run checks that exist for them, so that the reviewer
    knows what else to look at. It also names each requirement that was proven
    on `main` and whose item has other words now, so that the reviewer can
    compare them with the checks. That includes what belongs to the item below
    its first paragraph: indented text, such as a list or a table, and code
    blocks. A change of white space, of a link target or of a bold mark does not
    count.
27. Speed comparisons are needed for changed features only, not for linked
    ones. A row without a speed score can name the features that measure its
    speed, such as concurrent editing, which is measured under live updates.
    When it changes, those features are compared.
28. A low score never fails a pull request, also not for a new feature that
    misses its target. Getting worse does.
29. A pull request that changes only spec or research pages runs no tests.
    Then 25.1, 25.2 and 25.4 apply and the rest does not.
30. A generated file, such as the bundle of the document editor, has a short
    list of features that stand for it. When the pull request also changes
    sources of that file, the changed features are the owners of those sources.
    When it changes without them, they are the features on that list. The list
    also stands for the files that pin the dependencies and the build of the
    generated file, so a dependency update compares these features. A file that
    only records a hash of the inputs needs no comparison by itself. A change of
    `go.mod` or `go.sum` alone needs no comparison, and neither does a change of
    helper code that several scenarios share. The report says so, and the full
    run before the next release covers it.

### Accepting that something gets worse

31. A person with write access to the repository can accept findings of 25.4,
    25.5, 25.6 and 25.8. The report ends with a code computed from exactly those
    findings and from what they were found in: the changed content for a missing
    or slower comparison and for an action without times, the old and the new
    value for a target or statistic. The person comments
    `/scoreboard accept <code>` and runs the check again.
32. The acceptance covers these findings only. When a later commit adds a
    finding, or changes the content or value of one, the code is different and
    the check fails again. 25.1, 25.2, 25.3 and 25.7 cannot be accepted. When
    the check cannot establish who commented and what access they have, nothing
    is accepted. Nothing is accepted on a pull request from a fork either; a
    maintainer can push its branch to this repository and open it from there. An
    agent comments only when the maintainer said so for that report.
33. A pull request that changes the scoreboard's own code, scenarios or
    workflow is judged by its own version of them. The report says so at the
    top, and the reviewer reads those changes before trusting the result.

## Speed comparison

34. A comparison builds the flats binary of the pull request and of the commit
    it branched from, and measures both on the same machine, taking turns, five
    pairs of runs. Any machine will do, because only the difference counts.
35. A run gives one number: the action's statistic over the run's samples, or
    their median when the run has fewer than 20. For each pair, the ratio is new
    divided by old and the difference is new minus old. An action became
    **slower** when the median ratio is at least 1.10, the median difference is
    at least 2% of the target or 4 ms, whichever is less, and the new build is
    slower in at least 80% of the pairs. Before the tool reports that, it
    measures five more pairs and applies the same rule to all ten.
36. The smallest difference that counts is therefore 0.3 ms for a frame or a key
    press, and never more than 4 ms. Below it a difference passes, whatever the
    ratio. With fewer than 20 samples in a run, a slowdown that hits only the
    slowest cases passes too. The report shows every ratio, also of actions that
    pass.
37. A comparison belongs to the content of all shipped files, scenarios and
    their helper code that the pull request changes, before and after. Any later
    change to them makes it out of date, also when the file belongs to another
    feature. Changes on `main` to other files do not, and neither does a change
    of a file that only records a hash (rule 30).
38. Measuring again for the same content adds its pairs to the earlier ones.
    It does not replace them.
39. When the new scenario cannot run on the old build, the tool measures the
    old build with the old scenario and the report says so. An action that
    existed before needs times from both sides. Only a new action may have none
    for the old build.
40. Frame times and the delay after a key press move in steps of the display's
    refresh, so these actions have two numbers. The score uses the time that a
    display of 100 Hz or more shows. The comparison uses the main thread's work
    for each frame or key press, which does not depend on the display.
41. The tool refuses to measure on a busy machine, on battery power and when
    macOS runs it as background work. After building, it waits up to five
    minutes until none of these holds and the load is clearly below its limit.
    It looks again before each pair and after the last one, and stops when that
    has changed. The scenario it was running then gives no result; scenarios it
    had finished keep theirs. Every result records the kind of machine, the
    operating system, the browser, the load before and after, the power source
    and the raw times.
42. The times of an action count only after a trial of its scenario: 20 pairs of
    the same build, and 10 pairs in which one side is slowed on purpose by 25%,
    or by 2.5 times the smallest difference that counts when that is more. No
    five consecutive pairs of the same build may be called slower, and every
    five consecutive pairs with the slowed side must be. The trial records how
    much slower that side really became, and counts only when that is within a
    fifth of the intended amount. When a scenario measures several actions, each
    gets its own 10 slowed pairs and its own verdict. An action that has not
    passed stays "not measured", also when another one of the same scenario has.
    The trial shows that a scenario is usable, not how often it errs. A false
    alarm in later use sends the action back to its trial.
43. The runs of one comparison of five pairs take at most 60 seconds, and a
    trial at most 10 minutes. When a reliable measurement needs longer, the row
    says why.

## Before a release

44. Before each release the maintainer runs every scenario on the reference
    machine, comparing the release candidate with the previous release. This
    fills the tables and finds slowdowns that were too small to notice in each
    pull request. It informs the release decision; it does not block it by
    itself.

## Errors and limits

45. A scenario that fails, times out or loses its browser gives no result. It
    is not a time, and it does not count as slower.
46. A message that fails a pull request names the feature, what is missing and
    the command or the line that fixes it. A pull request that branched before
    the scoreboard existed gets the same messages.
47. Results are written by the person or agent who made the change. The check
    proves that they fit the source; it cannot prove that they were measured
    honestly. The reviewer can repeat the command on another machine.
48. The tool uses only loopback addresses, its own temporary data directories
    and disposable browser profiles. It never touches an installed Flats host.
    One command is different: in GitHub Actions it reads the comments of the
    pull request and the access of their authors from the API of GitHub (rule
    31), and nothing else. Results hold no user name, host name, path or
    address.

## Not included

- A web page or dashboard for the scores.
- Improving low scores. That is separate work, chosen from the tables.
- One number for a whole area or for Flats.
- Times from phones, tablets and Safari. Their requirements stay listed as not
  proven.

## Success criteria

| Criterion | Target |
| --- | --- |
| Coverage | Every shipped file has an owner or a reason, and every rule, criterion and statement of rule 5 is in a row or has a reason. |
| Honest checks | For each form of check that counts, a named check that is removed or made to skip fails the run that should have shown it. For a Node test this means a case that left its file, or one of the usual ways to skip a case in it (rule 9). |
| Missing row | A pull request that adds a shipped file without an owner fails, and the message names the file and the features that own its neighbours. |
| Lost proof | A pull request that loses the proof of one item and adds a proof of another item fails, also when it changes the words, the number or the page of the item. |
| Slower | A pull request in which an action became slower by the amount of rule 42 fails. The same pull request without the slowdown passes. |
| No way around | Marking the action "not measured", removing it, its scenario, its owner or the feature named for its speed, raising its target, changing its statistic, or changing a file after measuring fails without an acceptance. |
| Acceptance | An accepted finding passes. It fails again after one more finding, after a change of the content it was given for, and after another change of the target. An acceptance from someone without write access, from an app, or from a person whose access cannot be looked up does nothing. |
| Cost | A comparison of `board.canvas-view`, `notebook.views`, `sheet.grid-viewing`, `docs.editor` and `site.static`, 11 actions in all, ends within 20 minutes on the reference machine, builds included. |
| Everything measured | Every measured action has a result from the reference machine, or the row says why it cannot have one yet. |

## Current state

The first two [deliveries](feature-scoreboard-technical-design.md#delivery) are
implemented: the rows of every area, their correctness scores, the tables, the
map, all checks of rule 25, the comparison of two builds, the trial of a
scenario, and the scenarios of Websites and pages and of the Shared platform
that need no page.

An action of Board, Notebook, Sheet, Design, Documents or the operator console
has no scenario yet, so it is "not measured". These wait for the next
deliveries: the reference data of rule 20 except the host with 100 flats, the
browser and the emulated connection of rule 17, the two numbers of rule 40, and
the criterion "Cost". One call of an app to another server
(`site.runtime-fetch`) cannot be measured on loopback and stays "not measured".

`main` has no required checks. Until the repository settings require the
scoreboard checks, a failing check informs and does not stop a merge.

## Open questions

1. When the repository settings start to require the scoreboard checks. The
   maintainer decides after the checks have run on ten pull requests without a
   false failure.
