// Inline database views: the view bar, sort and filter chips, the table
// layout and the shared row state that the kanban layout also uses.
//
// The page editor calls renderDatabase(block, el, ctx) with
//   ctx.schema   database schema: {database, properties, options}
//   ctx.views    saved views in view order
//   ctx.open     the id of the open view, and ctx.openView(id, {replace, from})
//                asks for another one (App.openView)
//   ctx.own      the filters and sorts that only this person sees (ownviews.js)
//   ctx.onOwn(act, text)  runs act, which changes them, and shows the notice
//                text with Undo
//   ctx.onSave(view, op, unsaved)  sends the operation that saves those of a view
//                for everyone. unsaved(def) tells what is missing in def, which
//                the host stored, or gives null.
//   ctx.stored(id)  the definition of a view that the host has
//   ctx.searches the text of the quick search of each database
//   ctx.places   where hidden properties stood (dbviews.js)
//   ctx.folds    view id -> the groups that this person folded
//   ctx.chips    the views whose chips this person unfolded at phone width
//   ctx.tell     shows a notice
//   ctx.copyView copies the address of a view
//   ctx.rows()   current rows (captured windows plus overlays)
//   ctx.onOps    submits browser operations as one action, with the notice
//                that offers Undo (App.queue)
//   ctx.presence other editors: [{label, edit: {database, row, property}}]
// and optionally ctx.loading (rows still streaming), ctx.outdated (changes
// of others can be missing), ctx.readOnly, ctx.isPublic
// (a visitor, who finds out nothing about what the view hides),
// ctx.notices (view id -> removal notice), ctx.preview (conversion preview
// request), ctx.openRow (opens a row in the row panel), ctx.offer (offers back
// the typed text of a cell that cannot be saved) and ctx.onShown (the shown rows,
// their order or the view may have changed). It returns
// {update(ctx), resized(), stop()} and what the row panel asks of the view.
'use strict';


import {
  h, ops, moved, propertyOf, titleProperty, cellDisplay, valueEntry, optionPicker, propertyMenu,
  openPopover, closePopover, updatePopover, defaultPreview, filterDefaults, defaultWidth, clampWidth,
  newUnit, MIN_WIDTH, MAX_WIDTH, TYPE_NAMES, TYPED,
} from './dbschema.js';
import {
  shownIds, dropped, hideProperties, forgetPlaces, tabBar, sortable, menu, viewMenu, duplicateView, addViewMenu, canAddView,
  propertyForm, canAddProperty,
} from './dbviews.js';
import { filterForm, sortForm, filterLabel, placeOf, removeFilter, removeSort, clearFilters, unsavedText } from './dbforms.js';
import { searchField } from './dbsearch.js';
import { compareManual, conditionsOf, createQuery, dayOf, indexSchema, isRelative, matcher, normalizeRows, normalizeSchema, normalizeView } from './query-worker.js';
import { createVirtualRows } from './virtual.js';
import { renderKanban, cardMoveOps, cardOrder } from './kanban.js';
import { icon, placeBelow, plural, textMark } from './dom.js';
import { PHONE } from './theme.js';
import { arrowMove, groupsOf, isLine, keepsPlace, lineOf, linesOf } from './groups.js';

// The notes name whose filter or sort it is: “your” or “this view’s”.
export const sortedTableNote = (whose) => `Rows follow ${whose} sort, so dragging to reorder is off. Remove the sort to reorder.`;
export const sortedKanbanNote = (whose) => `Cards follow ${whose} sort, so reordering is off. Moving a card to another column still changes its group.`;
export const hiddenNote = (whose) => `Hidden by ${whose} filter. It stays here until you leave the view.`;
export const NOT_FOUND_NOTE = 'Does not match your search.';

const DRAG_ROW = 'Drag a row by its handle, or press Alt and an arrow key,';
const HELD = 'text/x-notebook-row'; // the row that is dragged
const MODIFIERS = new Set(['Shift', 'Control', 'Alt', 'Meta']);
const NOT_OFFERED = 'This property was deleted or hidden. Nothing was changed.';
const rowsText = (n) => `${n} ${n === 1 ? 'row' : 'rows'}`;

// OPEN_KEYS names the key that opens the focused row, for tooltips.
const OPEN_KEYS = /Mac|iP(hone|ad|od)/.test(globalThis.navigator?.platform ?? '') ? '⌘Enter' : 'Ctrl+Enter';

const databaseOf = (ctx) => normalizeSchema(ctx.schema).database?.id;

export function renderDatabase(block, el, ctx) {
  const db = createDatabaseView(block, el, ctx);
  db.update(ctx);
  return db;
}

function createDatabaseView(block, el, initial) {
  let ctx = initial;
  let schema = null;
  let views = [];
  let seen = null; // the open view as this person sees it (OwnViews.look)
  let rows = new Map();
  let order = [];
  let viewId = null;
  // Rows this tab created or edited in the open view stay visible even when
  // they stop matching (rule 11). Leaving the view forgets them.
  let kept = new Set();
  // The day that the rows were asked for, and what tells whether a row matches
  // the view on it. A row that only stays in sight is hidden.
  let today = null;
  let matches = null;
  const hidden = (r) => kept.has(r.id) && !matches(r);
  // What the quick search looks for. found has what to say about a row (answer in
  // query-worker.js). The rows that this tab created or edited since the text
  // changed stay too. fresh is on until the rows of a new text are drawn.
  let sought = '';
  let found = new Map();
  let edited = new Set();
  let fresh = false;
  const counts = (r) => !hidden(r) && found.get(r.id) !== null;
  // The groups of a table that has them and the property that made them, what
  // the table lists (the rows, and the line of each group), and the rows that
  // show in a folded group.
  let groups = null;
  let groupedBy = null;
  let lines = [];
  let loose = [];
  // row is a row, or the line of a group. There add tells the button that adds
  // a row from the one that folds, and col is the column to go on in.
  let focus = { row: null, col: 0, add: false };
  let editing = null;
  // The row whose menu or picker is open, and the one that gets the focus next.
  let popped = null;
  let coming = null;
  // leaveCell ends the open cell editor. The view calls it when it takes the
  // editor away, because not every browser then fires a blur event.
  let leaveCell = null;
  let virtual = null;
  let tableBody = null;
  let laidOut = null;
  let drawnId = null;
  const kanbanLimits = new Map();
  const query = createQuery();
  const live = h('p', { class: 'sr-only', role: 'status', 'aria-live': 'polite' });
  const root = h('section', { class: 'db', 'data-block': block?.id ?? '' });
  el.replaceChildren(root);

  const readOnly = () => !!ctx.readOnly;
  const view = () => views.find((v) => v.id === viewId) || views[0];
  const announce = (text) => { live.textContent = ''; live.textContent = text; };
  const submit = (list, undoable) => {
    if (!list.length || readOnly()) return;
    pressed = !byKey;
    ctx.onOps(list, undoable);
  };
  // Open controls may outlive a view update; apply only their change at commit.
  // One that was drawn before the host confirmed the view knows no incarnation.
  const writeView = (target, change) => {
    const current = views.find((v) => v.id === target.id && (v.inc === target.inc || target.inc === '0'));
    if (!current) return;
    const next = change(current.def);
    if (next) submit([ops.setView(schema, current, next)]);
  };
  const touched = (id) => { kept.add(id); edited.add(id); };
  const whose = (part) => (seen[part] ? 'your' : 'this view’s');
  const columns = () => shownIds(schema, { ...view().def, layout: 'table' }).map((id) => propertyOf(schema, id));

  // grouping is the property that groups the rows of a table.
  const grouping = () => {
    const { layout, groupBy } = view().def;
    const p = layout === 'table' ? propertyOf(schema, groupBy) : null;
    return p?.type === 'select' ? p : null;
  };
  // regrouped tells whether the rows have another grouping, or none, since the
  // groups were made. This is so until the next drawing, which waits while a
  // button is pressed. What a person does in the old groups gives no value then.
  const regrouped = () => groupedBy !== (grouping()?.id ?? null);
  // inGroup is the cell of a new row in a group.
  const inGroup = (id) => (groups && !regrouped() ? { [groupedBy]: id } : {});
  // groupOf is the group of a row. The value tells it for a row that is in no
  // list, because a filter took it while its menu was open.
  const groupOf = (r) => {
    const at = groups.find((g) => g.rows.some((x) => x.id === r.id));
    return (at ? at.id : rows.get(r.id)?.cells[groupedBy]) ?? null;
  };
  const folded = () => {
    if (!ctx.folds.has(viewId)) ctx.folds.set(viewId, new Set());
    return ctx.folds.get(viewId);
  };

  // inside lists the rows that a person is in: with the focus, a picker or the
  // row menu, or on the way to the focus.
  const inside = () => {
    const at = document.activeElement;
    const row = slots.body.contains(at) ? at.closest('tr[data-row]')?.dataset.row : null;
    return new Set([row, popped, coming]);
  };

  // Row signatures let an update rebuild only rows whose content changed,
  // so a remote edit elsewhere never replaces the row someone is in.
  let signatures = new Map();
  let shared = '';
  // What the next drawing draws anew, or null for everything. An answer of the
  // query can stand for more than one update.
  let stale = new Set();
  // byKey is on while a key is handled. pressed says that the next drawing shows
  // what a person did with the mouse, which scrolls nothing.
  let byKey = false;
  let pressed = false;
  const outdate = (changed) => { stale = stale && changed && new Set([...stale, ...changed]); };

  function update(next) {
    ctx = next ?? ctx;
    schema = indexSchema(normalizeSchema(ctx.schema));
    views = (ctx.views || []).map((v) => normalizeView(v));
    forgetPlaces(ctx.places, views);
    const open = views.some((v) => v.id === ctx.open) ? ctx.open : views[0]?.id ?? null;
    if (open !== viewId) enter(open);
    const list = normalizeRows(ctx.rows());
    rows = new Map(list.map((r) => [r.id, r]));
    const remaining = order.filter((id) => rows.has(id));
    if (remaining.length !== order.length) {
      order = remaining;
      if (virtual && !held) {
        const before = focusInside();
        setLines(lines.filter((id) => isLine(id) || rows.has(id)));
        if (before && !slots.body.contains(document.activeElement)) refocus(before);
      }
    }
    for (const id of kept) if (!rows.has(id)) kept.delete(id);
    if (!views.length) {
      for (const slot of Object.values(slots)) slot.replaceChildren();
      slots.body.append(h('p', { class: 'note' }, 'This database has no views.'));
      return;
    }
    seen = ctx.own.look(schema, view(), { loading: !!ctx.loading, shared: ctx.stored(viewId) });
    today = dayOf();
    matches = matcher(schema, seen.def, today);
    watchDay();
    const changed = new Set(kept);
    const nextSignatures = new Map();
    for (const r of list) {
      const sig = r.inc + r.body + JSON.stringify(r.cells);
      nextSignatures.set(r.id, sig);
      if (signatures.get(r.id) !== sig) changed.add(r.id);
    }
    signatures = nextSignatures;
    const nextShared = JSON.stringify([ctx.presence || [], seen, schema.properties, schema.options, !!ctx.readOnly]);
    outdate(nextShared === shared ? changed : null);
    shared = nextShared;
    query.run({ schema, view: seen.def, rows: list, keep: [...kept], today, search: searched() }, (answer) => {
      order = answer.order.filter((id) => rows.has(id));
      const says = [...new Set([...found.keys(), ...answer.found.keys()])].filter((id) => String(found.get(id)) !== String(answer.found.get(id)));
      found = answer.found;
      paint(new Set(says));
      ctx.onShown?.();
    });
  }

  // openIds are the properties that the view shows or groups by. A public visitor
  // searches, filters and sorts only by these (rule 57).
  const openIds = () => new Set([titleProperty(schema).id, ...shownIds(schema, view().def), view().def.groupBy]);
  const offered = () => (ctx.isPublic ? schema.properties.filter((p) => openIds().has(p.id)) : schema.properties);
  // refused says so if a form or a menu names a property that went meanwhile.
  const refused = (ids) => {
    const known = new Set(offered().map((p) => p.id));
    const wrong = !ids.every((id) => known.has(id));
    if (wrong) ctx.tell(NOT_OFFERED);
    return wrong;
  };

  function searched() {
    if (!sought) return null;
    const shown = [...openIds()];
    return { text: sought, shown, hidden: ctx.isPublic ? [] : schema.properties.map((p) => p.id).filter((id) => !shown.includes(id)), keep: [...edited] };
  }

  const search = searchField(ctx.searches.get(databaseOf(ctx)) ?? '', (value, text) => {
    ctx.searches.set(databaseOf(ctx), value);
    if (text === sought) return;
    sought = text;
    edited = new Set();
    fresh = true;
    update();
  });
  sought = search.text;

  // On another day a condition relative to today selects other rows. A timer to
  // midnight would be late after the computer slept, so a view with such a
  // condition looks at the clock.
  let clock = null;
  const look = () => { if (today !== dayOf()) update(); };
  function watchDay(on = isRelative(seen.def)) {
    if (on === !!clock) return;
    if (on) clock = setInterval(look, 60_000); else { clearInterval(clock); clock = null; }
    document[on ? 'addEventListener' : 'removeEventListener']('visibilitychange', look);
  }

  // ---- Chrome ----

  // enter draws another view. If the focus was in the one that goes away, it
  // comes to the tab, also when a person has scrolled the tabs out of sight.
  function enter(id) {
    const inside = root.contains(document.activeElement);
    closePopover(root); // a form of the view that goes away
    if (inside) arrival = { role: { kind: 'tab' }, from: document.activeElement };
    viewId = id;
    kept = new Set();
    focus = { row: null, col: 0, add: false };
    laidOut = null;
    kanbanLimits.clear();
  }

  // The buttons around the rows, each with the role that it has: the open tab,
  // a button of the view bar or the foot, the part of the chip of a condition
  // and its place, the property of a sort key and its place, or the button that
  // adds one. They are drawn again after a change, often later than the change,
  // and arrival is the role that then gets the focus.
  const roleOf = new Map();
  let arrival = null;
  const button = (role, attrs, ...kids) => {
    const el = h('button', { type: 'button', ...attrs }, kids);
    roleOf.set(el, role);
    return el;
  };

  const buttonOf = (role) => [...roleOf].find(([, r]) => Object.keys(role).every((k) => r[k] === role[k]))?.[0];

  // focusRole focuses the button that has a role now. A chip that is gone gives
  // the focus to the one at its place, to the one before, or to the button that
  // adds one. Nothing adds a sort key when all properties have one.
  // Save and Reset never give it to each other: a key would do the other thing.
  function focusRole({ kind, entry, at, part = 'edit', property, row, col }, how) {
    if (kind === 'column') { heading(property)?.focus(how); return; }
    if (kind === 'row') {
      if (isBoard(view())) { focusCard(row); return; }
      focus = { row, col, add: false };
      restoreFocus(); // in sight
      return;
    }
    if (kind === 'own') { (buttonOf({ kind, part }) ?? buttonOf(besideLine()))?.focus(how); return; }
    if (kind === 'filter' || kind === 'sort') openChips();
    const find = (want) => buttonOf({ kind, ...want });
    const beside = () => find({ at }) ?? find({ at: at - 1 });
    const el = kind === 'sort' ? (property && find({ property })) ?? beside()
      : kind !== 'filter' ? find({})
        : find({ part, at: entry ? placeOf(seen.def.filter, entry, at) : at }) ?? beside();
    (el ?? find({ part: 'add' }) ?? buttonOf(ADD_FILTER))?.focus(how);
  }

  // popup opens the popover of a button in the view bar. content is
  // {el, update} (dbviews.js) or an element. at stands for a button that is not
  // drawn yet.
  const popup = (role, label, content, at) => {
    const { el = content, update } = content;
    return openPopover(root, at?.isConnected ? at : buttonOf(role), label, el, { back: () => focusRole(role), update });
  };
  const [TAB, SETTINGS, NEW_VIEW] = ['tab', 'settings', 'newView'].map((kind) => ({ kind }));
  const ADD_FILTER = { kind: 'filter', part: 'add' };

  function viewBar() {
    const tabs = tabBar(form, {
      readOnly: readOnly(),
      select: (id, how) => ctx.openView(id, how),
      menu: tabMenu,
      order: orderViews,
    });
    roleOf.set(tabs.querySelector('[aria-selected=true]'), TAB);
    const tools = readOnly() ? null : h('div', { class: 'db-tools' },
      button(SETTINGS, { class: 'vtab', 'aria-haspopup': 'dialog', onclick: () => { if (there()) popup(SETTINGS, 'View settings', viewMenu(opened, { remove: removeView })); } }, 'View settings'),
      button(NEW_VIEW, { class: 'vtab', 'aria-label': 'Add view', 'aria-haspopup': 'menu', onclick: () => { if (canAddView(form)) popup(NEW_VIEW, 'New view', addViewMenu(form)); } }, '+'));
    return h('div', { class: 'db-head' }, h('span', { class: 'db-title' }, ctx.schema.title ?? ''), tabs, tools);
  }

  // tabMenu holds what a person can do with the open view, whose tab is at tab.
  function tabMenu(tab) {
    if (!there()) return;
    const { id } = view();
    const edits = !readOnly();
    const move = (label, step) => (moved(viewIds(), id, step) ? [label, () => orderViews(moved(viewIds(), id, step), id)] : null);
    const items = [
      ...(edits ? [['Rename', rename], ['Duplicate', () => duplicateView(form)]] : []),
      ['Copy link', () => ctx.copyView(id)],
      ...(edits ? [move('Move left', -1), move('Move right', 1), views.length > 1 ? ['Delete view', removeView, true] : null] : []),
    ].filter(Boolean).map(([label, act, danger]) => [label, () => { form.close(); act(); }, danger]);
    popup(TAB, 'View menu', menu('View', items), tab);
  }

  const viewIds = () => views.map((v) => v.id);

  function rename() {
    popup(TAB, 'View settings', viewMenu(opened, { remove: removeView })).querySelector('input').select();
  }

  function removeView() {
    const v = view();
    form.close();
    if (views.length > 1) submit([ops.deleteView(v)], `View “${v.def.name}” deleted.`);
  }

  // orderViews writes the order ids after the view id has moved.
  function orderViews(ids, id) {
    if (!ids) return;
    submit([ops.setViewOrder(schema, ids.map((x) => views.find((v) => v.id === x)))]);
    announce(`${views.find((v) => v.id === id).def.name} is now view ${ids.indexOf(id) + 1} of ${ids.length}.`);
  }

  // Someone else can delete the drawn view while a person types in its form or
  // presses one of its buttons. Then another view is open, and what follows
  // opens no menu or form of that one and does not change it. there tells
  // whether the drawn view still exists, and stands whether a view does and is
  // open.
  const there = () => views.some((v) => v.id === drawnId);
  const stands = (id = drawnId) => viewId === id && views.some((v) => v.id === id);

  // formOf is what the forms need of the open view (dbforms.js, dbviews.js). It
  // changes only the view with the id that of gives.
  const own = newUnit();
  const formOf = (of) => ({
    // view is the shared one, and every write starts from it. def is what the
    // person sees of it. order lists the shown properties as the view shows them.
    now: () => ({ schema, views, view: view(), def: seen.def, order: shownIds(schema, view().def), offered: offered() }),
    close: () => closePopover(root, true),
    write: (def) => { if (stands(of())) submit([ops.setView(schema, view(), def)]); },
    get shares() { return !readOnly(); },
    onOps: submit,
    own,
    announce,
    tell: (text) => ctx.tell(text),
    openView: (id, how) => ctx.openView(id, how),
    get places() { return ctx.places; },
    change(content, sets, role, text) {
      if (role) closePopover(root, true);
      if (!stands(of())) return;
      if (refused(conditionsOf(sets).map((one) => one.property))) return;
      if (role) arrival = { role, from: document.activeElement };
      pressed = !byKey;
      ctx.onOwn(() => ctx.own.change(schema, view(), content), text);
    },
  });
  // The buttons belong to the drawn view. A menu or form belongs to the open one,
  // which is drawn later, after its rows are sorted, and closes with it.
  const form = formOf(() => drawnId);
  const opened = formOf(() => viewId);

  // ---- What only this person sees (rule 10) ----

  const both = (parts) => parts.join(' and ');

  // ownLine tells about the personal filter and sort, and has the buttons that
  // end them. A save writes the whole view, so it waits until the page has what
  // others changed. It keeps the focus meanwhile.
  function ownLine() {
    const { own, changed, lost } = seen;
    const said = [
      own.length && `Only you see this ${both(own)}.`,
      changed.length && 'The shared one has changed since.',
      lost.length && `Something in your ${both(lost)} was deleted or changed.`,
    ].filter(Boolean).join(' ');
    slots.said.textContent = said;
    slots.own.replaceChildren(...(said ? [
      own.length && !readOnly() ? button({ kind: 'own', part: 'save' }, { class: 'btn', 'aria-disabled': ctx.outdated ? 'true' : null, onclick: saveOwn }, 'Save for everyone') : '',
      button({ kind: 'own', part: 'reset' }, { class: 'btn', onclick: resetOwn }, 'Reset'),
    ] : []));
  }

  // The line goes, so the focus comes to what stays in the bar.
  const besideLine = () => (phone() ? { kind: 'chips' } : ADD_FILTER);
  const leaveLine = () => { arrival = { role: besideLine(), from: document.activeElement }; };

  function saveOwn() {
    if (!stands() || readOnly() || ctx.outdated) return;
    leaveLine();
    pressed = !byKey;
    const { def } = seen;
    ctx.onSave(view(), ops.setView(schema, view(), def), (stored) => unsavedText(def, stored));
  }

  function resetOwn() {
    if (!stands()) return;
    leaveLine();
    pressed = !byKey;
    const parts = both(['filter', 'sort'].filter((part) => seen[part]));
    ctx.onOwn(() => ctx.own.reset(viewId), `Your ${parts} ${parts.includes(' ') ? 'were' : 'was'} reset.`);
  }

  const phone = () => globalThis.matchMedia(PHONE).matches;

  // foldChips shows or hides the chips at phone width, where one button stands
  // for them. On a wider screen they always show (app.css).
  function foldChips(open) {
    if (open) ctx.chips.add(viewId); else ctx.chips.delete(viewId);
    slots.chips.firstChild.classList.toggle('open', open);
    buttonOf({ kind: 'chips' }).setAttribute('aria-expanded', String(open));
  }
  const openChips = () => { if (phone() && !ctx.chips.has(viewId)) foldChips(true); };

  function chips() {
    const { sort, filter } = seen.def;
    const open = ctx.chips.has(viewId);
    const bar = h('div', { class: open ? 'chips open' : 'chips' });
    const said = [[filter, 'filter'], [sort, 'sort']].filter(([list]) => list.length).map(([list, one]) => plural(list.length, one)).join(', ');
    bar.append(button({ kind: 'chips' }, { class: 'chip-fold', 'aria-expanded': String(open), onclick: () => foldChips(!ctx.chips.has(viewId)) }, said || 'Filter and sort'));
    const opens = (role, label, content, ready = stands) => ({
      'aria-haspopup': 'dialog', onclick: (e) => { if (ready()) openPopover(root, e.currentTarget, label, content(), { back: () => focusRole(role) }); },
    });
    // A visitor can only take away what names a property that is not offered.
    const editable = new Set(offered().map((p) => p.id));
    const pair = (label, cross) => h('span', { class: 'chip on pair' }, label, cross);
    sort.forEach((s, at) => {
      const p = propertyOf(schema, s.property);
      if (!p) return;
      const role = { kind: 'sort', property: p.id, at };
      const label = `${p.name} ${s.direction === 'asc' ? '↑' : '↓'}`;
      const said = `Sorted by ${p.name}, ${s.direction === 'asc' ? 'ascending' : 'descending'}`;
      bar.append(editable.has(p.id)
        ? button(role, { class: 'chip on', 'aria-label': `${said}. Edit`, ...opens(role, 'Sort', () => sortForm(form, p.id)) }, label)
        : pair(h('span', { class: 'chip-edit', title: said }, label), button(role, { class: 'chip-x', 'aria-label': `Remove sort by ${p.name}`, onclick: () => removeSort(form, p.id) }, '×')));
    });
    filter.forEach((f, at) => {
      const label = filterLabel(schema, f);
      const role = { kind: 'filter', entry: f, at, part: 'edit' };
      bar.append(pair(
        conditionsOf([f]).every(({ property }) => editable.has(property))
          ? button(role, { class: 'chip-edit', title: label, 'aria-label': `Filter ${label}. Edit`, ...opens(role, 'Edit filter', () => filterForm(form, { entry: f, at })) }, label)
          : h('span', { class: 'chip-edit', title: label }, label),
        button({ ...role, part: 'remove' }, { class: 'chip-x', 'aria-label': `Remove filter ${label}`, onclick: () => removeFilter(form, f, at) }, '×')));
    });
    if (filter.length > 1) bar.append(button({ kind: 'filter', part: 'clear' }, { class: 'chip', onclick: () => clearFilters(form) }, 'Clear all'));
    const addSort = { kind: 'sort', part: 'add' };
    bar.append(
      button(ADD_FILTER, { class: 'chip', ...opens(ADD_FILTER, 'Add filter', () => filterForm(opened), there) }, 'Add filter'));
    if (offered().some((p) => !sort.some((s) => s.property === p.id))) {
      bar.append(button(addSort, { class: 'chip', ...opens(addSort, 'Sort', () => sortForm(opened), there) }, sort.length ? 'Add sort' : 'Sort'));
    }
    return bar;
  }

  // The root keeps fixed slots so a repaint never detaches the table, which
  // would drop focus from a cell or an open editor.
  const slots = {
    head: h('div', {}), notice: h('div', {}), chips: h('div', {}), said: h('span', { role: 'status' }), own: h('span', {}), loading: h('div', {}),
    body: h('div', { class: 'db-body' }), foot: h('div', {}), count: h('p', { class: 'note db-count' }),
  };
  root.append(h('div', { class: 'db-bar' }, slots.head, search.el), slots.notice, slots.chips, h('div', { class: 'note db-own' }, slots.said, slots.own), slots.loading, slots.body, h('div', { class: 'db-foot' }, slots.foot, slots.count), live);

  // The view bar, chips and footer are rebuilt only when what they show
  // changed, so a focused tab, chip or button survives a row change.
  let chrome = '';

  // A click needs the same element under the press and the release, so what
  // changes meanwhile is drawn after the release. A context menu can swallow the
  // release, and a move without a button tells of one that never came.
  const RELEASE = ['pointerup', 'pointercancel', 'contextmenu', 'pointermove'];
  let held = null;
  const letGo = (e) => {
    if (e.type === 'pointermove' && e.buttons !== 0) return;
    for (const type of RELEASE) document.removeEventListener(type, letGo, true);
    setTimeout(() => { const now = held; held = null; if (now?.late) paint(new Set()); }); // the click comes first
  };
  // A press can close an editor and save what is in it. The document tells of it
  // here first, because this was added before any editor was open.
  const press = (e) => {
    if (!root.contains(e.target)) return;
    held ??= { late: false };
    for (const type of RELEASE) document.addEventListener(type, letGo, true);
  };
  document.addEventListener('pointerdown', press, true);

  // The focus stays with what stands for the drawn-over element, unless a form
  // that was saved, another view, or a row that was added or moved sends it
  // elsewhere and the person has not gone on. A row can come later.
  function paint(changed = null) {
    outdate(changed);
    if (held) { held.late = true; return; }
    if (!views.length) return;
    if (editing && !order.includes(editing.row)) {
      const { row } = editing;
      leaveCell?.();
      // What is saved keeps its row (rule 11). The query has been asked again.
      if (kept.has(row)) return;
    }
    const at = document.activeElement;
    const awaited = at === arrival?.from ? arrival : null;
    const later = awaited?.role.kind === 'row' && !order.includes(awaited.role.row);
    const role = awaited && !later ? awaited.role : roleOf.get(at);
    const how = role && scrollFor(at);
    arrival = later ? awaited : null;
    coming = role?.row ?? null;
    const now = stale;
    stale = new Set();
    const inSight = role ? !how.preventScroll : focusInside()?.preventScroll === false;
    const quiet = pressed;
    pressed = false;
    const columnsBefore = laidOut?.widths;
    draw(now);
    coming = null;
    if (role) focusRole(role, how);
    if (inSight && !quiet && laidOut?.widths !== columnsBefore) showFocus();
    updatePopover(root);
  }

  function draw(changed) {
    const v = seen;
    drawnId = v.id;
    const sig = JSON.stringify([v, views.map((x) => [x.id, x.def.name]), readOnly(), !!ctx.isPublic, !!ctx.loading, !!ctx.outdated, ctx.schema.title ?? '', schema.properties, schema.options]);
    const rebuild = sig !== chrome;
    chrome = sig;
    if (rebuild) {
      roleOf.clear();
      const bar = slots.head.querySelector('.views');
      const [left, spot] = [bar?.scrollLeft ?? 0, openSpot(bar)];
      slots.head.replaceChildren(viewBar());
      placeTabs(left, spot);
    }
    const notice = ctx.notices?.get?.(v.id);
    slots.notice.replaceChildren(...(notice ? [h('div', { class: 'banner info', role: 'status' }, notice)] : []));
    if (rebuild) { slots.chips.replaceChildren(chips()); ownLine(); }
    slots.loading.replaceChildren(...(ctx.loading ? [h('p', { class: 'note db-loading', role: 'status' }, 'Loading rows. The order may change until every row has arrived.')] : []));
    const by = grouping();
    groups = by && groupsOf(schema, v.def, rows, order, counts);
    groupedBy = by?.id ?? null;
    const shape = isBoard(v) ? 'board' : tableShape(v);
    // A date is beside its cell, so it stays while the table still has the column.
    const beside = editing?.beside && !isBoard(v) && columns().some((p) => p.id === editing.prop && p.type === 'date');
    if (editing && !beside && laidOut?.shape !== shape) leaveCell?.();
    const foot = [];
    if (!readOnly()) {
      if (v.def.sort.length) foot.push(h('p', { class: 'note db-sorted' }, by ? `Rows follow ${whose('sort')} sort. ${DRAG_ROW} to change its ${by.name}.` : (v.def.layout === 'kanban' ? sortedKanbanNote : sortedTableNote)(whose('sort'))));
      else foot.push(h('p', { class: 'note' }, `All views share one row order. ${v.def.layout === 'kanban' ? 'Drag a card, or press Alt and an arrow key, to reorder.' : `${DRAG_ROW} to reorder${by ? ` it or to change its ${by.name}` : ''}.`}`));
    }
    const counted = order.filter((id) => counts(rows.get(id))).length;
    slots.count.textContent = isBoard(v) || ctx.loading ? '' : `${v.def.filter.length || sought ? `${counted} of ` : ''}${rowsText(rows.size)}`;
    search.count(sought && !ctx.loading ? `${counted} of ${rows.size}` : '');
    if (isBoard(v)) {
      if (rebuild) slots.foot.replaceChildren(...foot);
      virtual = null;
      tableBody = null;
      laidOut = null;
      const before = focusInside();
      if (isLine(focus.row)) focus.row = lines.slice(lines.indexOf(focus.row)).find((id) => rows.has(id)) ?? null;
      renderKanban(slots.body, {
        schema, view: v, rows, order, counts, notesOf, whose: whose('sort'), readOnly: readOnly(), onOps: submit, announce, touched,
        limits: kanbanLimits, focus: focus.row, setFocus: (id) => { focus.row = id; },
        focusCard,
        repaint: () => paint(), createRow, openRow: ctx.openRow,
      });
      if (before && focus.row) slots.body.querySelector(`.card[data-row=${focus.row}]`)?.focus(before);
      return;
    }
    if (rebuild && !readOnly()) foot.push(button({ kind: 'newRow' }, { class: 'addrow', onclick: () => createRow({}) }, 'New row'));
    if (rebuild) slots.foot.replaceChildren(...foot);
    const at = document.activeElement;
    const before = focusInside();
    const here = inside();
    const cols = laidOut?.cols;
    // The same view with other columns stays where a person has scrolled it. The
    // first sort and a new grouping start at the top.
    const stood = laidOut && laidOut.shape !== shape ? { place: laidOut.way === way(v) && virtual.place(), left: laidOut.wrap.scrollLeft, focused: virtual.focused } : null;
    if (laidOut?.shape !== shape) slots.body.replaceChildren(tableView(v, shape));
    if (fresh) focus.row = virtual.focused = null;
    if (stood) {
      virtual.focused = stood.focused;
      // The focus stays in its column, also when that stands elsewhere now.
      const col = laidOut.cols.indexOf(cols[focus.col]);
      if (col >= 0) focus.col = col;
    }
    for (const th of laidOut.wrap.querySelectorAll('th[data-prop]')) {
      const s = v.def.sort.find((x) => x.property === th.dataset.prop);
      if (s) th.setAttribute('aria-sort', s.direction === 'asc' ? 'ascending' : 'descending'); else th.removeAttribute('aria-sort');
    }
    setLines(groups ? linesOf(groups, folded(), here) : order, groups ? withLines(changed) : changed, editing != null);
    if (fresh) {
      fresh = false;
      laidOut.wrap.scrollTop = 0;
      virtual.paint();
    }
    if (stood) {
      laidOut.wrap.scrollLeft = stood.left;
      if (stood.place) virtual.scrollTo(stood.place);
      if (beside) keepBeside();
    }
    markStop();
    loose = groups ? groups.filter((g) => folded().has(g.id)).flatMap((g) => g.rows).map((r) => r.id).filter((id) => here.has(id)) : [];
    if (coming || !before || slots.body.contains(document.activeElement)) return;
    const column = at.closest('th')?.dataset.prop;
    if (column && cols) focusHeading(column, cols, { part: at.className, how: before }); else refocus(before);
  }

  // keepBeside puts an open date at its cell again, which stands elsewhere when
  // the columns change. While its row is scrolled out of sight, it stays.
  function keepBeside() {
    const cell = virtual.element(editing.row)?.querySelector(`td[data-prop=${editing.prop}]`);
    if (!cell) return;
    const [c, w] = [cell, laidOut.wrap].map((el) => el.getBoundingClientRect());
    if (c.bottom > w.top && c.top < w.bottom) editing.beside(cell);
  }

  // setLines draws the lines ids. If the one with the focus is gone, the next one
  // below that is still there takes its place, else the one above. For the line
  // of a group that is a line, because its rows went elsewhere.
  function setLines(ids, changed, keepFocused) {
    const old = lines;
    lines = ids;
    virtual.setRows(ids, changed, keepFocused);
    const at = old.indexOf(focus.row);
    if (at < 0 || virtual.indexOf(focus.row) >= 0) return;
    const left = [...old.slice(at + 1), ...old.slice(0, at).reverse()].filter((id) => virtual.indexOf(id) >= 0);
    const row = (isLine(focus.row) && left.find(isLine)) || left[0] || null;
    focus = { row, col: focus.col, add: false };
  }

  // refocus gives the focus back to the table, or to what stands beside an
  // empty one.
  function refocus(how) {
    if (lines.length) restoreFocus(how); else (buttonOf({ kind: 'newRow' }) ?? buttonOf(TAB))?.focus(how);
  }

  // hideLoose folds the rows away that a person has left. It waits for the
  // place that the focus goes to.
  const hideLoose = () => {
    if (loose.length) setTimeout(() => { if (root.isConnected && loose.some((id) => !inside().has(id))) paint(new Set()); });
  };
  root.addEventListener('focusout', hideLoose);

  // openSpot tells which view is open and at which place its tab stands.
  function openSpot(bar) {
    const tabs = [...(bar?.children ?? [])];
    const at = tabs.findIndex((b) => b.getAttribute('aria-selected') === 'true');
    return `${at} ${tabs[at]?.dataset.view}`;
  }

  // placeTabs scrolls the tabs to where they stood before, and a tab that was
  // opened or has moved into sight. Nothing else moves.
  function placeTabs(left, spot) {
    const bar = slots.head.querySelector('.views');
    const tab = bar.querySelector('[aria-selected=true]');
    const start = tab.offsetLeft - bar.offsetLeft;
    bar.scrollLeft = openSpot(bar) === spot ? left : Math.min(start, Math.max(left, start + tab.offsetWidth - bar.clientWidth));
  }

  // notesOf tells why a row is in sight that does not match, and in which hidden
  // properties the search found one.
  function notesOf(r) {
    const at = found.get(r.id);
    return [
      hidden(r) && hiddenNote(whose('filter')),
      at === null && NOT_FOUND_NOTE,
      at && `Found in ${at.map((id) => propertyOf(schema, id)?.name).join(', ')}`,
    ].filter(Boolean);
  }

  // scrollFor tells how to focus what takes the place of el: without a scroll
  // when the person scrolled away from el.
  function scrollFor(el) {
    const r = el.getBoundingClientRect();
    return { preventScroll: !el.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)) };
  }

  // showFocus scrolls sideways until what has the focus stands beside the title
  // and not behind it (rule 18). A browser takes no account of a fixed column.
  // If the column is wider than the free part, its start shows, and for its edge
  // the edge itself.
  function showFocus() {
    const at = document.activeElement;
    const cell = laidOut?.wrap.contains(at) ? at.closest('[data-prop]') : null;
    const title = cell?.parentNode.querySelector('.title');
    if (!title || title === cell) return;
    const { wrap } = laidOut;
    const place = (el) => Number(el.getAttribute('aria-colindex'));
    const [box, width] = [wrap.getBoundingClientRect(), title.getBoundingClientRect().width];
    const before = place(cell) < place(title);
    const from = box.left + cell.parentNode.firstChild.getBoundingClientRect().width + (before ? 0 : width);
    const to = box.left + wrap.clientWidth - (before ? width : 0);
    let r = cell.getBoundingClientRect();
    if (r.width > to - from && at.matches('.col-resize')) r = at.getBoundingClientRect();
    if (r.left < from || r.width > to - from) wrap.scrollLeft += r.left - from;
    else if (r.right > to) wrap.scrollLeft += r.right - to;
  }

  // Every key shows the focus, before it does something and after it. What a key
  // focuses later, such as Tab, comes before the next task.
  const keyed = () => { byKey = true; setTimeout(() => { byKey = false; }); };
  root.addEventListener('keydown', (e) => { if (!MODIFIERS.has(e.key)) { keyed(); showFocus(); } }, true);
  root.addEventListener('keydown', (e) => { if (!MODIFIERS.has(e.key)) showFocus(); });
  root.addEventListener('keyup', keyed, true); // a space presses a button here
  root.addEventListener('focusin', () => { if (byKey) showFocus(); });

  const focusInside = () => (slots.body.contains(document.activeElement) ? scrollFor(document.activeElement) : null);

  // focusHeading focuses a part of the heading of a column. If the column is
  // gone from cols, the next one takes its place, else the one before.
  function focusHeading(id, cols, { part, how } = {}) {
    const i = cols.indexOf(id);
    for (const x of [...cols.slice(i), ...cols.slice(0, i).reverse()]) {
      const el = heading(x, part);
      if (el) { el.focus(how); return; }
    }
  }

  const heading = (id, part = 'th-name') => laidOut?.wrap.querySelector(`th[data-prop=${id}] .${part}`);

  const isBoard = (v) => v.def.layout === 'kanban' && !!propertyOf(schema, v.def.groupBy);

  // The board repaints first, because it shows a limited number of cards and
  // always the focused one.
  function focusCard(id) {
    focus.row = id;
    paint();
    slots.body.querySelector(`.card[data-row=${id}]`)?.focus();
  }

  // way tells whether a view has a sort, and by what it groups its rows.
  const way = (v) => `${v.def.sort.length > 0}|${grouping()?.id}`;

  function tableShape(v) {
    return [v.id, way(v), readOnly(), v.def.wrap, grouping()?.name, ...columns().map((p) => `${p.id}:${p.name}:${p.type}:${p.format}:${v.def.widths[p.id] ?? ''}`)].join('|');
  }

  // ---- Table ----

  // The title takes at most a part of the box, whatever its stored width. The
  // style sheet says how much (--title-most), and titleMost gives it in pixels.
  const shownWidth = (p, px) => (p.type === 'title' ? `min(${px}px, var(--title-most))` : `${px}px`);
  const titleMost = () => Math.floor(slots.body.clientWidth * (phone() ? 0.5 : 0.6)) || MAX_WIDTH;
  let relimit = null; // tells the edge of the title how far it goes now

  function tableView(v, shape) {
    const cols = columns();
    const widths = cols.map((p) => v.def.widths[p.id] ?? defaultWidth(p));
    relimit = null;
    const headRow = h('tr', { 'aria-rowindex': '1' },
      h('th', { scope: 'col', class: 'handle-col' }, h('span', { class: 'sr-only' }, 'Row actions')),
      cols.map((p, ci) => headerCell(v, p, ci)),
      readOnly() ? null : h('th', { scope: 'col', class: 'add-col' }, h('button', { type: 'button', 'aria-label': 'Add property', 'aria-haspopup': 'dialog', onclick: (e) => newProperty(e.currentTarget) }, '+')));
    sortable(headRow, 'th[data-prop]', 'prop', form.own, (id, target, side) => orderColumns(dropped(form.now().order, id, target, side), id));
    tableBody = h('tbody');
    const table = h('table', { class: 'dbt', 'aria-label': `${ctx.schema.title || 'Database'}, ${v.def.name}`, 'aria-rowcount': String(order.length + 1), 'aria-colcount': String(cols.length + 1) },
      h('colgroup', {}, h('col', { class: 'handle-col' }), cols.map((p, ci) => {
        const col = h('col', { 'data-prop': p.id });
        col.style.width = shownWidth(p, widths[ci]);
        return col;
      })),
      h('thead', {}, headRow), tableBody);
    const wrap = h('div', { class: v.def.wrap ? 'tablewrap' : 'tablewrap oneline', tabindex: '-1' }, table);
    virtual = createVirtualRows({
      scroller: wrap,
      body: tableBody,
      // A row that was deleted during a press leaves after the release.
      renderRow: (id) => (isLine(id) ? lineElement(groups.find((g) => g.line === id), cols.length) : rows.has(id) ? rowElement(seen, cols, rows.get(id)) : h('tr', { 'data-row': id })),
      spacer: () => h('tr', { class: 'spacer' }, h('td', { colspan: String(cols.length + 2) })),
      onCount: (n) => table.setAttribute('aria-rowcount', String(n + 1)),
    });
    wrap.addEventListener('scroll', markStop); // the rows that came into sight are drawn
    laidOut = { shape, way: way(v), wrap, cols: cols.map((p) => p.id), widths: cols.map((p, ci) => `${p.id}:${widths[ci]}`).join() };
    return wrap;
  }

  function headerCell(v, p, ci) {
    const width = v.def.widths[p.id] ?? defaultWidth(p);
    return h('th', { scope: 'col', class: p.type === 'title' ? 'title' : null, 'data-prop': p.id, 'aria-colindex': String(ci + 2) },
      h('button', {
        type: 'button', class: 'th-name', draggable: readOnly() ? null : 'true', 'aria-haspopup': 'dialog', 'aria-label': `${p.name}, ${TYPE_NAMES[p.type]}. Sort${readOnly() ? ' and filter' : ', filter and settings'}`,
        onclick: (e) => columnMenu(p, e.currentTarget),
        onkeydown: (e) => {
          const step = e.altKey && { ArrowLeft: -1, ArrowRight: 1 }[e.key];
          if (!step || readOnly()) return;
          e.preventDefault(); // never a page of the browser
          orderColumns(moved(form.now().order, p.id, step), p.id);
        },
      }, p.name),
      readOnly() ? null : resizeHandle(v, p, width));
  }

  // orderColumns writes the order ids after the column id has moved.
  function orderColumns(ids, id) {
    if (!ids || !stands()) return;
    form.write({ ...view().def, visible: ids });
    announce(`${propertyOf(schema, id).name} is now column ${ids.indexOf(id) + 1} of ${ids.length}.`);
  }

  // newProperty asks for a property, and gives the focus to its column once
  // that is drawn.
  function newProperty(button) {
    if (!there() || !canAddProperty(opened)) return;
    const content = propertyForm(opened, (id, list) => {
      opened.close();
      arrival = { role: { kind: 'column', property: id }, from: document.activeElement };
      submit(list);
    });
    openPopover(root, button, 'New property', content, { back: () => (laidOut?.wrap.querySelector('.add-col button') ?? buttonOf(TAB))?.focus() }).querySelector('input').select();
  }

  // columnMenu holds what the open view does with a property, above the settings
  // of the property. A reader has only what changes nothing for others. At the
  // press of an item the heading can be another element, or none if the view
  // hides the column. A heading stays when its property goes and comes back
  // between two drawings.
  function columnMenu({ id }, button) {
    const p = propertyOf(schema, id);
    if (!p || !stands()) return;
    const { cols } = laidOut;
    const back = { back: () => focusHeading(p.id, cols) };
    const items = [
      ['Sort ascending', () => sortBy(p.id, 'asc')],
      ['Sort descending', () => sortBy(p.id, 'desc')],
      ['Filter by this property', () => {
        if (refused([p.id])) { form.close(); return; }
        const at = heading(p.id);
        if (!at) openChips();
        openPopover(root, at ?? buttonOf(ADD_FILTER), 'Add filter', filterForm(form, { property: p.id }), at ? back : { back: () => focusRole(ADD_FILTER) });
      }],
      ...(readOnly() ? [] : [
        ...[['Move left', -1], ['Move right', 1]].map(([label, step]) => (moved(form.now().order, p.id, step)
          ? [label, () => { form.close(); orderColumns(moved(form.now().order, p.id, step), p.id); }] : null)),
        p.type === 'title' ? null : ['Hide in this view', () => { form.close(); hideProperties(form, [p.id]); }],
      ]),
    ].filter(Boolean);
    if (readOnly()) {
      openPopover(root, button, p.name, menu(p.name, items.map(([label, act]) => [label, () => (propertyOf(schema, p.id) ? act() : form.close())])), back);
      return;
    }
    const { el, update } = propertyMenu({ now: form.now, onOps: submit, announce, tell: form.tell, preview: ctx.preview || defaultPreview, losing }, p, { items, close: (refocus) => closePopover(root, refocus) });
    openPopover(root, button, `${p.name} settings`, el, { ...back, update });
  }

  // sortBy makes a property the first sort key and keeps the others behind it.
  function sortBy(property, direction) {
    const { def } = form.now();
    form.close();
    if (def.sort[0]?.property === property && def.sort[0].direction === direction) return;
    const key = { property, direction };
    form.change({ sort: [key, ...def.sort.filter((s) => s.property !== property)] }, [key]);
  }

  // Resizing changes the column locally while the pointer moves and writes
  // the whole view definition once, on release or on Enter. A title that is
  // stored wider than the box lets it show starts at the width that it can have.
  function resizeHandle(v, p, stored) {
    const most = () => (p.type === 'title' ? titleMost() : MAX_WIDTH);
    const start = () => Math.min(stored, most());
    let px = null; // the width that a resize has reached
    const grip = h('span', {
      class: 'col-resize', role: 'separator', tabindex: '0', 'aria-orientation': 'vertical',
      'aria-label': `Resize ${p.name}`, 'aria-valuemin': String(MIN_WIDTH),
    });
    const tell = () => {
      grip.setAttribute('aria-valuemax', String(most()));
      grip.setAttribute('aria-valuenow', String(px ?? start()));
    };
    tell();
    if (p.type === 'title') relimit = tell;
    const show = (w) => {
      px = w == null ? null : Math.min(clampWidth(w), most());
      tell();
      const col = laidOut?.wrap.querySelector(`col[data-prop=${p.id}]`);
      if (col) col.style.width = shownWidth(p, px ?? stored);
    };
    const commit = () => {
      const width = px;
      if (width === start()) show(null);
      if (px == null) return;
      stored = width;
      px = null;
      writeView(v, (current) => current.layout === 'table'
        ? { ...current, widths: { ...current.widths, [p.id]: width } }
        : null);
    };
    grip.addEventListener('pointerdown', (e) => {
      e.preventDefault();
      const x0 = e.clientX;
      const w0 = px ?? start();
      const moveH = (m) => show(w0 + m.clientX - x0);
      const up = () => {
        document.removeEventListener('pointermove', moveH);
        document.removeEventListener('pointerup', up);
        commit();
      };
      document.addEventListener('pointermove', moveH);
      document.addEventListener('pointerup', up);
    });
    grip.addEventListener('keydown', (e) => {
      if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') { e.preventDefault(); show((px ?? start()) + (e.key === 'ArrowRight' ? 10 : -10)); }
      else if (e.key === 'Enter') { e.preventDefault(); commit(); }
      else if (e.key === 'Escape') { e.preventDefault(); show(null); }
    });
    grip.addEventListener('blur', commit);
    return grip;
  }

  function rowElement(v, cols, r) {
    const by = grouping();
    const sorted = v.def.sort.length > 0;
    const fixed = sorted && !by;
    const drag = [sorted ? '' : ' to reorder', by ? ` to change ${by.name}` : ''].filter(Boolean).join(' or');
    const tr = h('tr', { 'data-row': r.id, class: counts(r) ? null : 'hidden-by-filter' });
    const handle = h('button', {
      type: 'button', class: 'row-handle', tabindex: '-1', 'aria-haspopup': 'menu',
      'aria-label': `Row ${r.cells[titleProperty(schema).id] || 'Untitled'} actions${drag && `. Drag${drag}`}`,
      draggable: !readOnly() && !fixed ? 'true' : null,
      title: fixed ? sortedTableNote(whose('sort')) : null,
      onclick: (e) => rowPopover(r, e.currentTarget, 'Row actions', rowMenu(r)),
    }, '⋮');
    tr.append(h('td', { class: 'handle-col', 'aria-colindex': '1' }, readOnly() ? null : handle));
    if (!readOnly()) {
      handle.addEventListener('dragstart', (e) => {
        if (fixed) { e.preventDefault(); announce(sortedTableNote(whose('sort'))); return; }
        e.dataTransfer?.setData(HELD, r.id);
      });
      tr.addEventListener('dragover', (e) => { if (!fixed) e.preventDefault(); });
      tr.addEventListener('drop', (e) => {
        e.preventDefault();
        if (fixed) { announce(sortedTableNote(whose('sort'))); return; }
        const moved = rows.get(e.dataTransfer?.getData(HELD));
        if (!moved || moved.id === r.id) return;
        if (groups) dropIn(moved, { to: groupOf(r), before: r }); else moveRow(moved, r);
      });
    }
    cols.forEach((p, ci) => { tr.append(cellElement(r, p, ci)); });
    return tr;
  }

  // drawn holds what the line of each group shows. withLines adds the lines
  // that show something else now to the rows that changed. A change of the
  // options draws everything again.
  const drawn = new Map();
  function withLines(changed) {
    const out = changed && new Set(changed);
    for (const g of groups) {
      const sig = JSON.stringify([!!ctx.loading, g.count, folded().has(g.id), editorsIn(g)]);
      if (drawn.get(g.line) !== sig) out?.add(g.line);
      drawn.set(g.line, sig);
    }
    return out;
  }

  // editorsIn names who edits in a folded group, where no cell shows it.
  function editorsIn(g) {
    if (!folded().has(g.id)) return [];
    return [...new Set((ctx.presence || []).filter((e) => g.rows.some((r) => r.id === e.edit?.row?.id)).map((e) => e.label))];
  }

  function lineElement(g, cols) {
    const open = !folded().has(g.id);
    const who = editorsIn(g);
    const part = (add, attrs, ...kids) => {
      const el = h('button', { type: 'button', tabindex: '-1', ...attrs }, kids);
      el.addEventListener('focus', () => { focus = { row: g.line, col: focus.col, add }; virtual.focused = g.line; });
      el.addEventListener('keydown', (e) => lineKey(e, g.line));
      return el;
    };
    const line = h('div', { class: 'group-line' },
      part(false, {
        class: 'fold', 'aria-expanded': String(open), 'aria-label': ctx.loading ? g.name : `${g.name}, ${rowsText(g.count)}`,
        onclick: (e) => {
          e.currentTarget.focus(); // not every browser does it at a press
          if (open) folded().add(g.id); else folded().delete(g.id);
          paint(new Set());
        },
      }, icon('chev'), h('span', { class: `opt ${g.color}` }, g.name), ctx.loading ? null : h('span', { class: 'count' }, String(g.count))),
      readOnly() ? null : part(true, { class: 'group-add', 'aria-label': `New row in ${g.name}`, onclick: () => createRow(inGroup(g.id), null, true) }, '+'),
      who.length ? h('span', { class: 'presence' }, `${who.join(', ')} editing`) : null);
    const tr = h('tr', { class: 'group', 'data-group': g.id ?? '' }, h('td', { colspan: String(cols + (readOnly() ? 1 : 2)), 'aria-colindex': '1' }, line));
    if (readOnly()) return tr;
    tr.addEventListener('dragover', (e) => e.preventDefault());
    tr.addEventListener('drop', (e) => {
      e.preventDefault();
      const moved = rows.get(e.dataTransfer?.getData(HELD));
      if (moved) dropIn(moved, { to: g.id, before: groups.find((x) => x.id === g.id).rows[0] });
    });
    return tr;
  }

  // lineKey moves from the line of a group, whose buttons are its two ends.
  function lineKey(e, line) {
    const i = lines.indexOf(line);
    const last = lines.length - 1;
    const to = {
      ArrowDown: [i + 1], ArrowUp: [i - 1], PageDown: [Math.min(last, i + 10)], PageUp: [Math.max(0, i - 10)],
      Home: [e.ctrlKey ? 0 : i], End: e.ctrlKey ? [last] : [i, true], ArrowLeft: [i], ArrowRight: [i, true],
    }[e.key];
    if (!to || e.altKey || e.metaKey) return;
    e.preventDefault();
    go(to[0], focus.col, to[1]);
  }

  // rowPopover opens the menu or a picker of a row. The focus goes back to
  // where it was opened, which can be drawn again or gone meanwhile.
  function rowPopover(r, anchor, label, content, { closed, ...how } = {}) {
    const pop = openPopover(root, anchor, label, content, {
      back: () => {
        if (anchor.isConnected) { anchor.focus(); return; }
        if (!virtual) { focusCard(r.id); return; } // someone made the table a board
        const there = virtual.indexOf(r.id) >= 0;
        if (there) focus = { row: r.id, col: focus.col, add: false };
        restoreFocus();
        // A pick brings back a row that a filter took away meanwhile.
        if (!there && kept.has(r.id)) arrival = { role: { kind: 'row', row: r.id, col: focus.col }, from: document.activeElement };
      },
      ...how,
      closed: () => { popped = null; closed?.(); hideLoose(); },
    });
    popped = focus.row = r.id;
    return pop;
  }

  function rowMenu(r) {
    return h('div', { class: 'db-menu', role: 'menu' },
      ctx.openRow ? h('button', { type: 'button', role: 'menuitem', class: 'mi', onclick: () => { closePopover(root); ctx.openRow(r.id); } }, 'Open') : null,
      h('button', { type: 'button', role: 'menuitem', class: 'mi', onclick: () => { closePopover(root); createRow(inGroup(groups && groupOf(r)), r, true); } }, 'Insert row above'),
      h('button', { type: 'button', role: 'menuitem', class: 'mi danger', onclick: () => { closePopover(root, true); deleteRow(r); } }, 'Delete row'));
  }

  const deleteRow = (r) => submit([ops.deleteRows([r])], 'Row deleted.');

  // losing counts the rows that a deletion takes a value from. It reads the
  // rows of now, because a menu stays open while they change.
  const losing = (holds) => ({ rows: [...rows.values()].filter((r) => holds(r.cells)).length, loading: !!ctx.loading });

  function presenceFor(r, p) {
    return (ctx.presence || []).filter((e) => e.edit && e.edit.row?.id === r.id && e.edit.property?.id === p.id).map((e) => e.label);
  }

  function cellElement(r, p, ci) {
    const value = r.cells[p.id];
    const others = presenceFor(r, p);
    const td = h('td', {
      'data-prop': p.id, 'aria-colindex': String(ci + 2), tabindex: '-1',
      class: [p.type === 'number' ? 'num' : '', p.type === 'title' ? 'title' : '', others.length ? 'has-presence' : ''].filter(Boolean).join(' ') || null,
    });
    if (p.type === 'checkbox') {
      td.append(h('input', {
        type: 'checkbox', 'aria-label': p.name, checked: value === true, disabled: readOnly(), tabindex: '-1',
        onchange: (e) => setCell(r, p, e.target.checked),
      }));
    } else {
      const shown = cellDisplay(schema, p, value);
      if (p.type === 'title' && r.body) td.append(textMark());
      td.append(shown == null ? h('span', { class: 'empty' }, 'Empty') : shown);
    }
    if (p.type === 'title') td.append(...notesOf(r).map((text) => h('span', { class: 'note' }, text)));
    const open = p.type === 'title' && ctx.openRow ? openButton(r, value) : null;
    const who = others.length ? h('span', { class: 'presence' }, `${others.join(', ')} editing`) : null;
    if (open || who) td.append(h('span', { class: 'cell-end' }, open, who));
    td.addEventListener('focus', () => { focus = { row: r.id, col: ci, add: false }; if (virtual) virtual.focused = r.id; });
    td.addEventListener('keydown', (e) => cellKey(e, r, p, ci, td));
    td.addEventListener('dblclick', () => {
      const opens = TYPED.has(p.type) && !readOnly();
      if (opens) showFocus(); // a date opens at the place of its cell
      startEdit(r, p, td);
      if (opens) showFocus(); // a browser can scroll to an editor that is wider than its place
    });
    td.addEventListener('click', () => {
      if (p.type === 'select' || p.type === 'multi_select') startEdit(r, p, td);
    });
    return td;
  }

  function openButton(r, title) {
    const own = (e) => e.stopPropagation(); // the cell takes the same keys and a double-click to edit
    return h('button', {
      type: 'button', class: 'row-open', tabindex: '-1', 'aria-label': `Open ${title || 'Untitled'}`, title: `Open (${OPEN_KEYS})`,
      onclick: () => ctx.openRow(r.id), ondblclick: own, onkeydown: own,
    }, 'Open');
  }

  // markStop makes one cell or button of a line the table's tab stop: the one
  // that has or had the focus, else the first. A column can be gone.
  function markStop() {
    const id = virtual.indexOf(focus.row) >= 0 ? focus.row : lines[0];
    const tr = virtual.element(id);
    const cells = [...(tr?.querySelectorAll('td[data-prop]') ?? [])];
    const el = isLine(id)
      ? (focus.add && tr?.querySelector('.group-add')) || tr?.querySelector('.fold')
      : cells[focus.col] ?? cells.at(-1);
    if (!el) return null;
    for (const other of tableBody.querySelectorAll('[tabindex="0"]')) if (other !== el) other.setAttribute('tabindex', '-1');
    el.setAttribute('tabindex', '0');
    return el;
  }

  function setCell(r, p, value) {
    touched(r.id);
    submit([ops.setCell(schema, r, p, value)]);
  }

  // ending reads what was typed in a cell and returns what is left to do with
  // it, or null for a text that does not fit. Where the host would refuse the
  // text, it is offered back at once.
  function ending(r, p, entry) {
    if (readOnly() || !rows.has(r.id) || propertyOf(schema, p.id)?.type !== p.type) {
      return () => { if (entry.typed) ctx.offer?.(r.id, p, entry.input.value); };
    }
    const got = entry.take();
    return got.error ? null : () => { if (!got.same) setCell(r, p, got.value); };
  }

  function startEdit(r, p, td) {
    if (readOnly()) return;
    // Updates rebuild the schema, so p may be an older copy: match by id.
    focus = { row: r.id, col: columns().findIndex((c) => c.id === p.id), add: false };
    if (virtual) virtual.focused = r.id;
    if (p.type === 'checkbox') { setCell(r, p, r.cells[p.id] !== true); return; }
    if (p.type === 'select' || p.type === 'multi_select') {
      rowPopover(r, td, p.name, optionPicker({ ...ctx, onOps: (list) => { touched(r.id); submit(list); } }, schema, p, r, r.cells[p.id], () => closePopover(root, true)));
      return;
    }
    if (!TYPED.has(p.type)) return;
    if (p.type === 'date') { editDate(r, p, td); return; }
    editing = { row: r.id, prop: p.id };
    let done = false;
    const finish = (save, back = true) => {
      if (done) return true;
      const end = save ? ending(r, p, entry) : () => {};
      if (!end) return false;
      done = true; // what follows can draw the view and get here again
      leaveCell = null;
      end();
      editing = null;
      if (rows.has(r.id)) {
        virtual?.rerender(new Set([r.id]), false);
        if (back) restoreFocus(); else hideLoose();
      }
      return true;
    };
    // A person who leaves for another place stays there. When only the window
    // loses the focus, the field still has it.
    leaveCell = (back) => finish(true, back) || finish(false, back);
    const leave = () => leaveCell?.(document.activeElement === entry.input);
    const entry = valueEntry(p, r.cells[p.id], { save: () => finish(true), cancel: () => finish(false), leave });
    editing.entry = entry;
    td.replaceChildren(...entry.nodes);
    entry.input.focus();
  }

  // A date opens at its cell, because a cell can be too narrow for the
  // pickers. Whatever closes it saves a date that fits, as leaving a cell does.
  // Until something is entered it follows the cell, which the undo keys and
  // other people change. An update without a change of the cell leaves a picker
  // alone, because a new value would clear a half typed one.
  function editDate(r, p, td) {
    let open = true;
    const now = () => rows.get(r.id)?.cells[p.id] ?? null;
    const follow = () => { if (!entry.begun && now() !== entry.stored) entry.show(now()); };
    const finish = (save) => {
      if (!open) return true;
      const end = save ? ending(r, p, entry) : () => {};
      if (!end) return false;
      open = false;
      editing = leaveCell = null;
      end();
      return true;
    };
    const entry = valueEntry(p, r.cells[p.id], {
      save: () => { if (finish(true)) closePopover(root, true); },
      cancel: () => { finish(false); closePopover(root, true); },
      leave: () => closePopover(root),
      now,
    });
    // The names of the row and the property tell others what is edited.
    const pop = rowPopover(r, td, p.name, h('div', { 'data-row': r.id, 'data-prop': p.id }, entry.nodes), { closed: () => finish(true) || finish(false), update: follow });
    // A press on the frame leaves the focus where it is, so it is no leaving.
    pop.addEventListener('mousedown', (e) => { if (e.target === pop) e.preventDefault(); });
    editing = { row: r.id, prop: p.id, entry, beside: (cell) => placeBelow(pop, root, cell) };
    leaveCell = () => closePopover(root, true);
  }

  // go moves the focus to a cell of a row or to a button of a line.
  function go(i, col, add = false) {
    if (i < 0 || i >= lines.length) return;
    focus = { row: lines[i], col: Math.max(0, Math.min(columns().length - 1, col)), add };
    virtual.reveal(i);
    restoreFocus();
  }

  function cellKey(e, r, p, ci, td) {
    const cols = columns();
    const i = virtual.indexOf(r.id);
    if (e.altKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      e.preventDefault();
      if (readOnly()) return;
      const sorted = seen.def.sort.length > 0;
      if (groups) {
        const move = arrowMove(groups, manual(), r, e.key === 'ArrowUp' ? -1 : 1, sorted, (x) => virtual.indexOf(x.id) >= 0);
        if (move) regroup(r, move);
        return;
      }
      if (sorted) { announce(sortedTableNote(whose('sort'))); return; }
      const ids = virtual.ids;
      if (e.key === 'ArrowUp' && i > 0) moveRow(r, rows.get(ids[i - 1]));
      if (e.key === 'ArrowDown' && i < ids.length - 1) moveRow(r, ids[i + 2] ? rows.get(ids[i + 2]) : null);
      return;
    }
    switch (e.key) {
      case 'ArrowDown': e.preventDefault(); go(i + 1, ci); break;
      case 'ArrowUp': e.preventDefault(); go(i - 1, ci); break;
      case 'ArrowRight': e.preventDefault(); go(i, ci + 1); break;
      case 'ArrowLeft': e.preventDefault(); go(i, ci - 1); break;
      case 'Home': e.preventDefault(); go(e.ctrlKey ? 0 : i, e.ctrlKey ? ci : 0); break;
      case 'End': e.preventDefault(); go(e.ctrlKey ? virtual.ids.length - 1 : i, e.ctrlKey ? ci : cols.length - 1); break;
      case 'PageDown': e.preventDefault(); go(Math.min(virtual.ids.length - 1, i + 10), ci); break;
      case 'PageUp': e.preventDefault(); go(Math.max(0, i - 10), ci); break;
      case 'Enter': case 'F2':
        e.preventDefault();
        if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && ctx.openRow) ctx.openRow(r.id); else startEdit(r, p, td);
        break;
      case ' ': if (p.type === 'checkbox') { e.preventDefault(); startEdit(r, p, td); } break;
      case 'Delete':
        if (e.shiftKey && !readOnly()) { e.preventDefault(); deleteRow(r); }
        break;
    }
  }

  const manual = () => [...rows.values()].sort(compareManual);

  // dropIn moves a row that was dropped on a line or a row of a group.
  function dropIn(r, { to, before }) {
    const sorted = seen.def.sort.length > 0;
    if (sorted && groupOf(r) === to) announce(sortedTableNote(whose('sort'))); else regroup(r, { to, before: sorted ? undefined : before });
  }

  // regroup makes a move (groups.js) as one step, and the focus goes with the
  // row, also into a folded group.
  function regroup(r, { to, before }) {
    if (regrouped()) return;
    const { def } = view();
    const from = groupOf(r);
    const move = cardMoveOps(schema, def, rows.get(r.id), to, before, keepsPlace(manual(), r, before));
    if (!move.length) return;
    touched(r.id);
    arrival = { role: { kind: 'row', row: r.id, col: focus.col }, from: document.activeElement };
    submit(move);
    if (from !== to) announce(`Moved “${r.cells[titleProperty(schema).id] || 'Untitled'}” to ${groups.find((g) => g.id === to)?.name}. ${grouping().name} changed for everyone.`);
  }

  function moveRow(r, before) {
    touched(r.id);
    focus.row = r.id;
    submit([ops.moveRows([r], before)]);
  }

  function restoreFocus(how) {
    if (!virtual || focus.row == null) return;
    const i = virtual.indexOf(focus.row);
    if (i < 0) return;
    if (!virtual.element(focus.row)) virtual.reveal(i);
    markStop()?.focus(how);
  }

  // createRow adds a row with the view's matching defaults; the row stays
  // visible to its creator even if those defaults cannot make it match, and in a
  // group that was folded. enter sends the focus to its title.
  function createRow(cells, before = null, enter = false) {
    if (readOnly()) return null;
    // The host fills a row from the filter of the view that the operation names.
    // It does not know a personal one.
    const values = { ...filterDefaults(schema, seen.def, dayOf()), ...cells };
    const { op, id } = ops.createRow(schema, seen.filter ? null : view(), values, before);
    touched(id);
    if (groups) folded().delete(values[seen.def.groupBy] ?? null);
    if (enter) arrival = { role: { kind: 'row', row: id, col: 0 }, from: document.activeElement };
    else {
      focus = { row: id, col: 0, add: false };
      if (virtual) virtual.focused = id;
    }
    submit([op]);
    return id;
  }

  return {
    update,
    // resized draws the rows that fit now that the box can have another size.
    resized() { virtual?.paint(); relimit?.(); },
    stop() { document.removeEventListener('pointerdown', press, true); held = null; leaveCell?.(); watchDay(false); query.stop(); closePopover(root); },
    get view() { return view(); },
    get order() { return order; },
    get kept() { return new Set(kept); },
    get editing() { return editing; },
    // typed tells whether an open cell holds text that is not saved.
    get typed() { return !!editing?.entry?.typed; },
    createRow,
    // shown lists the rows in the order of the view, group by group.
    get shown() { return isBoard(view()) || grouping() ? cardOrder(schema, view().def, rows, order) : order; },
    touched,
    // focusRow focuses the title cell or the card of a row, or the line of its
    // folded group. If the view does not show the row, it takes the first one,
    // else the selected view tab.
    focusRow(id) {
      const list = this.shown;
      const at = list.includes(id) ? id : list[0];
      if (!at) focusRole(TAB);
      else if (isBoard(view())) focusCard(at);
      else {
        const group = groups && groupOf({ id: at });
        const col = Math.max(0, columns().indexOf(titleProperty(schema)));
        focus = { row: groups && folded().has(group) ? lineOf(group) : at, col, add: false };
        restoreFocus();
      }
    },
    root,
  };
}
