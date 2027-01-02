// The open views of a page in its address: what a link, a reload and a step in
// the browser's history open, and what they leave alone.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, openBoth, other, address, settled, view, row, property, database, DB, DB2, P, R, V, W } from './rows.mjs';
import { page, block, para, pid, bid, editable } from './page.mjs';
import { parseRoute, routeOf } from '../sidebar.js';

const each = async (t, cases, run) => { for (const [name, ...args] of cases) await t.test(name, (t) => run(t, ...args)); };
const named = (...ids) => `?view=${ids.join(',')}`;
const X = `#/${pid('a')}/${bid('x')}`; // a block above the database

const tabs = (host) => host.querySelectorAll('[role=tab]');
const openTab = (host) => tabs(host).filter((b) => b.getAttribute('aria-selected') === 'true').map((b) => b.textContent).join();
const shows = (a, name, list, message = 'the open view') => { assert.equal(openTab(a.db()), name, message); assert.equal(location.hash.replace(/^[^?]*/, ''), list, message); };
const step = async (n) => { history.go(n); await settled(); };
const visit = async (hash) => { location.hash = hash; await settled(); };
// atEntry is the number of steps that the person can go back.
const depth = () => history.state.n;

const X_BLOCK = block('x', 'a', para('hello'), { position: 'A' });
const DB_BLOCK = block('db', 'a', { kind: 'database', database: DB }, { position: 'C' });
const DB2_BLOCK = block('db2', 'a', { kind: 'database', database: DB2 }, { position: 'B' });

test('a link and a reload open the view that the address names', async (t) => {
  for (const access of ['private', 'public']) {
    const a = await open(t, { access });
    shows(a, 'All', named(V.table), 'the first view is named too');
    a.tab('Board').click();
    shows(a, 'Board', named(V.board));
    const b = await open(t, { access, hash: location.hash });
    shows(b, 'Board', named(V.board));
    assert.ok(b.card('one'));
  }
  const c = await open(t, { hash: address() + named(V.table), order: [V.board, V.sorted, V.table, V.open] });
  shows(c, 'All', named(V.table), 'someone moved the views since the link was copied');
});

test('an address holds a page, one part of it and views, and nothing else', () => {
  const read = (rest) => { const r = parseRoute(address() + rest); return r && [r.block ?? r.row, r.views]; };
  for (const [rest, expected] of [
    ['', [null, []]],
    [named(V.board), [null, [V.board]]],
    [`/${R.one}${named(V.board, V.table)}`, [R.one, [V.board, V.table]]],
    [`/${bid('x')}?x=1&view=${V.open}`, [bid('x'), [V.open]]],
    [`?view=board,${V.open}&#,v_x,,${V.table}/x`, [null, [V.open]]],
    ['?', [null, []]],
    [`/nothing${named(V.open)}`, [null, [V.open]]],
    [`/${R.one.slice(0, -1)}b?view=${V.open.slice(0, -1)}b,${V.board}`, [null, [V.board]]], // the host knows no such id
  ]) assert.deepEqual(read(rest), expected, rest);
  assert.equal(parseRoute(`#/x${named(V.open)}`), null);
  assert.equal(parseRoute(`#/${pid('a').slice(0, -1)}b`), null);
  assert.equal(routeOf(pid('a'), R.one, [V.board, V.table]), address('one') + named(V.board, V.table));
});

test('every database with a choice is named, in the order of the page', async (t) => {
  const a = await openBoth(t);
  shows(a, 'All', named(W[0], V.table));
  tabs(a.db2())[1].click();
  a.tab('Open').click();
  shows(a, 'Open', named(W[1], V.open));
  assert.equal(openTab(a.db2()), 'Other 2');
  a.tab('Open').click();
  a.button('Copy link', a.db()).click();
  await settled();
  assert.equal(globalThis.__clipboard.replace(/^[^#]*/, ''), address() + named(V.open), 'a link names its own view only');
  await step(-1);
  shows(a, 'All', named(W[1], V.table));
  assert.equal(openTab(a.db2()), 'Other 2', 'the other database stays as it was');
  const b = await openBoth(t, [W[0]]);
  shows(b, 'All', named(V.table), 'one view is no choice');
});

test('a view is only looked for in its own database', async (t) => {
  await each(t, [
    ['no such view', named('v_' + 'z'.padEnd(25, 'q') + 'a')],
    ['no id at all', '?view=board,,v_x&x=1'],
    ['a second view of the database', named(V.table, V.board)],
    ['a view of another page', named(W[1])],
  ], async (t, list) => {
    const a = await open(t, { hash: address() + list });
    shows(a, 'All', named(V.table));
    assert.equal(history.length, 1);
  });
});

test('a view that comes later opens, but not over a later choice', async (t) => {
  const start = async () => {
    const a = await open(t, { load: false, hash: address() + named(V.board) });
    a.welcome();
    a.tree();
    a.page();
    assert.equal(location.hash, address() + named(V.board), 'it stays in the address until it is there');
    a.schema();
    return a;
  };
  const a = await start();
  shows(a, 'Board', named(V.board), 'before the rows are there');
  a.rows();
  shows(a, 'Board', named(V.board));

  const LATE = 'v_' + 'l'.padEnd(25, 'q') + 'a';
  const b = await open(t, { load: false, hash: address() + named(LATE) });
  b.welcome();
  const late = { ...view('table', { name: 'Late' }), ref: { id: LATE, inc: '5' } };
  b.tree();
  b.page();
  b.schema();
  shows(b, 'All', named(V.table, LATE), 'the rest of the database is on its way');
  b.tab('Open').click();
  shows(b, 'Open', named(V.open, LATE));
  await step(-1);
  shows(b, 'All', named(V.table, LATE), 'Back works from a click that came while the page was loading');
  b.window(1, [late, row('one', { title: 'One' })], false);
  shows(b, 'All', named(V.table, LATE), 'the database does not list it yet');
  b.rows();
  shows(b, 'All', named(V.table), 'no other view will come');
});

test('a tab click and a step back change only the view', async (t) => {
  const a = await open(t, { hash: X });
  const text = editable(a.app, 'x');
  a.focused(text, 'the link goes to its block');
  a.tab('Board').focus();
  a.tab('Board').click();
  assert.equal(location.hash, X + named(V.board));
  a.focused(a.tab('Board'));
  await step(-1);
  assert.equal(location.hash, X + named(V.table));
  a.focused(a.tab('All'), 'the open tab');
  text.focus();
  document.scrolledTo = null;
  await step(1);
  assert.equal(openTab(a.db()), 'Board');
  a.focused(text);
  assert.equal(document.scrolledTo, null);
  a.app.titleEl.focus();
  await step(-1);
  await step(1);
  a.focused(a.app.titleEl, 'a step between two views leaves the focus where it is');
  a.app.go(`${pid('a')}/${bid('x')}`);
  shows(a, 'Board', named(V.board));
  a.card('one').focus();
  a.app.go(`${pid('a')}/${bid('x')}`);
  a.focused(text, 'a link to the block of the address goes to it');
  a.card('one').focus();
  document.scrolledTo = null;
  await step(-1);
  a.focused(a.tab('All'), 'the card went away');
  assert.equal(document.scrolledTo, null, 'without a scroll');
  assert.equal(history.length, 2);
});

test('a step to another block or row goes there', async (t) => {
  const a = await open(t);
  await visit(X);
  await visit(address());
  a.tab('Board').click();
  a.app.titleEl.focus();
  await step(-2);
  a.focused(editable(a.app, 'x'));
  a.app.titleEl.focus();
  await visit(X + named(V.open));
  shows(a, 'Open', named(V.open));
  a.focused(editable(a.app, 'x'), 'an address that was typed goes to its block again');
  await visit(address('one'));
  a.app.go(pid('a'));
  await settled();
  a.isClosed();
  a.app.go(`${pid('a')}?view=${V.open}`);
  await settled();
  shows(a, 'Open', named(V.open), 'a link in the page that names a view');
});

test('the address is only written when it changes, and not while a step is on its way', async (t) => {
  const a = await open(t);
  const { replaceState } = history;
  let writes = 0;
  history.replaceState = (...args) => { writes++; replaceState(...args); };
  t.after(() => { history.replaceState = replaceState; });
  a.delta([row('one', { title: 'Uno' }, { ver: '12' })]);
  a.app.render();
  assert.equal(writes, 0, 'a browser refuses many writes in a short time');
  a.app.openRow(R.one);
  a.tab('Open').click();
  a.button('Close').click();
  writes = 0;
  a.gone(V.open);
  assert.equal(writes, 0, 'the step back of the panel is on its way');
  await settled();
  a.isClosed();
  shows(a, 'All', named(V.table));
  // A browser tells of a typed address a moment later.
  const told = window.listeners.get('hashchange');
  window.listeners.set('hashchange', []);
  location.hash = address(null, 'b');
  a.gone(V.table);
  assert.equal(location.hash, address(null, 'b'), 'the address that was just typed');
  window.listeners.set('hashchange', told);
  for (const { fn } of told) fn({ type: 'hashchange' });
  assert.equal(a.app.page, pid('b'));
});

test('a click on a tab adds an entry and the arrow keys do not', async (t) => {
  const a = await open(t);
  a.tab('By score').click();
  assert.equal(history.length, 2);
  a.tab('By score').focus();
  a.press(a.active(), 'ArrowRight');
  a.focused(a.tab('Open'));
  a.delta([row('one', { title: 'Uno' }, { ver: '12' })]);
  a.press(a.active(), 'ArrowRight');
  a.focused(a.tab('Board'), 'also after the rows changed');
  a.press(a.active(), 'ArrowRight');
  shows(a, 'Board', named(V.board), 'the last one');
  assert.equal(a.press(a.active(), 'ArrowLeft', { altKey: true }).defaultPrevented, false, 'a key of the browser');
  a.press(a.active(), 'ArrowLeft');
  shows(a, 'Open', named(V.open));
  assert.equal(history.length, 2);
  await step(-1);
  shows(a, 'All', named(V.table));
});

test('links in the open page leave the views and another page starts with the first ones', async (t) => {
  const a = await open(t);
  a.tab('By score').click();
  a.app.go(pid('a'));
  shows(a, 'By score', named(V.sorted), 'the sidebar');
  assert.equal(history.length, 2, 'which changes nothing');
  a.app.go(`${pid('a')}/${bid('x')}`);
  assert.equal(location.hash, X + named(V.sorted));
  assert.equal(history.length, 3);
  a.app.go(pid('a'));
  assert.equal(location.hash, address() + named(V.sorted));
  assert.equal(history.length, 4, 'the block left the address');
  await visit(address('one'));
  a.isOpen('one');
  shows(a, 'By score', named(V.sorted), 'a link to a row that was typed');
  a.button('Close').click();
  await settled();
  await visit(address(null, 'b'));
  assert.equal(location.hash, address(null, 'b'));
  await visit(address());
  a.all();
  shows(a, 'All', named(V.table));
  await visit(address() + named(V.open));
  shows(a, 'Open', named(V.open), 'a link that names a view opens it');
  a.app.go(`${pid('a')}${named(V.board)}`);
  shows(a, 'Board', named(V.board), 'also a link on the page itself');
});

test('other people do not change which view is open', async (t) => {
  const a = await open(t);
  a.tab('Open').click();
  a.delta([database({ view_order: [V.open, V.board, V.table, V.sorted] }, { ver: '20' })]);
  assert.deepEqual(tabs(a.db()).map((b) => b.textContent), ['Open', 'Board', 'All', 'By score']);
  shows(a, 'Open', named(V.open));
  a.gone(V.open);
  shows(a, 'Board', named(V.board), 'the first one now');
  assert.equal(history.length, 2);
  a.gone(V.table);
  a.gone(V.sorted);
  shows(a, 'Board', '', 'no choice is left');
});

test('a view that is opened beside an open row stays when the row closes', async (t) => {
  const closes = [
    ['Close', (a) => a.button('Close').click()],
    ['Esc', (a) => { a.panel.focus(); a.press(a.active(), 'Escape'); }],
    ['Back', () => history.back()],
  ];
  for (const [how, close] of closes) for (const direct of [false, true]) {
    await t.test(`${how}${direct ? ', from a link to the row' : ''}`, async (t) => {
      if (direct && how === 'Back') return; // the page before is not ours
      const a = await open(t, direct ? { hash: address('one') } : {});
      if (!direct) a.app.openRow(R.one);
      const before = history.length;
      a.tab('Board').click();
      a.isOpen('one');
      shows(a, 'Board', named(V.board));
      assert.equal(history.length, before, 'one step back still closes the row');
      close(a);
      await settled();
      a.isClosed();
      shows(a, 'Board', named(V.board));
      assert.equal(history.length, before);
    });
  }
});

test('a step between two entries with the same address counts too', async (t) => {
  const ways = [
    ['the arrow keys went back to the first view', (a) => a.press(a.tab('By score'), 'ArrowLeft')],
    ['someone deleted the view that was clicked', (a) => a.gone(V.sorted)],
  ];
  await each(t, ways.flatMap(([how, same]) => [[`${how}, back`, same, [-1], 1], [`${how}, back and forward`, same, [-1, 1], 2]]), async (t, same, steps, number) => {
    const a = await open(t);
    a.tab('By score').click();
    same(a);
    for (const n of steps) {
      await step(n);
      shows(a, 'All', named(V.table));
    }
    a.app.openRow(R.one);
    assert.equal(depth(), number);
    a.tab('Board').click();
    await step(-1);
    a.isClosed();
    shows(a, 'Board', named(V.board), 'the view that was chosen beside the row');
    assert.equal(depth(), number - 1);
  });
});

test('the open address that is asked for again keeps its place in the history', async (t) => {
  await each(t, [
    ['the first entry', () => {}, 0],
    ['the entry of a click', (a) => a.tab('Board').click(), 1],
  ], async (t, before, number) => {
    const a = await open(t);
    before(a);
    location.assign(location.hash);
    assert.equal(depth(), number);
    a.press(a.tab(number ? 'Board' : 'All'), 'ArrowRight');
    a.app.openRow(R.one);
    assert.equal(depth(), number + 1);
    a.tab('By score').click();
    await step(-1);
    a.isClosed();
    shows(a, 'By score', named(V.sorted), 'the view that was chosen beside the row');
  });
});

test('every other step opens what its entry names', async (t) => {
  // The entries: 0 All, 1 By score, 2 By score with row one, on page b 3, and 4 row two with Open.
  const start = async (t) => {
    const a = await open(t);
    a.tab('By score').click();
    a.app.openRow(R.one);
    a.tab('Board').click();
    await visit(address(null, 'b'));
    await visit(address('two') + named(V.open));
    a.all();
    a.isOpen('two');
    shows(a, 'Open', named(V.open));
    assert.equal(depth(), 4);
    return a;
  };
  await each(t, [
    ['a row, back to another page', [-1], (a) => assert.equal(location.hash, address(null, 'b'))],
    ['then back to a row', [-1, -1], (a) => { a.all(); a.isOpen('one'); shows(a, 'Board', named(V.board)); }],
    ['and back from that row', [-1, -1, -1], (a) => { a.all(); a.isClosed(); shows(a, 'Board', named(V.board), 'the view that was chosen beside it'); }],
    ['and forward again', [-1, -1, -1, 1], (a) => { a.all(); a.isOpen('one'); shows(a, 'Board', named(V.board)); }],
    ['back to the first entry', [-1, -1, -1, -1], (a) => { a.all(); a.isClosed(); shows(a, 'All', named(V.table)); }],
    ['a jump over a page', [-3], (a) => { a.isClosed(); shows(a, 'By score', named(V.sorted), 'not the views beside the row'); }],
    ['a jump to a row', [-2], (a) => { a.isOpen('one'); shows(a, 'Board', named(V.board)); }],
  ], async (t, steps, done) => {
    const a = await start(t);
    for (const n of steps) { await step(n); a.all(); }
    done(a);
    assert.equal(history.length, 5);
  });
});

test('a reload keeps the numbers of the entries, and an earlier release has none', async (t) => {
  const a = await open(t);
  a.tab('By score').click();
  a.app.openRow(R.one);
  const { hash } = location;
  assert.deepEqual(history.state, { row: true, seen: true, n: 2 });
  const b = await open(t, { hash, state: history.state });
  b.tab('Board').click();
  assert.deepEqual(history.state, { row: true, seen: true, n: 2 });
  await visit(address(null, 'b'));
  assert.equal(depth(), 3);

  // An earlier release marked its entries and gave them no number.
  const c = await open(t, { hash: address(), state: { seen: true } });
  assert.deepEqual(history.state, { seen: true, n: undefined });
  shows(c, 'All', named(V.table));
  c.app.openRow(R.one);
  assert.equal(depth(), 0, 'the entry after it starts again');
  c.tab('Board').click();
  await step(-1);
  c.isClosed();
  shows(c, 'All', named(V.table), 'the entry has no number, so it is not known to be one step back');
  c.tab('Open').click();
  assert.equal(depth(), 0);
  const d = await open(t, { hash: address('one') + named(V.open), state: { seen: true, row: true } });
  d.isOpen('one');
  d.tab('Board').click();
  assert.equal(history.state.n, undefined);
  await visit(address());
  await step(-1);
  d.isOpen('one');
  shows(d, 'Board', named(V.board));
});

test('the panel of a Public visitor lists what the named view shows, also when nothing shows the view', async (t) => {
  const a = await open(t, { access: 'public', inToggle: true, hash: address('one') + named(V.board) });
  assert.equal(a.app.databases.size, 0);
  assert.deepEqual(a.fields()[0], ['Name', 'Score', 'Status', 'Site']);
  const b = await open(t, { access: 'public', inToggle: true, hash: address('one') });
  assert.deepEqual(b.fields()[0], ['Name', 'Score', 'Status', 'Due', 'Site']);
});
