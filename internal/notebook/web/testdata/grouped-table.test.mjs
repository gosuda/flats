// A table that groups its rows: the line of each group, folding, moves between
// groups, new rows and where the focus goes. The test plays the host.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, view, option, property, database, row, settled, place, address, DB, O, P, R, V } from './rows.mjs';
import { fire, removals } from './dom.mjs';
import { pid } from './page.mjs';
import { hiddenNote, sortedTableNote } from '../table.js';
import { byPosition, positionBetween } from '../state.js';

const each = async (t, cases, run) => { for (const [name, ...args] of cases) await t.test(name, (t) => run(t, ...args)); };
const id = (prefix, tag) => prefix + tag.padEnd(25, 'q') + 'a';
const [HIDDEN_NOTE, SORTED_TABLE_NOTE] = [hiddenNote, sortedTableNote].map((note) => note('this view’s'));
const G = id('v_', 'g');
const LATER = id('o_', 'later');
const OPTIONS = { todo: O.todo, doing: O.doing, later: LATER };
const rid = (name) => id('r_', name);
const NOT_DONE = [{ property: P.checkbox, op: 'is not checked' }];
const TODO = [{ property: P.select, op: 'is', value: O.todo }];
const BY_NUMBER = [{ property: P.number, direction: 'desc' }];

// rowOf is the row name at place i, and rowsOf reads "a:todo b:doing! c" as
// rows in this order. NOT_DONE hides a row with !.
const rowOf = (name, i, option, { done = false, ver } = {}) => row(rid(name), { title: name, number: String(i), select: OPTIONS[option] ?? null, checkbox: done }, { position: `V${i}`, ver });
const rowsOf = (text) => text.split(' ').map((part, i) => {
  const [, name, option, done] = part.match(/^(\w)(?::(\w+))?(!?)$/);
  return rowOf(name, i, option, { done: !!done });
});

// grouped is the view that groups by the property by, or by none.
const grouped = ({ by = P.select, empty = true, visible = [P.title, P.number, P.select], ver = '5', ...over } = {}) => ({
  ...view('table', { name: 'Grouped', display: { layout: 'table', visible, widths: [], ...(by && { group_by: by, show_empty: empty }) }, ...over }, { ver }), ref: { id: G, inc: '5' },
});
const PLAIN = { by: null };
const status = (order = [O.todo, O.doing, LATER], over = {}) => ({ ...property('select', over), option_order: order });

const ROWS = 'a:todo b:doing x:todo! c:todo y:doing! d e:todo f:doing z!';
// start opens the page with the grouped view. fold names the groups to fold.
async function start(t, { rows = ROWS, view = {}, fold = [], ...more } = {}) {
  const a = await open(t, { order: [G, V.table, V.sorted, V.board], items: [status(), option('select', 'Later', { ref: LATER }), grouped(view)], rows: rowsOf(rows), ...more });
  a.at = (name, k = 'title') => a.db().querySelector(`tr[data-row="${rid(name)}"] td[data-prop="${P[k]}"]`);
  a.line = (name) => a.db().querySelector(`tr[data-group="${OPTIONS[name] ?? ''}"]`);
  a.foldOf = (name) => a.line(name).querySelector('.fold');
  a.plus = (name) => a.line(name).querySelector('.group-add');
  a.handle = (name) => a.at(name).closest('tr').querySelector('.row-handle');
  a.menu = (name, item) => { a.handle(name).focus(); a.handle(name).click(); a.button(item, a.db().querySelector('.db-pop')).click(); };
  a.change = (...changes) => a.delta(changes);
  // moves someone else puts a row into another group.
  a.moves = (name, option, i = ROWS.split(' ').findIndex((x) => x.startsWith(name))) => a.change(rowOf(name, i, option, { ver: String(++version) }));
  for (const name of fold) a.foldOf(name).click();
  document.activeElement.blur?.();
  t.mock.timers.tick(1);
  return a;
}
let version = 10;

// host answers the last action: it puts the row where that says.
function host(a) {
  const { ops } = a.socket().frames('action').at(-1);
  const rows = ROWS.split(' ').map((x) => a.app.view().get(rid(x[0]))).sort(byPosition);
  const move = ops.find((o) => o.op === 'move_rows');
  const { id } = move ? move.rows[0] : ops[0].row;
  const [moved] = rows.splice(rows.findIndex((r) => r.ref.id === id), 1);
  const at = move?.before ? rows.findIndex((r) => r.ref.id === move.before.id) : rows.length;
  a.change({ ...moved, position: move ? positionBetween(rows[at - 1]?.position, rows[at]?.position) : moved.position, ver: String(++version) });
  a.ack();
}

// shown is what the table draws: "Todo 3: a c e | Doing 2 folded: | No value 1: d".
// N is the row that a test made.
const letter = (a) => (tr) => (tr.dataset.row === a.made ? 'N' : tr.dataset.row.slice(2, 3));
const shown = (a) => a.db().querySelectorAll('tbody tr').filter((tr) => !tr.matches('.spacer')).map((tr) => {
  if (!tr.matches('.group')) return letter(a)(tr);
  const [name, count] = [tr.querySelector('.opt').textContent, tr.querySelector('.count')?.textContent];
  return `| ${name}${count ? ` ${count}` : ''}${tr.querySelector('.fold').getAttribute('aria-expanded') === 'true' ? '' : ' folded'}:`;
}).join(' ').replace(/^\| /, '');
// whole is the order that a view without groups and filter shows.
const whole = (a) => { a.tab('All').click(); return a.db().querySelectorAll('tbody tr[data-row]').map(letter(a)).join(' '); };
const names = (a) => a.ops().map((o) => o.op);
const said = (a) => a.db().querySelector('p[role=status][aria-live]').textContent;
const notes = (a) => a.db().querySelectorAll('.note').map((n) => n.textContent);
const stops = (a) => a.db().querySelectorAll('tbody [tabindex="0"]');

function drag(el, to) {
  const data = new Map();
  const dataTransfer = { setData: (k, v) => data.set(k, v), getData: (k) => data.get(k) ?? '', get types() { return [...data.keys()]; } };
  assert.equal(el.getAttribute('draggable'), 'true');
  fire(el, 'dragstart', { dataTransfer });
  assert.equal(fire(to, 'dragover', { dataTransfer }).defaultPrevented, true, 'the browser lets it drop');
  fire(to, 'drop', { dataTransfer });
  fire(el, 'dragend', { dataTransfer });
}
const up = (name) => (a) => { a.at(name).focus(); a.press(a.at(name), 'ArrowUp', { altKey: true }); };
const down = (name) => (a) => { a.at(name).focus(); a.press(a.at(name), 'ArrowDown', { altKey: true }); };
const onRow = (name, to) => (a) => drag(a.handle(name), a.at(to).closest('tr'));
const onLine = (name, to) => (a) => drag(a.handle(name), a.line(to));

test('the lines and their counts', async (t) => {
  await each(t, [
    ['every row', {}, 'Todo 4: a x c e | Doing 3: b y f | Later 0: | No value 2: d z', '9 rows'],
    ['a filter', { filter: NOT_DONE }, 'Todo 3: a c e | Doing 2: b f | Later 0: | No value 1: d', '6 of 9 rows'],
    ['without empty groups', { empty: false }, 'Todo 4: a x c e | Doing 3: b y f | No value 2: d z', '9 rows'],
    ['a sort', { sort: BY_NUMBER }, 'Todo 4: e c x a | Doing 3: f y b | Later 0: | No value 2: z d', '9 rows'],
    ['without the property as a column', { visible: [P.number] }, 'Todo 4: a x c e | Doing 3: b y f | Later 0: | No value 2: d z', '9 rows'],
  ], async (t, view, lines, count) => {
    const a = await start(t, { view });
    assert.equal(shown(a), lines);
    assert.equal(a.db().querySelector('.db-count').textContent, count);
  });
  await t.test('a line above only rows that stay says 0', async (t) => {
    for (const empty of [true, false]) {
      const a = await start(t, { view: { filter: TODO, empty } });
      for (const name of ['a', 'c']) {
        a.at(name, 'select').click();
        a.button('Doing', a.db().querySelector('.db-pop')).click();
      }
      assert.equal(shown(a), `Todo 2: x e | Doing 0: a c${empty ? ' | Later 0: | No value 0:' : ''}`);
      assert.equal(a.db().querySelector('.db-count').textContent, '2 of 9 rows');
      assert.ok(a.at('a').textContent.includes(HIDDEN_NOTE));
      a.tab('All').click();
      a.tab('Grouped').click();
      assert.equal(shown(a), `Todo 2: x e${empty ? ' | Doing 0: | Later 0: | No value 0:' : ''}`, 'they go when the person leaves the view');
    }
  });
  await t.test('while rows load there is no number', async (t) => {
    const a = await open(t, { load: false, order: [G, V.table], items: [status(), option('select', 'Later', { ref: LATER }), grouped()] });
    a.welcome(); a.tree(); a.page(); a.schema();
    a.window(1, rowsOf('a:todo b:doing'), false);
    assert.equal(shown(a), 'Todo: a | Doing: b | Later: | No value:');
    assert.equal(a.db().querySelector('.fold').getAttribute('aria-label'), 'Todo');
    a.window(2, [rowOf('c', 2, 'todo')], true);
    assert.equal(shown(a), 'Todo 2: a c | Doing 1: b | Later 0: | No value 0:');
  });
  await t.test('a change by someone else', async (t) => {
    const a = await start(t);
    a.moves('c', 'later');
    a.change(option('select', 'Next', { ver: '20', ref: LATER, color: 'red' }));
    assert.equal(shown(a), 'Todo 3: a x e | Doing 3: b y f | Next 1: c | No value 2: d z');
    assert.ok(a.line('later').querySelector('.opt').className.includes('red'));
    a.change(option('select', 'Next', { ver: '21', ref: LATER, color: 'green' }));
    assert.ok(a.line('later').querySelector('.opt').className.includes('green'));
    a.gone(LATER);
    a.moves('c');
    a.change(status([O.doing, O.todo]));
    assert.equal(shown(a), 'Doing 3: b y f | Todo 3: a x e | No value 3: c d z', 'in the order of the options');
    a.change({ ...property('select', { type: 'text' }), ver: '30' });
    assert.equal(shown(a), 'a b x c y d e f z', 'a property of another type groups nothing');
  });
});

test('folding is personal, for a view, until a reload', async (t) => {
  const a = await start(t);
  a.foldOf('todo').click();
  t.mock.timers.tick(1);
  assert.equal(shown(a), 'Todo 4 folded: | Doing 3: b y f | Later 0: | No value 2: d z');
  a.focused(a.foldOf('todo'));
  a.tab('All').click();
  a.tab('Grouped').click();
  a.app.go(pid('b')); await settled();
  a.app.go(pid('a')); await settled();
  assert.equal(shown(a), 'Todo 4 folded: | Doing 3: b y f | Later 0: | No value 2: d z', 'also after another view and another page');
  a.moves('b', 'todo');
  assert.equal(shown(a), 'Todo 5 folded: | Doing 2: y f | Later 0: | No value 2: d z');
  a.foldOf('doing').click();
  a.foldOf('todo').click();
  assert.equal(shown(a), 'Todo 5: a b x c e | Doing 2 folded: | Later 0: | No value 2: d z');
  assert.deepEqual(a.ops(), [], 'nothing is sent');
  assert.equal(whole(a), 'a b x c y d e f z');

  await t.test('a button that the browser does not focus at a press', async (t) => {
    removals.tell = false;
    const b = await start(t);
    b.at('c').focus();
    b.foldOf('todo').click();
    t.mock.timers.tick(1);
    b.focused(b.foldOf('todo'));
    assert.ok(!b.at('c'), 'the row that had the focus hides too');
  });
});

test('a move changes the shared order as little as possible', async (t) => {
  // The view hides x, y and z, which stay where they are.
  const filter = NOT_DONE;
  const [SAME, BEFORE] = ['a b x c y d e f z', 'Todo 3: a c e | Doing 2: b f | Later 0: | No value 1: d'];
  const all = { filter }, tight = { filter, empty: false };
  const both = ['move_rows', 'set_cell'];
  await each(t, [
    ['a drop on a row of another group', all, onRow('d', 'b'), 'Todo 3: a c e | Doing 3: d b f | Later 0: | No value 0:', 'a d b x c y e f z', both, 'd Doing'],
    ['a drop on a row of its own group', all, onRow('e', 'a'), 'Todo 3: e a c | Doing 2: b f | Later 0: | No value 1: d', 'e a b x c y d f z', ['move_rows']],
    ['a drop on a row that it already stands before', all, onRow('b', 'c'), 'Todo 4: a b c e | Doing 1: f | Later 0: | No value 1: d', 'a x b c y d e f z', both, 'b Todo'],
    ['a drop on the row right below in the whole order', all, onRow('a', 'b'), 'Todo 2: c e | Doing 3: a b f | Later 0: | No value 1: d', SAME, ['set_cell'], 'a Doing'],
    ['a drop on a line', all, onLine('c', 'doing'), 'Todo 2: a e | Doing 3: c b f | Later 0: | No value 1: d', 'a c b x y d e f z', both, 'c Doing'],
    ['a drop on the line of a folded group', { ...all, fold: ['doing'] }, onLine('c', 'doing'), 'Todo 2: a e | Doing 3 folded: c | Later 0: | No value 1: d', 'a c b x y d e f z', both, 'c Doing'],
    ['a drop on the line of an empty group', all, onLine('c', 'later'), 'Todo 2: a e | Doing 2: b f | Later 1: c | No value 1: d', SAME, ['set_cell'], 'c Later'],
    ['a drop on its own line', all, onLine('e', 'todo'), 'Todo 3: e a c | Doing 2: b f | Later 0: | No value 1: d', 'e a b x c y d f z', ['move_rows']],
    ['a drop on its own line, when it is the first', all, onLine('b', 'doing'), BEFORE, SAME, []],
    ['a drop on No value', all, onLine('a'), 'Todo 2: c e | Doing 2: b f | Later 0: | No value 2: a d', 'b x c y a d e f z', both, 'a No value'],
    ['up', all, up('c'), 'Todo 3: c a e | Doing 2: b f | Later 0: | No value 1: d', 'c a b x y d e f z', ['move_rows']],
    ['down', all, down('a'), 'Todo 3: c a e | Doing 2: b f | Later 0: | No value 1: d', 'b x c a y d e f z', ['move_rows']],
    ['down to the end', all, down('c'), 'Todo 3: a e c | Doing 2: b f | Later 0: | No value 1: d', 'a b x y d e c f z', ['move_rows']],
    ['up from the first of a group', all, up('b'), 'Todo 4: a c e b | Doing 1: f | Later 0: | No value 1: d', 'a x c y d e b f z', both, 'b Todo'],
    ['up into an empty group', all, up('d'), 'Todo 3: a c e | Doing 2: b f | Later 1: d | No value 0:', SAME, ['set_cell'], 'd Later'],
    ['up over an empty group that is hidden', tight, up('d'), 'Todo 3: a c e | Doing 3: b f d', 'a b x c y e f d z', both, 'd Doing'],
    ['up into a folded group', { ...all, fold: ['todo'] }, up('b'), 'Todo 4 folded: b | Doing 1: f | Later 0: | No value 1: d', 'a x c y d e b f z', both, 'b Todo'],
    ['down from the last of a group', all, down('e'), 'Todo 2: a c | Doing 3: e b f | Later 0: | No value 1: d', 'a e b x c y d f z', both, 'e Doing'],
    ['down into an empty group', all, down('f'), 'Todo 3: a c e | Doing 1: b | Later 1: f | No value 1: d', SAME, ['set_cell'], 'f Later'],
    ['down over an empty group that is hidden', tight, down('f'), 'Todo 3: a c e | Doing 1: b | No value 2: f d', 'a b x c y f d e z', both, 'f No value'],
    ['up from the first row', all, up('a'), BEFORE, SAME, []],
    ['down from the last row', all, down('d'), BEFORE, SAME, []],
  ], async (t, { fold, ...view }, act, lines, order, ops, moved = '') => {
    const a = await start(t, { view, fold });
    act(a);
    assert.equal(shown(a), lines, 'at once');
    if (ops.length) host(a);
    assert.equal(shown(a), lines);
    assert.deepEqual(names(a), ops);
    if (ops.length > 1) {
      assert.ok(a.ops()[0].unit_id && a.ops()[0].unit_id === a.ops()[1].unit_id, 'one step for undo');
      assert.equal(a.socket().frames('action').length, 1);
    }
    const [name, ...group] = moved.split(' ');
    assert.equal(said(a), moved && `Moved “${name}” to ${group.join(' ')}. Status changed for everyone.`);
    if (ops.length) assert.equal(document.activeElement.closest('tr').dataset.row, a.ops()[0].rows?.[0].id ?? a.ops()[0].row.id, 'the row has the focus');
    assert.equal(whole(a), order);
  });

  await t.test('the way down and then up leads back', async (t) => {
    for (const empty of [true, false]) for (const fold of [[], ['doing']]) {
      const a = await start(t, { view: { filter, empty }, fold });
      const [before, visible] = [shown(a), a.db().querySelectorAll('tbody tr[data-row]').map(letter(a))];
      for (const name of visible) {
        down(name)(a);
        if (a.app.store.pending.size) host(a); else continue;
        assert.notEqual(shown(a), before, name);
        up(name)(a);
        host(a);
        assert.equal(shown(a), before, `${name} ${fold} ${empty}`);
      }
    }
  });
});

test('with a sort only the group changes', async (t) => {
  const view = { sort: BY_NUMBER };
  const BEFORE = 'Todo 4: e c x a | Doing 3: f y b | Later 0: | No value 2: z d';
  await each(t, [
    ['a drop on a row', onRow('c', 'y'), 'Todo 3: e x a | Doing 4: f y c b | Later 0: | No value 2: z d', 'c Doing'],
    ['a drop on a row far away', onRow('a', 'f'), 'Todo 3: e c x | Doing 4: f y b a | Later 0: | No value 2: z d', 'a Doing'],
    ['a drop on a line', onLine('c', 'later'), 'Todo 3: e x a | Doing 3: f y b | Later 1: c | No value 2: z d', 'c Later'],
    ['a drop in its own group', onRow('c', 'e'), BEFORE],
    ['a drop on its own line', onLine('c', 'todo'), BEFORE],
    ['down from the middle of a group', down('c'), 'Todo 3: e x a | Doing 4: f y c b | Later 0: | No value 2: z d', 'c Doing'],
    ['up from the middle of a group', up('y'), 'Todo 5: e y c x a | Doing 2: f b | Later 0: | No value 2: z d', 'y Todo'],
    ['up into an empty group', up('d'), 'Todo 4: e c x a | Doing 3: f y b | Later 1: d | No value 1: z', 'd Later'],
    ['up in the first group', up('c'), BEFORE, ''],
  ], async (t, act, lines, moved) => {
    const a = await start(t, { view });
    act(a);
    assert.equal(shown(a), lines);
    assert.deepEqual(names(a), moved ? ['set_cell'] : []);
    assert.equal(said(a), moved ? `Moved “${moved[0]}” to ${moved.slice(2)}. Status changed for everyone.` : moved ?? SORTED_TABLE_NOTE);
    assert.equal(whole(a), 'a b x c y d e f z');
  });
});

test('a new row goes where the person asks for it', async (t) => {
  const above = (name) => (a) => a.menu(name, 'Insert row above');
  const plus = (name) => (a) => a.plus(name).click();
  const below = (a) => { const b = a.button('New row', a.db()); b.focus(); b.click(); };
  const GROUPS = 'Todo 4: a x c e | Doing 3: b y f | Later 0: | No value 2: d z';
  await each(t, [
    ['the button of a line', {}, plus('doing'), GROUPS.replace('3: b y f', '4: b y f N'), 'a b x c y d e f z N', O.doing],
    ['the button of an empty line', {}, plus('later'), GROUPS.replace('0:', '1: N'), 'a b x c y d e f z N', LATER],
    ['the button of No value', {}, plus(), GROUPS.replace('2: d z', '3: d z N'), 'a b x c y d e f z N', null],
    ['the button of a folded line', { fold: ['doing'] }, plus('doing'), GROUPS.replace('3: b y f', '4: b y f N'), 'a b x c y d e f z N', O.doing],
    ['Insert row above', {}, above('y'), GROUPS.replace('3: b y f', '4: b N y f'), 'a b x c N y d e f z', O.doing],
    ['Insert row above in No value', {}, above('z'), GROUPS.replace('2: d z', '3: d N z'), 'a b x c y d e f N z', null],
    ['the button of No value with a filter that names an option', { filter: TODO }, plus(), 'Todo 4: a x c e | Doing 0: | Later 0: | No value 0: N', 'a b x c y d e f z N', null],
    ['the button below', {}, below, GROUPS.replace('2: d z', '3: d z N'), 'a b x c y d e f z N'],
    ['the button below, folded', { fold: [undefined] }, below, GROUPS.replace('2: d z', '3: d z N'), 'a b x c y d e f z N'],
    ['the button below with a filter that names an option', { filter: TODO, fold: ['todo'] }, below, 'Todo 5: a x c e N | Doing 0: | Later 0: | No value 0:', 'a b x c y d e f z N', O.todo],
  ], async (t, { fold, ...view }, act, lines, order, group) => {
    const a = await start(t, { view, fold });
    act(a);
    const [{ op, proposed_id, cells }] = a.ops();
    a.made = proposed_id;
    assert.deepEqual(names(a), [op], 'one write');
    const cell = cells.find((c) => c.property.id === P.select);
    assert.equal(cell && (cell.value?.id ?? cell.value), group, 'what it writes for the group');
    assert.equal(shown(a), lines);
    if (act === below) a.focused(a.button('New row', a.db()));
    else a.focused(a.db().querySelector(`tr[data-row="${a.made}"] td.title`));
    assert.equal(whole(a), order);
  });
});

test('Insert row above goes to the group of its row, also if a filter took the row meanwhile', async (t) => {
  const theirs = (a, option) => a.change(rowOf('b', 1, option, { done: true, ver: String(++version) }));
  await each(t, [
    ['the group has other rows', {}, 'b:doing', O.doing, 'Todo 1: a | Doing 2: N f | Later 0: | No value 1: d'],
    ['it was the only row of its group', { empty: false }, 'b:later', LATER, 'Todo 1: a | Doing 1: f | Later 1: N | No value 1: d'],
    ['someone else moved it too', {}, 'b:doing', O.todo, 'Todo 2: a N | Doing 1: f | Later 0: | No value 1: d', (a) => theirs(a, 'todo')],
    ['someone deleted its option too', {}, 'b:later', null, 'Todo 1: a | Doing 1: f | No value 2: N d', (a) => { theirs(a, 'later'); a.gone(LATER); }],
    ['in No value', {}, 'b', null, 'Todo 1: a | Doing 1: f | Later 0: | No value 2: N d'],
  ], async (t, view, row, value, lines, act = (a) => theirs(a, row.split(':')[1])) => {
    const a = await start(t, { rows: `a:todo ${row} f:doing d`, view: { filter: NOT_DONE, ...view } });
    a.handle('b').focus();
    a.handle('b').click();
    act(a);
    assert.equal(a.at('b'), null, 'the filter took the row');
    a.button('Insert row above', a.db().querySelector('.db-pop')).click();
    const [{ proposed_id, cells }] = a.ops();
    a.made = proposed_id;
    const cell = cells.find((c) => c.property.id === P.select);
    assert.equal(cell.value?.id ?? cell.value, value);
    assert.equal(shown(a), lines);
  });
});

test('a new row waits for its place', async (t) => {
  const a = await start(t, { fold: ['doing'] });
  a.at('c').focus();
  a.moves('c', 'doing');
  assert.equal(shown(a), 'Todo 3: a x e | Doing 4 folded: c | Later 0: | No value 2: d z');
  a.queries.slow = true; // a busy browser
  a.menu('c', 'Insert row above');
  t.mock.timers.tick(1);
  const made = a.ops()[0].proposed_id;
  assert.ok(!a.db().querySelector(`tr[data-row="${made}"]`), 'the table was drawn without the row');
  a.queries.answer();
  a.focused(a.db().querySelector(`tr[data-row="${made}"] td.title`));
});

test('a grouping that goes away under a press', async (t) => {
  const other = id('pr_', 'other');
  const STAGE = [{ ...property('select', { name: 'Stage' }), ref: { id: other, inc: '5' }, option_order: [] }, database({ property_order: [...Object.values(P), other], view_order: [G, V.table, V.sorted, V.board] }, { ver: '30' })];
  const changes = [
    ['no grouping', () => [grouped({ ...PLAIN, ver: '30' })]],
    ['another grouping', () => [...STAGE, grouped({ by: other, ver: '30' })]],
  ];
  const acts = [
    ['the button of a line', (a) => a.plus('doing'), (el) => el.click(), 'create_row'],
    ['Insert row above', (a) => { a.handle('b').click(); return a.button('Insert row above', a.db().querySelector('.db-pop')); }, (el) => el.click(), 'create_row'],
    ['Alt and an arrow', (a) => a.at('b'), (el, a) => a.press(el, 'ArrowUp', { altKey: true })],
    ['a drop on a line', (a) => a.line('doing'), (el) => fire(el, 'drop', { dataTransfer: { getData: () => rid('a') } })],
    ['a drop on a row', (a) => a.at('b').closest('tr'), (el) => fire(el, 'drop', { dataTransfer: { getData: () => rid('a') } })],
  ];
  await each(t, changes.flatMap(([change, next]) => acts.map(([name, ...rest]) => [`${name}, ${change}`, next, ...rest])), async (t, next, find, act, op) => {
    const a = await start(t);
    const el = find(a);
    fire(el, 'pointerdown');
    a.change(...next());
    if (op) fire(document.body, 'pointerup');
    act(el, a);
    if (!op) fire(document.body, 'pointerup');
    t.mock.timers.tick(1);
    assert.deepEqual(names(a), op ? [op] : []);
    for (const { cells } of a.ops()) assert.ok(!cells.some((c) => [P.select, other].includes(c.property.id)), 'the row gets no value for it');
    assert.ok(!a.line('doing'));
  });
});

test('a long table shows what is left when someone deletes rows and takes the grouping away at once', async (t) => {
  const many = Array.from({ length: 60 }, (_, i) => row(`r_${String(i).padStart(2, '0')}${'q'.repeat(22)}a`, { title: `Row ${i}`, select: i ? O.todo : O.doing }, { position: `V${String(i).padStart(3, '0')}` }));
  const a = await open(t, { order: [G, V.table, V.sorted, V.board], items: [grouped()], rows: many });
  const titles = () => a.db().querySelectorAll('tr[data-row] td.title').map((td) => td.textContent.replace('Open', ''));
  a.delta([grouped({ ...PLAIN, ver: '30' }), ...many.slice(1, 56).map((r) => ({ deleted: { id: r.ref.id, inc: '5' } }))]);
  assert.deepEqual(titles(), ['Row 0', 'Row 56', 'Row 57', 'Row 58', 'Row 59']);
  assert.equal(a.db().querySelector('.db-count').textContent, '5 rows');
  assert.equal(a.db().querySelector('tr.group'), null);
});

test('a row in a folded group moves past no row that is hidden', async (t) => {
  const a = await start(t, { fold: ['todo'] });
  a.at('b').focus();
  a.moves('b', 'todo');
  a.focused(a.at('b'));
  up('b')(a);
  assert.deepEqual(a.ops(), [], 'no group is above, and the row above is hidden');
  down('b')(a);
  const [move, cell] = a.ops();
  assert.deepEqual([move.op, move.before.id, cell.op, cell.cell.value.id], ['move_rows', rid('y'), 'set_cell', O.doing], 'it goes to the next group');
});

test('a row that a person is in stays in sight in a folded group', async (t) => {
  const visible = [P.title, P.number, P.select, P.date];
  const popover = (a) => a.db().querySelector('.db-pop');
  const typed = (k, text) => (a) => {
    a.at('c', k).focus();
    a.press(a.at('c', k), 'Enter');
    const input = a.active();
    assert.ok(input.matches('.cell-input'));
    input.value = text;
    fire(input, 'input');
    return () => { a.focused(input); assert.equal(input.value, text); assert.ok(input.isConnected); };
  };
  const opened = (open) => (a) => {
    open(a);
    const pop = popover(a), at = a.active();
    assert.ok(pop);
    return () => { assert.ok(popover(a) === pop, 'it stays open'); a.focused(at); };
  };
  const into = (a) => a.moves('c', 'doing');
  const leave = (a) => a.at('a').focus();
  const close = (a) => { a.press(a.active(), 'Escape'); a.focused(a.at('c', a.active().dataset.prop && Object.keys(P).find((k) => P[k] === a.active().dataset.prop)), 'back in the row'); leave(a); };
  await each(t, [
    ['the focus', (a) => { a.at('c', 'number').focus(); return () => a.focused(a.at('c', 'number')); }, leave, []],
    ['a text', typed('title', 'half'), leave, [['title', 'half']]],
    ['a text that does not fit', typed('number', '1e'), leave, []],
    ['a picker', opened((a) => { a.at('c', 'select').focus(); a.at('c', 'select').click(); }), close, []],
    ['a date', opened((a) => { a.at('c', 'date').focus(); a.press(a.at('c', 'date'), 'Enter'); }), (a) => { a.press(a.active(), 'Escape'); leave(a); }, []],
    ['the row menu', opened((a) => { a.handle('c').focus(); a.handle('c').click(); }), (a) => { a.press(a.active(), 'Escape'); leave(a); }, []],
  ], async (t, enter, leave, written) => {
    for (const tell of [true, false]) {
      removals.tell = tell;
      const a = await start(t, { view: { visible }, fold: ['doing'] });
      removals.tell = tell;
      const stays = enter(a);
      into(a);
      assert.equal(shown(a), 'Todo 3: a x e | Doing 4 folded: c | Later 0: | No value 2: d z');
      stays();
      a.moves('b', 'todo');
      t.mock.timers.tick(1);
      stays();
      assert.deepEqual(a.ops(), [], 'nothing is written');
      leave(a);
      t.mock.timers.tick(1);
      assert.equal(shown(a), 'Todo 4: a b x e | Doing 3 folded: | Later 0: | No value 2: d z', 'it hides when the person leaves it');
      a.focused(a.at('a'));
      assert.deepEqual(a.ops().map((o) => [Object.keys(P).find((k) => P[k] === o.cell.property.id), o.cell.value]), written);
    }
  });
  await t.test('a row that the person has moved there', async (t) => {
    for (const answer of [host, () => {}]) {
      const a = await start(t, { fold: ['doing'] });
      onLine('c', 'doing')(a);
      answer(a);
      a.focused(a.at('c'));
      leave(a);
      t.mock.timers.tick(1);
      assert.equal(shown(a), 'Todo 3: a x e | Doing 4 folded: | Later 0: | No value 2: d z');
      a.focused(a.at('a'));
    }
  });
  await t.test('a press elsewhere closes the picker', async (t) => {
    for (const tell of [true, false]) {
      const a = await start(t, { fold: ['doing'] });
      removals.tell = tell;
      a.at('c', 'select').focus();
      a.at('c', 'select').click();
      into(a);
      fire(document.body, 'pointerdown');
      t.mock.timers.tick(1);
      assert.equal(shown(a), 'Todo 3: a x e | Doing 4 folded: | Later 0: | No value 2: d z');
    }
  });
  await t.test('a row that nobody is in hides at once', async (t) => {
    const a = await start(t, { fold: ['doing'] });
    a.at('a').focus();
    into(a);
    assert.equal(shown(a), 'Todo 3: a x e | Doing 4 folded: | Later 0: | No value 2: d z');
  });
});

test('a filter takes a row away also while a person is in it', async (t) => {
  // As without groups: a text that fits is saved, and one that does not is
  // dropped. A picker and the row menu stay open and still act on the row.
  const popover = (a) => a.db().querySelector('.db-pop');
  const type = (k, text) => (a) => { a.at('c', k).focus(); a.press(a.at('c', k), 'Enter'); a.active().value = text; };
  await each(t, [
    ['a text that fits', type('number', '42'), (a) => assert.deepEqual(a.ops().map((o) => o.cell.value), ['42']), 'number', true],
    ['a text that does not fit', type('number', '1e'), (a) => assert.deepEqual(a.ops(), []), 'number'],
    ['a picker', (a) => { a.at('c', 'select').focus(); a.at('c', 'select').click(); }, (a) => {
      a.button('Doing', popover(a)).click();
      assert.deepEqual(a.ops().map((o) => [o.row.id, o.cell.value.id]), [[rid('c'), O.doing]]);
    }, 'select', true],
    ['the row menu', (a) => { a.at('c').focus(); a.handle('c').focus(); a.handle('c').click(); }, (a) => {
      a.button('Delete row', popover(a)).click();
      assert.deepEqual(a.ops().map((o) => [o.op, o.rows[0].id]), [['delete_rows', rid('c')]]);
    }, 'title'],
  ], async (t, enter, then, k, back = false) => {
    for (const tab of ['grouped', 'plain']) {
      const a = await start(t, { view: tab === 'grouped' ? { filter: NOT_DONE } : { ...PLAIN, filter: NOT_DONE } });
      enter(a);
      a.change(rowOf('c', 3, 'todo', { done: true, ver: String(++version) }));
      then(a);
      t.mock.timers.tick(1);
      assert.equal(!!a.at('c'), back, 'a row that the person has changed stays');
      a.focused(back ? a.at('c', k) : a.at(tab === 'grouped' ? 'e' : 'd', k), tab);
    }
  });
});

test('a picker gives the focus to its row if that is back, or comes back with the pick', async (t) => {
  const taken = async (t) => {
    const a = await start(t, { view: { filter: NOT_DONE } });
    a.at('c', 'select').focus();
    a.at('c', 'select').click();
    a.change(rowOf('c', 3, 'todo', { done: true, ver: String(++version) }));
    assert.equal(a.at('c'), null);
    return a;
  };
  const back = (a) => a.change(rowOf('c', 3, 'todo', { ver: String(++version) }));
  const a = await taken(t);
  back(a);
  a.press(a.active(), 'Escape');
  a.focused(a.at('c', 'select'), 'the row is back');
  const b = await taken(t);
  b.press(b.active(), 'Escape');
  b.focused(b.at('e', 'select'), 'nothing was picked');
  back(b);
  b.focused(b.at('e', 'select'), 'and someone else brings the row back');
  const c = await start(t);
  const redraw = () => c.change(rowOf('c', ++version, 'doing', { ver: String(version) }));
  c.at('c', 'select').click();
  c.button('Doing', c.db().querySelector('.db-pop')).click();
  c.at('c', 'select').click();
  redraw();
  c.press(c.active(), 'Escape');
  c.focused(c.at('c', 'select'));
  document.scrolledTo = null; // the person scrolls away
  redraw();
  c.focused(c.at('c', 'select'));
  assert.equal(document.scrolledTo, null, 'the table stays where the person has scrolled to');
});

test('a text that a filter ends keeps its row and the focus', async (t) => {
  // The table asks for the order again after the save, and the answer comes
  // later. Until then it shows what it did.
  await each(t, [
    ['in a group', {}, 'Todo 2: a c e | Doing 2: b f | Later 0: | No value 1: d', 'Todo 3: a c e | Doing 2: b f | Later 0: | No value 1: d'],
    ['the only row of its group', { rows: 'a:todo c:later d' }, 'Todo 1: a | Doing 0: | Later 0: c | No value 1: d', 'Todo 1: a | Doing 0: | Later 1: c | No value 1: d'],
    ['without groups', { view: PLAIN }, 'a b c d e f', 'a b c d e f'],
  ], async (t, { rows, view }, after, before) => {
    const a = await start(t, { rows, view: { ...view, filter: NOT_DONE } });
    assert.equal(shown(a), before);
    a.at('c').focus();
    a.press(a.active(), 'Enter');
    a.active().value = 'typed';
    a.queries.slow = true;
    const c = a.app.view().get(rid('c'));
    a.change({ ...c, ver: String(++version), cells: { ...c.cells, [P.checkbox]: { type: 'checkbox', value: true } } });
    a.queries.answer();
    assert.deepEqual(a.edits(), [[rid('c'), 'title', 'typed']]);
    assert.equal(shown(a), before, 'the row stays meanwhile');
    a.focused(a.at('c'));
    a.queries.answer();
    t.mock.timers.tick(1);
    assert.equal(shown(a), after);
    assert.ok(a.at('c').textContent.startsWith(`typed${HIDDEN_NOTE}`));
    a.focused(a.at('c'));
    assert.equal(stops(a).length, 1, 'one tab stop');
  });
});

test('the focus goes to what stands beside a thing that is gone', async (t) => {
  const cell = (name, k = 'number') => (a) => a.at(name, k);
  const fold = (name) => (a) => a.foldOf(name);
  await each(t, [
    ['a deleted row', {}, cell('c'), (a) => a.gone(rid('c')), cell('e')],
    ['the last row of a group', {}, cell('e'), (a) => a.gone(rid('e')), fold('doing')],
    ['the last row of the table', {}, cell('z'), (a) => a.gone(rid('z')), cell('d')],
    ['a row that a filter takes', { view: { filter: NOT_DONE } }, cell('b'), (a) => a.change(rowOf('b', 1, 'doing', { done: true, ver: '30' })), cell('f')],
    ['the line of a deleted option', {}, fold('later'), (a) => { a.gone(LATER); a.change(status([O.todo, O.doing])); }, fold()],
    ['the button of such a line', {}, (a) => a.plus('later'), (a) => { a.gone(LATER); a.change(status([O.todo, O.doing])); }, fold()],
    ['a line without rows, when empty groups are hidden', { rows: 'a:todo b:doing d', view: { empty: false } }, fold('doing'), (a) => a.moves('b', 'todo', 1), fold()],
    ['the only line', { rows: 'a:todo', view: { empty: false } }, fold('todo'), (a) => a.gone(rid('a')), (a) => a.button('New row', a.db())],
    ['the only row', { rows: 'a:todo', view: { empty: false } }, cell('a'), (a) => a.gone(rid('a')), (a) => a.button('New row', a.db())],
    ['the only line, for a reader', { rows: 'a:todo', view: { empty: false }, access: 'public' }, fold('todo'), (a) => a.gone(rid('a')), (a) => a.tab('Grouped')],
    ['the grouping', {}, fold('doing'), (a) => a.change(grouped({ ...PLAIN, ver: '30' })), cell('b', 'title')],
    ['the grouping, after a cell of a row', {}, (a) => { a.at('a', 'select').focus(); a.press(a.active(), 'ArrowUp'); return a.foldOf('todo'); }, (a) => a.change(grouped({ ...PLAIN, ver: '30' })), cell('a', 'select')],
    ['the grouping, for another one', {}, fold('doing'), (a) => a.change({ ...property('text', { name: 'Stage', type: 'select' }), ver: '30' }, grouped({ by: P.text, ver: '30' })), fold()],
    ['the grouping, for another one, from a row', {}, cell('c'), (a) => a.change({ ...property('text', { name: 'Stage', type: 'select' }), ver: '30' }, grouped({ by: P.text, ver: '30' })), cell('c')],
    ['a line of a table that becomes a board', {}, fold('doing'), (a) => a.change({ ...grouped({ ver: '30' }), definition: view('board').definition }), (a) => a.db().querySelector(`.card[data-row="${rid('b')}"]`)],
    ['a deleted row without groups', { view: PLAIN }, cell('c'), (a) => a.gone(rid('c')), cell('y')],
    ['the last row without groups', { view: PLAIN }, cell('z'), (a) => a.gone(rid('z')), cell('f')],
    ['the only row without groups', { rows: 'a', view: PLAIN }, cell('a'), (a) => a.gone(rid('a')), (a) => a.button('New row', a.db())],
    ['the last column', {}, cell('c', 'select'), (a) => a.change(grouped({ visible: [P.title, P.number], ver: '30' })), cell('c')],
  ], async (t, options, from, change, to) => {
    for (const tell of [true, false]) {
      const a = await start(t, options);
      removals.tell = tell;
      from(a).focus();
      a.focused(from(a));
      change(a);
      t.mock.timers.tick(1);
      a.focused(to(a));
      if (a.db().querySelector('tbody tr[data-row]')) assert.equal(stops(a).length, 1, 'one tab stop');

      const b = await start(t, options);
      from(b).focus();
      if (b.active().matches('.group *')) b.app.titleEl.focus(); else b.active().blur();
      const at = b.active();
      change(b);
      b.focused(at, 'the focus stays outside of the table');
      if (b.db().querySelector('tbody tr[data-row]')) assert.equal(stops(b).length, 1, 'one tab stop');
    }
  });
});

test('the menu of a row gives the focus back', async (t) => {
  // A press on the handle does not focus it in every browser.
  const open = async (t) => {
    const a = await start(t);
    a.handle('c').click();
    assert.ok(a.active().closest('.db-pop'));
    return a;
  };
  const a = await open(t);
  a.press(a.active(), 'Escape');
  a.focused(a.handle('c'));
  const b = await open(t);
  b.gone(rid('c'));
  b.press(b.active(), 'Escape');
  b.focused(b.at('e'), 'the row is gone');
});

test('the menu and a picker of a row still act when someone makes the table a board', async (t) => {
  const board = { layout: 'kanban', group_by: P.select, visible: [P.title], show_empty: true };
  const open = async (t, press) => {
    const a = await start(t);
    press(a);
    assert.ok(a.active().closest('.db-pop'));
    a.change(grouped({ display: board, ver: String(++version) }));
    return a;
  };
  const [menu, picker] = [(a) => a.handle('c').click(), (a) => { a.at('c', 'select').focus(); a.at('c', 'select').click(); }];
  const card = (a, x) => a.db().querySelector(`.card[data-row="${rid(x)}"]`);
  for (const press of [menu, picker]) {
    const a = await open(t, press);
    a.press(a.active(), 'Escape');
    a.focused(card(a, 'c'));
  }
  const popover = (a) => a.db().querySelector('.db-pop');
  const a = await open(t, menu);
  a.button('Delete row', popover(a)).click();
  assert.deepEqual(a.ops().map((o) => [o.op, o.rows[0].id]), [['delete_rows', rid('c')]]);
  const b = await open(t, picker);
  b.button('Doing', popover(b)).click();
  assert.deepEqual(b.ops().map((o) => [o.row.id, o.cell.value.id]), [[rid('c'), O.doing]]);
  b.focused(card(b, 'c'));
});

test('a text is saved when the window loses the focus, and the row keeps it', async (t) => {
  const a = await start(t);
  a.at('c').focus();
  a.press(a.active(), 'Enter');
  const input = a.active();
  input.value = 'later';
  fire(input, 'blur'); // it is still the active element of the page
  t.mock.timers.tick(1);
  assert.deepEqual(a.ops().map((o) => o.cell.value), ['later']);
  a.focused(a.at('c'));
});

test('a line with the focus stays while the table scrolls', async (t) => {
  const letters = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789';
  const a = await start(t, { rows: [...letters].map((x) => `${x}:todo`).join(' ') });
  const [button, box] = [a.foldOf('todo'), a.db().querySelector('.tablewrap')];
  button.focus();
  box.clientHeight = 200;
  box.scrollTop = 36 * 40;
  fire(box, 'scroll');
  assert.ok(!a.at('a'), 'the first row is out of sight');
  assert.ok(button.isConnected);
  a.focused(button);
});

test('the keys go through the lines and the rows', async (t) => {
  const a = await start(t);
  const press = (key, props) => { assert.equal(a.press(a.active(), key, props).defaultPrevented, true); assert.deepEqual(stops(a), [a.active()], 'one tab stop'); };
  assert.deepEqual(stops(a), [a.foldOf('todo')], 'the first line takes the first Tab');
  a.at('a', 'number').focus();
  for (const [key, target, props] of [
    ['ArrowUp', () => a.foldOf('todo')], ['ArrowUp', () => a.foldOf('todo')], ['ArrowRight', () => a.plus('todo')], ['ArrowRight', () => a.plus('todo')],
    ['ArrowDown', () => a.at('a', 'number')], ['ArrowUp', () => a.foldOf('todo')], ['End', () => a.plus('todo')], ['Home', () => a.foldOf('todo')],
    ['End', () => a.plus('todo')], ['ArrowLeft', () => a.foldOf('todo')], ['PageDown', () => a.foldOf()], ['ArrowDown', () => a.at('d', 'number')],
    ['End', () => a.at('z', 'number'), { ctrlKey: true }], ['ArrowDown', () => a.at('z', 'number')], ['PageUp', () => a.at('x', 'number')],
    ['Home', () => a.foldOf('todo'), { ctrlKey: true }], ['End', () => a.at('z', 'number'), { ctrlKey: true }], ['Home', () => a.foldOf('todo'), { ctrlKey: true }],
    ['PageUp', () => a.foldOf('todo')], ['PageDown', () => a.foldOf()], ['PageDown', () => a.at('z', 'number')], ['PageUp', () => a.at('x', 'number')],
  ]) {
    press(key, props);
    a.focused(target(), key);
  }
  a.foldOf('doing').focus();
  press('PageUp');
  a.focused(a.foldOf('todo'), 'not above the first line');
  for (const key of ['Enter', ' ', 'Tab', 'x']) assert.equal(a.press(a.active(), key).defaultPrevented, false, 'a button knows what to do');
  for (const props of [{ altKey: true }, { metaKey: true }]) assert.equal(a.press(a.active(), 'ArrowDown', props).defaultPrevented, false);
  a.focused(a.foldOf('todo'));
  assert.deepEqual(a.ops(), []);
  a.active().click();
  t.mock.timers.tick(1);
  press('ArrowDown');
  a.focused(a.foldOf('doing'), 'past the rows that are folded');
});

test('the open row follows the groups', async (t) => {
  const a = await start(t, { fold: ['doing'] });
  a.app.openRow(rid('a'));
  const seen = [];
  for (let i = 0; i < 9; i++) { seen.push(a.app.row.slice(2, 3)); a.button('Next row').click(); }
  assert.equal(seen.join(' '), 'a x c e b y f d z', 'also through a folded group');
  for (const [name, target] of [['y', () => a.foldOf('doing')], ['c', () => a.at('c')]]) {
    a.app.openRow(rid(name));
    a.panel.focus();
    a.press(a.panel, 'Escape');
    await settled();
    assert.equal(place(), address());
    a.focused(target());
  }
});

test('the texts of a table say what a drag does', async (t) => {
  const [ALL, SORTED] = ['All views share one row order. Drag a row by its handle, or press Alt and an arrow key, to reorder', 'Rows follow this view’s sort. Drag a row by its handle, or press Alt and an arrow key, to change its Status.'];
  await each(t, [
    ['grouped', {}, `${ALL} it or to change its Status.`, 'Row a actions. Drag to reorder or to change Status', 'true'],
    ['grouped and sorted', { sort: BY_NUMBER }, SORTED, 'Row a actions. Drag to change Status', 'true'],
    ['neither', PLAIN, `${ALL}.`, 'Row a actions. Drag to reorder', 'true'],
    ['sorted', { ...PLAIN, sort: BY_NUMBER }, SORTED_TABLE_NOTE, 'Row a actions', null],
    ['grouped by a property that is no column', { visible: [P.title] }, `${ALL} it or to change its Status.`, 'Row a actions. Drag to reorder or to change Status', 'true'],
  ], async (t, view, note, label, draggable) => {
    const a = await start(t, { view });
    assert.deepEqual(notes(a).filter((n) => /order|sort/.test(n)), [note]);
    assert.equal(a.handle('a').getAttribute('aria-label'), label);
    assert.equal(a.handle('a').getAttribute('draggable'), draggable);
    assert.equal(a.handle('a').getAttribute('title'), draggable ? null : SORTED_TABLE_NOTE);
    a.change(status(undefined, { name: 'Stage' }));
    assert.equal(a.handle('a').getAttribute('aria-label'), label.replace('Status', 'Stage'));
    assert.deepEqual(notes(a).filter((n) => /order|sort/.test(n)), [note.replace('Status', 'Stage')]);
  });
});

test('a line tells its name, its state and its number', async (t) => {
  const a = await start(t, { fold: ['doing'] });
  assert.deepEqual(a.db().querySelectorAll('.fold').map((b) => [b.getAttribute('aria-label'), b.getAttribute('aria-expanded')]),
    [['Todo, 4 rows', 'true'], ['Doing, 3 rows', 'false'], ['Later, 0 rows', 'true'], ['No value, 2 rows', 'true']]);
  assert.deepEqual(a.db().querySelectorAll('.group-add').map((b) => b.getAttribute('aria-label')), ['Todo', 'Doing', 'Later', 'No value'].map((x) => `New row in ${x}`));
  const numbers = () => [a.db().querySelector('table').getAttribute('aria-rowcount'), ...a.db().querySelectorAll('tbody tr[aria-rowindex]').map((tr) => tr.getAttribute('aria-rowindex'))].join(' ');
  assert.equal(numbers(), '11 2 3 4 5 6 7 8 9 10 11');
  a.foldOf('doing').click();
  t.mock.timers.tick(1);
  assert.equal(numbers(), '14 2 3 4 5 6 7 8 9 10 11 12 13 14');
  a.moves('c', undefined);
  a.gone(rid('e'));
  assert.equal(a.foldOf('todo').getAttribute('aria-label'), 'Todo, 2 rows');
  a.gone(rid('a'));
  assert.equal(a.foldOf('todo').getAttribute('aria-label'), 'Todo, 1 row');
});

test('a folded line names who edits in it', async (t) => {
  const a = await start(t);
  const edits = (...list) => a.socket().recv({ t: 'presence', editors: list.map(([label, name]) => ({ label, verified: true, page: pid('a'), edit: { database: { id: DB, inc: '5' }, row: { id: rid(name), inc: '5' }, property: { id: P.title, inc: '5' } } })) });
  const mark = (el) => el.querySelector('.presence')?.textContent;
  edits(['Ana', 'b'], ['Ben', 'y'], ['Ana', 'f'], ['Cem', 'a']);
  assert.equal(mark(a.line('doing')), undefined);
  assert.equal(mark(a.at('b')), 'Ana editing');
  a.foldOf('doing').click();
  t.mock.timers.tick(1);
  assert.deepEqual(['todo', 'doing', 'later'].map((g) => mark(a.line(g))), [undefined, 'Ana, Ben editing', undefined]);
  edits(['Ben', 'y']);
  assert.equal(mark(a.line('doing')), 'Ben editing');
  // Two rows change places, so no number changes.
  a.foldOf('todo').click();
  a.change(rowOf('y', 4, 'todo', { ver: '40' }), rowOf('a', 0, 'doing', { ver: '40' }));
  assert.deepEqual(['todo', 'doing'].map((g) => mark(a.line(g))), ['Ben editing', undefined]);
  a.change(rowOf('y', 4, 'doing', { ver: '41' }), rowOf('a', 0, 'todo', { ver: '41' }));
  assert.deepEqual(['todo', 'doing'].map((g) => mark(a.line(g))), [undefined, 'Ben editing']);
  edits();
  assert.equal(mark(a.line('doing')), undefined);
});

test('a Public visitor folds and changes nothing', async (t) => {
  const a = await start(t, { access: 'public', view: { visible: [P.title] } });
  assert.equal(shown(a), 'Todo 4: a x c e | Doing 3: b y f | Later 0: | No value 2: d z');
  assert.equal(a.db().querySelectorAll('.group-add, .row-handle, .addrow').length, 0);
  for (const td of a.db().querySelectorAll('tbody tr.group td')) assert.equal(td.getAttribute('colspan'), String(a.db().querySelectorAll('thead th').length));
  down('a')(a);
  a.at('a').focus();
  a.press(a.active(), 'ArrowUp');
  a.press(a.active(), 'ArrowRight');
  a.focused(a.foldOf('todo'), 'there is no other button');
  a.active().click();
  t.mock.timers.tick(1);
  assert.equal(shown(a), 'Todo 4 folded: | Doing 3: b y f | Later 0: | No value 2: d z');
  a.app.openRow(rid('b'));
  assert.deepEqual(a.fields().flat(), ['Name', 'Status'], 'the lines show the group already');
  assert.deepEqual(a.ops(), []);
});

test('the settings of a table group it', async (t) => {
  const pop = (a) => a.db().querySelector('.db-pop');
  const settings = (a, tab) => { if (tab) a.tab(tab).click(); a.button('View settings', a.db()).click(); };
  const by = (a) => pop(a).querySelectorAll('select').find((x) => x.getAttribute('aria-label') === 'Group by');
  const label = (a, text) => pop(a).querySelectorAll('label').find((x) => x.textContent === text);
  const hidden = (el) => !!el.closest('[hidden]');
  const set = (el, value) => { el.value = value; fire(el, 'change'); };
  const written = (a) => a.ops().at(-1).definition.display;

  const a = await start(t);
  settings(a, 'All');
  assert.deepEqual([by(a).value, by(a).children.map((o) => o.textContent)], ['', ['None', 'Status']]);
  assert.ok(hidden(label(a, 'Show empty groups')));
  set(by(a), P.select);
  assert.deepEqual([written(a).group_by.id, written(a).show_empty, written(a).layout], [P.select, false, 'table']);
  assert.ok(!hidden(label(a, 'Show empty groups')));
  assert.equal(shown(a), 'Todo 4: a x c e | Doing 3: b y f | No value 2: d z');
  assert.equal(a.handle('a').getAttribute('aria-label'), 'Row a actions. Drag to reorder or to change Status', 'the rows are drawn again');
  const box = label(a, 'Show empty groups').querySelector('input');
  box.checked = true;
  fire(box, 'change');
  assert.equal(written(a).show_empty, true);
  assert.equal(shown(a), 'Todo 4: a x c e | Doing 3: b y f | Later 0: | No value 2: d z');
  set(by(a), '');
  assert.deepEqual(Object.keys(written(a)), ['layout', 'visible', 'widths'], 'without both fields it is a plain table');
  assert.equal(shown(a), 'a b x c y d e f z');

  await t.test('and a copy keeps the grouping', async (t) => {
    const a = await start(t);
    a.tab('Grouped').click();
    a.button('Duplicate', pop(a)).click();
    assert.deepEqual([a.ops()[0].op, written(a).group_by.id, written(a).show_empty], ['create_view', P.select, true]);
  });
  await t.test('a board has no None and says columns', async (t) => {
    const a = await start(t);
    settings(a, 'Board');
    assert.deepEqual(by(a).children.map((o) => o.textContent), ['Status']);
    assert.ok(!hidden(label(a, 'Show empty columns')));
  });
  await t.test('without a select property there is nothing to choose', async (t) => {
    const a = await start(t, { view: { ...PLAIN, visible: [P.title] } });
    a.gone(P.select);
    settings(a);
    const note = pop(a).querySelectorAll('.note').find((n) => n.textContent === 'Grouping needs a select property.');
    assert.ok(!hidden(note));
    assert.ok(hidden(by(a)));
    a.change({ ...property('text', { name: 'Stage', type: 'select' }), ver: '30' });
    assert.ok(hidden(note));
    assert.deepEqual([hidden(by(a)), by(a).children.map((o) => o.textContent)], [false, ['None', 'Stage']]);
  });
});

test('a deletion of the grouping property says what the view lost', async (t) => {
  const a = await start(t);
  a.socket().recv({ t: 'view_adjustment', view: G, notice_seq: '11', removed: [`row_group:${P.select}`] });
  assert.ok(a.db().textContent.includes('A schema change removed the grouping by Status from this view.'));
});

test('a page from an earlier release says so', async (t) => {
  for (const connect of [true, false]) {
    const a = await start(t);
    if (!connect) { a.socket().drop(); a.timers.advance(60000); a.socket().open(); }
    a.socket().recv({ type: 'fatal', code: 'outdated_page' });
    assert.ok(document.body.textContent.includes('Editing stopped. This page is from an earlier release of Flats. Reload it.'));
  }
  const b = await start(t);
  b.socket().recv({ type: 'fatal', code: 'protocol' });
  assert.ok(!document.body.textContent.includes('earlier release'), 'and for nothing else');
});

test('what a kept row says follows the filter of now', async (t) => {
  const a = await start(t, { view: { filter: TODO } });
  a.at('c', 'number').focus();
  a.press(a.active(), 'Enter');
  a.active().value = '7';
  a.press(a.active(), 'Enter');
  host(a);
  assert.ok(!a.at('c').textContent.includes(HIDDEN_NOTE));
  a.change(grouped({ filter: [{ property: P.select, op: 'is', value: O.doing }], ver: '40' }));
  assert.equal(shown(a), 'Todo 0: c | Doing 3: b y f | Later 0: | No value 0:');
  assert.ok(a.at('c').textContent.includes(HIDDEN_NOTE));
  a.change(grouped({ ver: '41' }));
  assert.ok(!a.at('c').textContent.includes(HIDDEN_NOTE));
});

test('a group stays folded when the host sends everything again', async (t) => {
  const a = await start(t, { fold: ['doing'] });
  const before = shown(a);
  assert.match(before, /Doing \d+ folded/);
  a.resync();
  a.all();
  assert.equal(shown(a), before);
});

test('a press on a fold button holds while others change rows', async (t) => {
  const a = await start(t);
  const button = a.foldOf('todo');
  fire(button, 'pointerdown');
  a.moves('b', 'todo');
  assert.ok(button.isConnected, 'the button under the pointer stays');
  fire(document.body, 'pointerup');
  button.click();
  t.mock.timers.tick(1);
  assert.equal(shown(a), 'Todo 5 folded: | Doing 2: y f | Later 0: | No value 2: d z');
  a.focused(a.foldOf('todo'));
});

test('a drop does nothing for a row that is gone or a thing that is no row', async (t) => {
  const a = await start(t);
  const drop = (value) => { for (const to of [a.line('doing'), a.at('b').closest('tr')]) fire(to, 'drop', { dataTransfer: { getData: () => value } }); };
  drop('');
  drop(rid('q'));
  fire(a.at('b').closest('tr'), 'drop', { dataTransfer: { getData: () => rid('b') } });
  onLine('b', 'doing')(a);
  assert.deepEqual(a.ops(), []);
  a.moves('c', 'doing');
  t.mock.timers.tick(1);
  a.focused(document.body, 'nobody asked for the focus');
  a.tab('All').click();
  fire(a.at('b').closest('tr'), 'drop', { dataTransfer: { getData: () => rid('b') } });
  assert.deepEqual(a.ops(), [], 'nor on itself in a view without groups');
});

test('a dropped row gets the focus, and nothing else on the way', async (t) => {
  // The press on the handle focuses it, and the cell that had the focus before
  // can be far away, so a focus on it would scroll the table.
  const a = await start(t);
  a.at('f').focus();
  a.handle('c').focus();
  const seen = [];
  a.at('f').addEventListener('focus', () => seen.push('f'));
  onLine('c', 'doing')(a);
  a.focused(a.at('c'));
  assert.deepEqual(seen, []);
});

test('a drop on a line goes before the first row of now', async (t) => {
  const a = await start(t);
  a.change({ ...rowOf('y', 4, 'doing', { ver: String(++version) }), position: 'V05' });
  assert.equal(shown(a), 'Todo 4: a x c e | Doing 3: y b f | Later 0: | No value 2: d z');
  onLine('c', 'doing')(a);
  assert.equal(a.ops()[0].before.id, rid('y'));
});

test('a row that leaves the filter with its group stays for the person who moved it', async (t) => {
  const a = await start(t, { view: { filter: TODO } });
  onLine('c', 'doing')(a);
  assert.equal(shown(a), 'Todo 3: a x e | Doing 0: c | Later 0: | No value 0:');
  assert.ok(a.at('c').textContent.includes(HIDDEN_NOTE));
});
