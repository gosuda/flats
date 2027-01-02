// The notebook page editor: shell, routing, connection status, typing
// flushes, notices and the wiring between the modules (TECH 9, 13, 14, 18).
'use strict';


import { $, h, icon, replace, toast, plural, placeBelow } from './dom.js';
import { Store, ref, isText, inBody, groupVersion, PARENT_KINDS, TEXT_KINDS, withDefaults } from './state.js';
import { Net } from './net.js';
import { PageView } from './blocks.js';
import { Editor, fieldRuns } from './editor.js';
import { ModelSelection, readCaret, readEndpoint, placeCaret, selectionText } from './selection.js';
import { Sidebar, parseRoute, resolveRoute, breadcrumb, routeOf } from './sidebar.js';
import { OpenViews } from './openviews.js';
import { OwnViews } from './ownviews.js';
import { SlashMenu, actionMenu, kindLabel } from './menu.js';
import { Presence, activity } from './presence.js';
import { undoOp, undoMessage, undoKey, keepsOwnUndo } from './undo.js';
import * as paste from './paste.js';
import { announce, nearestSurvivor } from './a11y.js';
import { Theme } from './theme.js';
import { History } from './history.js';
import * as act from './actions.js';
import { deleteRange, textLength, plainText } from './richtext.js';
import { fill } from './fill.js';
import { renderDatabase } from './table.js';
import { RowPanel } from './rowpanel.js';
import { RowBody } from './rowbody.js';
import { indexSchema, normalizeRows, normalizeSchema, normalizeView } from './query-worker.js';

export const FLUSH_MS = 200;   // typing reaches the server within 200 ms
export const RUN_IDLE_MS = 750; // a typing run closes after 750 ms idle
export const ROW_MS = 300;     // the least time between two requests for the text of a row
export const NOTICES_MAX = 8;
const RETAINED_MAX = 64;

const HAS_SUBPAGES = 'It has subpages.';
const TABLE_IN_ROW = 'A row cannot hold a table.';
const ROW_GONE = 'The row you were editing was deleted.';

// Texts by reject reason or, for other stops, by code.
const STOPPED = {
  session_expired: 'The server no longer knows this tab, so your unsaved edits cannot be sent.',
  receipt_expired: 'The server no longer has the receipt of an earlier edit, so your unsaved edits cannot be sent safely.',
  conflict: 'An unsaved edit conflicts with what the server recorded, so editing stopped.',
  too_large: 'An edit is too large to send.',
  outdated_page: 'This page is from an earlier release of Flats. Reload it.',
};

// What to say when the host refuses one of these operations.
const REFUSED = {
  create_view: 'The view was not added.',
  create_property: 'The property was not added.',
  set_view_order: 'The order was not changed.',
  set_option_order: 'The order was not changed.',
  set_view: 'The view was not changed.',
  set_property: 'The property was not changed.',
  set_option: 'The option was not changed.',
  set_page_layout: 'The width of the page was not changed.',
  move_page_into_row: 'The page was not moved.',
};
const REASONS = {
  item_limit: 'The database has reached a limit.',
  'move_page_into_row item_limit': 'The row cannot hold that much.',
  has_subpages: HAS_SUBPAGES,
  database_in_row: TABLE_IN_ROW,
};

const READ_ONLY = 'This notebook is over its disk quota. You can read it, but not edit it. Raise the quota or free space, then reload this page to edit.';
const NO_ROOM = 'This notebook has no room left in its disk quota. Raise the quota or free space.';

const pageTitleOf = (view, id) => { const p = view.get(id); return p ? p.title || 'Untitled' : 'another page'; };

export class App {
  constructor({ connect, fetch: fetchImpl = globalThis.fetch && globalThis.fetch.bind(globalThis), timers = globalThis, now } = {}) {
    this.timers = timers;
    this.fetch = fetchImpl;
    this.store = new Store();
    this.presence = new Presence();
    this.selection = new ModelSelection();
    this.notices = [];        // overwritten or refused text this tab remembers
    this.retained = [];       // recently acknowledged own content writes
    this.open = new Map();    // toggle id -> personal open state
    this.page = null;         // shown page id, or null
    this.missing = null;      // unknown page id from the address
    this.row = null;          // row id of the address: the row that the panel shows
    this.rowBlock = null;     // database block of that row, once the row was seen
    this.tables = new Map();  // the same for every row that the panel has shown
    this.trail = null;        // {order, at}: the last place of that row in the view
    this.arrival = null;      // {row or block, from}: gets the focus once it is loaded
    this.leaving = null;      // address changes that wait for the step back of closeRow
    this.hash = null;         // the address that is shown
    this.entry = null;        // the number of its entry in the browser's history, if it has one
    this.views = new OpenViews();
    this.own = new OwnViews(() => globalThis.sessionStorage); // filters and sorts that only this person sees
    this.saves = new Map();   // action that saves such a one for everyone -> what to do with the answer
    this.searches = new Map(); // database id -> the text of its quick search
    this.places = new Map();  // where hidden properties stood in their views (dbviews.js)
    this.folds = new Map();   // view id -> its folded groups (table.js)
    this.chips = new Set();   // views whose chips are unfolded at phone width (table.js)
    this.filled = null;       // the last block, if its table fills the window (fill.js)
    this.run = null;          // {key, action_id, idle}
    this.flushTimer = null;
    this.focusAfter = null;
    this.confirmDelete = false;
    this.peopleOpen = false;
    this.databases = new Map(); // block id -> {el, deps, handle} of mounted database views
    this.viewNotices = new Map(); // view id -> removal notice text (rule 10a)
    this.noticeVersion = 0;
    // {action, text, session, toast}: what Undo would reverse now. A change that
    // only this person sees has no action.
    this.offer = null;
    this.restores = 0; // page restores that the host has not answered
    // left is how many edits the redo keys can bring back. Only a change of an
    // own filter or sort needs a count: the host forgets its list at an edit.
    this.redoable = { left: Infinity };
    this.watched = { databases: '', row: null }; // what the last watch asked for besides the page
    this.rowTimer = null;     // runs for ROW_MS after a request for the text of a row
    this.rowDue = false;      // the next one waits for it
    this.#layout();
    this.theme = new Theme(() => this.#layoutClass());
    this.net = new Net(this.store, {
      welcome: (m) => this.#welcome(m),
      changed: (d) => this.#changed(d),
      confirmCreation: (ref) => { for (const l of this.lists) l.blocks.confirmCreation(ref); this.editor.confirmCreation(ref); },
      ack: (a, m) => this.#ack(a, m),
      reject: (a, m) => this.#reject(a, m),
      stopped: () => {
        for (const a of this.saves.keys()) this.#saved(a, []);
        this.#dropAction();
        this.render();
      },
      presence: (m) => { this.presence.update(m); this.render(); },
      activity: (m) => activity(m, this.main),
      overwrote: (list) => this.#overwrote(list),
      viewAdjustment: (m) => this.#viewAdjustment(m),
      status: () => (this.net.open ? this.#status() : this.render()), // a lost connection also changes what can be done
    }, { ...(connect ? { connect } : {}), timers, ...(now ? { now } : {}) });
    const context = (holder) => ({
      writable: () => this.writable(),
      view: () => this.view(),
      composing: () => this.#composingIn(holder()),
      presenceFor: (id) => this.presence.editing(id),
      assetExt: (hash) => this.store.canonical.assets.get(hash),
      renderDatabase: (block, el) => this.#database(block, el),
      toggleOpen: (id) => this.#toggle(id),
      isOpen: (b) => this.#isOpen(b),
      selected: (id) => this.#selected().has(id),
      onCheck: (b, checked) => b && this.queue([act.setBlock(b, { ...b.content, checked })]),
      onLanguage: (b, language) => b && this.queue([act.setBlock(b, { ...b.content, language })]),
      handle: (b, el) => this.#handle(b, el),
      caret: { read: readCaret, place: placeCaret },
    });
    this.pageView = new PageView(context(() => this.page));
    this.body = new RowBody(context(() => this.row), {
      write: () => this.#writeRow(),
      take: (button) => this.#takePage(button),
    });
    // An empty row has no block to drop another one on.
    this.#takesBlocks(this.body.start, () => 'inside', (view, blocks) => ({ inRow: true, ops: act.moveToPage(view, blocks, this.row) }));
    // The two lists of blocks that the editor serves. order is the one of the
    // last render.
    this.lists = [
      { el: this.pageEl, blocks: this.pageView, holder: () => this.page, order: [], leave: () => this.titleEl.focus() },
      { el: this.body.root, blocks: this.body.blocks, holder: () => this.row, order: [], leave: () => this.panel.focus() },
    ];
    this.editor = new Editor(this);
    for (const l of this.lists) {
      this.editor.attach(l.el);
      l.el.addEventListener('keydown', (e) => this.#selectionKey(e, l));
    }
    this.slashMenu = new SlashMenu((key, block, range) => this.#pickSlash(key, block, range));
    this.history = new History(this.historyEl, {
      fetch: this.fetch,
      session: () => this.net.open && this.writable() ? this.net.session : null,
      overQuota: () => this.net.readOnly === 'disk_quota',
      currentPages: () => new Set([...this.view().map.values()].filter((item) => item.kind === 'page').map((item) => item.ref.id)),
      onRecovering: (request) => this.#restoring(request),
      onRecovered: ({ root }) => { if (root) this.go(root.id); this.render(); },
      onClose: () => { this.historyBtn.setAttribute('aria-expanded', 'false'); this.render(); },
    });
    this.panel = new RowPanel(this.panelEl, {
      close: () => this.closeRow(),
      step: (id) => this.openRow(id, { focus: false }),
      copyLink: () => this.#copyLink(this.row),
      remove: () => this.#deleteRow(),
      submit: (ops) => {
        this.databases.get(this.rowBlock)?.handle.touched(this.row); // rule 11
        this.queue(ops);
      },
      offer: (property, text) => this.#lostValue(text, property, { deleted: this.panel.model.state === 'deleted' }),
      announce,
      body: this.body,
      resized: () => this.render(),
    });
    this.sidebar = new Sidebar({
      view: () => this.view(),
      current: () => this.page,
      go: (id) => this.go(id),
      writable: () => this.writable(),
      presenceOn: (id) => this.presence.onPage(id),
    }, this.treeHost);
    this.#events();
    this.#route();
    this.net.start();
    this.render();
  }

  // ---- state ----

  view() { return this.store.view(); }
  writable() { return this.net.access === 'private' && !this.net.readOnly && !this.net.stopped; }
  slashOpen() { return this.slashMenu.open; }
  menuKey(e) { return this.slashMenu.key(e); }
  pickSlash() { this.slashMenu.pick(); }
  closeSlash() { this.slashMenu.close(); }
  editableOf(id, field = 'text') { return (this.#listOf(id) ?? this.lists.find((l) => l.blocks.entryOf(id)))?.blocks.editableOf(id, field) ?? null; }
  announce(text) { announce(text); }

  // ---- the blocks of the page and of the open row ----

  // #listOf is the list that holds a block, if it is shown.
  #listOf(id) {
    const holder = this.view().get(id)?.page;
    return holder && this.lists.find((l) => l.holder() === holder);
  }

  // #listAt is the list that an element stands in.
  #listAt(el) { return this.lists.find((l) => l.el.contains(el)); }

  // #composingIn is the composition in one of the lists. The other one goes on
  // changing meanwhile.
  #composingIn(holder) { return this.store.composing?.page === holder ? this.store.composing : null; }

  // ---- layout ----

  #layout() {
    const root = $('#app');
    this.toggleSide = h('button', { type: 'button', class: 'btn icon menu-btn', 'aria-label': 'Pages', 'aria-expanded': 'false', 'aria-controls': 'side' }, icon('menu'));
    this.crumbs = h('nav', { class: 'crumbs', 'aria-label': 'Breadcrumb' });
    this.statusEl = h('span', { class: 'status', role: 'status' });
    this.peopleEl = h('div', { class: 'people-host' });
    this.historyBtn = h('button', { type: 'button', class: 'btn', 'aria-expanded': 'false', 'aria-controls': 'history' }, icon('history'), h('span', { class: 'lbl' }, 'History'));
    this.treeHost = h('div', { class: 'tree-host' });
    this.newPageBtn = h('button', { type: 'button', class: 'side-btn priv-only' }, icon('plus'), 'New page');
    this.side = h('nav', { id: 'side', class: 'side', 'aria-label': 'Notebook' },
      h('div', { class: 'side-head' }, h('span', { class: 'nb' }, 'Notebook')),
      h('div', { class: 'side-label', id: 'pages-label' }, 'Pages'),
      this.treeHost,
      h('div', { class: 'side-foot' }, this.newPageBtn));
    this.banners = h('div', { class: 'banners' });
    this.titleEl = h('h1', { class: 'ptitle', 'aria-label': 'Page title', 'data-ph': 'Untitled' });
    this.subpages = h('div', { class: 'subs' });
    this.pageEl = h('div', { class: 'blocks', tabindex: '-1', 'aria-label': 'Page content' });
    this.article = h('article', { class: 'page' }, this.banners, this.titleEl, this.subpages, this.pageEl);
    this.scroll = h('div', { class: 'scroll' }, this.article);
    // The next frame, because what fits changes the sizes that are observed.
    const sizes = new ResizeObserver(() => requestAnimationFrame(() => this.#fit()));
    for (const el of [this.scroll, this.article]) sizes.observe(el);
    this.panelEl = h('section', { class: 'rowpanel', tabindex: '-1' });
    this.panelEl.hidden = true;
    this.main = h('main', { class: 'main' },
      h('div', { class: 'top' }, this.toggleSide, this.crumbs, this.statusEl, this.peopleEl, this.historyBtn),
      h('div', { class: 'view' }, this.scroll, this.panelEl));
    this.historyEl = h('aside', { id: 'history', class: 'side hist', 'aria-label': 'History' });
    this.historyEl.hidden = true;
    replace(root, this.side, this.main, this.historyEl);
  }

  // #fit gives the last table the rest of the window. Every table draws the rows
  // that fit now.
  #fit() {
    this.last = this.pageEl.lastChild;
    this.filled = fill({ scroll: this.scroll, article: this.article, last: this.last, before: this.filled });
    for (const { handle } of this.databases.values()) handle.resized();
  }

  #layoutClass() {
    const root = $('#app');
    if (root) root.classList.toggle('phone', this.theme ? this.theme.phone : false);
    if (this.panel) this.#renderRow();
  }

  #events() {
    addEventListener('hashchange', () => {
      const waiting = this.leaving;
      this.leaving = null;
      this.#route({ closed: !!waiting });
      for (const change of waiting || []) change();
    });
    // A step to an entry with the same address shows nothing else, and only
    // this event tells of it. It also comes when a person asks for the open
    // address again. The browser then replaces the entry, which has no mark.
    addEventListener('popstate', () => {
      if (location.hash !== this.hash) return;
      if (history.state?.seen) this.entry = history.state.n ?? null;
      else this.#address(history.state, this.hash);
    });
    addEventListener('beforeunload', (e) => {
      if (!this.store.pending.size && !this.panel.typed && ![...this.databases.values()].some((m) => m.handle.typed)) return;
      e.preventDefault();
      e.returnValue = '';
    });
    document.addEventListener('click', (e) => {
      const a = e.target.closest && e.target.closest('a[href^="#/"]');
      if (!a || e.defaultPrevented || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      e.preventDefault();
      this.go(a.getAttribute('href').slice(2));
    });
    document.addEventListener('keydown', (e) => this.#undoKey(e));
    document.addEventListener('copy', (e) => this.#copy(e));
    document.addEventListener('focusin', (e) => this.#focusin(e));
    document.addEventListener('focusout', (e) => {
      if (e.target && e.target.closest && e.target.closest('[data-field]')) this.closeRun();
    });
    document.addEventListener('mouseup', () => this.#pointerSelection());
    this.toggleSide.addEventListener('click', () => this.#side(!this.side.classList.contains('open')));
    this.historyBtn.addEventListener('click', () => { this.closeRow(); this.#toggleHistory(!this.history.open); });
    this.newPageBtn.addEventListener('click', () => this.newPage(null));
    this.titleEl.addEventListener('input', (e) => { if (!e.isComposing) this.#titleInput(); });
    this.titleEl.addEventListener('compositionend', () => this.#titleInput());
    this.titleEl.addEventListener('keydown', (e) => this.#titleKey(e));
    this.titleEl.addEventListener('paste', (e) => {
      e.preventDefault();
      const text = (e.clipboardData && e.clipboardData.getData('text/plain')) || '';
      const s = getSelection();
      if (s && s.rangeCount) { s.deleteFromDocument(); s.getRangeAt(0).insertNode(document.createTextNode(text.replace(/\s*\n\s*/g, ' '))); s.collapseToEnd(); }
      this.#titleInput();
    });
  }

  #side(open) {
    this.side.classList.toggle('open', open);
    this.toggleSide.setAttribute('aria-expanded', String(open));
    if (open) this.side.querySelector('[role="treeitem"][tabindex="0"]')?.focus();
  }

  #toggleHistory(open) {
    this.history.toggle(open);
    this.historyBtn.setAttribute('aria-expanded', String(open));
  }

  // ---- routing ----

  // #route shows what the address names. closed tells that the address changed
  // because the row panel closed, focus is false when an opened row leaves the
  // focus where it is, and link tells that a person followed a link. Every
  // entry of the history gets a mark and a number when it is first shown, so a
  // step in the history is known from a new address, and one step back from
  // every other step. An entry of an earlier release has only the mark.
  #route({ closed = false, focus = true, link = false } = {}) {
    const { seen, n = null } = history.state ?? {};
    const last = { hash: parseRoute(this.hash), entry: this.entry };
    this.entry = seen ? n : (last.entry ?? -1) + 1;
    const r = resolveRoute(this.view(), location.hash);
    // The page may simply not be loaded yet; the tree decides once it is.
    const missing = r.missing && this.store.canonical.hasScope({ kind: 'tree' }) ? r.missing : null;
    const page = r.page || (missing ? null : r.missing) || null;
    const row = page && !this.leaving ? r.row || null : null;
    const was = { row: this.row, block: this.rowBlock };
    const from = document.activeElement;
    const shut = !!was.row && !row && page === this.page;
    // One step back from a row keeps the views that were opened beside it.
    const stay = closed || (shut && this.entry === last.entry - 1);
    closed ||= shut && !!seen;
    const turned = page !== this.page;
    const same = seen && !link && last.hash?.page === page && last.hash.block === r.block && row === was.row;
    if (turned) {
      if (this.page) this.editor.finish(this.page);
      this.views.clear();
      this.searches.clear();
    }
    if (!stay) this.views.name(r.views ?? []);
    if (was.row && row !== was.row) this.#leaveRow();
    this.hash = location.hash; // what ends before this draws the page that was open
    if (row !== was.row) { this.row = row; this.rowBlock = null; this.trail = null; }
    this.missing = missing;
    if (r.redirect || !seen) this.#address(history.state, r.redirect ? routeOf(page) : location.hash);
    if (page || missing) this.#show(page);
    // A new page has asked for its row already. The text of a row that was
    // deleted and came back is not here any more.
    if (row && !turned && (row !== this.watched.row || !this.store.canonical.hasScope({ kind: 'row', id: row }))) this.#watchRow();
    if (row && this.history.open) this.#toggleHistory(false);
    // Closing the panel to the address of a block returns to the row instead,
    // and a step that changes only the open views moves nothing.
    if (same) { /* what is on its way stays so */ } else if (!row) this.arrival = r.block && !closed ? { block: r.block, from } : null;
    else if (row !== was.row) this.arrival = focus ? { row, from } : null;
    this.render();
    if (shut && !this.arrival) this.#returnFocus(was.row, was.block);
  }

  // #address changes the address without a new entry in the history.
  #address(state, to) {
    history.replaceState({ ...state, seen: true, n: this.entry ?? undefined }, '', to);
    this.hash = location.hash;
  }

  // go follows a link in the app: a page id, or a page id with '/' and the id
  // of a block or a row. A link that names no views leaves them as they are.
  go(to) {
    this.#side(false);
    this.#navigate(() => {
      const [now, next] = [parseRoute(location.hash), parseRoute(routeOf(to))];
      const here = next && !next.views.length && next.page === now?.page && next.block === now.block && next.row === now.row;
      if (here || location.hash === routeOf(to)) this.#route({ link: true });
      else location.hash = routeOf(to);
    });
  }

  // ---- the open views ----

  // #settleViews brings the open views and the address in line with what is
  // there. An address that was typed a moment ago is not shown yet, and stays.
  #settleViews() {
    const view = this.view();
    const ids = this.#databases();
    const complete = [{ kind: 'page', id: this.page }, ...ids.map((id) => ({ kind: 'database', id }))].every((s) => this.store.canonical.hasScope(s));
    this.views.settle(view, ids.map((id) => view.get(id)).filter(Boolean), complete);
    this.#nameViews();
  }

  // #nameViews writes the open views into the address in place. While the
  // browser is about to take a step, it leaves the address alone.
  #nameViews() {
    if (!this.page || this.leaving || location.hash !== this.hash) return;
    const to = this.#addressNow();
    if (to !== this.hash) this.#address(history.state, to);
  }

  #addressNow() {
    const r = parseRoute(this.hash);
    return routeOf(this.page, r.block || r.row, this.views.names());
  }

  // openView opens a view of a database. It adds an entry to the history,
  // unless replace is set or a row is open: one step back closes the row. from
  // is the view that a new one was made from.
  openView(database, id, { replace = false, from = null } = {}) {
    this.#navigate(() => {
      if (this.views.of(database) === id) return;
      this.views.choose(database, id, from);
      if (this.row || replace) this.#address(history.state, this.#addressNow());
      else {
        this.entry = (this.entry ?? -1) + 1;
        history.pushState({ seen: true, n: this.entry }, '', this.#addressNow());
        this.hash = location.hash;
      }
      this.render();
    });
  }

  // #navigate changes the address now, or after the step back that closes the
  // row panel. The browser takes that step later and would undo the change.
  #navigate(change) { if (this.leaving) this.leaving.push(change); else change(); }

  // ---- the open row ----

  // openRow opens a row of this page in the panel. The first one adds an
  // address, with a mark that says that one step back closes the panel.
  openRow(id, { focus = true } = {}) {
    this.#navigate(() => {
      if (id === this.row) { if (focus) this.panel.focus(); return; }
      const to = routeOf(this.page, id);
      if (this.row) this.#address(history.state, to);
      else history.pushState({ row: true }, '', to);
      this.#route({ focus });
    });
  }

  // closeRow closes the panel at once and then takes the row out of the
  // address. next is the row that gets the focus in place of the closed one,
  // and change is what the closed panel gives way to.
  closeRow(next = null, change = () => this.render()) {
    if (!this.row) return;
    const { row, rowBlock } = this;
    this.#leaveRow();
    this.row = null;
    this.rowBlock = null;
    this.arrival = null;
    if (history.state?.row) { this.leaving = []; history.back(); }
    else this.#address(null, routeOf(this.page));
    change();
    this.#returnFocus(next || row, rowBlock);
  }

  // #leaveRow ends what a person does in the panel: it goes, or shows another
  // row. What they typed is saved or offered back.
  #leaveRow() {
    this.editor.finish(this.row);
    this.panel.leave();
    this.closeRun();
    this.closeSlash();
    this.#closePopup();
    this.selection.clear();
  }

  // #writeRow gives a row its first block.
  #writeRow() {
    const plan = act.createBlock(this.view(), null, withDefaults({ kind: 'paragraph', text: [] }), { page: this.view().get(this.row) });
    this.queue(plan.ops, { focus: { block: plan.id, offset: 0 } });
  }

  // #takePage asks for a page and moves its blocks into the open row. The page
  // itself goes, so one with subpages cannot be chosen.
  #takePage(button) {
    const row = this.view().get(this.row);
    const subpages = (p) => (this.view().pages(p.ref.id).length ? HAS_SUBPAGES : null);
    this.#pagePicker(button, 'Move into this row', (p) => this.queue([{ op: 'move_page_into_row', page: ref(p), row: ref(row) }], { undoable: `“${p.title || 'Untitled'}” is in this row now.` }), { except: this.page, refuse: subpages });
  }

  #deleteRow() {
    const { next, prev } = this.panel.model;
    const ops = [{ op: 'delete_rows', rows: [ref(this.view().get(this.row))] }];
    // The panel saves its text first, so Undo brings back the newest one.
    this.closeRow(next || prev, () => this.queue(ops, { undoable: 'Row deleted.' }));
  }

  // #returnFocus moves the focus from the closed panel to its row in the
  // view, or to the toggle that hides the database. A person who works
  // elsewhere keeps the focus there.
  #returnFocus(row, block) {
    const el = document.activeElement;
    if (el && el !== document.body && !this.panelEl.contains(el)) return;
    const toggle = this.pageView.entryOf(this.#closedToggle(block));
    const mounted = this.databases.get(block);
    if (toggle) toggle.mark.focus(); else if (mounted) mounted.handle.focusRow(row); else this.titleEl.focus();
  }

  // #arrive gives the focus to what the address names once it is there,
  // unless the person went on elsewhere meanwhile.
  #arrive() {
    const { row, block, from } = this.arrival;
    const there = row ? this.panel.model.state === 'row' : this.view().get(block)?.page === this.page;
    if (!there) {
      if (block && this.store.canonical.hasScope({ kind: 'page', id: this.page })) this.arrival = null;
      return;
    }
    this.arrival = null;
    const el = document.activeElement;
    if (el && el !== document.body && el !== from) return;
    if (row) this.panel.focus(); else this.focusBlock(block, 0);
  }

  // #renderRow shows the open row. The banners stand in the open panel, where
  // they stay in sight, and a page that it covers takes no focus.
  #renderRow() {
    const open = !!this.row;
    if (this.panelEl.hidden === open) {
      this.panelEl.hidden = !open;
      (open ? this.panel.notices : this.article).prepend(this.banners);
    }
    const covers = open && (this.theme.covers || this.panel.wide);
    const behind = covers && this.scroll.contains(document.activeElement);
    this.scroll.inert = covers;
    if (!open) { this.panel.close(); return; }
    this.panel.update(this.#rowModel());
    if (behind) this.panel.focus();
  }

  #rowModel() {
    const view = this.view();
    const item = view.get(this.row);
    const db = item?.kind === 'row' ? view.get(item.database) : null;
    const block = db && view.get(db.block);
    const here = block?.page === this.page;
    if (here) { this.rowBlock = block.ref.id; this.tables.set(this.row, this.rowBlock); }
    const handle = this.#closedToggle(this.rowBlock) ? null : this.databases.get(this.rowBlock)?.handle;
    const shared = { id: this.row, readOnly: !this.writable(), ...this.#beside(handle?.shown) };
    if (!here) {
      const scopes = [{ kind: 'page', id: this.page }, ...this.#databases().map((id) => ({ kind: 'database', id }))];
      const state = !scopes.every((s) => this.store.canonical.hasScope(s)) ? 'loading'
        : view.get(this.rowBlock)?.page === this.page ? 'deleted' : 'none';
      return { ...shared, state, row: null };
    }
    return {
      ...shared,
      state: 'row',
      row: normalizeRows([item])[0],
      schema: indexSchema(normalizeSchema(this.#schemaOf(db).schema)),
      visible: this.net.access === 'public' ? this.#shownProperties(db) : null,
      presence: this.presence.editors.filter((e) => e.edit?.row?.id === this.row),
      view,
      loading: !!item.body && this.store.canonical.loading({ kind: 'row', id: this.row }),
    };
  }

  // #shownProperties are the ones that the view of a Public visitor shows.
  // The owner may have hidden the others because they are private.
  #shownProperties(db) {
    const { def } = normalizeView(this.view().get(this.views.of(db.ref.id)));
    return new Set([...def.visible, def.groupBy]);
  }

  // #beside finds the rows before and after the open one in the view, if it
  // had a place there. A row that left the view keeps its last place.
  #beside(shown) {
    const at = shown ? shown.indexOf(this.row) : -1;
    if (at >= 0) this.trail = { order: shown, at };
    if (!shown || !this.trail) return { prev: null, next: null };
    const { order, at: place } = this.trail;
    const live = order === shown ? null : new Set(shown);
    const find = (step) => {
      for (let i = place + step; i >= 0 && i < order.length; i += step) if (!live || live.has(order[i])) return order[i];
      return null;
    };
    return { prev: find(-1), next: find(1) };
  }

  #show(id) {
    if (this.page === id) return;
    this.closeRun();
    this.flush();
    this.closeSlash();
    this.selection.clear();
    this.confirmDelete = false;
    this.page = id;
    if (id) {
      this.sidebar.reveal(this.view(), id);
      this.#watch();
      this.net.presence({ page: id, edit: null });
    }
  }

  // #watch asks the host for what is shown: the page with its tables, and the
  // text of the open row.
  #watch() {
    const databases = this.#databases();
    this.watched = { databases: databases.join(','), row: this.row };
    this.net.watch(this.page, databases, this.row);
  }

  // #watchRow asks for the text of the open row: at once for the first one, and
  // while a person goes through the rows once in ROW_MS for the last one. The
  // host allows a Public visitor few requests.
  #watchRow() {
    this.rowDue = !!this.rowTimer;
    if (this.rowDue) return;
    this.#watch();
    this.rowTimer = this.timers.setTimeout(() => {
      this.rowTimer = null;
      if (this.rowDue && this.row) this.#watchRow();
    }, ROW_MS);
  }

  // #askRow sends a request that waits. An edit needs it first: the host tells
  // only about the text of the row that it was asked for.
  #askRow() {
    if (!this.rowDue || !this.row) return;
    this.rowDue = false;
    this.#watch();
  }

  #databases() {
    if (!this.page) return [];
    return this.view().order(this.page).filter((b) => b.content.kind === 'database').map((b) => b.content.database);
  }

  // ---- connection ----

  #welcome(m) {
    document.body.classList.toggle('public', m.access !== 'private');
    // Announced here and not by the banner, which is inserted again whenever any banner changes.
    if (m.read_only) announce(`Read only. ${READ_ONLY}`);
    if (this.page) this.net.presence({ page: this.page, edit: null });
    if (this.offer?.session !== this.net.sessionId || !this.writable()) this.#dropAction();
    this.render();
  }

  #changed(d) {
    if (d && this.run && this.run.block) {
      // A remote content change to the block being typed closes the run.
      const remote = !(d.from && d.from.session_id === this.net.sessionId);
      if (remote && (d.changes || []).some((c) => (c.ref && c.ref.id === this.run.block) || (c.deleted && c.deleted.id === this.run.block))) this.closeRun();
    }
    if (d?.resync) this.#edited(); // after a rollback the host has no undo history
    const tree = this.store.canonical.hasScope({ kind: 'tree' });
    if (!this.store.composing) {
      if (!this.page || (this.missing == null && tree && !this.view().get(this.page))) this.#route();
      else if (tree && this.missing && this.view().get(this.missing)) this.#route();
    }
    if (this.page && this.#databases().join(',') !== this.watched.databases) this.#watch();
    // The host says so when a row that was deleted is back with its text.
    if (this.row && d?.scopes?.some((s) => s.kind === 'row' && s.id === this.row)) this.#watchRow();
    this.render();
  }

  #status() {
    const s = this.net.status;
    const pending = this.store.pending.size;
    if (s === 'unsaved' && this.statusEl.dataset.state !== s) announce(`Not saved. ${NO_ROOM}`);
    this.statusEl.dataset.state = s;
    const text = this.net.access === 'public' && s !== 'offline' ? 'Public · read only'
      : this.net.readOnly && s === 'saved' ? 'Read only'
      : s === 'saved' ? 'Saved' : s === 'saving' ? 'Saving…' : s === 'unsaved' ? 'Not saved' : s === 'stopped' ? 'Editing stopped'
        : pending ? `Disconnected · ${plural(pending, 'unsaved edit')}` : 'Disconnected';
    replace(this.statusEl, h('span', { class: 'dot', 'aria-hidden': 'true' }), text);
    this.#banners();
  }

  // ---- actions ----

  // queue sends ops as one action now. Typing held for the flush window is
  // released first so actions keep their order. undoable is the text of the
  // notice that offers Undo once the host has applied the action, or a function
  // that then gives the text, or null for no notice. It gets whether the host
  // adjusted the action.
  queue(ops, { focus, close = true, undoable } = {}) {
    if (!this.writable() || !ops.length) return null;
    this.closeRun();
    this.#releaseDraft();
    this.#edited();
    this.#askRow();
    const a = this.store.pending.push({ action_id: act.newActionId(), ops, close });
    if (undoable) {
      const late = typeof undoable === 'function';
      this.offer = { action: a, text: late ? null : undoable, late: late ? undoable : null, session: this.net.sessionId, toast: null };
      if (!this.net.open) this.#speakOffer();
    }
    if (focus) this.focusAfter = focus;
    this.render();
    this.net.flush();
    return a;
  }

  apply(plan) {
    if (!plan) return;
    if (plan.select) { this.selectBlocks(plan.select); return; }
    this.closeSlash();
    this.queue(plan.ops, { focus: plan.focus });
  }

  // typing records one content edit of a typing run. Edits within one flush
  // window coalesce into a single held action whose last write wins.
  typing(block, content, { baseV } = {}) {
    if (!this.writable()) return;
    const key = 'block:' + block.ref.id;
    this.#runFor(key, block.ref.id);
    this.#askRow();
    const draft = this.store.pending.draft(key);
    const canonical = this.store.canonical.get(block.ref.id);
    const op = { op: 'set_block', block: ref(block), content, base_v: baseV || (draft ? draft.ops[0].base_v : groupVersion(canonical || block, 'content')) };
    if (draft) this.store.pending.replaceOps(draft, [op]);
    else this.store.pending.push({ action_id: this.run.action_id, typing_block: ref(block), ops: [op], held: true, draftKey: key });
    this.#scheduleFlush();
  }

  #titleInput() {
    const page = this.view().get(this.page);
    if (!page || !this.writable()) return;
    const title = this.titleEl.textContent.replace(/\n/g, ' ');
    const key = 'title:' + page.ref.id;
    this.#runFor(key, null);
    const draft = this.store.pending.draft(key);
    const op = { op: 'set_page_title', page: ref(page), title };
    if (draft) this.store.pending.replaceOps(draft, [op]);
    else this.store.pending.push({ action_id: this.run.action_id, ops: [op], held: true, draftKey: key });
    this.#scheduleFlush();
    this.sidebar.render(this.view());
    replace(this.crumbs, breadcrumb(this.view(), this.page));
  }

  #titleKey(e) {
    if (e.isComposing) return;
    if (e.key === 'Enter' || (e.key === 'ArrowDown' && !e.shiftKey)) {
      e.preventDefault();
      const first = this.view().order(this.page)[0];
      if (first) this.focusBlock(first.ref.id, 0);
      else if (e.key === 'Enter' && this.writable()) {
        const plan = act.createBlock(this.view(), null, withDefaults({ kind: 'paragraph', text: [] }), { page: this.view().get(this.page) });
        this.queue(plan.ops, { focus: { block: plan.id, offset: 0 } });
      }
    }
  }

  #runFor(key, block) {
    this.#edited();
    if (this.run && this.run.key !== key) this.closeRun();
    if (!this.run) this.run = { key, block, action_id: act.newActionId(), idle: null };
    this.timers.clearTimeout(this.run.idle);
    this.run.idle = this.timers.setTimeout(() => this.closeRun(), RUN_IDLE_MS);
  }

  // closeRun ends the typing run: a caret jump, blur, idle time, a remote
  // change to the block or any other action (TECH 10).
  closeRun() {
    if (!this.run) return;
    this.timers.clearTimeout(this.run.idle);
    const draft = this.store.pending.draft(this.run.key);
    this.run = null;
    if (draft) { this.store.pending.release(draft, true); this.net.flush(); }
  }

  #scheduleFlush() {
    if (this.flushTimer) return;
    this.flushTimer = this.timers.setTimeout(() => { this.flushTimer = null; this.flush(); }, FLUSH_MS);
  }

  // flush releases held typing so it is sent; composition holds it back.
  flush() {
    if (this.store.composing) { this.#scheduleFlush(); return; }
    this.#releaseDraft();
    this.net.flush();
    this.#status();
  }

  #releaseDraft() {
    const last = this.store.pending.actions.at(-1);
    if (last && last.held) this.store.pending.release(last, !this.run || this.run.key !== last.draftKey);
  }

  // undo takes the newest change back. What only this person sees is newer than
  // the edits, or it is forgotten (ownviews.js).
  undo(redo) {
    const id = this.own.back(redo, (view) => !!this.view().get(view));
    if (!id) {
      const { redoable } = this;
      if (redo && !redoable.left) { toast(undoMessage({}, redo)); return; }
      const a = this.queue([undoOp(redo)]);
      if (a) { a.redoable = redoable; redoable.left += redo ? -1 : 1; }
      return;
    }
    this.#dropOffer();
    const { database, definition } = this.view().get(id);
    if (this.views.of(database) !== id) toast(`Your filter or sort of the view “${definition.name}” changed.`);
    this.render();
  }

  // #uncount corrects the count for an undo that left nothing to redo, or for a
  // redo that the host refused.
  #uncount({ redoable, ops: [{ op }] }) {
    redoable.left = Math.max(0, redoable.left + (op === 'redo' ? 1 : -1));
  }

  // #undoKey runs the undo keys wherever the focus is, except in a field
  // that has its own undo.
  #undoKey(e) {
    if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
    const step = undoKey(e);
    if (!step || keepsOwnUndo(e.target)) return;
    const redo = step === 'redo';
    if (!this.writable() && !this.own.can(redo)) return; // the browser can use the key
    e.preventDefault();
    this.undo(redo);
  }

  // #edited runs before an edit, which is newer than what the undo keys and the
  // notice would take back, and after a rollback, which leaves nothing of it.
  #edited() {
    this.#dropOffer();
    this.own.edited();
  }

  // #changeOwn runs act, which changes a filter or a sort that only this person
  // sees, and tells whether it did. text is for the notice with Undo.
  #changeOwn(act, text) {
    if (act()) {
      this.redoable = { left: 0 };
      this.#dropOffer();
      if (text) this.offer = { text, spoken: true, toast: toast(text, { actions: [['Undo', () => this.undo(false)]] }) };
    }
    this.render();
  }

  // #saveOwn sends op, which saves the filter and the sort of a view for
  // everyone. unsaved gives what the host left out, by what it stored.
  #saveOwn({ id }, op, unsaved) {
    const lost = () => { const def = this.#stored(id); return def && unsaved(def); };
    const done = this.own.save(id);
    const a = this.queue([op], { undoable: (adjusted) => (adjusted && lost()) || 'Saved for everyone.' });
    if (!a) { done(null); return; }
    this.saves.set(a, (applied, adjusted) => {
      const newest = this.offer?.action === a;
      done(applied ? this.#stored(id) : null, newest);
      const text = adjusted && !newest && lost();
      if (text) toast(text); // something newer has taken the notice
    });
  }

  // #saved tells such a save how the host answered, or that it never will.
  #saved(a, statuses) {
    const done = this.saves.get(a);
    this.saves.delete(a);
    done?.(['applied', 'adjusted'].includes(statuses[0]), statuses[0] === 'adjusted');
  }

  // #stored is the definition of a view that the host has.
  #stored(id) {
    const v = this.store.canonical.get(id);
    return v && normalizeView(v).def;
  }

  // The host undoes only the last entry of this session, so the notice goes
  // away with anything that puts another entry on top or empties the stack.
  // The notice speaks the deletion, or speakOffer if no notice comes. Without a
  // connection both speak: the deletion at once, and the offer when it comes.
  #showOffer(a, statuses) {
    if (!this.offer || this.offer.action !== a) return;
    const done = statuses.every((s) => s === 'applied' || s === 'adjusted');
    if (done && this.offer.late) this.offer.text = this.offer.late(statuses.includes('adjusted'));
    if (done && this.offer.text && !this.restores) {
      this.offer.toast = toast(this.offer.text, { actions: [['Undo', () => this.undo(false)]] });
      return;
    }
    if (done || statuses.every((s) => s === 'ignored')) this.#speakOffer();
    this.offer = null;
  }

  // A restored page is an undo entry of its own. Until the host answers, that
  // entry can be newer than any deletion, so no deletion offers Undo.
  async #restoring(request) {
    this.#edited();
    this.restores++;
    try { await request; } catch { /* History shows the error. */ }
    this.restores--;
    this.#dropOffer();
  }

  #dropOffer() {
    if (!this.offer) return;
    if (this.offer.toast) this.offer.toast.remove(); else this.#speakOffer();
    this.offer = null;
  }

  // #dropAction drops the notice of an edit that Undo cannot reverse any more.
  // Before the answer of the host nobody knows whether it was done.
  #dropAction() {
    if (!this.offer?.action) return;
    this.offer.toast?.remove();
    this.offer = null;
  }

  #speakOffer() {
    if (!this.offer.text || this.offer.spoken) return;
    announce(this.offer.text);
    this.offer.spoken = true;
  }

  // ---- results ----

  #ack(a, m) {
    const status = new Map();
    for (const g of m.outcomes || []) for (const i of g.indexes) status.set(i, g);
    const statuses = a.ops.map((_, i) => status.get(i)?.status);
    this.#saved(a, statuses);
    const lost = [];
    const refused = [];
    a.ops.forEach((op, i) => {
      const s = status.get(i);
      if (!s || s.status === 'applied' || s.status === 'adjusted') {
        if (op.op === 'set_block') this.#retain(a.n, op);
        return;
      }
      if (op.op === 'set_cell') this.#lostCell(op);
      if (op.op === 'set_block' || op.op === 'create_block') lost.push({ op, s });
      if (s.status !== 'ignored') refused.push([op, s.reason || s.status]);
    });
    this.#refused(refused);
    // A lost creation is kept next to the block it was placed after.
    const originalOf = (op) => (op.block ? op.block.id : op.place && (op.place.after || op.place.before) ? (op.place.after || op.place.before).id : null);
    if (lost.length) {
      const first = lost[0].s;
      const row = this.store.bodyOf(a);
      const message = row && !this.view().get(row) ? ROW_GONE
        : first.reason === 'kind' ? 'This block was changed into a kind your text cannot go into.'
        : first.status === 'ignored' ? 'The block you edited was deleted, so your edit was not applied.'
          : first.failed_index != null ? 'Your edit could not be applied whole, so none of it was applied.'
            : `Your edit was refused (${first.reason || first.status}).`;
      for (const { op } of lost) if (op.content && (isText(op.content.kind) || op.content.kind === 'code') && plainText(fieldRuns({ content: op.content }, 'text'))) this.notice(message, op.content, originalOf(op), row);
    }
    if (a.ops.length === 1 && (a.ops[0].op === 'undo' || a.ops[0].op === 'redo')) {
      if (a.ops[0].op === 'undo' && !['applied', 'adjusted'].includes(statuses[0])) this.#uncount(a);
      const msg = undoMessage(m.undo, a.ops[0].op === 'redo', status.get(0)?.reason);
      if (msg) toast(msg);
    }
    this.render();
    this.#showOffer(a, statuses); // it looks at the drawn view
  }

  #reject(a, m) {
    this.#saved(a, []);
    this.#showOffer(a, ['refused']);
    for (const op of a.ops) {
      if (op.op === 'undo' || op.op === 'redo') this.#uncount(a);
      if (op.op === 'set_cell') this.#lostCell(op);
      if ((op.op === 'set_block' || op.op === 'create_block') && op.content && (isText(op.content.kind) || op.content.kind === 'code')) {
        this.notice(`Your edit was refused (${m.code}).`, op.content, op.block ? op.block.id : null, this.store.bodyOf(a));
      }
    }
    if (!this.#refused(a.ops.map((op) => [op, m.code])) && !this.notices.length) toast(`Your edit was refused (${m.code}).`, { error: true });
    this.render();
  }

  // #refused says that something new or changed did not come to be. What the tab
  // showed of it is gone then. refused holds [operation, reason], and the first
  // one speaks for the others of its action.
  #refused(refused) {
    const [op, reason] = refused.find(([op]) => REFUSED[op.op]) ?? [];
    if (op) toast(`${REFUSED[op.op]} ${REASONS[`${op.op} ${reason}`] ?? REASONS[reason] ?? `Reason: ${reason}.`}`, { error: true });
    return !!op;
  }

  // #retain remembers this tab's acknowledged content writes, so an
  // overwrite notice can show the person's own text (TECH 14).
  #retain(n, op) {
    this.retained.push({ session_id: this.net.sessionId, n, block: op.block.id, content: op.content });
    while (this.retained.length > RETAINED_MAX) this.retained.shift();
  }

  // #overwrote handles delta entries naming a replaced content version of
  // one of this tab's receipts.
  #overwrote(list) {
    for (const o of list) {
      if (!o.source) continue;
      const r = this.retained.find((x) => x.session_id === o.source.session_id && x.n === o.source.n && x.block === o.block.id);
      if (!r) continue;
      const block = this.view().get(o.block.id);
      const who = o.by && o.by.label ? o.by.label : 'Someone';
      this.notice(`${who} changed this ${block ? kindLabel(block.content.kind).toLowerCase() : 'block'} after you.`, r.content, o.block.id, block?.page);
    }
    this.render();
  }

  // notice keeps text the person would otherwise lose, with Keep my text.
  // original is the block that the text belongs to, and holder the page or the
  // row that it was written in, or null for the open page.
  notice(message, content, original, holder = null) {
    this.notices.push({ id: act.newUnitId(), message, content, original, holder, page: this.page });
    while (this.notices.length > NOTICES_MAX) this.notices.shift();
    announce(message);
  }

  // #lostCell offers back what a person typed into a cell when the host did
  // not apply it. A choice or a checkbox has no text to keep.
  #lostCell(op) {
    if (typeof op.cell.value !== 'string') return;
    const view = this.view();
    const { id } = op.cell.property;
    this.#lostValue(op.cell.value, { id, name: view.get(id)?.definition.name }, { row: op.row.id, deleted: !view.get(op.row.id) });
  }

  #lostValue(text, property, { row = this.row, deleted = false } = {}) {
    if (!text.trim()) return;
    const view = this.view();
    const message = deleted ? ROW_GONE
      : view.get(row) && !view.get(property.id) ? 'The property you were editing was deleted.'
        : `Your edit of ${property.name} was not saved.`;
    const db = view.get((view.get(property.id) || view.get(row))?.database);
    this.notice(message, { kind: 'paragraph', text: [{ text, marks: [] }] }, db ? db.block : this.rowBlock);
    this.#banners();
  }

  // #keep puts such a text after its block, at the end of the page or row where
  // the block was, or below the table of a row that is gone too.
  #keep(n) {
    const view = this.view();
    const held = view.get(n.holder);
    const plan = act.keepMyText(view, held || view.get(n.original) ? n.original : this.tables.get(n.holder), n.content, held ? n.holder : n.page);
    this.notices = this.notices.filter((x) => x !== n);
    // An open panel keeps the focus, and the page stays where it is.
    const inRow = held?.kind === 'row';
    if (plan) this.queue(plan.ops, this.row || inRow ? {} : { focus: { block: plan.id, offset: 0 } });
    toast(`Your text was added as a new block${inRow && n.holder !== this.row ? ' in its row' : ''}. Nothing else changed.`);
  }

  // ---- rendering ----

  render() {
    const view = this.view();
    const page = this.page && view.get(this.page);
    const focused = this.#focusedBlock();
    this.#settleViews();
    document.body.classList.toggle('editing', this.writable());
    this.article.classList.toggle('narrow', !!page?.narrow);
    this.sidebar.render(view);
    replace(this.crumbs, page ? breadcrumb(view, this.page) : []);
    this.peopleEl.replaceChildren();
    const faces = this.net.access === 'private' && this.presence.faces(() => { this.peopleOpen = !this.peopleOpen; this.render(); }, this.peopleOpen, (id) => pageTitleOf(view, id));
    if (faces) this.peopleEl.appendChild(faces);
    this.historyBtn.hidden = this.net.access !== 'private' || !!this.net.stopped;
    this.newPageBtn.hidden = !this.writable();
    if (!page) {
      if (this.store.composing) { this.#status(); return; }
      this.pageView.page = null;
      this.pageEl.replaceChildren();
      this.subpages.replaceChildren();
      this.titleEl.removeAttribute('contenteditable');
      if (this.missing) {
        this.titleEl.textContent = 'This page does not exist';
        const first = view.firstPage();
        this.subpages.append(h('p', {}, first ? h('a', { class: 'ext', href: routeOf(first.ref.id) }, `Go to ${first.title || 'Untitled'}`) : null,
          this.net.access === 'private' ? [' or ', h('button', { type: 'button', class: 'linkish', onclick: () => this.history.toggle(true) }, 'look for it in History')] : null));
      } else {
        this.titleEl.textContent = 'Loading…';
      }
      this.#sweepDatabases();
      this.#renderRow();
      this.#status();
      return;
    }
    if (document.activeElement !== this.titleEl || this.titleEl.dataset.page !== page.ref.id) {
      this.titleEl.textContent = page.title;
      this.titleEl.dataset.page = page.ref.id;
    }
    if (this.writable()) this.titleEl.setAttribute('contenteditable', 'true'); else this.titleEl.removeAttribute('contenteditable');
    this.#subpages(view, page);
    if (!this.store.composing && this.store.canonical.loading({ kind: 'page', id: page.ref.id }) && !view.order(page.ref.id).length) {
      this.pageEl.replaceChildren(h('p', { class: 'note loading' }, 'Loading…'));
      this.pageView.page = null;
    } else {
      this.pageView.render(view, page.ref.id, this.pageEl);
    }
    this.#sweepDatabases();
    this.#renderRow();
    if (!this.store.composing) this.#settleFocus(view, focused);
    if (this.pageEl.lastChild !== this.last) this.#fit(); // also if no size changed
    if (!this.store.composing && this.arrival) this.#arrive();
    this.#status();
  }

  // #settleFocus gives the focus to what an action asked for, to the focused
  // block if it moved between the page and the open row, and to a neighbor if it
  // is gone. A block that the person left with its page or row is still there.
  #settleFocus(view, focused) {
    const list = this.lists.find((l) => l.order.includes(focused));
    const now = focused && this.#listOf(focused);
    if (focused && !view.get(focused)) {
      const next = nearestSurvivor(list?.order ?? [], focused, (id) => this.#listOf(id) === list);
      if (next) this.focusBlock(next, 0); else (list ?? this.lists[0]).leave();
      announce('The block you were editing was removed.');
    } else if (list && now && now !== list) this.focusBlock(focused, 0);
    for (const l of this.lists) l.order = l.holder() ? view.order(l.holder()).map((b) => b.ref.id) : [];
    const f = this.focusAfter;
    this.focusAfter = null;
    if (f && view.get(f.block)) this.focusBlock(f.block, f.offset ?? Infinity, f.field);
  }

  #subpages(view, page) {
    const kids = view.pages(page.ref.id);
    const items = [];
    if (kids.length) items.push(h('span', { class: 'note' }, icon('page'), `${plural(kids.length, 'subpage')}: `, kids.map((c, i) => [i ? ', ' : '', h('a', { class: 'ext', href: routeOf(c.ref.id) }, c.title || 'Untitled')])));
    if (this.writable()) {
      items.push(h('button', { type: 'button', class: 'btn', 'aria-haspopup': 'menu', onclick: (e) => this.#pageMenu(e.currentTarget) }, icon('grip'), h('span', { class: 'lbl' }, 'Page')));
    }
    replace(this.subpages, items);
  }

  #banners() {
    const out = [];
    const n = this.store.pending.size;
    if (this.net.stopped) {
      const { code, detail } = this.net.stopped;
      out.push(h('div', { class: 'banner bad', role: 'alert' }, icon('bad'),
        h('div', {}, h('strong', {}, 'Editing stopped. '), STOPPED[detail.reason] || STOPPED[code] || `The server could not accept your edits (${code}).`, n ? ` ${plural(n, 'unsaved edit')} stay on this screen. Copy them before you reload.` : ''),
        n ? this.#unsent() : null));
    } else if (this.net.readOnly) {
      out.push(h('div', { class: 'banner warn' }, icon('warn'), h('div', {}, h('strong', {}, 'Read only. '), READ_ONLY)));
    } else if (this.net.status === 'unsaved') {
      out.push(h('div', { class: 'banner bad' }, icon('bad'),
        h('div', {}, h('strong', {}, 'Not saved. '), `${NO_ROOM} This page keeps ${plural(n, 'unsaved edit')} and tries again to save. Copy your text before you close it.`),
        this.#unsent()));
    } else if (!this.net.open && n) {
      out.push(h('div', { class: 'banner warn', role: 'status' }, icon('warn'),
        h('div', {}, h('strong', {}, 'Reconnecting. '), `Your ${plural(n, 'unsaved edit')} stay on screen and are sent again when the connection is back. They are not saved yet.`)));
    }
    if (this.confirmDelete) {
      const page = this.view().get(this.page);
      const subs = page ? this.view().subtreeSize(page.ref.id) : 0;
      out.push(h('div', { class: 'banner bad', role: 'alert' }, icon('trash'),
        h('div', {}, h('strong', {}, `Delete “${page ? page.title || 'Untitled' : ''}”${subs ? ` and ${plural(subs, 'subpage')}` : ''}?`), ' You can restore it from History.'),
        h('div', { class: 'acts' },
          h('button', { type: 'button', class: 'btn danger', onclick: () => this.#deletePage() }, 'Delete'),
          h('button', { type: 'button', class: 'btn', onclick: () => { this.confirmDelete = false; this.render(); } }, 'Cancel'))));
    }
    for (const nt of this.notices) {
      const text = nt.content.kind === 'code' ? nt.content.text : plainText(nt.content.text || nt.content.caption || []);
      out.push(h('div', { class: 'banner info', role: 'status', 'data-notice': nt.id }, icon('info'),
        h('div', {}, h('strong', {}, nt.message), ' Your text was: ', h('q', {}, text),
          h('div', { class: 'note' }, 'Only this tab remembers your text. Reloading or closing it drops this notice.')),
        h('div', { class: 'acts' },
          this.writable() ? h('button', { type: 'button', class: 'btn primary', onclick: () => this.#keep(nt) }, 'Keep my text') : null,
          h('button', { type: 'button', class: 'btn', onclick: () => this.#copyUnsent([text]) }, 'Copy'),
          h('button', { type: 'button', class: 'btn', onclick: () => { this.notices = this.notices.filter((x) => x !== nt); this.render(); } }, 'Dismiss'))));
    }
    // Presence and every resend come here. A banner that stays the same keeps
    // its nodes, and with them the focus and a selection in the unsaved text.
    const shown = this.banners.children;
    if (out.length === shown.length && out.every((b, i) => b.isEqualNode(shown[i]))) return;
    const held = this.panelEl.contains(document.activeElement);
    replace(this.banners, out);
    if (held && !this.panelEl.contains(document.activeElement)) this.panel.focus();
  }

  // #unsent offers the unconfirmed text for copying and the edits as a file.
  #unsent() {
    const texts = this.store.unsentText();
    return [
      h('div', { class: 'acts' },
        h('button', { type: 'button', class: 'btn primary', onclick: () => this.#copyUnsent(texts) }, icon('copy'), ' Copy unsaved text'),
        h('button', { type: 'button', class: 'btn', onclick: () => this.#downloadUnsent() }, icon('download'), ' Download')),
      h('textarea', { class: 'unsent', 'aria-label': 'Unsaved text', readonly: '', rows: '3', hidden: !texts.length || null }, texts.join('\n\n')),
    ];
  }

  async #copyUnsent(texts) {
    const text = texts.join('\n\n');
    try {
      await navigator.clipboard.writeText(text);
      toast(`Copied ${plural(texts.length, 'text')}.`);
    } catch {
      const ta = this.banners.querySelector('textarea.unsent');
      if (ta) { ta.hidden = false; ta.focus(); ta.select(); }
      toast('Copying was blocked. Select the text and copy it.');
    }
  }

  #downloadUnsent() {
    const data = JSON.stringify({ notebook: location.pathname, pending: this.store.pending.actions.map((a) => ({ n: a.n, ops: a.ops })), text: this.store.unsentText() }, null, 2);
    const url = URL.createObjectURL(new Blob([data], { type: 'application/json' }));
    const a = h('a', { href: url, download: 'notebook-unsaved.json' });
    document.body.appendChild(a);
    a.click();
    a.remove();
    this.timers.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  // ---- focus and selection ----

  #focusedBlock() {
    const el = document.activeElement;
    const blk = el && el.closest && el.closest('.blk');
    return blk && this.#listAt(blk) ? blk.dataset.id : null;
  }

  focusBlock(id, offset = 0, field = 'text') {
    const el = this.editableOf(id, field);
    const block = this.view().get(id);
    if (!el || !block) { if (block) this.selectBlocks([id]); return; }
    this.selection.clear();
    el.focus();
    const len = textLength(fieldRuns(block, field) || []);
    placeCaret(el, { start: Math.min(offset, len) });
  }

  // #selectedIn is the list of a selection of blocks. One selection stays in
  // one list.
  #selectedIn() { return this.selection.crossBlock ? this.#listOf(this.selection.anchor.block) : undefined; }

  #selected() {
    const list = this.#selectedIn();
    return new Set(list ? this.selection.blocks(this.view(), list.holder()) : []);
  }

  selectBlocks(ids) {
    this.closeRun();
    this.selection.selectBlocks(ids);
    this.render();
    this.#listOf(ids[0])?.el.focus();
    announce(`${plural(ids.length, 'block')} selected.`);
  }

  // extendSelection starts or extends a cross-block selection from a caret
  // at a block boundary (Shift+arrow).
  extendSelection(block, caret, dir) {
    if (!this.selection.active) this.selection.set({ block: block.ref.id, offset: caret.anchor ?? caret.start });
    if (this.selection.extend(this.view(), block.page, dir)) {
      this.render();
      this.#listOf(block.ref.id)?.el.focus();
      announce(`${plural(this.#selected().size, 'block')} selected.`);
    }
  }

  // #pointerSelection materializes a native selection dragged across
  // blocks as model endpoints.
  #pointerSelection() {
    const s = globalThis.getSelection && getSelection();
    if (!s || !s.anchorNode || s.isCollapsed) return;
    const a = s.anchorNode.parentNode && (s.anchorNode.nodeType === 1 ? s.anchorNode : s.anchorNode.parentNode).closest('.blk');
    const f = s.focusNode.parentNode && (s.focusNode.nodeType === 1 ? s.focusNode : s.focusNode.parentNode).closest('.blk');
    const list = a && this.#listAt(a);
    if (!f || a === f || !list || this.#listAt(f) !== list) return;
    const ea = this.editableOf(a.dataset.id), ef = this.editableOf(f.dataset.id);
    const ca = ea ? readEndpoint(ea, s.anchorNode, s.anchorOffset) : null;
    const cf = ef ? readEndpoint(ef, s.focusNode, s.focusOffset) : null;
    if (ca == null || cf == null) return;
    this.selection.set({ block: a.dataset.id, offset: ca }, { block: f.dataset.id, offset: cf });
    s.removeAllRanges();
    this.render();
    list.el.focus();
  }

  #selectionKey(e, { el, blocks: drawn, holder }) {
    if (e.target !== el || !this.selection.active) return;
    const view = this.view();
    const ids = this.selection.blocks(view, holder());
    const blocks = act.roots(view, ids);
    const mod = e.metaKey || e.ctrlKey;
    if (e.key === 'Escape') { e.preventDefault(); this.selection.clear(); this.render(); return; }
    if (e.key === 'Enter') { e.preventDefault(); const b = ids[0]; this.selection.clear(); this.focusBlock(b, Infinity); return; }
    if ((e.key === 'ArrowUp' || e.key === 'ArrowDown') && !mod) {
      e.preventDefault();
      const dir = e.key === 'ArrowUp' ? -1 : 1;
      if (e.shiftKey) this.selection.extend(view, holder(), dir);
      else {
        const order = view.order(holder());
        const i = order.findIndex((b) => b.ref.id === (dir < 0 ? ids[0] : ids.at(-1)));
        const next = order[i + dir];
        if (next) this.selection.selectBlocks([next.ref.id]);
      }
      this.render();
      return;
    }
    if (!this.writable() || !blocks.length) return;
    if (e.key === 'Backspace' || e.key === 'Delete') {
      e.preventDefault();
      const next = nearestSurvivor(view.order(holder()).map((b) => b.ref.id), ids.at(-1), (id) => !ids.includes(id));
      this.selection.clear();
      this.queue(act.remove(blocks), { focus: next ? { block: next, offset: 0 } : null });
      announce(`Deleted ${plural(blocks.length, 'block')}.`);
      return;
    }
    if (mod && e.key.toLowerCase() === 'd') { e.preventDefault(); this.queue(act.duplicate(blocks)); return; }
    if (mod && e.shiftKey && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
      e.preventDefault();
      const ops = act.moveBy(view, blocks, e.key === 'ArrowUp' ? -1 : 1);
      if (ops) this.queue(ops);
      return;
    }
    if (e.key === 'Tab') {
      e.preventDefault();
      const plan = e.shiftKey ? act.outdent(view, blocks) : act.indent(view, blocks);
      if (plan && !plan.refused) this.queue(plan.ops);
      return;
    }
    if (mod && e.key === '/') { e.preventDefault(); this.#blockMenu(blocks, el, drawn.entryOf(ids.at(-1)).el); }
  }

  #copy(e) {
    const list = this.#selectedIn();
    if (!list) return;
    e.preventDefault();
    e.clipboardData.setData('text/plain', selectionText(this.view(), list.holder(), this.selection));
  }

  #focusin(e) {
    const blk = e.target && e.target.closest && e.target.closest('.blk');
    if (!this.page || this.net.access !== 'private') return;
    const block = blk && this.view().get(blk.dataset.id);
    const at = (edit) => this.net.presence({ page: this.page, edit: this.writable() ? edit : null });
    if (blk && block && block.content.kind === 'database') { at(this.#cellOf(e.target)); return; }
    if (blk && !e.target.closest('[data-field]')) return;
    if (this.selection.active && e.target !== this.#listOf(this.selection.anchor.block)?.el) { this.selection.clear(); this.render(); }
    at(block ? { block: ref(block) } : this.#cellOf(e.target));
  }

  // ---- block handle, menus, drag ----

  #handle(b, el) {
    const grip = el.querySelector('.grip'), add = el.querySelector('.add');
    grip.addEventListener('click', () => {
      const view = this.view();
      const ids = this.#selected();
      const blocks = ids.has(b.ref.id) ? act.roots(view, [...ids]) : [view.get(b.ref.id)].filter(Boolean);
      this.#blockMenu(blocks, grip);
    });
    add.addEventListener('click', () => {
      const block = this.view().get(b.ref.id);
      if (!block) return;
      const plan = act.createBlock(this.view(), block, withDefaults({ kind: 'paragraph', text: [] }));
      this.queue(plan.ops, { focus: { block: plan.id, offset: 0 } });
      const t = this.editableOf(plan.id);
      if (t) this.slashMenu.show(t, this.view().get(plan.id), '', { start: 0, end: 0 });
    });
    grip.addEventListener('dragstart', (e) => {
      const ids = this.#selected();
      const list = ids.has(b.ref.id) ? [...ids] : [b.ref.id];
      e.dataTransfer.setData('application/x-notebook-blocks', JSON.stringify(list));
      e.dataTransfer.effectAllowed = 'move';
    });
    const target = () => this.view().get(b.ref.id);
    this.#takesBlocks(el, (e) => this.#dropWhere(e, el, target()), (view, blocks, e) => {
      const at = target();
      if (!at || blocks.some((x) => x.ref.id === b.ref.id)) return null;
      return { inRow: inBody(at), ops: act.moveTo(view, blocks, at, this.#dropWhere(e, el, at)) };
    });
  }

  // #takesBlocks lets a person drop blocks on an element. where tells which mark
  // the element gets, and plan gives the operations and whether they lead into a
  // row, or null for no move.
  #takesBlocks(el, where, plan) {
    el.addEventListener('dragover', (e) => {
      if (!e.dataTransfer || !Array.from(e.dataTransfer.types || []).includes('application/x-notebook-blocks')) return;
      e.preventDefault();
      el.dataset.drop = where(e);
    });
    el.addEventListener('dragleave', () => { delete el.dataset.drop; });
    el.addEventListener('drop', (e) => {
      e.preventDefault();
      e.stopPropagation();
      delete el.dataset.drop;
      const view = this.view();
      let ids;
      try { ids = JSON.parse(e.dataTransfer.getData('application/x-notebook-blocks')); } catch { return; }
      const blocks = act.roots(view, ids);
      const move = blocks.length ? plan(view, blocks, e) : null;
      if (!move) return;
      const table = (x) => x.content.kind === 'database' || view.blocks(x.page, x.ref.id).some(table);
      if (move.inRow && blocks.some(table)) { toast(`The blocks were not moved. ${TABLE_IN_ROW}`, { error: true }); return; }
      this.queue(move.ops);
    });
  }

  #dropWhere(e, el, target) {
    const r = el.getBoundingClientRect();
    const y = (e.clientY - r.top) / Math.max(1, r.height);
    if (target && PARENT_KINDS.includes(target.content.kind) && y > 0.5 && (e.clientX - r.left) > 48) return 'inside';
    return y < 0.5 ? 'before' : 'after';
  }

  // #popup opens a menu below an element, which is the anchor if none is named.
  // The anchor gets the focus back.
  #popup(menu, anchor, at = anchor) {
    this.#closePopup();
    const close = menu.close;
    menu.close = () => { close(); this.popup = null; anchor.focus && anchor.focus(); };
    this.popup = menu;
    const host = this.panelEl.contains(anchor) ? this.panel.body : this.article;
    host.appendChild(menu);
    placeBelow(menu, host, at, parseFloat(getComputedStyle(host).paddingRight) || 0);
    menu.focusFirst();
    menu.scrollIntoView({ block: 'nearest' });
    const outside = (e) => { if (!menu.contains(e.target)) { menu.remove(); this.popup = null; document.removeEventListener('pointerdown', outside, true); } };
    document.addEventListener('pointerdown', outside, true);
  }

  #closePopup() { if (this.popup) { this.popup.remove(); this.popup = null; } }

  #blockMenu(blocks, anchor, at = anchor) {
    if (!blocks.length) return;
    const view = this.view();
    const targets = act.turnTargets(blocks);
    const entries = ['Turn into'];
    if (targets.length) for (const k of targets) entries.push([kindLabel(k), () => this.queue(act.turn(blocks, k))]);
    else entries.push([`${kindLabel(blocks[0].content.kind)} blocks cannot be turned into another kind.`, () => {}, { disabled: true }]);
    entries.push(blocks.length > 1 ? `${blocks.length} blocks` : 'Block',
      ['Duplicate', () => this.queue(act.duplicate(blocks))],
      ['Move up', () => { const ops = act.moveBy(view, blocks, -1); if (ops) this.queue(ops); }, { disabled: !act.moveBy(view, blocks, -1) }],
      ['Move down', () => { const ops = act.moveBy(view, blocks, 1); if (ops) this.queue(ops); }, { disabled: !act.moveBy(view, blocks, 1) }],
      ['Move to page…', () => this.#pagePicker(anchor, 'Move to page', (p) => { this.queue(act.moveToPage(view, blocks, p.ref.id)); toast(`Moved ${plural(blocks.length, 'block')} to ${p.title || 'Untitled'}.`); }, { at, except: blocks[0].page })],
      // An address has one place for a block or a row.
      ['Copy link', () => this.#copyLink(inBody(blocks[0]) ? this.row : blocks[0].ref.id)],
      ['Delete', () => { this.selection.clear(); this.queue(act.remove(blocks)); announce(`Deleted ${plural(blocks.length, 'block')}.`); }]);
    this.#popup(actionMenu('Block actions', entries), anchor, at);
  }

  // #pagePicker offers the pages except one. refuse gives the reason why a page
  // cannot be picked, or null.
  #pagePicker(anchor, label, onPick, { at = anchor, except = null, refuse = () => null } = {}) {
    const view = this.view();
    const entries = [label];
    const walk = (parent, depth) => {
      for (const p of view.pages(parent)) {
        const hint = refuse(p);
        if (p.ref.id !== except) entries.push([`${'  '.repeat(depth)}${p.title || 'Untitled'}`, () => onPick(p), { disabled: !!hint, hint }]);
        walk(p.ref.id, depth + 1);
      }
    };
    walk(null, 0);
    if (entries.length === 1) entries.push(['There is no other page.', () => {}, { disabled: true }]);
    this.#popup(actionMenu(label, entries), anchor, at);
  }

  async #copyLink(id, views = []) {
    const url = location.origin + location.pathname + routeOf(this.page, id, views);
    try { await navigator.clipboard.writeText(url); toast('Link copied.'); } catch { toast('Copying was blocked.'); }
  }

  #pageMenu(anchor) {
    const page = this.view().get(this.page);
    if (!page) return;
    this.#popup(actionMenu('Page actions', [
      ['Add subpage', () => this.newPage(page)],
      ['Duplicate page', () => this.queue([{ op: 'duplicate_page', page: ref(page) }])],
      ['Full width', () => this.queue([{ op: 'set_page_layout', page: ref(page), narrow: !page.narrow }]), { checked: !page.narrow }],
      ['Move page…', () => this.#pagePicker(anchor, 'Move under', (p) => this.queue([{ op: 'move_page', page: ref(page), parent: ref(p), before: null }]), { except: page.ref.id })],
      ['Move to top level', () => this.queue([{ op: 'move_page', page: ref(page), parent: null, before: null }]), { disabled: !page.parent }],
      ['Delete page', () => { this.closeRow(); this.confirmDelete = true; this.render(); }, { disabled: !page.parent && this.view().pages(null).length <= 1, hint: !page.parent && this.view().pages(null).length <= 1 ? 'A notebook keeps at least one page.' : null }],
    ]), anchor);
  }

  newPage(parent) {
    const plan = act.createPage(this.view(), parent);
    this.closeRow(); // the open panel can cover the title, which gets the focus
    this.queue(plan.ops);
    if (parent) this.sidebar.expanded.add(parent.ref.id);
    this.go(plan.id);
    this.titleEl.focus();
  }

  #deletePage() {
    const page = this.view().get(this.page);
    this.confirmDelete = false;
    if (!page) return;
    const sibling = this.view().pages(null).find((p) => p.ref.id !== page.ref.id);
    const next = page.parent || (sibling && sibling.ref.id);
    this.queue([{ op: 'delete_page', page: ref(page) }]);
    toast(`Deleted “${page.title || 'Untitled'}”. Links to it show Missing page.`);
    if (next) this.go(next);
  }

  #toggle(id) {
    const b = this.view().get(id);
    if (!b) return;
    this.open.set(id, !this.#isOpen(b));
    this.render();
  }

  #isOpen(b) { return this.open.get(b.ref.id) ?? !!b.content.open_default; }

  // #closedToggle is the outermost closed toggle around a block, if any. The
  // blocks in it can keep their elements, which nobody sees and which are not
  // brought up to date.
  #closedToggle(id) {
    let found = null;
    for (let b = this.view().get(id); b; b = this.view().get(b.parent)) if (b.content.kind === 'toggle' && !this.#isOpen(b)) found = b.ref.id;
    return found;
  }

  // ---- slash menu ----

  openSlash(el, block, query, range) {
    if (!this.writable()) return;
    this.slashMenu.show(el, block, query, range);
  }

  #pickSlash(key, blockId, range) {
    const view = this.view();
    const block = view.get(blockId);
    if (!block) return;
    this.closeRun();
    const rest = deleteRange(block.content.text, range.start, range.end);
    const empty = !textLength(rest);
    if (TEXT_KINDS.includes(key) || key === 'code') {
      const content = key === 'code' ? { kind: 'code', text: plainText(rest), language: '' } : { ...withDefaults({ kind: key, text: rest }), ...(key === block.content.kind ? { ...block.content, text: rest } : {}) };
      this.queue([act.setBlock(block, content)], { focus: { block: blockId, offset: range.start } });
      return;
    }
    const cleaned = empty ? [] : [act.setBlock(block, { ...block.content, text: rest })];
    const finish = (create, focus) => {
      const ops = act.replaceWith(view, block, [...cleaned, ...create], empty);
      this.queue(ops, { focus });
    };
    switch (key) {
      case 'divider': finish([{ op: 'create_block', ref: 'divider', proposed_id: act.newId('block'), place: { page: ref(view.get(block.page)), parent: block.parent ? ref(view.get(block.parent)) : null, after: ref(block) }, content: { kind: 'divider' } }]); return;
      case 'new_page': { const p = act.newPageLink(view, block); finish(p.ops); this.go(p.page); return; }
      case 'database': { const d = act.newDatabase(view, block); finish(d.ops); return; }
      case 'page_link': {
        const anchor = this.editableOf(blockId);
        this.#pagePicker(anchor, 'Link to page', (p) => finish([{ op: 'create_block', ref: 'link', proposed_id: act.newId('block'), place: { page: ref(view.get(block.page)), parent: block.parent ? ref(view.get(block.parent)) : null, after: ref(block) }, content: { kind: 'page_link', target: p.ref.id } }]));
        return;
      }
      case 'image': this.#pickImage(block, cleaned, empty); return;
    }
  }

  #pickImage(block, cleaned, empty) {
    const input = h('input', { type: 'file', accept: paste.IMAGE_TYPES.join(','), class: 'sr' });
    input.addEventListener('change', async () => {
      input.remove();
      const file = input.files && input.files[0];
      if (!file) return;
      const created = await this.#uploadImages([file], block);
      if (created.length) this.queue(act.replaceWith(this.view(), block, [...cleaned, ...created], empty));
    });
    document.body.appendChild(input);
    input.click();
  }

  async #uploadImages(files, after) {
    const view = this.view();
    const out = [];
    let prev = after;
    for (const file of files) {
      try {
        const r = await paste.upload(this.fetch, file);
        if (r.ext) this.store.canonical.assets.set(r.hash, r.ext);
        const id = act.newId('block');
        out.push({ op: 'create_block', ref: 'img' + out.length, proposed_id: id, place: { page: ref(view.get(after.page)), parent: after.parent ? ref(view.get(after.parent)) : null, after: out.length ? { tmp: 'img' + (out.length - 1) } : ref(prev) }, content: { kind: 'image', asset: r.hash, alt: file.name ? file.name.replace(/\.[^.]+$/, '') : '', caption: [] } });
        prev = null;
      } catch (err) {
        toast(`The image could not be uploaded: ${err.message}`, { error: true });
      }
    }
    return out;
  }

  // ---- paste ----

  async paste(data, t, caret) {
    const c = paste.classify(data);
    if (c.kind === 'plain' || t.field !== 'text' || t.block.content.kind === 'code') {
      this.editor.insertPlain(t, caret, c.text || (data.getData && data.getData('text/plain')) || '');
      return;
    }
    const block = this.view().get(t.block.ref.id);
    if (c.kind === 'image') {
      const created = await this.#uploadImages(c.files, block);
      if (created.length) this.queue(created);
      return;
    }
    const empty = !textLength(block.content.text);
    try {
      let r, view, inRow, live = block;
      // A table becomes code in a row, so a block that moved meanwhile needs
      // the answer for its new place.
      do {
        inRow = inBody(live);
        r = await paste.convert(this.fetch, { ...(c.kind === 'html' ? { html: c.html } : { markdown: c.text }), ...(inRow && { row: true }) });
        view = this.view();
        live = view.get(block.ref.id);
        if (!live) return;
      } while (inBody(live) !== inRow);
      const op = {
        op: 'markdown_to_blocks',
        place: { page: ref(view.get(live.page)), parent: live.parent ? ref(view.get(live.parent)) : null, after: ref(live) },
        markdown: r.markdown,
        proposed_ids: (r.refs || []).map((x) => ({ ref: x.ref, proposed_id: act.newId(x.kind) })),
      };
      if (r.warnings && r.warnings.length) toast(`Pasted with ${plural(r.warnings.length, 'change')}: ${r.warnings[0].message}`);
      this.queue(act.replaceWith(view, live, [op], empty));
    } catch {
      this.editor.insertPlain(t, caret, c.text || '');
    }
  }

  // ---- databases (table.js renders them) ----

  // #database mounts a database view once per block element and afterwards
  // only updates it, and only when something it shows changed, so focus and
  // an open cell editor survive remote changes (TECH 18). A view whose block
  // leaves the page is stopped by #sweepDatabases.
  #database(block, el) {
    const id = block.ref.id;
    const mounted = this.databases.get(id);
    // Renders happen on every keystroke; a view needs work only when the
    // display state or what decorates it changed.
    this.#settleOwn(block.content.database);
    const at = [this.view(), this.views.of(block.content.database), this.own.version, this.presence.editors, this.noticeVersion, this.writable(), this.#outdated(block.content.database)];
    if (mounted && mounted.el === el && sameItems(mounted.at, at)) return;
    const data = this.#databaseData(block);
    if (!data) {
      if (mounted) { mounted.handle.stop(); this.databases.delete(id); }
      el.replaceChildren(h('p', { class: 'note loading' }, 'Loading…'));
      return;
    }
    if (mounted && mounted.el === el) {
      mounted.at = at;
      if (sameItems(mounted.deps, data.deps)) return;
      mounted.deps = data.deps;
      mounted.handle.update(data.ctx);
      return;
    }
    if (mounted) mounted.handle.stop();
    this.databases.set(id, { el, at, deps: data.deps, handle: renderDatabase(block, el, data.ctx) });
  }

  // #databaseData gathers what table.js reads, with the items it came from
  // as deps: the view caches items, so an unchanged item keeps its identity.
  #databaseData(block) {
    const view = this.view();
    const db = view.get(block.content.database);
    if (!db) return null;
    const id = db.ref.id;
    const { schema, items } = this.#schemaOf(db);
    const views = (db.view_order || []).map((v) => view.get(v)).filter(Boolean);
    const rows = [];
    for (const it of view.map.values()) if (it.kind === 'row' && it.database === id) rows.push(it);
    const loading = this.store.canonical.loading({ kind: 'database', id });
    const writable = () => this.writable();
    const presence = this.presence.editors.filter((e) => e.edit && e.edit.database && e.edit.database.id === id);
    const open = this.views.of(id);
    const outdated = this.#outdated(id);
    const deps = [...items, ...views, ...rows, open, this.own.version, loading, writable(), outdated, JSON.stringify(presence), this.noticeVersion];
    const ctx = {
      schema,
      views,
      open,
      openView: (view, how) => this.openView(id, view, how),
      copyView: (view) => this.#copyLink(null, [view]),
      own: this.own,
      onOwn: (act, text) => this.#changeOwn(act, text),
      onSave: (view, op, unsaved) => this.#saveOwn(view, op, unsaved),
      stored: (view) => this.#stored(view),
      searches: this.searches,
      isPublic: this.net.access === 'public',
      places: this.places,
      folds: this.folds,
      chips: this.chips,
      tell: (text) => toast(text),
      rows: () => rows,
      loading,
      outdated,
      get readOnly() { return !writable(); }, // a view that is taken away asks before it saves
      presence,
      notices: this.viewNotices,
      preview: (property, definition) => this.#conversionPreview(property, definition),
      onOps: (ops, undoable) => this.queue(ops, { undoable }),
      openRow: (row) => this.openRow(row),
      offer: (row, property, text) => this.#lostValue(text, property, { row, deleted: !this.view().get(row) }),
      onShown: () => { if (this.row) this.#renderRow(); },
    };
    return { deps, ctx };
  }

  // #outdated tells whether the page can miss a change of others to a database:
  // from a lost connection until the database has arrived again.
  #outdated(id) { return !this.net.open || !this.store.canonical.hasScope({ kind: 'database', id }); }

  // #settleOwn ends the personal filters and sorts that everyone has now. A
  // write of this person that is on its way can still be refused.
  #settleOwn(database) {
    const waits = new Set(this.store.pending.actions.flatMap((a) => a.ops).filter((op) => op.op === 'set_view').map((op) => op.view.id));
    for (const id of this.view().get(database)?.view_order ?? []) {
      const def = !waits.has(id) && this.own.views.has(id) && this.#stored(id);
      if (def) this.own.settle(id, def);
    }
  }

  // #schemaOf gathers the properties and options of a database, with the items
  // that they came from.
  #schemaOf(db) {
    const get = (ids) => (ids || []).map((id) => this.view().get(id)).filter(Boolean);
    const props = get(db.property_order);
    const options = props.map((p) => get(p.option_order));
    const properties = props.map((p, i) => ({ ref: p.ref, definition: p.definition, options: options[i] }));
    return { schema: { database: db, title: db.title, properties }, items: [db, ...props, ...options.flat()] };
  }

  #sweepDatabases() {
    for (const [id, m] of this.databases) {
      const e = this.pageView.entryOf(id);
      if (e && e.db === m.el && m.el.isConnected) continue;
      m.handle.stop();
      this.databases.delete(id);
    }
  }

  // #cellOf names the value an element is in, for presence: a cell of a table
  // or a field of the row panel.
  #cellOf(el) {
    const cell = el.closest && el.closest('[data-prop]');
    const host = cell && cell.closest('[data-row]');
    const view = this.view();
    const row = host && view.get(host.dataset.row);
    const prop = cell && view.get(cell.dataset.prop);
    const db = row && view.get(row.database);
    return db && prop ? { database: ref(db), row: ref(row), property: ref(prop) } : null;
  }

  // #viewAdjustment keeps a schema change's view repair notice for this
  // tab until reload (rule 10a).
  #viewAdjustment(m) {
    const view = this.view();
    const text = adjustmentText(view, m.removed || []);
    if (!text) return;
    const prev = this.viewNotices.get(m.view);
    this.viewNotices.set(m.view, prev ? `${prev} ${text}` : text);
    this.noticeVersion++;
    this.render();
  }

  async #conversionPreview(property, definition) {
    const res = await this.fetch('/_notebook/api/conversion-preview', {
      method: 'POST', credentials: 'same-origin',
      headers: { 'X-Flats-Notebook': '1', 'Content-Type': 'application/json' },
      body: JSON.stringify({ property, definition }),
    });
    if (!res.ok) throw new Error(`preview failed: ${res.status}`);
    return res.json();
  }
}

const sameItems = (a, b) => a.length === b.length && a.every((x, i) => x === b[i]);

const REMOVED = {
  sort: (n) => `the sort by ${n}`,
  filter: (n) => `the filter on ${n}`,
  'filter-option': (n) => `the filter on ${n}, which named a deleted option`,
  'filter-value': (n) => `a deleted option in the filter on ${n}`,
  'filter-part': (n) => `the condition on ${n} in a filter with several conditions`,
  visible: (n) => `${n} from the shown properties`,
  width: (n) => `the column width of ${n}`,
  group_by: (n) => `grouping by ${n}, so the view is now a table`,
  row_group: (n) => `the grouping by ${n}`,
  gone: () => 'a reference to a deleted item',
  title_position: () => 'a position other than first for the title column',
  title_visibility: () => 'hiding the title column',
};

// adjustmentText names what a view repair removed, using property names
// that still exist.
function adjustmentText(view, removed) {
  const parts = [];
  for (const r of new Set(removed)) {
    const at = r.indexOf(':');
    const kind = at < 0 ? r : r.slice(0, at);
    const target = at < 0 ? null : view.get(r.slice(at + 1));
    const name = target && target.definition ? target.definition.name : 'a deleted property';
    const say = REMOVED[kind];
    if (say) parts.push(say(name));
  }
  if (!parts.length) return '';
  return `A schema change removed ${parts.length > 1 ? parts.slice(0, -1).join(', ') + ' and ' + parts.at(-1) : parts[0]} from this view.`;
}

if (!globalThis.notebookTest) globalThis.notebook = new App();
