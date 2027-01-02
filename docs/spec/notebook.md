# Notebook content type

Status: partly implemented. The notebook type runs end to end, but no success
criterion has been measured yet; see [Current state](#current-state). The
technical design is in
[notebook-technical-design.md](notebook-technical-design.md).

This page sets what the first notebook release (N1) must do, why, and the
rules a notebook keeps. The technical design decides the storage format, the
protocol and where computation runs.

## Summary

A **notebook** (`type: "notebook"`) is a tree of pages that people and agents
edit live. Each page holds a list of blocks: paragraphs, headings, lists,
to-dos, toggles, quotes, callouts, code, dividers, images, links to other
pages, and inline databases. An inline database is a small typed table that
people view as a table or a kanban board, sorted and filtered. People use a
notebook for wikis, notes, trackers and task lists. Agents read it through MCP
as structured data and write pages, blocks and rows the same way people do.

A notebook follows the **Revision model** of
[content-models.md](content-models.md) unchanged. It has no Draft, versions,
previews or publish. Edits apply at once without approval, and history is
kept as revisions.

| Type | Written by | What people change in the browser | Changes reach the URL |
|---|---|---|---|
| `docs` | people and agents | Markdown text | at once |
| `design` | people and agents | artboard layout, text written in the source, tweaks and notes | at once |
| `board` | people and agents | every element of a whiteboard | at once |
| **`notebook`** | **people and agents** | **every page, block, database, row and view** | **at once** |
| `page` | an agent | nothing | after an approved version and deployment |
| `flat` | an agent | nothing | after an approved version and deployment |

## Why

- **No type holds structured data that people keep editing.** A `docs` flat
  is a set of Markdown documents with no structure people can query: a task
  list in Markdown cannot be sorted by due date or grouped by status. A
  `board` is spatial. A `page` or `flat` is written by an agent and changes
  only after approval.
- **Wikis and trackers need both prose and records.** A team keeps a project
  page with its goals and decisions next to the list of its open tasks. In
  N1 both live on the same page: blocks for the prose, an inline database for
  the tasks.
- **Agents should keep these up to date.** An agent that reads a PR
  discussion should be able to add the decisions to the right page and the
  follow-ups as rows in the tracker, without rewriting a Markdown file people
  are editing.
- **Hosted notebooks need accounts and outside servers.** Flats already has a
  single binary, Private networking, the Revision model and MCP.

## Users and scenarios

| User | Scenario |
|---|---|
| An operator keeping notes | Writes meeting notes and a reading list, nests them under a few top pages and finds them again from the sidebar. |
| A small team (tailnet members) | Keeps a team wiki and a task tracker in one notebook, and edits the same page at the same time. |
| An agent | Turns a Markdown summary into blocks on the right page, adds rows to a tracker, and reads the tracker filtered by status. |
| An outside viewer | Reads, read-only and live, a notebook the operator approved as Public. |

A typical flow:

1. An agent creates a notebook with `create_flat {type: "notebook"}` and gives
   the user its Private URL.
2. The user adds a page "Release 0.16", writes its goals and adds an inline
   database "Tasks" with Status, Owner and Due properties.
3. The user asks the agent to "add the open items from this PR thread to
   Tasks". The agent reads the database's properties and options, then in one
   write adds the rows. The open page shows them live, and that write becomes
   one revision.
4. Teammates switch the database to its kanban view and drag cards from Todo
   to Done. Each person's edits become their own revisions.
5. Someone deletes a subpage by mistake. A person with write access opens the
   History panel, opens a revision that still has the page, and restores it.

## Principles

1. **Structure people can edit and agents can read.** Every page, block,
   database, row and view is structured data. People change all of it in the
   browser. Agents read and write the same data through MCP, never by
   scraping rendered HTML or editing a serialized file.
2. **Concurrent editing is the default.** Several people and agents edit the
   same notebook at the same time. An edit that passes permission,
   validation, limit, disk quota and guard checks is never refused because
   someone else changed another value at the same moment. When two writers
   change the same value, the [concurrency rules](#concurrency-rules) decide;
   the server's order is final.
3. **Nothing in retained history disappears.** Every page, block, row and
   asset that a retained revision records can be viewed and recovered.
   Intermediate states between revisions, and revisions the quota deleted
   automatically, are not guaranteed.
4. **Text is text.** Notebook content never runs script or HTML. Rich text is
   a list of text runs with a fixed set of marks.
5. **Flats' existing rules apply unchanged.** A notebook does not redefine the
   Revision model, Private and Public access, the actions that need approval
   (visibility changes and deletion), the disk quota or fixed types.

## Content

1. **Explicit type.** A flat becomes a notebook only through
   `create_flat {type: "notebook"}` or a notebook write to a new slug. The type
   never changes, and saves of another type are refused.
2. **Pages.** A notebook is a tree of pages.
   - Each page has an id unique within the notebook, a title (plain text,
     possibly empty), a parent page or none, a position among its siblings,
     and a list of blocks.
   - A page fills the width beside the sidebar, or is narrow. This is the same
     for everyone. A new page is not narrow.
   - Pages without a parent are top-level pages. A new notebook has one
     top-level page.
   - The tree is at most **8 levels** deep: a top-level page is level 1. A
     move or creation that would put any page below level 8, or a page inside
     its own subtree, is refused.
   - Deleting a page deletes its whole subtree. The browser asks for
     confirmation inline, naming how many subpages go with it. Deleted pages
     are recovered from history ([Revisions](#revisions)).
   - A notebook always keeps at least one page. Deleting the last top-level
     page is refused.
3. **Blocks.** A block has an id unique within the notebook, a kind, and the
   fields of its kind. The block kinds in N1:

   | Block | Fields |
   |---|---|
   | Paragraph | rich text |
   | Heading 1, 2, 3 | rich text |
   | Bulleted list item | rich text, child blocks |
   | Numbered list item | rich text, child blocks |
   | To-do | rich text, checked, child blocks |
   | Toggle | rich text (the summary), open by default or not, child blocks |
   | Quote | rich text |
   | Callout | rich text, a tone (neutral, info, success, warning, danger) |
   | Code | plain text, a language label |
   | Divider | none |
   | Image | an asset of the notebook, alt text, a rich-text caption |
   | Page link | a target page id |
   | Inline database | a database ([Databases](#databases)) |

   - List items, to-dos and toggles may hold child blocks, nested up to 6
     levels below the page. Other kinds have no children.
   - Consecutive numbered list items at the same level number themselves
     1, 2, 3 in display. The number is not stored.
   - A toggle's open or closed state in the browser is personal and not
     saved. Its "open by default" field is content.
   - A page link shows the target's current title and follows it on click.
     If the target is deleted, the block stays and shows "Missing page". If
     the page is restored later with its original id, the link works again.
   - **Turning a block into another kind** keeps its id. Only these
     conversions exist:

     | From | To | What is kept |
     |---|---|---|
     | a text kind (paragraph, headings, list items, to-do, toggle, quote, callout) | another text kind | the rich text; fields only the new kind has get their defaults (not checked, closed by default, neutral tone) |
     | a text kind | code | the text without marks; a link keeps its text and loses its target |
     | code | a text kind | the text as one unmarked run |

     Divider, image, page link and inline database blocks cannot be turned
     into another kind, and no block can be turned into them; the menu does
     not offer it. Child blocks stay when the new kind holds children and
     move to the parent level, right after the block, when it does not.
     Turning several selected blocks into a kind is offered only when every
     one of them can take it.
4. **Rich text.** Rich text is a list of runs. Each run has text and any of
   the marks **bold**, *italic*, ~~strike~~, `inline code` and a link.
   - A link is an `http`, `https` or `mailto` URL, or a page of the same
     notebook by id. Other schemes are refused.
   - Rich text never holds HTML, images, mentions or equations.
   - Line breaks inside a run are allowed (Shift+Enter in the browser).
5. **Assets.** Images are stored as files of the notebook. The host accepts
   PNG, JPEG, GIF and WebP, not SVG. File size follows the host upload limit,
   and pixel count has its own limit. An asset that a retained revision
   references stays as long as that revision exists.
6. **Limits.** Limits apply to the current notebook, and the host refuses an
   edit that exceeds one with the reason. N1 targets, fixed by measurement
   before release ([Open questions](#open-questions)):

   | Limit | Target |
   |---|---|
   | Pages per notebook | 2,000 |
   | Blocks per page, and per database row | 2,000 |
   | Characters of rich text per block | 8,000 |
   | Inline databases per notebook | 200 |
   | Rows per database | 5,000 |
   | Properties per database | 32 |
   | Options per select or multi-select property | 100 |
   | Views per database | 10 |
   | Data per database (serialized row values and the blocks of the rows) | 64 MiB |
   | Data per page (serialized blocks, and its databases) | 64 MiB |

   Each limit is judged on its own. If a lowered limit leaves an item already
   over it, the notebook and rollbacks to its revisions are not refused. Only
   edits that increase how far that item is over the limit are refused.

## Databases

7. **An inline database lives in one block.** It has a title, a list of
   properties, a list of rows and a list of views. Deleting the block deletes
   the database with it. Moving the block moves it. A database is not shared
   between pages in N1.
8. **Properties.** Each property has an id, a name unique within the
   database, and a type. Exactly one property has the type title. It cannot
   be deleted or change type. An open row shows it first, and a table can show
   its column at another place.

   | Type | Value | Empty value |
   |---|---|---|
   | Title | plain text | empty text |
   | Text | plain text | empty text |
   | Number | a finite decimal number, shown with an optional format (plain, comma-grouped, percent) | none |
   | Select | one option | none |
   | Multi-select | a set of options | empty set |
   | Date | a calendar date, with an optional time and no time zone conversion | none |
   | Checkbox | true or false | false |
   | URL | an `http` or `https` URL | none |

   - Select and multi-select options are items of their own, each with an
     id, a name unique within the property and a color. Rows store option
     ids, so renaming or recoloring an option changes it in every row at
     once. Deleting an option removes it from every row.
   - Before the browser deletes a property or an option, it says how many
     rows lose a value and asks. If that number changes before the answer,
     it asks again.
   - Changing a property's type converts each value where a conversion is
     defined (number to text, text to number when it parses, select to
     multi-select, multi-select to select keeping the first option, text to
     select creating one option per distinct value) and empties the rest.
     The options of a property that stops being a select or multi-select are
     deleted. The browser says how many values will be emptied before the
     change applies. The previous values stay in the revision closed just
     before it.
   - Property deletion and type changes also adjust the views that depend
     on them (rule 10a).
9. **Rows.** A row has an id, one value per property, and a list of blocks,
   its **body**. A missing value is the empty value of its type. A new row has
   an empty body.
   - The blocks of a body follow the rules of the blocks of a page: the same
     kinds, nesting, limits and concurrency rules. Blocks move and are copied
     between pages and rows.
   - A body holds no inline database. The host refuses every way to put one
     there, also a move or a copy of a block that has one.
   - A body belongs to its row. It is deleted, copied, undone, restored and
     rolled back with the row, and moves with the database.
   - A row whose body has anything but empty paragraphs is a row with text. A
     table and a card show a mark at its title, which a screen reader reads as
     "Has text". A row is not a page: it is not in the page tree, and no page
     link leads to it.
   - **Move page into this row** moves all blocks of a page to the end of a
     body and deletes the page. The blocks keep their ids, and one undo takes
     all of it back. It is refused for a page that has subpages or holds an
     inline database, so also for the page with the table of the row.
   - Filters and the quick search do not look into bodies.
10. **Views.** Each database has at least one view. A view has an id, a name,
    a layout and its settings:
    - **Table.** Rows as lines and properties as columns. Settings: visible
      properties and their order, column widths, whether text wraps, and, if the
      table groups its rows, a select property and whether empty groups are
      shown.
    - **Wrap text.** With it off a cell shows one line and the rows are lower. An
      ellipsis stands for what does not fit, and a space for a line break. The row
      panel shows the whole value. An open cell still grows, and the note of a row
      that the filter hides (rule 11) keeps a line of its own. A table wraps
      unless its view says otherwise.
    - **Fixed columns.** The handle and the title of a row stay in sight when a
      table scrolls sideways, wherever the title stands in the order of the
      columns. In a table that scrolls sideways the title takes at most 60% of
      the width that shows, and half of it at phone width. This limit does not
      change the stored width. Columns that do not fill the table are stretched,
      the title too, also beyond the limit.
    - **Groups of a table.** Each option of the grouping property has a line
      above its rows, in option order, and "No value" is the last one. The line
      has the number of its rows. It counts as the row count below does, so a
      line above only rows that stay in sight says 0. Inside a group the rows
      are in the order of the view.
    - **Kanban.** One column per option of a chosen select property, plus a
      "No value" column, in option order. Each card shows the title and the
      visible properties with their names. Moving a card to another column sets that
      property's cell of the row. Settings: the grouping property, visible
      properties, and whether empty columns are shown.
    - **Sort.** An ordered list of properties, each ascending or descending.
      Empty values sort last in both directions. Ties keep the manual row
      order.
    - **Filter.** A list of entries that all must hold (AND). An entry is a
      condition, or a group of parts of which at least one must hold (OR). A
      part is a condition, or several conditions that all must hold. Groups go
      no deeper. A condition names a property, an operator and a value:

      | Property type | Operators |
      |---|---|
      | Title, Text, URL | contains, does not contain, is, is not, is empty, is not empty |
      | Number | =, ≠, <, ≤, >, ≥, is between, is empty, is not empty |
      | Select | is, is not, is any of, is none of, is empty, is not empty |
      | Multi-select | contains, does not contain, contains any of, contains all of, contains none of, is empty, is not empty |
      | Date | is, before, after, on or before, on or after, is between, is relative to today, is empty, is not empty |
      | Checkbox | is checked, is not checked |

      Text comparison ignores letter case. Both ends of "is between" count,
      and a last day without a time stands for its whole day. An empty cell
      matches "is none of" and "contains none of", and it matches neither "is
      between" nor "is relative to today".

      The value of "is relative to today" is today, yesterday, tomorrow, this,
      last or next week or month, or the past or next 1 to 3,650 days, which
      include today. A week goes from Monday to Sunday for everyone. Today is
      the day of the viewer's device. If it changes while such a view is open,
      the view shows the rows of the new day within a minute. Nothing is
      written for that.
    - **Manual order.** Each database has one stored row order, shared by all
      its views. Without a sort, a table shows rows in that order and a
      kanban column shows its cards in that order. Dragging a row in a
      table, or a card within or across kanban columns, moves the row in the
      stored order to just before the row it was dropped above, or to the
      end. With a sort, rows and cards show in sorted order and dragging to
      reorder is unavailable, and the view says why; dragging a card to
      another column still sets the grouping cell, and the card lands at its
      sorted place.
    - **Moves in a grouped table.** A row that is dropped on another row goes
      into its group, just before it. A row that is dropped on the line of a
      group goes just before the first row of that group. Alt with the up or down
      arrow moves a row past the one beside it, and at an end of its group into
      the next group that has a line, as its last or its first row. Rows that the
      view hides stay where they are, and in an empty group the row keeps its
      place in the stored order. The place and the cell are one step for undo.
      With a sort only the group changes, and a drop in the own group does
      nothing and says why.
    - **Own filter and sort.** A change of the filter or the sort applies to this
      person only and writes nothing, until the person presses **Save for
      everyone**. That writes both into the view, as one step for undo. The
      filter and the sort are two parts: the part that the person did not change
      still follows the view. **Reset** drops the own parts, and one that is the
      same as the shared one ends by itself. A line below the chips says which
      parts only this person sees, that the shared ones have changed since, and
      that something in an own part was deleted or changed (rule 10a). The own
      parts stay in this tab, also after another view, another page or a reload.
      The host, the address and a copied link never have them.
    - **Quick search.** Each database has a search field, also for readers. The
      view then shows only rows in which the title, a text, a URL, a number, a
      date or the name of an option contains the text, after the filter and in
      the order of the view. Letter case and spaces at both ends do not count. A
      number matches as it is shown, and without its commas. A checkbox never
      matches. A row that matches only in properties that the view hides names
      them, as in "Found in Notes". The text counts while a person types. During
      a composition a single Korean letter at its end does not count yet. Beside
      the field stands how many rows match, as in "12 of 357". Other views of the
      database keep the text. Another page or a reload forgets it, and it is never
      stored or sent.
    - **Row count.** Below a table is the number of its rows, or with a filter or
      a search how many of them match, as in "23 of 357 rows". A row that stays in
      sight only by rule 11 does not count. While rows load there is no number.
    - View settings are content: changing them changes them for everyone and
      is part of history, except for an own filter and sort. Which view
      is open is personal (rule 13). So is which groups of a table are folded: a
      tab keeps that for each view until a reload. A folded group keeps its line
      and its number. It still shows a row that this person is in, with the focus,
      an open cell or an open menu, until the person leaves that row.

10a. **Views stay valid when the schema changes.** Every saved view refers
    only to properties and options that exist, with settings valid for the
    property's current type.
    - When a property is deleted, or its type changes, the same edit removes
      the sort keys, filter conditions and visible-property entries that no
      longer fit it. A kanban whose grouping property is deleted or stops
      being a select becomes a table view with the same name and settings. A
      table loses such a grouping and keeps the rest.
    - When an option is deleted, a condition with several options loses this
      one, and a condition that names no other option is removed.
    - Conditions in a group go in the same way. A group with one part or one
      condition left becomes that one, and an empty group goes. A view whose
      filter has no entry left shows every row.
    - Each view changed this way shows a notice the next time someone opens
      it, naming what was removed. For a filter it says whether the whole
      condition went, one of its options, or a condition of a group. The
      notice is not content and is not saved in history.
    - A view write, from a person or an agent, is checked against the schema
      when it applies, not against what the writer saw. A person's view
      write that names a missing property or option, or a setting that does
      not fit the current type, is applied without those parts and reported
      as adjusted. An agent's call with such a view write is refused whole
      (rule 36).
    - An own filter or sort (rule 10) shows without the parts that would go, and
      shows them again if they come back. After a change of a type a condition
      with a value goes, and one without a value stays if the new type has its
      operator.
11. **Rows that stop matching.** A row added in a filtered view gets the
    values that make it match the `is` and `is checked` conditions of the filter
    that the person sees, so it does not disappear at once. A person's row also
    gets the day of today
    for a condition relative to today, if it then matches every condition on
    that property. A condition in a group gives no value. If a row the person
    added or edited in this view, including a card they moved to another
    column or a row they moved to another group, no longer matches, the view
    keeps it visible to that person until they leave the view, marked as
    hidden by the filter. Other people's views follow the filter at once. A
    row that is added on the line of a group, or above a row of a grouped
    table, gets the value of that group, whatever the filter says, and its
    group opens. A row that the person adds or edits during a search stays, with a
    note, until the text of the search changes. The search gives a new row no
    value.

## Viewing

12. **Layout.** A sidebar lists the page tree. Each page expands and collapses
    its subpages, and the expanded state is personal and not saved. The main
    area shows the selected page: its breadcrumb (ancestors), title and
    blocks.
    - The title, the texts and the databases use the whole width of the page. On
      a narrow page they are at most 748 px wide. The number of rows of a
      database stands beside **New row** if both fit.
    - If a table is the last block of a page, it can take the rest of the
      window. If its rows need more, it ends at the bottom of the window and
      only the table scrolls. If they need less, it ends after its last row. If
      other content leaves it less than 320 px, the page scrolls as with any
      other table.
    - A database row opens in a panel that shows its title, every property
      with its name, and its body below them. The panel stands beside the page,
      and over it when the window is at most 1,100 px wide. In a wider window a
      button in the panel gives it the place of the page too, and back. The
      browser remembers that choice for the device. The top bar stays in reach.
    - Properties that are empty when the row opens fold into one line. One
      that gets a value while the line is closed moves above it and stays.
      Previous and next go through the rows in the order of the open view,
      and are off while a closed toggle hides that view.
    - The panel and History take turns: opening one closes the other.
13. **Routing.** The address of a page is `/#/<page id>`. Opening a notebook
    without a page id shows its first top-level page. An id that does not
    exist shows "This page does not exist" with a link to the first page, and
    for writers a link to History to look for it.
    - `/#/<page id>/<row id>` also opens a row of that page, and
      `/#/<page id>/<block id>` goes to a block. Any other second part is
      ignored.
    - Opening a row adds one step to the browser's history, so Back closes
      the panel. Previous, next and another row add none. Previous and next
      follow the groups of a table, also the folded ones.
    - `?view=<view id>,…` at the end names the open view of each database on
      the page that has more than one. A reload and a copied address open these
      views. A database that is not named keeps its open view if the page was
      open already, and else shows its first one.
    - A click on a tab adds one step to the browser's history. The arrow keys
      on the tabs, and another view beside an open row, add none.
    - A block in the body of a row has no address of its own. **Copy link** on
      it copies the link of the row.
    - A link to a row or a block names no view, so it leaves the open ones of
      that page as they are. An id of no view on the page leaves the address.
    - An open view stays open when people reorder, add or delete others. If it
      is deleted, the first one opens.
    - Until the row is there the panel says "Loading…". A body that is not
      there yet has that text in its place, and the properties do not wait for
      it. If the open row is deleted it says "This row was deleted." For any
      other row that is not on the page it says "This page has no such row. It
      may have been deleted, or moved to another page with its database." A
      row that comes later, or comes back, shows in the panel.
14. **Live.** An open notebook shows every change without a reload, whoever
    made it, including changes to the page tree and to pages other than the
    open one.
15. **Connection state.** The screen always shows whether the notebook is
    saving, saved or disconnected
    ([Disconnection and reconnection](#disconnection-and-reconnection)).
16. **Theme.** The notebook follows the light or dark theme. Callout tones,
    option colors and code stay readable in both.
17. **Phone width.** At about 400 px the sidebar becomes a menu and the page
    never scrolls sideways; only code blocks and table views scroll inside
    their own box. The row panel covers the page, and what it covers takes no
    focus. One button stands for the filters and sorts of a view, tells how many
    there are, and opens and closes them. A tab keeps that for each view until a
    reload.
18. **Accessibility.**
    - With the keyboard alone, people move through the sidebar, open a page,
      move between blocks, edit text, change block kinds, reorder blocks and
      rows, and use every database control.
    - Ctrl or Cmd+Enter opens the focused row, and Enter opens a card. The
      focus goes into the panel. Esc closes the panel, and the focus goes back
      to the row, to the line of its folded group, or to the closed toggle that
      hides it. In a block of the body, as on a page, Esc first selects the
      block and then ends the selection. On a board without
      editing the arrow keys move between cards.
    - While a person presses on a database, the changes of others to it wait
      for the release, so the click counts. They also do not scroll back to a
      focused row, chip or heading that is out of sight. A press beside an open
      form closes the form and counts too, also where the form made the page
      longer.
    - When a person closes a form of a view with Esc or one of its buttons, the
      focus goes back to the chip or the heading that it belongs to, also if
      that was drawn again. If it is gone, the focus goes to the one beside it,
      or to **Add filter** or **Add sort**.
    - What has the focus in a table shows beside the title and not behind it,
      after every key, after a double-click that opens a cell, and when someone
      else changes the columns while it is in sight. A single press scrolls
      nothing.
    - An empty cell is blank until it has the focus or the pointer. A screen
      reader hears "Empty".
    - The arrow keys of a table also stop at the lines of its groups and keep the
      column. On a line, Left goes to the button that folds and Right to the one
      that adds a row. A row that a key moves to another group keeps the focus
      and its height on the screen, as far as the table can scroll. A dropped row
      gets the focus where it lands. A screen reader hears the new group.
    - If a row or a line with the focus goes away, the focus goes to the next one
      below, else to the one above, else to **New row** or the open tab. After a
      line it goes to another line, if there is one.
    - The arrow keys open the tab beside the open one. Enter, Space or Down on
      the open tab opens its menu. After a choice there the focus is on the tab
      of the view that is open then, and for **Rename** in the field of its name.
    - Alt with an arrow key moves the column of a focused heading and the option
      of a focused name. A screen reader hears the new place of a view, a column,
      a shown property or an option.
    - A screen reader reads the page tree as a tree, headings as headings,
      lists as lists, to-dos as checkboxes and table views as tables.
    - Color is never the only way to convey meaning: option colors always
      come with the option name, and another person's activity is also named.

## Editing in the browser

Editing is available on Private routes only.

19. **Writing.** People type into blocks directly.
    - Enter at the end of a block creates a new block below it: a list item,
      to-do or numbered item continues the list, other kinds create a
      paragraph. Enter in an empty list item ends the list.
    - Enter inside a block splits it at the caret. Backspace at the start of
      a block merges it into the previous one when both hold rich text, and
      otherwise selects the previous block.
    - Tab and Shift+Tab nest and unnest a block under the block above, within
      the nesting rules.
    - Markdown shortcuts at the start of an empty block change its kind:
      `# `, `## `, `### `, `- ` or `* `, `1. `, `[] `, `> `, ```` ``` ````,
      `---`. Typing `**text**`, `*text*`, `~~text~~` and `` `text` `` applies
      the mark.
    - While an input method (IME, for example for Korean) is composing,
      remote changes to that block do not break the composition. They apply
      after the composition ends.
20. **Block menu.** Typing `/` in a block, or pressing the + beside an empty
    block, opens a menu of block kinds filtered as the person types. Every
    block has a handle that opens actions (turn into, duplicate, move to
    another page, copy link, delete) and drags the block to reorder it, also
    into or out of a toggle or list. Both menus open right below the line or
    the handle. In the body of a row the menu of kinds has no **Database**
    (rule 9).
21. **Selection.** People select several blocks by dragging across them or
    with Shift and the arrow keys, then move, delete, duplicate or turn them
    into another kind together. A selection stays in the page or in one body.
22. **Paste.** Pasting plain text inserts it into the block. Pasting
    Markdown, or HTML from another application, converts it with the same
    rules as `markdown_to_blocks` (rule 44), keeping only what those rules
    produce. Pasting an image uploads it as an image block.
23. **Pages.** People create a page from the sidebar, as a subpage from a
    page's menu, or as a page link block with "New page". They rename a page
    in its title, drag pages in the sidebar to reorder or nest them, and
    delete a page or change its width from its menu.
24. **Databases.** People edit cells in place, add and delete rows,
    properties, options and views, change a view's sort, filter and grouping,
    drag rows (table, without sort or into another group) and cards (kanban),
    and resize columns.
    - A table that a person adds, with its database or as a new view, starts
      with **Wrap text** off. A copy keeps the setting of its original. A
      table that comes in as Markdown or HTML, also by a paste, starts with it
      on.
    - A resize of the title starts at its stored width or at the limit of rule
      10, whichever is less, and stops at that limit. Only a resize saves a
      width.
    - Leaving a cell without a change writes nothing.
    - Title and text cells keep their line breaks, and a table shows them.
      Enter saves the cell and Shift+Enter adds a line. So does a line break that
      comes without the Enter key, for example from dictation.
    - The row panel edits every property of the row with the checks of a
      cell, also a property that the view hides. Leaving the row saves a value
      that fits its type and offers back one that does not (rule 32).
    - The panel edits the body of the row as rules 19 to 22 say for a page. An
      empty body offers **Write something**, which adds a paragraph and puts the
      caret into it, and **Move a page here…** (rule 9), which asks for the page.
      While the panel stands beside the page, blocks go from the page into the
      open row, also an empty one, and back by dragging. They go from a row to
      any page with **Move to page…**.
    - A filter chip opens its condition or its group. Only its × and **Remove
      filter** remove it, and **Clear all** removes the whole filter in one step.
      In the form, **Or…** adds a part and **And…** adds a condition to a part.
      Each condition then has a × of its own, and nothing changes before
      **Apply**. A second option turns "is" into "is any of", "is not" into "is
      none of", "contains" into "contains any of" and "does not contain" into
      "contains none of". A list of one option is saved with the operator for
      one.
    - A condition or a group that someone else changed or removed meanwhile, or
      whose new property or option is gone, is not saved, and the form says so.
    - The menu of a column heading sorts by the property, filters by it, moves
      it and hides it. Sort keys move up and down. The filter and the sort change
      for this person first (rule 10), and everything else for everyone. A reader
      who cannot write has the filter, the sort and the search too, and only
      these.
    - The menu of the open tab renames, duplicates, moves and deletes the view,
      and copies a link to it. A copy has every setting that the view has for
      everyone, takes the next free name and opens. A reader who cannot write has
      only the link.
    - Tabs and columns also move by dragging, within their database. The view
      settings list the shown properties in their order, then the hidden ones,
      and the property settings list the options. Both have buttons that move a
      line.
    - A property that this person hid returns to its place with its width.
      **Show all** gives it its width too, but puts it where the order of the
      database puts it, as in every other case.
    - A new property gets its name and type first. A new view, a new property,
      and a new order, name, color or format show at once. If the host refuses
      one, it goes away, and the notebook says why.
    - The open settings of a view or a property show what others change in them,
      and keep a text that is typed and not saved. The form of a sort key or a
      filter keeps what the person has chosen in it, and changes only that one.
    - A date can be typed or picked, with or without a time, in a filter, a
      cell and the row panel. One visit to a date is one step for undo. An
      open cell or panel shows a date that another person changes, until
      something is entered.
    - A list of 10 or more options has a field that narrows it.
25. **Personal undo and redo.** As on a board: undo reverses only the
    person's own edits, never other people's or agents'.
    - The unit is one typing run in one block (closed by a pause, a caret
      jump or leaving the block), or one action such as a paste, a move, a
      deletion or a cell edit.
    - If someone else later changed a value the person had changed, undo
      leaves that value and says "Changes other people made later were not
      undone".
    - Undoing a person's own deletion restores the page, block or row with
      its original id, and a row with its body. If one deletion holds more text
      than the undo history has room for, it cannot be undone, and undo says
      so. Then that tab cannot undo its earlier edits either. Other tabs keep
      their history. The text is in History.
    - The undo and redo keys work wherever the focus is. An open text field,
      such as a cell editor or the page title, keeps the browser's own undo. In
      the pickers of a date, undo first takes back what was typed or picked in
      that date and is not saved yet. Redo does not bring it back.
    - The keys also take back changes of the own filter and sort (rule 10), the
      newest first, in every view and page. An edit is newer than these, and
      from then on the keys reverse edits only. What was undone before the last
      such change or the last saved edit cannot be redone. If the changed view
      is not open, the page names it. Readers have the keys for this too.
    - After a row, property, option or view is deleted, or a filter condition or
      a sort is removed or reset, a notice names it and offers **Undo**. It stays
      for 10 seconds, or until Undo would reverse something else. The same notice
      follows **Save for everyone**. It says if the filter or the sort was not
      saved, or only in part, because someone deleted or changed the property or
      option at that moment.
    - Each tab has its own history. A reload or a whole-notebook rollback
      clears it. A tab that cannot keep up gets everything again. It then loses
      the notice, and the keys no longer take back its changes of the own filter
      and sort. A tab that had no connection during a rollback can usually still
      take these back.

## Collaboration

26. **Presence.** Private editors see who else has the notebook open, which
    page each person is on, and the block or cell each person is editing,
    marked with their name. The line of a folded group names who edits in it.
    This mark is not a lock.
27. **Identity.** On Tailscale routes the notebook shows the trusted
    Tailscale identity as verified. On Local and NetBird routes it uses the
    name entered on first opening and shows it as unverified. A value the
    client sends can never earn the verified mark.
28. **Agent activity.** An agent's write appears as a short notice, such as
    "The agent added 4 rows to Tasks", with a brief highlight of what changed.
    Presence is never exposed to agents.

## Concurrency rules

The issue calls the unit of last-writer-wins a *bundle*. This spec calls it a
**value group**: values that only make sense together change together and
are overwritten together.

29. **Value groups.**

    | Group | Contains |
    |---|---|
    | Page title | the page's title |
    | Page place | the page's parent and position among its siblings |
    | Page width | whether the page is narrow |
    | Block content | the block's kind and every field of that kind (rich text, checked, tone, language, asset, alt, caption, target) |
    | Block place | the page or row that holds the block, the parent block and the position |
    | Database title | the database's title |
    | Property | one property's name, type and number format |
    | Option | one option's name and color |
    | Option order | the order of one property's options |
    | Property order | the order of the properties |
    | Cell | one row's value for one property |
    | Row place | the row's position in the stored order |
    | View | one view's name, layout and all its settings |
    | View order | the order of the views |

30. **Different values all apply.** If one person retitles a page while
    another types in one of its blocks, both stay. Two people editing
    different blocks, or different cells of the same row, both stay.
31. **In the same group, the last write stays.** When two writers change the
    same group, the value the server received later stays. Text inside one
    block is not merged character by character in N1: the later block
    content wins whole.
    - The person whose text was overwritten gets a notice. Its **Keep my
      text** action inserts their overwritten text as a new block right after
      the original. This text can be kept only while that tab remembers it.
    - An overwritten value can be recovered from history only when a
      retained revision records it (principle 3).
32. **Deletion wins.** An edit to a deleted page, block, database, property,
    option, row or view does not apply and is reported as ignored. Edits to
    other values in the same action still apply, except within one editing
    step that only makes sense whole, such as splitting or merging blocks,
    indenting, pasting several blocks, or dropping a card into another
    column: if any part of it is ignored or refused, none of it applies and
    the person's text from it is offered back. An edit to a block inside a
    deleted page or row is an edit to a deleted block. Because options are their
    own items, renaming a property never restores an option someone deleted,
    and setting a cell to a deleted option is ignored. Text that a person
    typed into a cell or the row panel is offered back with the reason when it
    is not saved: the row or property was deleted, the property got another
    type, the host did not apply the edit, or the tab stopped taking edits.
    The same holds for text in a body. **Keep my text** puts it at the end of
    the row if someone deleted the block, and below the table if the row is gone.
33. **Restored items.** When a page, block or row reappears through undo,
    page recovery or a rollback, edits prepared before that do not apply to
    it.
34. **Structure stays valid.** The server checks every move against the
    current tree, not against what the writer saw. A move that would create
    a cycle, exceed the depth limits or put children under a kind that holds
    none is refused, and the writer's screen returns to the server's state.
35. **Whole-notebook rollback** follows the rollback rule of the shared
    Revision model. Edits that arrive after the rollback apply on top of the
    restored notebook by the rules on this page, except that edits prepared
    before the rollback to items it removed or brought back are ignored
    (rules 32 and 33). Open tabs resync and everyone's personal undo history
    is cleared.
36. **Agent writes.**
    - One agent write call applies whole or not at all. If validation, a
      limit, the disk quota or a guard fails, nothing changes.
    - If an item the call targets was deleted in the meantime, the host
      refuses the whole call, and the agent reads again and resends.
    - An agent can give a guard: refuse if the notebook changed since the
      agent read it, or refuse if named pages, blocks or rows changed since
      then. A guard checks the current state, including people's edits that
      are not yet part of a revision.
    - An agent's change without a guard is merged by the same group rules as
      a person's.
37. **Reported results.** For a person's action, the result tells apart what
    was applied, what was ignored (a deleted target, or a block content write
    whose kind the current block cannot turn into by rule 3) and what was refused
    (validation, structure, limit, quota). An agent's call either applies
    whole or is refused with its reason.

## Disconnection and reconnection

N1 does not support offline editing, but people do not lose edits through
ordinary disconnections. These rules match the board's.

38. The notebook shows **Saved** only after the server confirms that it
    recorded the edit durably. Edits shown as saved stay even if the host
    restarts right after.
39. A person's own unconfirmed edits stay on screen and are sent again on
    reconnection. A resent edit never applies twice.
40. On reconnection the browser receives other people's changes made in the
    meantime and merges its own unconfirmed edits by the
    [concurrency rules](#concurrency-rules). If the server can no longer
    accept them, editing stops and the notebook explains why; the person can
    copy their unconfirmed text out of the notice. Closing or reloading a tab
    with unconfirmed edits, or with typed text in an open cell or panel, warns
    first.

## Agents

41. **Create.** `create_flat {type: "notebook"}` creates a notebook with one
    empty top-level page. `update_notebook` also creates a notebook on a slug
    that does not exist yet.
42. **Read.** `get_notebook` reads the notebook as structured data.
    - Without a selector, it returns the page tree (ids, titles, parents,
      positions) and an identifier of the current state.
    - With a page, it returns that page's blocks with their ids, kinds,
      fields and children, and the schema and views of its inline databases.
      `format: "markdown"` returns the page as Markdown instead, with block
      ids kept in a form `markdown_to_blocks` and the agent can refer to.
    - With a row, it returns the row and its body, also as Markdown. Rows that
      are read with a page or a database say whether they have text, and not
      which. A page as Markdown has one warning for each database with such rows.
    - With a database, it returns rows, optionally through one of its views
      or an ad-hoc sort and filter of the same kinds as views, in pages of
      results. For a filter relative to today the read takes a day or the name
      of a time zone. Without them the day in UTC counts. The result names the
      day, which stays the same for all pages of the read.
    - Every page of one read comes from the same state, even when people
      edit meanwhile. The host keeps that state for a limited time; when it
      has expired, the read says so and the agent reads again.
43. **Write.** `update_notebook` sends a list of operations in one call, with
    the atomicity and guards of rule 36: create, update, move and delete
    pages, blocks, databases, properties, options, rows and views, and
    upload image assets. Operations may refer to items created earlier in
    the same call by a temporary name, and the result returns the new ids.
    Items the call does not name stay as they are.
44. **Markdown to blocks.** An `update_notebook` operation
    `markdown_to_blocks` converts Markdown into blocks inserted at a given
    place.
    - CommonMark with GitHub tables, task lists and strikethrough.
    - `#`, `##`, `###` become headings; deeper headings become heading 3.
    - Lists, task lists, block quotes, fenced code with its language, and
      thematic breaks become their block kinds, with nesting kept up to the
      nesting limit and flattened below it. Pathologically deep quote and
      list nesting is reduced during parsing, preserving visible text and
      reporting a warning.
    - A GitHub alert (`> [!NOTE]`, `[!TIP]`, `[!IMPORTANT]`, `[!WARNING]`,
      `[!CAUTION]`) becomes a callout with the matching tone.
    - A table becomes an inline database: the first column becomes the title
      property, the other columns text properties, and one table view shows
      them all. In the body of a row, which holds no database, a table stays
      Markdown text in code blocks, and the result warns about it. No part of a
      table is lost or refused there because of its size.
    - An image becomes an image block only when its path names an asset of
      the notebook or one uploaded in the same call; otherwise the call is
      refused with that path.
    - Raw HTML, footnotes and other constructs without a block kind are kept
      as plain paragraph text, and the result lists a warning for each.
    - The same input always produces the same blocks.
45. **Revisions.** Agents use the existing revision tools (`list_revisions`,
    `get_revision`, `rollback_revision`, `pin_revision`) without approval.
    `get_revision` reads one page, row or database of an earlier revision as
    `get_notebook` does.
46. **No versions.** Draft, version, preview, deployment and version
    rollback tools refuse a notebook and point to the notebook and revision
    tools. Version-model tools cannot write notebook content.
47. **Guidance.** The guide gets `topic.notebook` when the feature ships: when
    to choose a notebook over `docs`, a board or a design, the page, block
    and database model, the concurrency rules and guards, and
    `markdown_to_blocks`. The guide index routes to it.

## Revisions

A notebook follows the Revision model of [content-models.md](content-models.md)
unchanged.

48. **Revision unit.** One agent write call is one revision. A person's edits
    are grouped per person and close after 30 seconds idle or 5 minutes from
    the group's start. One rollback is one revision. Before an agent write or
    a rollback applies, open groups close as one revision crediting everyone
    who edited.
49. **Whole notebook.** A revision holds the whole notebook: every page,
    block, database, row with its body, view and asset. Unchanged parts share
    storage.
50. **Quotas and pins** follow the existing rules: defaults of 100 revisions
    and 20 pins, changeable per flat, 0 means unlimited.
51. **Rollback.** Rolling back to revision R creates a new revision equal to
    R's whole notebook. It adds only metadata, is never refused for disk
    quota, and may leave the notebook over its quota (rule 58).
52. **History panel.** People with write access open History from the
    notebook to list revisions (kind, author, time, message and which pages
    changed), open an earlier revision read-only, pin and unpin, and roll
    back the whole notebook. In an earlier revision a row with text has a button
    that shows its body below the table.
53. **Page recovery.** With an earlier revision open, a person picks a page
    and restores it.
    - If the page does not exist now, it comes back with its original ids,
      its subpages and their blocks and databases, under its original parent
      if that still exists and at the top level otherwise. Page links to it
      work again.
    - If the page exists now, the person can restore it as a copy, with new
      ids, next to the current page and titled "<title> (restored)".
    - Any page, block, database, property, option, row or view of the
      restored subtree whose id already exists in the current notebook, for
      example a subpage moved elsewhere since, gets a new id in the restored
      copy, as does everything in a copy.
    - References follow the restored items. A page link or rich-text link
      whose target is part of what is restored points to the restored item,
      under its new id if it got one. A reference to a page outside what is
      restored keeps its original id: it works if that page exists now and
      shows "Missing page" otherwise. Existing pages, and their links, are
      not changed.
    - Recovery is an ordinary edit: it is part of the person's edit group,
      it can be undone, and it does not change other pages.

## Lifecycle and access

54. **Runs at once.** Creating or writing a notebook applies at once without
    approval. A new notebook is Private.
55. **Visibility and deletion need approval.** Making a notebook Public,
    making it Private again, and deleting it each need operator approval, as
    for every flat. A Public approval does not pin a revision, and the
    notebook as it is when the approval applies becomes Public.
56. **Write access.** Only Private routes (Local, Tailscale and NetBird) and
    MCP can write. The notebook trusts only the Flats core's route decision
    for the access level and treats a missing or unknown decision as Public.
    It accepts browser write requests only from the same origin.
57. **Public boundary.** A Public route receives only the current notebook
    content.
    - Viewers navigate pages, open toggles, follow links, switch between
      a database's saved views, and search, filter and sort for themselves (rule
      10). None of this is saved or sent.
    - There is no editing, undo of edits, presence or History. The revision list,
      earlier revisions and assets that exist only in earlier revisions are
      not reachable.
    - The row panel lists only the properties that the open view shows, and
      the one that groups its rows or cards. It also shows the body of the row.
      The search covers only these properties and the
      title, and a new filter or sort names no other one. This is layout and not
      protection: the route sends the values of hidden properties too, and the
      rows that a filter hides. A viewer can remove the filter of a view and then
      sees these rows.
    - When the notebook returns to Private, its route stops, or it is renamed
      or deleted, open Public connections close at once.
58. **Disk quota.** A notebook follows the existing
    [quota rules](content-models.md#quotas) unchanged. A person's edit is
    checked before it applies, including the space its revision will need,
    and refused if it does not fit; the optimistic display is undone. Agent
    writes get the same check. While a notebook is over its quota, every edit
    is refused, a deletion included, until the quota is raised or space is
    freed. When there is no room left to record even the refusal, a person's
    edits stay on their screen, marked as not saved, and are sent again.
    People can still open and read it, look through its History and roll it
    back. A tab opened while the notebook is over its quota is read-only and
    says why. Reloading the tab once there is room makes it editable.
59. **Console.** The console lists notebooks with their own label and icon
    and links to the notebook. It shows no versions, previews, database or
    server settings for a notebook.
60. **No outside requests.** The notebook screen requests no outside
    resources and runs no content script or HTML. Links open in a new tab
    with no referrer.

## Success criteria

These are the release criteria for N1. The technical design fixes the
reference data generator and the measurement scripts.

**Reference environment**

- Desktop: an Apple M2-class laptop, the latest stable Chrome and Safari, a
  1440×900 window. Phone: an iPhone of the last three generations, latest
  Safari.
- Network: tailnet RTT of 50 ms or less, bandwidth of 50 Mbps or more.
- Data "reference notebook": 1,000 pages up to 8 levels deep; one page with
  1,000 mixed blocks; one inline database with 5,000 rows, 12 properties of
  every type and 4 views.

| Criterion | Target |
|---|---|
| Open | Warm cache: the reference notebook's first page is interactive in 1.5 seconds or less; cold cache: 3 seconds or less. |
| Typing | On the 1,000-block page, p95 of 16.7 ms or less from a key press to the character on screen. |
| Database | On the 5,000-row database, changing a sort or filter updates the table view in 200 ms or less, and scrolling keeps p95 frame time of 16.7 ms or less. |
| Remote display | p95 of 200 ms or less from the server receiving an edit to it showing on another editor's screen, while 5 people each edit twice per second. |
| Concurrent editing | Under that load, every edit the concurrency rules say must apply stays, with the same result on every screen. |
| Reconnection | After disconnecting and reconnecting, each unconfirmed edit applies exactly once. |
| Recovery | Every page, block, row and asset of a retained revision can be viewed and restored. Rollback succeeds with the disk quota full. |
| Refusal | On a Public route, writes, presence and history access are all refused. An edit over the disk quota is refused before other participants see it. |
| Agent | A fixed reference corpus of Markdown documents, set by the technical design, each at most 300 lines and using only constructs rule 44 maps without loss (headings 1–3, lists nested within the limit, task lists, single-paragraph quotes, code, alerts, dividers, marks, links and one table whose cells hold plain text). For every document, `markdown_to_blocks` followed by `get_notebook` with `format: "markdown"` returns the same document after removing block ids and normalizing whitespace, list markers and emphasis markers. A second corpus of lossy input (deeper headings and nesting, raw HTML, footnotes) produces exactly the normalized output and warnings rule 44 defines. |
| Dependencies | Runs from the single Flats binary, with no outside service, account or separate server. |

## Not in N1

Databases inside a row, links to a row, relations, rollups, formulas, gallery and calendar views,
templates, comments, mentions, anonymous guest editing, Notion import,
character-level text merging inside a block, offline editing, synced blocks,
embeds, search across pages, and export of a page or notebook as a file.

Also outside N1, as for every type: accounts and per-person permissions,
model calls inside the notebook, plugins and arbitrary HTML, replication
across hosts, and Version-model features.

## Current state

The `notebook` type, its browser app, the tools `get_notebook` and
`update_notebook`, the HTTP routes, the `flats notebook` CLI commands,
revisions, the read-only Public route and `topic.notebook` are implemented but
not released. Desktop Chrome was driven against a disposable host over
loopback for editing, undo and redo, table and kanban views, Markdown and
image paste, history, Korean IME composition, reconnection after a host
restart, and the read-only Public route and its withdrawal. The lifecycle gate
census checks notebook writes against the store and the approval list, so that
`update_notebook` leaves the notebook's `versions` and `version_numbers` rows and
the approval list unchanged.

Not done yet:

- No success criterion is measured. The reference data generator and the
  scripts of the technical design's section 22.5 do not exist yet.
- Safari, the iPhone, touch, VoiceOver and Korean IME on Safari are
  unchecked, and nothing has run over a real tailnet.
- No fault-injection test checks that a content read still answers when the
  catch-up revision import before it fails.
- The limits of [Open question 1](#open-questions) are the planned values.

## Open questions

1. **Limit numbers.** The limits in rule 6 are planned values, fixed after
   measurement with the reference notebook.
