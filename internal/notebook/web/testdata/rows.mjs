// rows.mjs opens the notebook on a page with a database of every property type
// and four views, for the tests of the row panel. The test plays the host.
'use strict';

import assert from 'node:assert/strict';
import { startApp, page, block, para, pid, bid, FakeSocket } from './page.mjs';
import { fire, post, task } from './dom.mjs';
import { answer } from '../query-worker.js';

const id = (prefix, tag) => prefix + tag.padEnd(25, 'q') + 'a';
export const DB = id('d_', 'd');
export const P = Object.fromEntries(['title', 'text', 'number', 'checkbox', 'select', 'multi', 'date', 'url'].map((k) => [k, id('pr_', k)]));
export const O = { todo: id('o_', 'todo'), doing: id('o_', 'doing'), red: id('o_', 'red'), blue: id('o_', 'blue') };
export const V = { table: id('v_', 't'), sorted: id('v_', 's'), open: id('v_', 'o'), board: id('v_', 'b') };
export const R = Object.fromEntries(['one', 'two', 'three', 'four'].map((k) => [k, id('r_', k)]));
export const NAMES = { title: 'Name', text: 'Notes', number: 'Score', checkbox: 'Done', select: 'Status', multi: 'Tags', date: 'Due', url: 'Site' };

const item = (kind, ref, fields) => ({ kind, ref: { id: ref, inc: '5' }, ver: '5', v: {}, ...fields });
const typeOf = (k) => (k === 'multi' ? 'multi_select' : k);

export const property = (k, over = {}) => item('property', P[k], {
  database: DB, definition: { name: NAMES[k], type: typeOf(k), ...(k === 'number' ? { format: 'plain' } : {}), ...over },
  option_order: k === 'select' ? [O.todo, O.doing] : k === 'multi' ? [O.red, O.blue] : [],
});

export const row = (name, cells = {}, { inc = '5', ver = inc, position } = {}) => ({
  ...item('row', R[name] ?? name, { database: DB, position: position ?? 'V' + Object.keys(R).indexOf(name) }),
  ref: { id: R[name] ?? name, inc }, ver,
  cells: Object.fromEntries(Object.entries(cells).map(([k, value]) => [P[k], { type: typeOf(k), value }])),
});

export const ROWS = [
  row('one', { title: 'One', text: 'First note', number: '3', checkbox: true, select: O.todo, multi: [O.red], date: '2026-12-31', url: 'https://one.test/' }),
  row('two', { title: 'Two', number: '9', select: O.doing }),
  row('three', { title: 'Three', number: '5', select: O.todo }),
  row('four', { title: 'Four', number: '1' }),
];

// text is a block in the body of a row, or of another one by its id.
export const text = (tag, name, content, more) => ({ ...block(tag, 'a', content, more), page: R[name] ?? name });

const table = (extra) => ({ display: { layout: 'table', visible: [P.title, P.number, P.select, P.date, P.url], widths: [] }, sort: [], filter: [], ...extra });
const VIEWS = {
  table: { name: 'All', ...table() },
  sorted: { name: 'By score', ...table({ sort: [{ property: P.number, direction: 'desc' }] }) },
  open: { name: 'Open', ...table({ filter: [{ property: P.select, op: 'is', value: O.todo }] }) },
  board: { name: 'Board', display: { layout: 'kanban', group_by: P.select, visible: [P.number, P.url], show_empty: true }, sort: [], filter: [] },
};

// view is a saved view with some parts of its definition replaced.
export const view = (k, over = {}, { ver = '5' } = {}) => ({ ...item('view', V[k], { database: DB, definition: { ...VIEWS[k], ...over } }), ver });

export const option = (k, name, { ref = O[name.toLowerCase()], color = 'gray', ver = '5' } = {}) => ({ ...item('option', ref, { property: P[k], name, color }), ver });

export const database = (over, { ver = '5' } = {}) => ({
  ...item('database', DB, { block: bid('db'), title: 'Tasks', property_order: Object.values(P), view_order: [V.table, V.sorted, V.open, V.board], ...over }), ver,
});

const schema = (over) => [
  database(over),
  ...Object.keys(P).map((k) => property(k)),
  option('select', 'Todo'),
  option('select', 'Doing', { color: 'blue' }),
  option('multi', 'Red', { color: 'red' }),
  option('multi', 'Blue', { color: 'blue' }),
  ...Object.keys(V).map((k) => view(k)),
];

export const settled = () => new Promise((resolve) => setImmediate(resolve));
export const address = (name, tag = 'a') => `#/${pid(tag)}${name ? '/' + (R[name] ?? name) : ''}`;
// place is the address without the open views (views.test.mjs looks at those).
export const place = () => location.hash.split('?')[0];

const PAGES = [page('a', { title: 'Home', position: 'A' }), page('b', { title: 'Plans', position: 'B' })];

// open starts the app. hash is the first address and access the route. With
// load false the host only answers what the test tells it to. inToggle puts the
// database into a closed toggle, order sets the order of the saved views, rows
// replaces the rows, and items replaces or adds other parts of the database.
// The query of a view answers as the worker of a browser does: after the event
// or message that asks for it. A test that sets slow says itself when, with
// answer. With worker false the query answers at once, as in a browser that
// cannot start one. now is the time on the clock, which then runs by
// t.mock.timers. more are blocks that the page has below the database.
export async function open(t, { hash, state, storage, device, access = 'private', readOnly = null, width, load = true, inToggle = false, order, rows = ROWS, items: own = [], now, pages = PAGES, more = [], worker = true, fetch } = {}) {
  t.mock.timers.reset();
  t.mock.timers.enable(now ? { apis: ['setTimeout', 'setInterval', 'Date'], now: new Date(now) } : { apis: ['setTimeout'] });
  const { setTimeout } = globalThis;
  globalThis.setTimeout = (fn, ms) => setTimeout(() => task(fn), ms);
  const queries = { slow: false, asked: [], answer() { for (const reply of queries.asked.splice(0)) reply(); } };
  if (worker) globalThis.Worker = class {
    postMessage({ id, request }) {
      queries.asked.push(() => this.onmessage({ data: { id, ...answer(request) } }));
      if (!queries.slow) post(queries.answer);
    }
    terminate() {}
  };
  t.after(() => { delete globalThis.Worker; });
  const items = [...schema(order && { view_order: order }).filter((i) => !own.some((o) => o.ref.id === i.ref.id)), ...own];
  const blocks = [
    block('x', 'a', para('hello'), { position: 'A' }),
    ...(inToggle ? [block('fold', 'a', para('Details', 'toggle'), { position: 'B' })] : []),
    block('db', 'a', { kind: 'database', database: DB }, { position: 'C', parent: inToggle ? 'fold' : null }),
    ...more,
  ];
  const a = await startApp({ hash, state, storage, device, width, access: null, fetch: fetch ?? (async () => ({ ok: true, json: async () => ({ revisions: [] }) })) });
  t.after(() => { a.app.net.stop('test'); for (const m of a.app.databases.values()) m.handle.stop(); });

  const send = (m) => a.socket().recv(m);
  const { app } = a;
  let seq = 10;
  const snapshot = (scope, data, more = {}) => send({
    t: 'snapshot', generation: app.net.generation, seq: String(seq), scope, spill: 's', spill_part: 0, part: 0, parts: 1, data: { items: data }, ...more,
  });
  Object.assign(a, {
    queries,
    stop: () => task(() => app.net.stop('session_expired')),
    welcome: (more = {}) => send({ t: 'welcome', access, ...(readOnly ? { read_only: readOnly } : { session: 'tok', session_id: 'me' }), me: { label: 'Ann', verified: true }, ...more }),
    tree: (list = pages) => snapshot({ kind: 'tree' }, list),
    // The host sends a page with the schema of its databases, and without rows.
    page: (list = [...blocks, ...items]) => snapshot({ kind: 'page', id: pid('a') }, list),
    pageOf: (tag, list) => snapshot({ kind: 'page', id: pid(tag) }, list),
    window: (window, list, final, db = DB) => snapshot({ kind: 'database', id: db }, list, { window, rows: list.filter((i) => i.kind === 'row').length, final_window: final, spill_part: window }),
    schema: () => a.window(0, items, false),
    rows: (list = rows) => a.window(1, list, true),
    // body is what the host sends of a row: the row and its blocks.
    body: (name, list) => snapshot({ kind: 'row', id: R[name] }, [a.app.store.canonical.get(R[name]) ?? rows.find((r) => r.ref.id === R[name]), ...list]),
    watches: () => a.socket().frames('watch'),
    all: () => { a.tree(); a.page(); a.schema(); a.rows(); },
    delta: (changes, more = {}) => send({ t: 'delta', generation: app.net.generation, seq: String(++seq), tree: [], changes, ...more }),
    gone: (ref, more) => a.delta([{ deleted: { id: ref, inc: '5' } }], more),
    resync: () => send({ t: 'resync', generation: app.net.generation + 1, seq: String(++seq), scopes: [] }),
    presence: (label, name, k) => send({ t: 'presence', editors: [{ label, verified: true, page: pid('a'), edit: { database: { id: DB, inc: '5' }, row: { id: R[name], inc: '5' }, property: { id: P[k], inc: '5' } } }] }),
    // reconnect drops the socket and opens the next one with the welcome more.
    reconnect: (more) => { a.socket().drop(); a.timers.advance(60000); a.socket().open(); a.welcome(more); },

    db: () => app.pageView.entryOf(bid('db')).db,
    cell: (name, k = 'title') => a.db().querySelector(`tr[data-row="${R[name]}"] td[data-prop="${P[k]}"]`),
    // cellInput is the open editor of a cell. A date opens at its cell.
    cellInput: (name, k) => (k === 'date' ? a.db().querySelector('.db-pop') : a.cell(name, k)).querySelector('.cell-input'),
    card: (name) => a.db().querySelector(`.card[data-row="${R[name]}"]`),
    tab: (name) => a.db().querySelectorAll('[role=tab]').find((b) => b.textContent === name),
    button: (label, host = app.panelEl) => host.querySelectorAll('button').find((b) => b.textContent === label || b.getAttribute('aria-label') === label),
    press: (el, key, props = {}) => fire(el, 'keydown', { key, ...props }),

    panel: app.panelEl,
    field: (k) => app.panelEl.querySelector(`[data-prop="${P[k]}"]`),
    input: (k) => a.field(k).querySelector('.cell-input'),
    note: () => app.panel.note.textContent,
    fields: () => [app.panel.main, app.panel.rest].map((host) => (host.hidden ? [] : host.children.map((f) => f.querySelector('.rowpanel-name').textContent))),
    type: (k, text, input = a.input(k)) => { input.focus(); input.value = text; fire(input, 'input'); return input; },
    unfold: () => { if (!a.fields()[1].length) app.panel.foldBtn.click(); },
    fold: (tag = 'fold') => app.pageView.entryOf(bid(tag)).mark, // the button of a toggle
    active: () => document.activeElement,
    // focused compares without printing both elements when they differ.
    focused: (el, message = '') => assert.ok(el && document.activeElement === el, `${message || 'the focus'}: it is on ${name(document.activeElement)}, not on ${name(el)}`),
    notices: () => app.notices.map((n) => [n.message, (n.content.text || []).map((r) => r.text).join('')]),
    spoken: () => document.querySelector('#announce').textContent,
  });

  // ops lists the operations of this tab in order, sent or waiting.
  const seen = new Map();
  a.ops = () => {
    for (const s of FakeSocket.all) for (const m of s.frames('action')) seen.set(m.n, m.ops);
    for (const p of app.store.pending.actions) seen.set(p.n, p.ops);
    return [...seen.values()].flat();
  };
  // edits lists the written values as [row, property, value].
  a.edits = () => a.ops().filter((o) => o.op === 'set_cell').map((o) => [keyOf(R, o.row.id), keyOf(P, o.cell.property.id), ids(o.cell.value)]);
  a.ack = (status = 'applied') => {
    const m = a.socket().frames('action').at(-1);
    send({
      t: 'ack', n: m.n, seq: String(seq), outcomes: [{ indexes: m.ops.map((_, i) => i), status }],
      summary: { applied: 0, ignored: 0, refused: 0, copied_roots: [], complete: true }, results: [], results_sample: { total: 0, complete: true },
    });
    return m;
  };
  a.reject = () => send({ t: 'reject', n: a.socket().frames('action').at(-1).n, code: 'quota', retry: false, detail: {} });
  // isOpen checks that the panel shows this row and that the address names it.
  a.isOpen = (name) => {
    assert.equal(app.panelEl.hidden, false, 'the panel is open');
    assert.equal(app.row, R[name]);
    assert.equal(place(), address(name));
    assert.equal(app.panelEl.getAttribute('aria-label'), `Row: ${app.view().get(R[name]).cells[P.title].value || 'Untitled'}`);
  };
  a.isClosed = (hash = address()) => {
    assert.equal(app.panelEl.hidden, true, 'the panel is closed');
    assert.equal(app.row, null);
    assert.equal(place(), hash);
  };

  a.socket().open();
  if (load) { a.welcome(); a.all(); }
  return a;
}

// A second database with two views, on the page or on page b.
export const DB2 = id('d_', 'e');
export const W = [id('v_', 'w'), id('v_', 'y')];
const TITLE2 = id('pr_', 'z');
export const other = (order = W) => [
  item('database', DB2, { block: bid('db2'), title: 'Others', property_order: [TITLE2], view_order: order }),
  item('property', TITLE2, { database: DB2, definition: { name: 'Name', type: 'title' }, option_order: [] }),
  ...W.map((ref, i) => item('view', ref, { database: DB2, definition: { name: `Other ${i + 1}`, ...table({ display: { layout: 'table', visible: [TITLE2], widths: [] } }) } })),
];

// openBoth opens the page with the second database above the first one. order
// sets the order of its views.
export async function openBoth(t, order) {
  const a = await open(t, { load: false });
  a.welcome();
  a.tree();
  a.page([
    block('x', 'a', para('hello'), { position: 'A' }),
    block('db2', 'a', { kind: 'database', database: DB2 }, { position: 'B' }),
    block('db', 'a', { kind: 'database', database: DB }, { position: 'C' }),
  ]);
  a.schema();
  a.window(0, other(order), true, DB2);
  a.rows();
  return Object.assign(a, { db2: () => a.app.pageView.entryOf(bid('db2')).db });
}

const ids = (value) => (Array.isArray(value) ? value.map(ids) : value?.id ?? value);
const name = (el) => (el ? `${el.tagName}.${el.className} “${el.textContent.slice(0, 40)}”` : 'nothing');
export const keyOf = (names, ref) => Object.keys(names).find((k) => names[k] === ref) ?? ref;
