// What a person does with the views of a database: the menu of a tab, a copy,
// a new view, and the order of tabs, columns, shown properties and options. The
// test plays the host, so it also sees what shows before the host answers.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, openBoth, view, option, property, database, row, keyOf, address, settled, DB, O, P, R, V, ROWS } from './rows.mjs';
import { pid } from './page.mjs';
import { fire } from './dom.mjs';
import { copyName } from '../dbviews.js';
import { popoverAnchor } from '../dbschema.js';

const each = async (t, cases, run) => { for (const [name, ...args] of cases) await t.test(name, (t) => run(t, ...args)); };
const plain = (x) => (Array.isArray(x) ? x.map(plain) : x && typeof x === 'object' ? (x.id ?? (x.tmp ? { tmp: x.tmp } : Object.fromEntries(Object.entries(x).map(([k, v]) => [k, plain(v)])))) : x);

const pop = (a) => a.db().querySelector('.db-pop');
const tabs = (a) => a.db().querySelectorAll('[role=tab]').map((b) => b.textContent);
const openTab = (a) => a.db().querySelectorAll('[role=tab]').find((b) => b.getAttribute('aria-selected') === 'true');
const items = (a) => pop(a)?.querySelectorAll('.mi').map((b) => b.textContent);
const pick = (a, label) => a.button(label, pop(a)).click();
const menu = (a, name, item) => { if (openTab(a).textContent !== name) a.tab(name).click(); a.tab(name).click(); if (item) pick(a, item); };
const settings = (a, name = null) => { if (name) a.tab(name).click(); a.button('View settings', a.db()).click(); return pop(a); };
const labelled = (host, label) => host.querySelectorAll('input, select, button').find((x) => x.getAttribute('aria-label') === label);
const set = (el, value) => { el.value = value; fire(el, 'change'); };
const said = (a) => a.db().querySelector('p[role=status][aria-live]').textContent;
const toasts = () => document.querySelectorAll('.toast').map((x) => x.querySelector('.toast-text').textContent);
const ops = (a, op) => a.ops().filter((o) => o.op === op);
const only = (a, op) => { const all = a.ops(); assert.deepEqual(all.map((o) => o.op), [op], 'one write'); return all[0]; };
const heading = (a, k) => a.db().querySelector(`th[data-prop="${P[k] ?? k}"] .th-name`);
const columns = (a) => a.db().querySelectorAll('th[data-prop]').map((th) => th.querySelector('.th-name').textContent);
const lines = (a) => pop(a).querySelectorAll('.db-line').map((l) => `${l.querySelector('input').checked ? '+' : '-'}${l.querySelector('label').textContent.replace(' (always shown)', '')}`);
const orderOf = (names, refs) => refs.map((r) => keyOf(names, r.id));

// confirm plays the host that has added what the last action creates.
const confirm = (a) => {
  for (const op of a.ops().filter((o) => o.op === 'create_view' || o.op === 'create_property')) {
    if (a.app.store.canonical.get(op.proposed_id)) continue;
    const [kind, order] = op.op === 'create_view' ? ['view', 'view_order'] : ['property', 'property_order'];
    const db = a.app.store.canonical.get(DB);
    a.delta([
      { kind, ref: { id: op.proposed_id, inc: '9' }, ver: '30', v: {}, database: DB, definition: plain(op.definition), ...(kind === 'property' && { option_order: [] }) },
      { ...db, [order]: [...db[order], op.proposed_id], ver: String(Number(db.ver) + 20) },
    ]);
  }
  a.ack();
};

test('a name that is typed when its view goes away changes no other view', async (t) => {
  const type = (a, text) => { const el = labelled(settings(a, 'By score'), 'View name'); el.value = text; fire(el, 'input'); };
  await each(t, [
    ['someone deletes the view', (a) => a.gone(V.sorted), []],
    ['the person opens another one', (a) => { location.hash = `${address()}?view=${V.board}`; }, [[V.sorted, 'Mine']]],
  ], async (t, act, saved) => {
    const a = await open(t);
    type(a, 'Mine');
    act(a);
    assert.equal(pop(a), null);
    assert.notEqual(openTab(a).textContent, 'By score');
    assert.deepEqual(ops(a, 'set_view').map((o) => [o.view.id, o.definition.name]), saved);
  });
});

test('a button that is pressed when its view goes away changes no other view', async (t) => {
  const filter = [{ property: P.select, op: 'is', value: O.todo }];
  const sort = [{ property: P.number, direction: 'desc' }];
  const press = async (t, find) => {
    const a = await open(t, { items: [view('table', { filter, sort }), view('open', { filter, sort })] });
    a.tab('Open').click();
    const button = find(a);
    fire(button, 'pointerdown');
    a.gone(V.open);
    fire(document.body, 'pointerup');
    button.click();
    const opened = pop(a)?.getAttribute('aria-label') ?? null;
    t.mock.timers.tick(1);
    assert.equal(openTab(a).textContent, 'All');
    assert.deepEqual(a.ops(), []);
    return opened;
  };
  const named = (label) => (a) => a.button(label, a.db());
  await each(t, [
    ['the × of a condition', named('Remove filter Status is Todo')],
    ['its tab', openTab],
    ['View settings', named('View settings')],
    ['a condition', named('Filter Status is Todo. Edit')],
    ['a sort key', named('Sorted by Score, descending. Edit')],
    ['Add filter', named('Add filter')],
    ['a heading', (a) => heading(a, 'title')],
    ['Add property', named('Add property')],
  ], async (t, find) => assert.equal(await press(t, find), null, 'nothing opens'));
  await t.test('Add view, which is for no view', async (t) => assert.equal(await press(t, named('Add view')), 'New view'));
  await t.test('also when the person opens another view, before that one is drawn', async (t) => {
    const a = await open(t, { items: [view('table', { filter, sort })] });
    a.tab('Open').click();
    a.queries.slow = true;
    a.tab('All').click();
    named('Remove filter Status is Todo')(a).click();
    assert.deepEqual(a.ops(), []);
  });
});

test('a menu or form that opens before its view is drawn changes that view', async (t) => {
  const named = (label) => (a) => a.button(label, a.db()).click();
  const typed = (a) => { const el = labelled(pop(a), 'View name'); el.value = 'Mine'; fire(el, 'change'); };
  const filter = [{ property: P.select, op: 'is', value: O.todo }];
  await each(t, [
    ['Rename', (a) => { fire(a.tab('By score'), 'contextmenu'); pick(a, 'Rename'); typed(a); }, { name: 'Mine' }],
    ['View settings', (a) => { a.tab('By score').click(); named('View settings')(a); typed(a); }, { name: 'Mine' }],
    ['Add sort', (a) => { a.tab('By score').click(); named('Sort')(a); set(labelled(pop(a), 'Sort by'), P.title); fire(pop(a).querySelector('form'), 'submit'); }, { sort: [P.number, P.title] }],
    ['Add filter', (a) => { a.tab('By score').click(); named('Add filter')(a); set(labelled(pop(a), 'Property'), P.title); set(labelled(pop(a), 'Condition'), 'is empty'); fire(pop(a).querySelector('form'), 'submit'); }, { filter: [P.select, P.title] }],
    ['Add property', (a) => { a.tab('By score').click(); named('Add property')(a); fire(pop(a).querySelector('form'), 'submit'); }, {}],
    ['a condition of the drawn view', (a) => { a.tab('By score').click(); named('Filter Status is Todo. Edit')(a); }, null],
    ['the × of a condition of the drawn view', (a) => { a.tab('By score').click(); named('Remove filter Status is Todo')(a); }, null],
    ['a heading of the drawn view', (a) => { a.tab('By score').click(); heading(a, 'number').click(); }, null],
    ['a key on a heading of the drawn view', (a) => { a.tab('By score').click(); heading(a, 'number').focus(); a.press(a.active(), 'ArrowRight', { altKey: true }); }, null],
  ], async (t, act, saved) => {
    const a = await open(t, { items: [view('table', { filter }), view('sorted', { filter })] });
    a.queries.slow = true;
    act(a);
    assert.equal(openTab(a).textContent, 'All', 'not drawn yet');
    const writes = ops(a, 'set_view').map(({ view, definition: { name, sort, filter } }) => ({ view: view.id, ...plain({ name, sort: sort.map((s) => s.property), filter: filter.map((f) => f.property) }) }));
    assert.deepEqual(writes, saved ? [{ view: V.sorted, name: 'By score', sort: [P.number], filter: [P.select], ...saved }] : []);
    if (!saved) assert.deepEqual([pop(a), /now column/.test(said(a))], [null, false], 'nothing opens or is told');
    a.queries.answer();
    assert.equal(openTab(a).textContent, saved?.name ?? 'By score');
  });
});

test('the menu of the open tab opens with a click, a key and the right button', async (t) => {
  const ALL = ['Rename', 'Duplicate', 'Copy link', 'Move right', 'Delete view'];
  await each(t, [
    ['a click', 'All', (a) => a.tab('All').click(), ALL],
    ['Down', 'All', (a) => { a.tab('All').focus(); assert.equal(a.press(a.active(), 'ArrowDown').defaultPrevented, true); }, ALL],
    ['the context menu', 'All', (a) => assert.equal(fire(a.tab('All'), 'contextmenu').defaultPrevented, true), ALL],
    ['the context menu of another tab', 'By score', (a) => fire(a.tab('By score'), 'contextmenu'), ['Rename', 'Duplicate', 'Copy link', 'Move left', 'Move right', 'Delete view']],
    ['the last tab', 'Board', (a) => { a.tab('Board').click(); a.tab('Board').click(); }, ['Rename', 'Duplicate', 'Copy link', 'Move left', 'Delete view']],
  ], async (t, name, act, expected) => {
    const a = await open(t);
    act(a);
    assert.equal(openTab(a).textContent, name);
    assert.deepEqual(items(a), expected);
    assert.equal(popoverAnchor(pop(a).parentNode).textContent, name, 'it stands at the open tab');
    assert.equal(history.length, name === 'All' ? 1 : 2);
    a.focused(pop(a).querySelector('.mi'));
    a.press(a.active(), 'ArrowUp');
    a.focused(pop(a).querySelectorAll('.mi').at(-1), 'the last item');
    a.press(a.active(), 'ArrowDown');
    a.press(a.active(), 'ArrowDown');
    a.focused(pop(a).querySelectorAll('.mi')[1]);
    a.press(a.active(), 'End');
    a.focused(pop(a).querySelectorAll('.mi').at(-1));
    a.press(a.active(), 'Home');
    a.focused(pop(a).querySelector('.mi'));
    a.press(a.active(), 'Escape');
    assert.equal(pop(a), null);
    a.focused(openTab(a));
    assert.deepEqual(a.ops(), []);
  });
  const held = await open(t);
  const tab = held.tab('By score');
  fire(tab, 'pointerdown', { button: 2 });
  fire(tab, 'contextmenu');
  assert.ok(popoverAnchor(pop(held).parentNode) === tab, 'the press is not over, so the tabs are drawn later');
  t.mock.timers.tick(1);
  assert.equal(tab.isConnected, false);
  assert.equal(openTab(held).textContent, 'By score');
  assert.equal(items(held).length, 6);
  held.press(held.active(), 'Escape');
  held.focused(openTab(held));
  const a = await open(t);
  a.tab('Board').click();
  assert.equal(pop(a), null, 'a click on another tab only opens its view');
  assert.deepEqual(a.db().querySelectorAll('[role=tab]').map((b) => b.getAttribute('aria-haspopup')), [null, null, null, 'menu']);
  const b = await open(t, { order: [V.table] });
  menu(b, 'All');
  assert.deepEqual(items(b), ['Rename', 'Duplicate', 'Copy link'], 'the only view');
  for (const more of [{ access: 'public' }, { readOnly: 'disk_quota' }]) {
    const c = await open(t, more);
    menu(c, 'All');
    assert.deepEqual(items(c), ['Copy link']);
    assert.equal(c.tab('All').getAttribute('draggable'), null);
  }
});

test('the menu of a tab closes when nothing in it works any more', async (t) => {
  const a = await open(t);
  menu(a, 'All');
  a.gone(V.table);
  assert.equal(pop(a), null);
  a.focused(openTab(a), 'the view that opens');
  menu(a, 'By score');
  a.reconnect({ read_only: 'disk_quota', session: undefined, session_id: undefined });
  assert.equal(pop(a), null);
  menu(a, 'By score');
  assert.deepEqual(items(a), ['Copy link']);
});

test('Copy link names the page and this view only', async (t) => {
  for (const more of [{}, { access: 'public' }, { readOnly: 'disk_quota' }, { hash: address('one') }]) {
    const a = await open(t, more);
    menu(a, 'All', 'Copy link');
    await settled();
    assert.equal(globalThis.__clipboard, `https://nb.test/#/${pid('a')}?view=${V.table}`);
    assert.deepEqual(toasts(), ['Link copied.']);
    a.focused(a.tab('All'));
    menu(a, 'Board', 'Copy link');
    await settled();
    assert.equal(globalThis.__clipboard, `https://nb.test/#/${pid('a')}?view=${V.board}`);
  }
});

test('Rename selects the name in the view settings, and the focus comes back to the tab', async (t) => {
  const a = await open(t);
  menu(a, 'By score', 'Rename');
  assert.equal(pop(a).getAttribute('aria-label'), 'View settings');
  const name = labelled(pop(a), 'View name');
  a.focused(name);
  assert.deepEqual([name.selectionStart, name.selectionEnd], [0, 'By score'.length]);
  name.value = 'All';
  a.press(name, 'Enter');
  assert.match(pop(a).textContent, /Another view already has this name/);
  name.value = 'Ranking';
  a.press(name, 'Enter');
  assert.equal(only(a, 'set_view').definition.name, 'Ranking');
  a.press(name, 'Escape');
  assert.equal(openTab(a).textContent, 'Ranking');
  a.focused(openTab(a));
});

test('Duplicate copies the whole view in one write and opens the copy', async (t) => {
  const full = [
    ['a table', view('table', {
      display: { layout: 'table', visible: [P.url, P.title, P.number], widths: [{ property: P.title, px: 333 }] },
      sort: [{ property: P.number, direction: 'desc' }, { property: P.title, direction: 'asc' }],
      filter: [{ property: P.select, op: 'is any of', value: [O.todo, O.doing] }, { property: P.date, op: 'is empty' }],
    }), 'All'],
    ['a kanban', view('board', {
      display: { layout: 'kanban', group_by: P.select, visible: [P.url, P.date], show_empty: false },
      sort: [{ property: P.date, direction: 'asc' }], filter: [{ property: P.text, op: 'contains', value: 'x' }],
    }), 'Board'],
  ];
  await each(t, full, async (t, source, name) => {
    const a = await open(t, { items: [source] });
    menu(a, name, 'Duplicate');
    const op = only(a, 'create_view');
    assert.deepEqual(plain(op.definition), { ...source.definition, name: `${name} 2` });
    assert.deepEqual(tabs(a), ['All', 'By score', 'Open', 'Board', `${name} 2`], 'at once, as the last tab');
    assert.equal(openTab(a).textContent, `${name} 2`);
    a.focused(openTab(a));
    assert.equal(location.hash, `${address()}?view=${op.proposed_id}`);
    confirm(a);
    assert.equal(openTab(a).textContent, `${name} 2`);
    a.focused(openTab(a));
    history.back();
    await settled();
    assert.equal(openTab(a).textContent, name);
  });
});

test('the name of a copy counts up', () => {
  const long = '가'.repeat(200);
  for (const [name, names, expected] of [
    ['All', ['All'], 'All 2'],
    ['All 2', ['All 2'], 'All 2 2'],
    ['All 2', ['All', 'All 2'], 'All 3'],
    ['All', ['All', 'All 2', 'All 3'], 'All 4'],
    ['All 3', ['All', 'All 3', 'All 4'], 'All 5'],
    ['Sprint 2026', ['Sprint 2026'], 'Sprint 2026 2'],
    ['2026', ['2026'], '2026 2'],
    ['a\nb 1', ['a\nb', 'a\nb 1'], 'a\nb 2'],
    [long, [long], `${'가'.repeat(198)} 2`],
    [`${'😀'.repeat(198)} 9`, ['😀'.repeat(198), `${'😀'.repeat(198)} 9`], `${'😀'.repeat(197)} 10`],
  ]) assert.equal(copyName(name, names), expected);
});

test('a copy is a view like every other before the host has confirmed it', async (t) => {
  const a = await open(t);
  a.socket().drop();
  menu(a, 'All', 'Duplicate');
  const [{ proposed_id: id }] = ops(a, 'create_view');
  menu(a, 'All 2', 'Duplicate');
  assert.deepEqual(tabs(a).slice(4), ['All 2', 'All 3']);
  const [, { proposed_id: other }] = ops(a, 'create_view');
  menu(a, 'All 3', 'Move left');
  assert.deepEqual(tabs(a).slice(4), ['All 3', 'All 2']);
  assert.deepEqual(ops(a, 'set_view_order')[0].views.slice(-2), [{ id: other, inc: '0' }, { id, inc: '0' }]);
  menu(a, 'All 2', 'Rename');
  a.press(Object.assign(a.active(), { value: 'Mine' }), 'Enter');
  assert.deepEqual(ops(a, 'set_view')[0].view, { id, inc: '0' });
  a.press(a.active(), 'Escape');
  assert.deepEqual(tabs(a).slice(4), ['All 3', 'Mine']);
  a.button('New row', a.db()).click();
  assert.deepEqual(ops(a, 'create_row')[0].view, { id, inc: '0' });
});

test('what was drawn for a new view before the host confirmed it still writes to it', async (t) => {
  const a = await open(t);
  menu(a, 'All', 'Duplicate');
  const { proposed_id: id } = only(a, 'create_view');
  const grip = a.db().querySelector(`th[data-prop="${P.number}"] .col-resize`);
  settings(a);
  const name = labelled(pop(a), 'View name');
  confirm(a);
  assert.ok(grip.isConnected);
  assert.ok(name.isConnected);
  a.press(grip, 'ArrowRight');
  a.press(grip, 'Enter');
  assert.deepEqual(ops(a, 'set_view').at(-1).view, { id, inc: '9' });
  assert.equal(ops(a, 'set_view').at(-1).definition.display.widths.length, 1);
  set(name, 'Mine');
  assert.deepEqual([ops(a, 'set_view').at(-1).definition.name, openTab(a).textContent], ['Mine', 'Mine']);
});

test('Back after a second view opens the first one', async (t) => {
  for (const add of [(a) => menu(a, 'All', 'Duplicate'), (a) => { a.button('Add view', a.db()).click(); pick(a, 'Table'); }]) {
    const a = await open(t, { order: [V.table] });
    assert.equal(location.hash, address());
    add(a);
    assert.equal(tabs(a).length, 2);
    assert.equal(openTab(a), a.db().querySelectorAll('[role=tab]')[1]);
    a.focused(openTab(a));
    history.back();
    await settled();
    assert.equal(openTab(a).textContent, 'All');
    assert.equal(location.hash, `${address()}?view=${V.table}`);
  }
});

test('a view beside an open row is added without another step back', async (t) => {
  const a = await open(t);
  a.app.openRow(R.one);
  menu(a, 'All', 'Duplicate');
  a.isOpen('one');
  assert.equal(history.length, 2);
  a.button('Close').click();
  await settled();
  a.isClosed();
  assert.equal(openTab(a).textContent, 'All 2');
});

test('a view that the host refuses goes away and says why', async (t) => {
  const refuse = (a, reason = 'item_limit') => {
    const m = a.socket().frames('action').at(-1);
    a.socket().recv({
      t: 'ack', n: m.n, seq: '99', outcomes: [{ indexes: m.ops.map((_, i) => i), status: 'refused', reason }],
      summary: { applied: 0, ignored: 0, refused: 1, copied_roots: [], complete: true }, results: [], results_sample: { total: 0, complete: true },
    });
  };
  const LIMIT = 'The view was not added. The database has reached a limit.';
  const start = async (t, from = 'By score') => { const a = await open(t); menu(a, from, 'Duplicate'); return a; };
  await each(t, [
    ['the copy is open', () => {}, 'By score'],
    ['the source is gone', (a) => a.gone(V.sorted), 'All'],
    ['another view is open', (a) => a.tab('Board').click(), 'Board'],
  ], async (t, before, expected) => {
    const a = await start(t);
    const entries = history.length;
    before(a);
    refuse(a);
    assert.deepEqual(toasts(), [LIMIT]);
    assert.equal(openTab(a).textContent, expected);
    assert.ok(!tabs(a).includes('By score 2'));
    if (expected !== 'Board') { a.focused(openTab(a)); assert.equal(history.length, entries); }
  });
  await t.test('another page is open', async (t) => {
    const a = await start(t);
    location.hash = address(null, 'b');
    await settled();
    refuse(a);
    assert.equal(location.hash, address(null, 'b'));
    assert.deepEqual(toasts(), [LIMIT]);
  });
  await t.test('a confirmed copy that someone deletes later falls back to the first view', async (t) => {
    const a = await start(t);
    confirm(a);
    a.gone(ops(a, 'create_view')[0].proposed_id, { changes: [{ deleted: { id: ops(a, 'create_view')[0].proposed_id, inc: '9' } }] });
    assert.equal(openTab(a).textContent, 'All');
  });
  await t.test('an order and a property', async (t) => {
    const a = await open(t);
    menu(a, 'All', 'Move right');
    assert.deepEqual(tabs(a).slice(0, 2), ['By score', 'All']);
    refuse(a, 'invalid');
    assert.deepEqual(toasts(), ['The order was not changed. Reason: invalid.']);
    assert.deepEqual(tabs(a).slice(0, 2), ['All', 'By score']);
    menu(a, 'All', 'Move right');
    a.ack('ignored');
    assert.deepEqual(toasts().length, 1, 'something of it was gone, which shows');
    const b = await open(t);
    b.button('Add property', b.db()).click();
    fire(pop(b).querySelector('form'), 'submit');
    assert.equal(columns(b).at(-1), 'Property');
    heading(b, ops(b, 'create_property')[0].proposed_id).click();
    refuse(b);
    assert.equal(pop(b), null);
    assert.deepEqual(toasts(), ['The property was not added. The database has reached a limit.']);
    assert.ok(!columns(b).includes('Property'));
    const c = await open(t);
    menu(c, 'All', 'Duplicate');
    c.reject();
    assert.deepEqual(toasts(), ['The view was not added. Reason: quota.']);
  });
  await each(t, [
    ['a new name of a view', (a) => set(labelled(settings(a), 'View name'), 'Mine'), 'The view was not changed. Reason: name.'],
    ['a new name of a property', (a) => { heading(a, 'number').click(); set(labelled(pop(a), 'Property name'), 'Mine'); }, 'The property was not changed. Reason: name.'],
    ['a new color', (a) => { heading(a, 'select').click(); set(labelled(pop(a), 'Color of Todo'), 'red'); }, 'The option was not changed. Reason: name.'],
  ], async (t, act, told) => {
    const a = await open(t);
    act(a);
    assert.equal(a.ops().length, 1);
    refuse(a, 'name');
    assert.deepEqual(toasts(), [told]);
  });
});

test('at a limit nothing is sent and the tab says so', async (t) => {
  const more = Array.from({ length: 6 }, (_, i) => ({ ...view('table', { name: `View ${i}` }), ref: { id: 'v_' + `n${'abcdef'[i]}`.padEnd(25, 'q') + 'a', inc: '5' } }));
  const a = await open(t, { items: more, order: [...Object.values(V), ...more.map((v) => v.ref.id)] });
  assert.equal(tabs(a).length, 10);
  menu(a, 'All', 'Duplicate');
  a.button('Add view', a.db()).click();
  assert.deepEqual(toasts(), Array(2).fill('A database can have at most 10 views.'));
  assert.equal(pop(a), null);
  const props = Array.from({ length: 24 }, (_, i) => ({ ...property('text', { name: `P ${i}` }), ref: { id: 'pr_' + `n${'abcdefghijklmnopqrstuvwxyz'[i]}`.padEnd(25, 'q') + 'a', inc: '5' } }));
  const b = await open(t, { items: [database({ property_order: [...Object.values(P), ...props.map((p) => p.ref.id)] }), ...props] });
  b.button('Add property', b.db()).click();
  assert.deepEqual(toasts(), ['A database can have at most 32 properties.']);
  assert.equal(pop(b), null);
  assert.deepEqual([...a.ops(), ...b.ops()], []);
});

// drag moves el over to and drops it on its first or second half.
const drag = (el, to, half, between = () => {}) => {
  const data = new Map();
  const dataTransfer = { setData: (k, v) => data.set(k, v), getData: (k) => data.get(k) ?? '', get types() { return [...data.keys()]; } };
  const at = { dataTransfer, clientX: half === 'before' ? 100 : 500 };
  assert.equal(el.getAttribute('draggable'), 'true');
  fire(el, 'dragstart', at);
  const over = fire(to, 'dragover', at);
  between(over);
  fire(to, 'drop', at);
  fire(el, 'dragend', at);
};
const marks = (a) => a.db().querySelectorAll('[data-drop]').map((x) => `${x.textContent} ${x.dataset.drop}`);

test('a tab moves with its menu and by dragging', async (t) => {
  await each(t, [
    ['Move right', (a) => menu(a, 'By score', 'Move right'), ['All', 'Open', 'By score', 'Board'], 'By score is now view 3 of 4.'],
    ['Move left', (a) => menu(a, 'By score', 'Move left'), ['By score', 'All', 'Open', 'Board'], 'By score is now view 1 of 4.'],
    ['a drag behind the last', (a) => { a.tab('By score').click(); drag(a.tab('By score'), a.tab('Board'), 'after', () => assert.deepEqual(marks(a), ['Board after'])); }, ['All', 'Open', 'Board', 'By score'], 'By score is now view 4 of 4.'],
    ['a drag of another tab', (a) => { a.tab('By score').click(); drag(a.tab('Board'), a.tab('All'), 'before', () => assert.deepEqual(marks(a), ['All before'])); }, ['Board', 'All', 'By score', 'Open'], 'Board is now view 1 of 4.'],
  ], async (t, act, expected, spoken) => {
    const a = await open(t);
    act(a);
    assert.deepEqual(tabs(a), expected);
    const op = only(a, 'set_view_order');
    assert.deepEqual(op.database, { id: DB, inc: '5' });
    assert.equal(op.views.length, 4);
    assert.equal(said(a), spoken);
    assert.equal(openTab(a).textContent, 'By score', 'the open view stays');
    assert.deepEqual(marks(a), []);
    if (act.toString().includes('menu(')) a.focused(openTab(a));
  });
  const a = await open(t);
  drag(a.tab('Board'), a.tab('All'), 'after', (over) => {
    assert.equal(over.defaultPrevented, true, 'so the browser lets it drop');
    const at = { dataTransfer: over.dataTransfer, clientX: 100 };
    fire(a.tab('Open'), 'dragover', at);
    assert.deepEqual(marks(a), ['Open before'], 'one line at a time');
    fire(a.tab('Open'), 'dragleave', { relatedTarget: document.body });
    assert.deepEqual(marks(a), []);
    fire(a.tab('All'), 'dragover', { ...at, clientX: 500 });
  });
  assert.equal(only(a, 'set_view_order').views[1].id, V.board);
  const { length } = a.ops();
  drag(a.tab('Board'), a.tab('Board'), 'after');
  assert.deepEqual(marks(a), []);
  drag(heading(a, 'number'), a.tab('Board'), 'after', (over) => assert.equal(over.defaultPrevented, false, 'a column does not go there'));
  assert.equal(a.ops().length, length);
});

test('what is dragged stays in its own table', async (t) => {
  const a = await openBoth(t);
  const theirTab = () => a.db2().querySelectorAll('[role=tab]')[1];
  let mine = null;
  const no = (over) => { mine = over.dataTransfer; assert.equal(over.defaultPrevented, false, 'there is no place for it'); };
  drag(a.tab('Board'), theirTab(), 'after', no);
  drag(heading(a, 'number'), a.db2().querySelector('th[data-prop] .th-name'), 'after', no);
  drag(theirTab(), a.tab('Board'), 'before', no);
  assert.equal(document.querySelectorAll('[data-drop]').length, 0, 'no line');
  assert.deepEqual(a.ops(), []);
  const b = await open(t);
  const at = { dataTransfer: mine, clientX: 100 };
  assert.equal(fire(b.tab('All'), 'dragover', at).defaultPrevented, false, 'a tab of another window');
  fire(b.tab('All'), 'drop', at);
  assert.deepEqual(b.ops(), []);
});

test('what goes away while it is dragged is not moved', async (t) => {
  const a = await open(t);
  drag(a.tab('Board'), a.tab('All'), 'before', () => a.gone(V.board));
  drag(heading(a, 'url'), heading(a, 'number').closest('th'), 'before', () => theirs(a, [P.title, P.number]));
  assert.deepEqual(a.ops(), []);
});

test('a move keeps what others did meanwhile', async (t) => {
  const a = await open(t);
  menu(a, 'All', 'Move right');
  const NEW = 'v_' + 'n'.padEnd(25, 'q') + 'a';
  a.delta([{ ...view('table', { name: 'Theirs' }), ref: { id: NEW, inc: '5' } }, database({ view_order: [NEW, V.table, V.sorted, V.open, V.board] }, { ver: '20' })]);
  assert.deepEqual(tabs(a), ['By score', 'All', 'Open', 'Board', 'Theirs'], 'as the host will order them');
  a.gone(V.open);
  assert.deepEqual(tabs(a), ['By score', 'All', 'Board', 'Theirs']);
  const b = await open(t);
  menu(b, 'All');
  b.delta([database({ view_order: [V.sorted, V.open, V.board, V.table] }, { ver: '20' })]);
  pick(b, 'Move right');
  assert.deepEqual(b.ops(), [], 'it is the last one by now');
});

test('a column moves with the keyboard, its menu and by dragging', async (t) => {
  const NAMES = ['Name', 'Score', 'Status', 'Due', 'Site'];
  const key = (a, k, name) => { heading(a, k).focus(); return a.press(a.active(), name, { altKey: true }); };
  await each(t, [
    ['Alt+Right', (a) => assert.equal(key(a, 'number', 'ArrowRight').defaultPrevented, true), 'number', ['Name', 'Status', 'Score', 'Due', 'Site'], 'Score is now column 3 of 5.'],
    ['Alt+Left, before the title', (a) => key(a, 'number', 'ArrowLeft'), 'number', ['Score', 'Name', 'Status', 'Due', 'Site'], 'Score is now column 1 of 5.'],
    ['the title', (a) => key(a, 'title', 'ArrowRight'), 'title', ['Score', 'Name', 'Status', 'Due', 'Site'], 'Name is now column 2 of 5.'],
    ['Move left', (a) => { heading(a, 'url').click(); assert.ok(!items(a).includes('Move right')); pick(a, 'Move left'); }, 'url', ['Name', 'Score', 'Status', 'Site', 'Due'], 'Site is now column 4 of 5.'],
    ['Move right', (a) => { heading(a, 'title').click(); assert.ok(!items(a).includes('Move left')); pick(a, 'Move right'); }, 'title', ['Score', 'Name', 'Status', 'Due', 'Site'], 'Name is now column 2 of 5.'],
    ['a drag', (a) => { heading(a, 'url').focus(); drag(heading(a, 'url'), heading(a, 'number').closest('th'), 'before', () => assert.deepEqual(marks(a), ['Score before'])); }, 'url', ['Name', 'Site', 'Score', 'Status', 'Due'], 'Site is now column 2 of 5.'],
  ], async (t, act, k, expected, spoken) => {
    const a = await open(t);
    act(a);
    assert.deepEqual(columns(a), expected);
    const op = only(a, 'set_view');
    assert.deepEqual([op.view.id, op.definition.name, op.definition.display.visible.length], [V.table, 'All', 5]);
    assert.equal(said(a), spoken);
    a.focused(heading(a, k));
    a.tab('By score').click();
    assert.deepEqual(columns(a), NAMES, 'other views stay as they are');
  });
  const a = await open(t);
  for (const [k, name] of [['title', 'ArrowLeft'], ['url', 'ArrowRight']]) assert.equal(key(a, k, name).defaultPrevented, true, 'the browser does not leave the page');
  assert.equal(a.press(heading(a, 'title'), 'ArrowRight').defaultPrevented, false);
  assert.deepEqual(a.ops(), []);
  const b = await open(t, { items: [view('table', { display: { layout: 'table', visible: [P.number, P.select], widths: [] } })] });
  assert.deepEqual(columns(b), ['Name', 'Score', 'Status'], 'a view that does not list the title');
  key(b, 'title', 'ArrowRight');
  assert.deepEqual(orderOf(P, only(b, 'set_view').definition.display.visible), ['number', 'title', 'select']);
});

test('Shown properties lists the shown ones in their order and moves them', async (t) => {
  const a = await open(t);
  settings(a);
  assert.deepEqual(lines(a), ['+Name', '+Score', '+Status', '+Due', '+Site', '-Notes', '-Done', '-Tags']);
  const locks = () => pop(a).querySelectorAll('.db-line').filter((l) => l.querySelector('input').disabled).map((l) => l.querySelector('label').textContent);
  assert.deepEqual(locks(), ['Name (always shown)']);
  const move = (name, way) => labelled(pop(a), `Move ${name} ${way}`);
  assert.deepEqual(['Name', 'Score', 'Site', 'Notes'].map((n) => ['up', 'down'].map((w) => { const b = move(n, w); return b.hidden ? 'hidden' : b.disabled ? 'off' : 'on'; }).join()), ['off,on', 'on,on', 'on,off', 'hidden,hidden']);
  move('Site', 'up').focus();
  move('Site', 'up').click();
  assert.deepEqual(lines(a).slice(0, 5), ['+Name', '+Score', '+Status', '+Site', '+Due']);
  assert.equal(said(a), 'Site is now property 4 of 5.');
  a.focused(move('Site', 'up'));
  for (let i = 0; i < 3; i++) move('Site', 'up').click();
  assert.equal(lines(a)[0], '+Site');
  a.focused(move('Site', 'down'), 'up is of no use any more');
  assert.equal(ops(a, 'set_view').length, 4);
  theirs(a, [P.url, P.title, P.number, P.select]);
  assert.deepEqual(lines(a), ['+Site', '+Name', '+Score', '+Status', '-Notes', '-Done', '-Tags', '-Due']);
});
// theirs is the open table after someone else changed what it shows.
let ver = 40;
const theirs = (a, visible, over = {}) => { while (a.app.store.pending.size) a.ack(); a.delta([view('table', { display: { layout: 'table', visible, widths: [] }, ...over }, { ver: String(++ver) })]); };

test('a hidden property returns to its place with its width', async (t) => {
  const WIDE = { display: { layout: 'table', visible: [P.url, P.number, P.title, P.select], widths: [{ property: P.number, px: 222 }] } };
  const TITLED = { display: { ...WIDE.display, widths: [...WIDE.display.widths, { property: P.title, px: 333 }] } };
  const tick = (a, name) => { const box = pop(a).querySelectorAll('.db-line').find((l) => l.querySelector('label').textContent === name).querySelector('input'); box.checked = !box.checked; fire(box, 'change'); };
  const start = async (t, over = WIDE) => { const a = await open(t, { items: [view('table', over)] }); settings(a); return a; };
  const last = (a) => { const { display } = ops(a, 'set_view').at(-1).definition; return [orderOf(P, display.visible), (display.widths ?? []).map((w) => w.px)]; };
  await t.test('hidden here', async (t) => {
    const a = await start(t);
    tick(a, 'Score');
    assert.deepEqual(last(a), [['url', 'title', 'select'], []]);
    tick(a, 'Score');
    assert.deepEqual(last(a), [['url', 'number', 'title', 'select'], [222]]);
    tick(a, 'Site');
    tick(a, 'Score');
    tick(a, 'Score');
    assert.deepEqual(last(a)[0], ['number', 'title', 'select'], 'its neighbour is hidden');
    tick(a, 'Site');
    assert.deepEqual(last(a)[0], ['url', 'number', 'title', 'select'], 'which was the first');
  });
  await t.test('with the column menu, and another view keeps its own places', async (t) => {
    const a = await start(t);
    a.press(a.active(), 'Escape');
    heading(a, 'number').click();
    pick(a, 'Hide in this view');
    settings(a);
    tick(a, 'Score');
    assert.deepEqual(last(a)[0], ['url', 'number', 'title', 'select']);
  });
  await t.test('shown again by someone else', async (t) => {
    const a = await start(t);
    tick(a, 'Score');
    theirs(a, [P.url, P.title, P.select, P.number]);
    tick(a, 'Score');
    tick(a, 'Score');
    assert.deepEqual(last(a)[0], ['url', 'title', 'select', 'number'], 'the later place');
    theirs(a, [P.url, P.title, P.select, P.number]);
    theirs(a, [P.url, P.title, P.select]);
    tick(a, 'Score');
    assert.deepEqual(last(a)[0], ['url', 'title', 'number', 'select'], 'someone else hid it: behind the title, as in the database');
  });
  await t.test('all at once, and every column keeps its width', async (t) => {
    const a = await start(t, TITLED);
    tick(a, 'Score');
    tick(a, 'Site');
    assert.deepEqual(last(a), [['title', 'select'], [333]]);
    pick(a, 'Show all');
    assert.equal(last(a)[0].length, 8);
    assert.deepEqual(last(a)[1].sort(), [222, 333]);
    pick(a, 'Hide all');
    assert.deepEqual(last(a), [['title'], [333]]);
    pick(a, 'Show all');
    assert.deepEqual(last(a)[1].sort(), [222, 333]);
  });
  await t.test('Show all and Hide all', async (t) => {
    const a = await start(t);
    tick(a, 'Score');
    pick(a, 'Hide all');
    assert.deepEqual(last(a), [['title'], []]);
    tick(a, 'Score');
    assert.deepEqual(last(a), [['number', 'title'], [222]], 'its place from before');
    pick(a, 'Show all');
    assert.deepEqual(last(a)[0], ['number', 'checkbox', 'select', 'multi', 'date', 'url', 'title', 'text'], 'each behind the one that stands before it in the database');
    assert.equal(a.ops().length, 4, 'one write each');
    const b = await open(t, { items: [view('board', { display: { layout: 'kanban', group_by: P.select, visible: [P.url, P.title], show_empty: true } })] });
    settings(b, 'Board');
    assert.deepEqual(lines(b).slice(0, 2), ['+Site', '+Name']);
    assert.ok(pop(b).querySelectorAll('.db-line input').every((x) => !x.disabled), 'a card can do without its title');
    pick(b, 'Hide all');
    assert.deepEqual(last(b)[0], []);
    assert.ok(lines(b).every((l) => l.startsWith('-')));
  });
});

const optionNames = (a) => pop(a).querySelectorAll('.db-option .opt').map((o) => o.textContent);
const THREE = [property('select', { }), option('select', 'Later', { ref: 'o_' + 'later'.padEnd(25, 'q') + 'a', color: 'green' })];
const three = (t) => { const [p, later] = THREE; return open(t, { items: [{ ...p, option_order: [O.todo, O.doing, later.ref.id] }, later] }); };

test('an option moves with its buttons and with Alt and an arrow key', async (t) => {
  const a = await three(t);
  heading(a, 'select').click();
  assert.deepEqual(optionNames(a), ['Todo', 'Doing', 'Later']);
  const down = labelled(pop(a), 'Move Todo down');
  assert.equal(labelled(pop(a), 'Move Todo up').disabled, true);
  down.focus();
  down.click();
  assert.deepEqual(optionNames(a), ['Doing', 'Todo', 'Later']);
  const op = only(a, 'set_option_order');
  assert.deepEqual([op.property.id, orderOf(O, op.options.slice(0, 2)), op.options.length], [P.select, ['doing', 'todo'], 3]);
  assert.equal(said(a), 'Todo is now option 2 of 3.');
  a.focused(down);
  const name = labelled(pop(a), 'Rename option Todo');
  a.type(null, 'To do', name);
  assert.equal(a.press(name, 'ArrowDown', { altKey: true }).defaultPrevented, true);
  assert.deepEqual(optionNames(a), ['Doing', 'Later', 'Todo']);
  a.focused(name);
  assert.equal(name.value, 'To do', 'not saved, and still there');
  assert.equal(ops(a, 'set_option').length, 0);
  a.press(name, 'ArrowDown', { altKey: true });
  assert.equal(ops(a, 'set_option_order').length, 2, 'the last one stays');
  assert.equal(a.press(name, 'ArrowUp').defaultPrevented, false);
  fire(name, 'change'); // a press on a button leaves the field
  labelled(pop(a), 'Move To do up').click();
  assert.deepEqual([ops(a, 'set_option').length, ops(a, 'set_option_order').length], [1, 3]);
  assert.deepEqual([optionNames(a), name.value], [['Doing', 'To do', 'Later'], 'To do'], 'before the host has answered');
  set(labelled(pop(a), 'Color of To do'), 'red');
  assert.equal(pop(a).querySelectorAll('.db-option .opt')[1].className, 'opt red');
});

test('an open list follows the changes of others and keeps what is typed', async (t) => {
  const a = await three(t);
  heading(a, 'select').click();
  const later = THREE[1].ref.id;
  const order = (...ids) => a.delta([{ ...property('select'), option_order: ids, ver: String(++ver) }]);
  const name = labelled(pop(a), 'Rename option Doing');
  a.type(null, 'In progress', name);
  order(later, O.doing, O.todo);
  assert.deepEqual(optionNames(a), ['Later', 'Doing', 'Todo']);
  a.focused(name);
  a.delta([option('select', 'Active', { ref: O.doing, color: 'red', ver: '50' }), option('select', 'Someday', { ref: later, color: 'pink', ver: '50' })]);
  assert.deepEqual(optionNames(a), ['Someday', 'Active', 'Todo']);
  assert.equal(name.value, 'In progress');
  assert.equal(labelled(pop(a), 'Rename option Someday').value, 'Someday', 'a field without a change shows the name of now');
  assert.equal(labelled(pop(a), 'Color of Someday').value, 'pink');
  fire(name, 'change');
  assert.deepEqual(only(a, 'set_option'), { op: 'set_option', option: { id: O.doing, inc: '5' }, name: 'In progress', color: 'red' });
  set(labelled(pop(a), 'Color of Someday'), 'blue');
  assert.deepEqual([ops(a, 'set_option')[1].name, ops(a, 'set_option')[1].color], ['Someday', 'blue']);
  const other = labelled(pop(a), 'Rename option Todo');
  a.type(null, 'Someday', other);
  fire(other, 'change');
  assert.match(pop(a).textContent, /Another option already has this name/);
  assert.equal(ops(a, 'set_option').length, 2);
  a.ack(); a.ack();
  labelled(pop(a), 'Move Todo up').focus();
  a.delta([{ deleted: { id: O.todo, inc: '5' } }, { ...property('select'), option_order: [later, O.doing], ver: String(++ver) }]);
  a.focused(labelled(pop(a), 'Rename option Active'), 'the line before the one that is gone');
  a.delta([{ deleted: { id: O.doing, inc: '5' } }, { ...property('select'), option_order: [later], ver: String(++ver) }]);
  a.focused(labelled(pop(a), 'Rename option Someday'));
  a.delta([{ deleted: { id: later, inc: '5' } }, { ...property('select'), option_order: [], ver: String(++ver) }]);
  a.focused(a.button('Add option', pop(a)));
});

test('the lines of an open form wait for the release of a press', async (t) => {
  const a = await open(t);
  settings(a);
  const box = pop(a).querySelectorAll('.db-line input')[1];
  fire(box, 'pointerdown');
  theirs(a, [P.title, P.url, P.number]);
  assert.deepEqual(lines(a).slice(0, 3), ['+Name', '+Score', '+Status']);
  fire(document.body, 'pointerup');
  t.mock.timers.tick(1);
  assert.deepEqual(lines(a).slice(0, 4), ['+Name', '+Site', '+Score', '-Notes']);
  assert.ok(box.isConnected);
  const down = labelled(pop(a), 'Move Site down');
  fire(down, 'pointerdown');
  theirs(a, [P.title, P.number]);
  down.click();
  fire(document.body, 'pointerup');
  t.mock.timers.tick(1);
  assert.deepEqual(a.ops(), [], 'someone hid it during the press');
  const name = labelled(pop(a), 'View name');
  theirs(a, [P.title], { name: 'Everything' });
  assert.equal(name.value, 'Everything');
  a.type(null, 'Mine', name);
  theirs(a, [P.title], { name: 'All of it' });
  assert.equal(name.value, 'Mine');
});

test('a new property gets its name and type first, and its column shows at once', async (t) => {
  const a = await open(t);
  const add = () => a.button('Add property', a.db());
  add().click();
  const name = labelled(pop(a), 'Property name');
  a.focused(name);
  assert.equal(name.value, 'Property');
  a.press(name, 'Escape');
  a.focused(add());
  assert.deepEqual(a.ops(), []);
  add().click();
  const field = labelled(pop(a), 'Property name');
  const send = () => fire(pop(a).querySelector('form'), 'submit');
  for (const [value, message] of [['  ', /A name cannot be empty/], ['x'.repeat(201), /Use at most 200 characters/], ['Score', /Another property already has this name/]]) {
    field.value = value;
    a.button('Add', pop(a)).focus();
    assert.equal(send().defaultPrevented, true);
    assert.match(pop(a).querySelector('.db-error').textContent, message);
    a.focused(field);
  }
  assert.deepEqual(a.ops(), []);
  field.value = 'Cost';
  labelled(pop(a), 'Type').value = 'number';
  send();
  const [create, show] = a.ops();
  assert.deepEqual(create.definition, { name: 'Cost', type: 'number', format: 'plain' });
  assert.equal(create.unit_id, show.unit_id);
  assert.deepEqual(columns(a), ['Name', 'Score', 'Status', 'Due', 'Site', 'Cost']);
  const id = create.proposed_id;
  a.focused(heading(a, id));

  heading(a, id).click();
  const type = labelled(pop(a), 'Type');
  type.value = 'text';
  fire(type, 'change');
  assert.equal(type.value, 'number');
  assert.match(pop(a).textContent, /The property is not saved yet\./);
  confirm(a);
  assert.ok(type.isConnected, 'the menu stays open');
  set(labelled(pop(a), 'Property name'), 'Price');
  assert.deepEqual(ops(a, 'set_property').at(-1), { op: 'set_property', property: { id, inc: '9' }, definition: { name: 'Price', type: 'number', format: 'plain' } });
  set(labelled(pop(a), 'Number format'), 'comma');
  assert.equal(ops(a, 'set_property').at(-1).definition.format, 'comma');

  const b = await open(t);
  b.button('Add property', b.db()).click();
  fire(pop(b).querySelector('form'), 'submit');
  b.button('Add property', b.db()).click();
  assert.equal(labelled(pop(b), 'Property name').value, 'Property 2', 'also before the host has confirmed the first');
  b.app.titleEl.focus();
  b.focused(b.app.titleEl);
});

test('the settings of a view follow the changes of others', async (t) => {
  const a = await open(t);
  settings(a, 'Board');
  const group = labelled(pop(a), 'Group by');
  const empty = () => pop(a).querySelectorAll('label').find((l) => l.textContent === 'Show empty columns').querySelector('input').checked;
  const board = (group_by, show_empty) => a.delta([view('board', { display: { layout: 'kanban', group_by, visible: [P.number], show_empty } }, { ver: String(++ver) })]);
  assert.deepEqual([group.value, group.children.map((o) => o.textContent), empty()], [P.select, ['Status'], true]);
  a.delta([property('text', { name: 'Stage', type: 'select' })]);
  board(P.text, false);
  assert.deepEqual([group.value, group.children.map((o) => o.textContent), empty()], [P.text, ['Stage', 'Status'], false]);
  set(group, P.select);
  assert.equal(only(a, 'set_view').definition.display.group_by.id, P.select);
  a.ack();
  a.delta([view('board', { display: { layout: 'table', visible: [P.title, P.number], widths: [] } }, { ver: String(++ver) })]);
  assert.deepEqual([group.value, group.children.map((o) => o.textContent)], ['', ['None', 'Stage', 'Status']], 'the property that grouped it is gone, so it is a table now');

  const b = await open(t, { order: [V.table] });
  settings(b);
  const remove = () => [b.button('Delete view', pop(b)).disabled, pop(b).querySelectorAll('.note').some((n) => !n.hidden && n.textContent === 'A database keeps at least one view.')];
  assert.deepEqual(remove(), [true, true]);
  b.delta([database({ view_order: [V.table, V.board] }, { ver: '20' })]);
  assert.deepEqual(remove(), [false, false]);
  b.gone(V.board);
  assert.deepEqual(remove(), [true, true]);
});

test('an open question has the name of now', async (t) => {
  const a = await open(t);
  const asked = () => pop(a).querySelector('.db-confirm p').textContent;
  const yes = async (label) => { a.button(label, pop(a).querySelector('.db-confirm')).click(); await settled(); };
  const rename = (name) => a.delta([{ ...property('number', { name }), ver: String(++ver) }]);
  heading(a, 'number').click();
  rename('Points');
  pick(a, 'Delete property');
  assert.equal(asked(), 'Delete “Points”? 4 rows lose a value.');
  rename('Marks');
  assert.equal(asked(), 'Delete “Marks”? 4 rows lose a value.');
  await yes('Delete');
  a.ack();
  assert.deepEqual(toasts(), ['Property “Marks” deleted.']);

  heading(a, 'select').click();
  labelled(pop(a), 'Delete option Todo').click();
  a.delta([option('select', 'Later', { ref: O.todo, ver: String(++ver) })]);
  assert.equal(asked(), 'Delete “Later”? 2 rows lose a value.');
  await yes('Delete');
  a.ack();
  assert.equal(toasts().at(-1), 'Option “Later” deleted.');
});

test('a change of a type keeps the name that someone else gives meanwhile', async (t) => {
  const a = await open(t);
  const asked = () => pop(a).querySelector('.db-confirm p').textContent;
  // The number that the host gives a preview depends on the whole property.
  a.app.fetch = async (_, { body }) => ({ ok: true, json: async () => ({ preview: body, emptied: 1, options_created: 0 }) });
  heading(a, 'number').click();
  set(labelled(pop(a), 'Type'), 'text');
  await settled();
  assert.match(asked(), /^Change Score from Number to Text\./);
  a.delta([{ ...property('number', { name: 'Points' }), ver: String(++ver) }]);
  assert.match(asked(), /^Change Points from Number to Text\./);
  // The line holds one question at a time, and a rename changes the words of the one that is open.
  pick(a, 'Delete property');
  a.delta([{ ...property('number', { name: 'Grades' }), ver: String(++ver) }]);
  assert.match(asked(), /^Delete “Grades”\?/);
  set(labelled(pop(a), 'Type'), 'number');
  set(labelled(pop(a), 'Type'), 'text');
  await settled();
  a.delta([{ ...property('number', { name: 'Marks' }), ver: String(++ver) }]);
  assert.match(asked(), /^Change Marks from Number to Text\./);
  pick(a, 'Change type');
  await settled();
  assert.deepEqual(a.ops(), [], 'it asks again');
  pick(a, 'Change type');
  await settled();
  assert.deepEqual(only(a, 'set_property').definition, { name: 'Marks', type: 'text' });
});

test('a menu that is opened again before a type change ends follows it', async (t) => {
  const a = await open(t);
  const waiting = [];
  a.app.fetch = () => new Promise((resolve) => waiting.push(() => resolve({ ok: true, json: async () => ({ preview: 'p', emptied: 1, options_created: 0 }) })));
  const count = async () => { await settled(); waiting.shift()(); await settled(); };
  heading(a, 'number').click();
  set(labelled(pop(a), 'Type'), 'checkbox');
  await count();
  pick(a, 'Change type');
  a.press(pop(a), 'Escape');
  heading(a, 'number').click();
  await count();
  assert.equal(only(a, 'set_property').definition.type, 'checkbox');
  a.delta([{ ...property('number', { type: 'checkbox' }), ver: String(++ver) }]); // the host converts the cells
  assert.equal(labelled(pop(a), 'Type').value, 'checkbox');
  set(labelled(pop(a), 'Property name'), 'Points');
  assert.equal(ops(a, 'set_property')[1].definition.type, 'checkbox');
});

test('the settings of a property follow the changes of others', async (t) => {
  const a = await open(t);
  heading(a, 'number').click();
  a.delta([property('number', { name: 'Points', format: 'percent' })]);
  assert.equal(pop(a).querySelector('.db-form-head').textContent, 'Points');
  assert.deepEqual(['Property name', 'Number format'].map((x) => labelled(pop(a), x).value), ['Points', 'percent']);
  set(labelled(pop(a), 'Property name'), 'Name');
  assert.match(pop(a).textContent, /Another property already has this name/);
  assert.deepEqual(a.ops(), []);
});

const restored = (over) => ({ ...property('number', over), ref: { id: P.number, inc: '8' }, ver: '30' });

test('the options of a property write nothing to one that came back', async (t) => {
  const yes = (a) => pop(a).querySelector('.db-confirm button')?.click();
  await each(t, [
    ['adding', (a) => a.button('Add option', pop(a)).click()],
    ['renaming', (a) => set(labelled(pop(a), 'Rename option Todo'), 'Mine')],
    ['recoloring', (a) => set(labelled(pop(a), 'Color of Todo'), 'red')],
    ['reordering', (a) => labelled(pop(a), 'Move Doing up').click()],
    ['deleting', async (a) => { labelled(pop(a), 'Delete option Todo').click(); yes(a); await settled(); }],
  ], async (t, act) => {
    const a = await open(t);
    heading(a, 'select').click();
    fire(pop(a), 'pointerdown');
    a.gone(P.select);
    a.delta([{ ...property('select', { name: 'Back' }), ref: { id: P.select, inc: '8' }, ver: '30' }, database()]);
    await act(a);
    await settled();
    assert.deepEqual(a.ops(), []);
    fire(document.body, 'pointerup');
    t.mock.timers.tick(1);
    await settled();
    assert.equal(pop(a), null);
  });
});

test('the settings of a property close and say so when it is deleted', async (t) => {
  const TOLD = ['Property “Points” was deleted.'];
  const typed = (a, text) => { const el = labelled(pop(a), 'Property name'); el.value = text; return el; };
  const opened = async (t) => {
    const a = await open(t);
    a.app.fetch = async () => ({ ok: true, json: async () => ({ preview: 'p', emptied: 2, options_created: 0 }) });
    heading(a, 'number').click();
    a.delta([property('number', { name: 'Points', ver: '20' })]);
    return a;
  };
  await each(t, [
    ['while nothing is typed', () => {}],
    ['while a name is typed', (a) => typed(a, 'Mine')],
    ['while a type is picked', async (a) => { set(labelled(pop(a), 'Type'), 'text'); await settled(); assert.ok(a.button('Change type', pop(a))); }],
  ], async (t, act) => {
    const a = await opened(t);
    await act(a);
    a.gone(P.number);
    assert.equal(pop(a), null);
    assert.deepEqual(toasts(), TOLD);
    a.delta([restored({ name: 'Back' })]);
    assert.deepEqual([a.ops(), toasts()], [[], TOLD]);
  });
  await t.test('and leave the focus where the person has it', async (t) => {
    const a = await opened(t);
    openTab(a).focus();
    a.gone(P.number);
    assert.deepEqual([pop(a), toasts()], [null, TOLD]);
    a.focused(openTab(a));
  });
  // A change of others is drawn after the release of a press. Until then the menu is still there.
  await each(t, [
    ['a name', (a) => fire(typed(a, 'Mine'), 'change')],
    ['a format', (a) => set(labelled(pop(a), 'Number format'), 'percent')],
    ['a type', (a) => set(labelled(pop(a), 'Type'), 'text')],
    ['nothing', () => {}],
  ], async (t, act) => {
    const a = await opened(t);
    fire(pop(a), 'pointerdown');
    a.gone(P.number);
    a.delta([restored({ name: 'Back' }), database()]);
    act(a);
    const told = toasts();
    fire(document.body, 'pointerup');
    t.mock.timers.tick(told.length ? 5000 : 1); // the text goes, and the table is drawn
    await settled();
    assert.equal(pop(a), null);
    assert.deepEqual([a.ops(), [...told, ...toasts()]], [[], TOLD]);
  });
});

test('a heading opens the settings of the property of now', async (t) => {
  const a = await open(t);
  const drawn = heading(a, 'number');
  fire(drawn, 'pointerdown');
  a.gone(P.number);
  a.delta([restored(), database()]);
  fire(document.body, 'pointerup');
  t.mock.timers.tick(1);
  assert.equal(heading(a, 'number'), drawn, 'nothing that it shows has changed');
  drawn.click();
  set(labelled(pop(a), 'Property name'), 'Mine');
  assert.deepEqual(ops(a, 'set_property').map((o) => [o.property.inc, o.definition.name]), [['8', 'Mine']]);
  a.press(pop(a), 'Escape');
  fire(drawn, 'pointerdown');
  a.delta([{ deleted: { id: P.number, inc: '8' } }]);
  drawn.click();
  assert.equal(pop(a), null, 'the property is gone');
});

test('the settings of a new property write to it after the host has confirmed it', async (t) => {
  const a = await open(t);
  a.button('Add property', a.db()).click();
  fire(pop(a).querySelector('form'), 'submit');
  const { proposed_id: id } = ops(a, 'create_property')[0];
  heading(a, id).click();
  confirm(a);
  set(labelled(pop(a), 'Property name'), 'Mine');
  assert.deepEqual(ops(a, 'set_property').map((o) => [o.property.id, o.property.inc, o.definition.name]), [[id, '9', 'Mine']]);
});

test('the options of a new property write to it after the host has confirmed it', async (t) => {
  const a = await open(t);
  a.button('Add property', a.db()).click();
  set(labelled(pop(a), 'Type'), 'select');
  fire(pop(a).querySelector('form'), 'submit');
  const { proposed_id: id } = ops(a, 'create_property')[0];
  heading(a, id).click();
  confirm(a);
  a.button('Add option', pop(a)).click();
  assert.deepEqual(ops(a, 'create_option').map((o) => o.property), [{ id, inc: '9' }]);
});

test('deleting a new property writes to it after the host has confirmed it', async (t) => {
  const a = await open(t);
  a.button('Add property', a.db()).click();
  fire(pop(a).querySelector('form'), 'submit');
  const { proposed_id: id } = ops(a, 'create_property')[0];
  heading(a, id).click();
  confirm(a);
  a.button('Delete property', pop(a)).click();
  pop(a).querySelector('.db-confirm button').click();
  await settled();
  assert.deepEqual(ops(a, 'delete_property').map((o) => o.property), [{ id, inc: '9' }]);
});

test('the settings of a property follow a change of its type', async (t) => {
  const a = await open(t);
  a.app.fetch = async () => ({ ok: true, json: async () => ({ preview: 'p', emptied: 1, options_created: 0 }) });
  heading(a, 'number').click();
  const type = () => labelled(pop(a), 'Type');
  const parts = () => [type().value, ...pop(a).querySelectorAll('select, .db-options').filter((x) => !x.hidden && ['Number format', 'Score options'].includes(x.getAttribute('aria-label'))).map((x) => x.getAttribute('aria-label'))];
  assert.deepEqual(parts(), ['number', 'Number format']);
  const NEW = `o_${'n'.repeat(25)}a`;
  a.delta([{ ...property('number', { type: 'select' }), option_order: [NEW] }, option('number', 'New', { ref: NEW })]);
  assert.deepEqual(parts(), ['select', 'Score options']);
  assert.ok(labelled(pop(a), 'Rename option New'));
  set(type(), 'date');
  await settled();
  a.delta([property('number', { type: 'text' })]);
  assert.deepEqual(parts(), ['date'], 'the picked type stays');
  a.button('Cancel', pop(a)).click();
  await settled();
  assert.deepEqual(parts(), ['text']);
  a.delta([property('number', { type: 'multi_select' })]);
  assert.deepEqual(parts(), ['multi_select', 'Score options']);
  assert.deepEqual(a.ops(), []);
});

test('a view that came back is another one for a handle that was pressed before', async (t) => {
  const a = await open(t);
  const grip = a.db().querySelector(`th[data-prop="${P.number}"] .col-resize`);
  fire(grip, 'pointerdown', { clientX: 100 });
  a.delta([{ ...view('table', {}, { ver: '30' }), ref: { id: V.table, inc: '8' } }]);
  fire(document.body, 'pointermove', { clientX: 160, buttons: 1 });
  fire(document.body, 'pointerup');
  assert.deepEqual(a.ops(), []);
});

test('a kanban without its grouping property is a table with a title', async (t) => {
  const a = await open(t);
  a.tab('Board').click();
  a.gone(P.select);
  assert.deepEqual(columns(a), ['Name', 'Score', 'Site']);
});

test('the foot of a table counts the rows that match', async (t) => {
  const count = (a) => a.db().querySelector('.db-count').textContent;
  const a = await open(t, { load: false });
  a.welcome();
  a.tree();
  a.page();
  a.schema();
  assert.equal(count(a), '', 'rows are on their way');
  a.rows();
  assert.equal(count(a), '4 rows');
  a.gone(R.four);
  assert.equal(count(a), '3 rows');
  a.tab('Open').click();
  assert.equal(count(a), '2 of 3 rows');
  a.press(a.cell('one', 'select'), 'Enter');
  a.button('Doing', pop(a)).click();
  assert.ok(a.cell('one'), 'it stays in sight');
  assert.equal(count(a), '1 of 3 rows');
  a.tab('Board').click();
  assert.equal(count(a), '');
  const b = await open(t, { access: 'public', rows: ROWS.slice(0, 1) });
  assert.equal(count(b), '1 row');
  b.tab('Open').click();
  assert.equal(count(b), '1 of 1 row');
});

test('deleting a view gives the focus to the one that opens', async (t) => {
  for (const act of [(a) => menu(a, 'Open', 'Delete view'), (a) => { settings(a, 'Open'); pick(a, 'Delete view'); }]) {
    const a = await open(t);
    act(a);
    assert.equal(pop(a), null);
    only(a, 'delete_view');
    a.gone(V.open);
    a.ack();
    a.focused(a.tab('All'));
    assert.deepEqual(toasts(), ['View “Open” deleted.']);
    const b = await open(t);
    act(b);
    b.app.titleEl.focus();
    b.gone(V.open);
    b.focused(b.app.titleEl, 'the person has gone on');
  }
});

test('the buttons of the view bar and New row keep the focus when they are drawn again', async (t) => {
  const a = await open(t);
  for (const label of ['View settings', 'Add view', 'New row']) {
    const before = a.button(label, a.db());
    before.focus();
    theirs(a, [P.title, P.number], { name: `All ${label}` });
    assert.equal(before.isConnected, false);
    a.focused(a.button(label, a.db()));
  }
});
