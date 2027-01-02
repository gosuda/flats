// Filters and sorts that only one person sees: who has them, saving them for
// everyone, the undo keys, the storage of the tab, and what others change.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, openBoth, view, row, property, option, database, keyOf, address, settled, O, P, R, V } from './rows.mjs';
import { Storage } from './page.mjs';
import { fire, task } from './dom.mjs';
import {
  each, on, TODO, HIGH, repairs, filtered, writes, plain, filterOf, sortOf, unwritten, share, written, ownLine, undoIn, chips, cross,
  inBar, pop, choose, mark, bound, apply, press, offers, theirs, menu,
} from './filters.mjs';

const by = (...sort) => sort.map(([k, direction = 'asc']) => ({ property: P[k], direction }));
const both = (filter, sort = []) => ({ items: [view('table', { filter, sort })] });
const shown = (a) => a.db().querySelectorAll('tr[data-row]').map((tr) => keyOf(R, tr.dataset.row));
const cut = (a, label) => cross(a, label).click();
const buttons = (a) => a.db().querySelector('.db-own').querySelectorAll('button').map((b) => b.textContent);
const says = (a, text, message = 'the line') => assert.deepEqual([ownLine(a), buttons(a)], [text, text ? [...(/Only you/.test(text) ? ['Save for everyone'] : []), 'Reset'] : []], message);
const saveable = (a) => a.button('Save for everyone', a.db())?.getAttribute('aria-disabled') === null;
const steps = (a) => a.ops().filter((o) => ['undo', 'redo'].includes(o.op)).map((o) => o.op);
const key = (a, name = 'z', props = {}, el = a.cell('one')) => a.press(el ?? a.db().querySelector('td[data-prop]'), name, { ctrlKey: true, ...props });
const redo = (a) => key(a, 'y');
const change = (a) => { a.press(a.cell('one'), 'Enter'); a.press(a.type(null, 'New', a.cellInput('one', 'title')), 'Enter'); };
const visit = async (hash) => { location.hash = hash; await settled(); };
const TWO = ['Status is Todo', 'Score > 2', 'Clear all', 'Add filter', 'Sort'];
const FILTER = 'Only you see this filter.', SORT = 'Only you see this sort.', BOTH = 'Only you see this filter and sort.';
const SINCE = 'The shared one has changed since.', SAVED = 'Saved for everyone.';

// ---- For oneself and for everyone ----

test('a changed filter or sort is for this person until it is saved for everyone', async (t) => {
  const a = await open(t, both([TODO, HIGH]));
  says(a, '');
  cut(a, 'Score > 2');
  says(a, FILTER);
  menu(a, 'title', 'Sort descending');
  says(a, BOTH);
  assert.deepEqual(shown(a), ['three', 'one']);
  a.tab('By score').click();
  says(a, '', 'another view has nothing of it');
  a.tab('All').click();
  says(a, BOTH);
  unwritten(a);

  a.button('Save for everyone', a.db()).focus();
  share(a);
  assert.deepEqual([written(a), sortOf(writes(a)[0])], [[TODO], ['title desc']], 'both parts in one write');
  says(a, '', 'at once');
  a.focused(inBar(a, 'Add filter'));
  assert.deepEqual(offers(), []);
  theirs(a, { filter: [TODO], sort: by(['title', 'desc']) });
  a.ack();
  says(a, '');
  assert.deepEqual(offers(), [SAVED]);
  undoIn(a, SAVED);
  assert.deepEqual(steps(a), ['undo']);
  theirs(a, { filter: [TODO, HIGH] }, '30');
  assert.deepEqual(chips(a), TWO, 'nothing of it is left for oneself');
  says(a, '');
});

test('what is not saved stays with this person', async (t) => {
  const start = async (t) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    share(a);
    says(a, '');
    return a;
  };
  await each(t, [
    ['the host refuses the write', (a) => a.ack('refused')],
    ['the host rejects the message', (a) => a.reject()],
    ['the page stops before the answer', (a) => a.stop()],
  ], async (t, act) => {
    const a = await start(t);
    act(a);
    assert.equal(ownLine(a), FILTER);
    assert.deepEqual(chips(a).slice(0, 1), ['Status is Todo']);
    assert.ok(!offers().includes(SAVED));
  });
});

test('the undo keys take back what a refused save left', async (t) => {
  const start = async (t) => { const a = await open(t, both([TODO, HIGH])); change(a); a.ack(); cut(a, 'Score > 2'); cut(a, 'Status is Todo'); key(a); share(a); return a; };
  await each(t, [
    ['the host refuses the write', (a) => a.ack('refused'), TWO],
    ['the host rejects the message', (a) => a.reject(), TWO],
    ['the page stops before the answer', (a) => a.stop(), ['Status is Todo', 'Add filter', 'Sort']], // it still shows what it sent
  ], async (t, act, last) => {
    const a = await start(t);
    act(a);
    redo(a);
    assert.equal(chips(a)[0], 'Add filter');
    key(a);
    assert.equal(ownLine(a), FILTER);
    key(a);
    assert.deepEqual([chips(a), steps(a), ownLine(a)], [last, [], '']);
  });
  await each(t, [
    ['an edit is newer', change, ['undo']],
    ['another own change is newer', (a) => menu(a, 'title', 'Sort descending'), []],
  ], async (t, act, want) => {
    const a = await start(t);
    act(a);
    a.ack('refused');
    key(a);
    assert.deepEqual([steps(a), chips(a)[0], ownLine(a)], [want, 'Status is Todo', FILTER]);
  });
});

test('a reset leaves what is on its way to the host', async (t) => {
  const a = await open(t, both([TODO, HIGH]));
  cut(a, 'Score > 2');
  share(a);
  menu(a, 'title', 'Sort descending');
  says(a, SORT);
  a.button('Reset', a.db()).click();
  assert.deepEqual(offers(), ['Your sort was reset.']);
  says(a, '');
  a.ack('refused');
  says(a, FILTER, 'the save was refused, so it is in force again');
  assert.deepEqual(chips(a).slice(0, 2), ['Status is Todo', 'Add filter']);
});

test('a change before the answer stays', async (t) => {
  await each(t, [
    ['another filter', (a) => { inBar(a, 'Add filter').click(); choose(a, 'Property', P.title); a.press(a.type(null, 'o', bound(a, 0)), 'Enter'); }, ['Status is Todo', 'Name contains o']],
    ['the filter of before', (a) => { inBar(a, 'Add filter').click(); choose(a, 'Property', P.number); choose(a, 'Condition', '>'); a.press(a.type(null, '2', bound(a, 0)), 'Enter'); }, ['Status is Todo', 'Score > 2']],
  ], async (t, act, want) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    share(a);
    act(a);
    const now = () => chips(a).slice(0, 2);
    assert.deepEqual(now(), want);
    says(a, FILTER, 'it is not what is on its way');
    theirs(a, { filter: [TODO] });
    a.ack();
    assert.deepEqual(now(), want);
    says(a, FILTER, 'and compares with what the host has now');
    a.button('Reset', a.db()).click();
    assert.deepEqual(chips(a)[0], 'Status is Todo');
    assert.equal(cross(a, want[1]), undefined);
  });
});

test('after a save the own filter compares with what the host stored', async (t) => {
  const add = (a, text) => { inBar(a, 'Add filter').click(); choose(a, 'Property', P.title); a.press(a.type(null, text, bound(a, 0)), 'Enter'); };
  const start = async (t) => { const a = await open(t, both([TODO, HIGH])); cut(a, 'Score > 2'); return a; };
  const answer = (a) => { theirs(a, { filter: [TODO] }, '30'); a.ack(); };
  await each(t, [
    ['an edit after the change', (a) => { add(a, 'o'); change(a); answer(a); }, 'Name contains o'],
    ['a change that the undo keys bring back', (a) => { add(a, 'o'); add(a, 'e'); answer(a); key(a); }, 'Name contains o'],
    ['a change that the redo keys bring back', (a) => { add(a, 'o'); key(a); answer(a); says(a, ''); redo(a); }, 'Name contains o'],
  ], async (t, act, last) => {
    const a = await start(t);
    share(a);
    act(a);
    assert.equal(chips(a)[1], last);
    says(a, FILTER);
  });
  await t.test('and before the answer with nothing', async (t) => {
    const a = await start(t);
    theirs(a, { filter: [HIGH] });
    says(a, `${FILTER} ${SINCE}`);
    share(a);
    says(a, '');
    add(a, 'o');
    says(a, FILTER, 'the shared one is about to change');
  });
  await t.test('but not the one of another view', async (t) => {
    const a = await start(t);
    share(a);
    a.tab('By score').click();
    for (const text of ['o', 'e']) add(a, text);
    answer(a);
    key(a);
    assert.deepEqual(chips(a).slice(0, 2), ['Score ↓', 'Name contains o']);
    says(a, FILTER);
  });
  await t.test('also if something was deleted from it', async (t) => {
    const a = await open(t, both([]));
    menu(a, 'number', 'Sort ascending');
    menu(a, 'title', 'Sort ascending');
    a.gone(P.number);
    says(a, `${SORT} Something in your sort was deleted or changed.`);
    share(a);
    says(a, '');
  });
});

test('a save tells what the host left out', async (t) => {
  const PART = (what, why) => `A part of the ${what} was not saved, because its ${why}.`;
  const ALL = (what, why) => `The ${what} was not saved, because its ${why}.`;
  await each(t, [
    ['the sort', [HIGH], [], { sort: [] }, ALL('sort', 'property was deleted')],
    ['a part of the sort', [HIGH], [], { sort: by(['title']) }, PART('sort', 'property was deleted')],
    ['a part of the filter', [], [], { filter: [TODO], sort: by(['title'], ['number']) }, PART('filter', 'property or option was deleted or changed')],
    ['of both', [], [], { filter: [], sort: [] }, `${ALL('filter', 'property or option was deleted or changed')} ${ALL('sort', 'property was deleted')}`],
    ['nothing', [], [], { filter: [TODO, HIGH], sort: by(['title'], ['number']) }, SAVED],
  ], async (t, before, none, stored, text) => {
    const a = await open(t, both(before));
    if (!before.length) for (const [k, op] of [['select', 'Todo'], ['number', '>']]) {
      inBar(a, 'Add filter').click();
      choose(a, 'Property', P[k]);
      if (k === 'select') mark(a, op);
      else { choose(a, 'Condition', op); a.type(null, '2', bound(a, 0)); }
      apply(a);
    }
    menu(a, 'number', 'Sort ascending');
    menu(a, 'title', 'Sort ascending');
    share(a);
    theirs(a, { filter: before, ...stored });
    a.ack('adjusted');
    assert.deepEqual(offers(), [text]);
    says(a, '');
  });
  await t.test('also when a newer change has its own notice', async (t) => {
    const a = await open(t, both([TODO, HIGH]));
    menu(a, 'number', 'Sort ascending');
    share(a);
    cut(a, 'Score > 2');
    theirs(a, { filter: [TODO, HIGH], sort: [] });
    a.ack('adjusted');
    assert.deepEqual(offers(), ['Filter “Score > 2” removed.', ALL('sort', 'property was deleted')]);
    undoIn(a, 'Filter “Score > 2” removed.');
    assert.equal(cross(a, 'Score > 2') != null, true);
  });
});

// ---- What others change ----

test('a personal filter or sort stays when others change the view', async (t) => {
  const start = async (t) => { const a = await open(t, both([TODO, HIGH])); cut(a, 'Score > 2'); return a; };
  await each(t, [
    ['the same part', { filter: [HIGH] }, `${FILTER} ${SINCE}`, ['Status is Todo', 'Add filter', 'Sort'], ['one', 'three']],
    ['the other part', { filter: [TODO, HIGH], sort: by(['title', 'desc']) }, FILTER, ['Name ↓', 'Status is Todo', 'Add filter', 'Add sort'], ['three', 'one']],
    ['the name and the columns', { filter: [TODO, HIGH], name: 'Renamed' }, FILTER, ['Status is Todo', 'Add filter', 'Sort'], ['one', 'three']],
    ['to the same', { filter: [TODO] }, '', ['Status is Todo', 'Add filter', 'Sort'], ['one', 'three']],
  ], async (t, over, line, bar, rows) => {
    const a = await start(t);
    theirs(a, over);
    says(a, line);
    assert.deepEqual([chips(a), shown(a)], [bar, rows]);
    unwritten(a);
    if (line) return;
    theirs(a, { filter: [HIGH] }, '30');
    assert.deepEqual(chips(a)[0], 'Score > 2', 'and then it follows the shared one again');
  });
  await t.test('until the person ends it, whatever else they change', async (t) => {
    const a = await start(t);
    theirs(a, { filter: [HIGH] });
    inBar(a, 'Add filter').click();
    choose(a, 'Property', P.title);
    a.press(a.type(null, 'o', bound(a, 0)), 'Enter');
    says(a, `${FILTER} ${SINCE}`);
  });
  await t.test('one part to the same', async (t) => {
    const a = await start(t);
    menu(a, 'title', 'Sort descending');
    theirs(a, { filter: [TODO] });
    says(a, SORT);
    theirs(a, { filter: [HIGH] }, '30');
    assert.deepEqual(chips(a).slice(0, 2), ['Name ↓', 'Score > 2']);
    says(a, SORT);
  });
  await t.test('and back again', async (t) => {
    const a = await start(t);
    theirs(a, { filter: [HIGH] });
    theirs(a, { filter: [TODO, HIGH] }, '30');
    says(a, FILTER);
  });
  await t.test('a save replaces it and compares with itself then', async (t) => {
    const a = await start(t);
    theirs(a, { filter: [HIGH] });
    share(a);
    theirs(a, { filter: [TODO] }, '30');
    a.ack();
    cut(a, 'Status is Todo');
    says(a, FILTER);
    theirs(a, { filter: [TODO, HIGH] }, '40');
    says(a, `${FILTER} ${SINCE}`);
  });
});

test('the same filter in another order of its options is no other filter', async (t) => {
  const list = (...value) => on('select', 'is any of', value);
  const a = await open(t, both([list(O.todo, O.doing), HIGH]));
  cut(a, 'Score > 2');
  theirs(a, { filter: [list(O.doing, O.todo)] });
  says(a, '');
});

test('a personal filter loses what is deleted, and gets it back', async (t) => {
  await each(t, repairs.map((c) => [c.name, c]), async (t, { filter, gone, want }) => {
    const storage = new Storage();
    const shared = [on('url', 'is not empty')];
    storage.setItem('flats-notebook-own-views-1', JSON.stringify([[V.table, { filter: { now: filter, from: shared, types: Object.fromEntries(Object.values(P).map((id) => [id, { [P.select]: 'select', [P.multi]: 'multi_select', [P.number]: 'number', [P.title]: 'title' }[id]])) } }]]));
    const a = await open(t, { ...both(shared), storage });
    const before = chips(a);
    says(a, FILTER);
    a.gone(gone);
    const lost = JSON.stringify(want) !== JSON.stringify(filter);
    says(a, `${FILTER}${lost ? ' Something in your filter was deleted or changed.' : ''}`);
    share(a);
    assert.deepEqual(written(a), want, 'what is left');
    a.reject();
    const [k] = Object.entries(P).find(([, id]) => id === gone) ?? [];
    const name = { [O.todo]: ['select', 'Todo'], [O.doing]: ['select', 'Doing'], [O.red]: ['multi', 'Red'], [O.blue]: ['multi', 'Blue'] }[gone];
    a.delta([k ? { ...property(k), ver: '20' } : option(...name, { ver: '20' })]);
    assert.deepEqual(chips(a), before);
    says(a, FILTER);
  });
});

test('a personal filter or sort names what was deleted from it', async (t) => {
  const LOST = (what) => `Something in your ${what} was deleted or changed.`;
  await each(t, [
    ['the sort', [[P.number]], [TODO], ['number', 'title'], SORT, LOST('sort')],
    ['a filter and a sort', [[P.number]], [TODO, HIGH], ['number', 'title'], BOTH, LOST('filter and sort')],
    ['all of it', [[P.number]], [TODO], ['number'], '', LOST('sort')],
  ], async (t, [[gone]], filter, sort, line, text) => {
    const a = await open(t, both([TODO]));
    if (filter.length > 1) { inBar(a, 'Add filter').click(); choose(a, 'Property', P.number); choose(a, 'Condition', '>'); a.type(null, '2', bound(a, 0)); apply(a); }
    for (const k of [...sort].reverse()) menu(a, k, 'Sort ascending');
    says(a, line || SORT);
    a.gone(gone);
    says(a, [filter.length > 1 ? SORT : line, text].filter(Boolean).join(' '), 'a filter without the condition is the shared one again');
  });
});

test('a personal condition on a property with another type', async (t) => {
  await each(t, [
    ['with a value', [on('text', 'contains', 'x')], 'text', 'url', []],
    ['without a value that the new type has', [on('text', 'is empty')], 'text', 'number', [on('text', 'is empty')]],
    ['without a value that it has not', [on('checkbox', 'is checked')], 'checkbox', 'number', []],
  ], async (t, filter, k, type, want) => {
    const a = await open(t, both([...filter, TODO]));
    cut(a, 'Status is Todo');
    says(a, FILTER);
    a.delta([{ ...property(k, { type }), ver: '20' }]);
    says(a, `${FILTER}${want.length ? '' : ' Something in your filter was deleted or changed.'}`);
    share(a);
    assert.deepEqual(written(a), want);
  });
});

test('a personal sort stays when a property gets another type', async (t) => {
  const a = await open(t, both([]));
  for (const k of ['number', 'select']) menu(a, k, 'Sort ascending');
  a.delta([{ ...property('number', { type: 'text' }), ver: '20' }]);
  assert.deepEqual(chips(a).slice(0, 2), ['Status ↑', 'Score ↑']);
  says(a, SORT);
});

test('a change while the database loads keeps what is not there yet', async (t) => {
  const storage = new Storage();
  const part = async (storage, shared) => {
    const a = await open(t, { items: [shared], storage, load: false });
    a.welcome();
    a.tree();
    a.page();
    a.window(0, [database(), property('title'), property('select'), property('url'), shared], false);
    return a;
  };
  const add = (a) => { inBar(a, 'Add filter').click(); choose(a, 'Property', P.title); a.press(a.type(null, 'o', bound(a, 0)), 'Enter'); };
  const first = await open(t, { storage });
  for (const k of ['number', 'title']) menu(first, k, 'Sort descending');
  for (const [k, op, value] of [['select', 'is', 'Todo'], ['number', '>', '2']]) {
    inBar(first, 'Add filter').click();
    choose(first, 'Property', P[k]);
    if (k === 'select') mark(first, value); else { choose(first, 'Condition', op); first.type(null, value, bound(first, 0)); }
    apply(first);
  }
  const kept = storage.getItem('flats-notebook-own-views-1');
  const a = await part(storage, view('table'));
  assert.equal(saveable(a), false, 'a save would leave something out');
  assert.doesNotMatch(ownLine(a), /Something/);
  menu(a, 'url', 'Sort ascending');
  add(a);
  a.schema();
  a.rows();
  assert.deepEqual(chips(a).slice(0, 6), ['Site ↑', 'Name ↓', 'Score ↓', 'Status is Todo', 'Score > 2', 'Name contains o']);
  says(a, BOTH);
  assert.equal(saveable(a), true);

  const b = await part(new Storage(), view('table', { filter: [TODO, HIGH] }));
  add(b);
  b.schema();
  b.rows();
  assert.deepEqual(chips(b).slice(0, 3), ['Status is Todo', 'Score > 2', 'Name contains o'], 'a condition of the shared filter too');
  says(b, FILTER);

  const again = new Storage();
  again.setItem('flats-notebook-own-views-1', kept);
  const c = await part(again, view('table'));
  add(c);
  c.window(1, [property('number', { type: 'text' }), option('select', 'Todo'), option('select', 'Doing')], true);
  assert.deepEqual(chips(c).slice(2, 4), ['Status is Todo', 'Name contains o'], 'the type of before still counts');
  says(c, `${BOTH} Something in your filter was deleted or changed.`);
});

test('nothing is deleted while the database loads', async (t) => {
  const storage = new Storage();
  const a = await open(t, { ...both([TODO, HIGH]), storage });
  cut(a, 'Score > 2');
  menu(a, 'number', 'Sort descending');
  const b = await open(t, { ...both([TODO, HIGH]), storage, load: false });
  b.welcome();
  b.tree();
  b.page();
  b.window(0, [view('table', { filter: [TODO, HIGH] })], false);
  assert.doesNotMatch(b.db().textContent, /Something in your/);
  assert.equal(saveable(b), false, 'a save would leave something out');
  b.schema();
  b.rows();
  says(b, BOTH);
  assert.deepEqual(chips(b).slice(0, 2), ['Score ↓', 'Status is Todo']);
});

test('a save waits until the page has what others changed', async (t) => {
  const saves = (a, can, message) => assert.equal(saveable(a), can, message);
  const lose = (a) => { a.socket().drop(); saves(a, false, 'without a connection'); };
  const back = (a, more) => { a.timers.advance(60000); a.socket().open(); a.welcome(more); };
  await each(t, [
    ['after a lost connection', (a) => { lose(a); back(a); }],
    ['after a lost connection and a new session', (a) => { lose(a); back(a, { session: 'other', session_id: 'other' }); }],
    ['after a message that did not arrive', (a) => { a.delta([], { seq: '99' }); saves(a, false, 'at once'); a.socket().open(); a.welcome(); }],
    ['after the host skipped changes', (a) => a.resync()],
  ], async (t, act) => {
    const table = view('table', { filter: [TODO, HIGH] });
    const a = await open(t, { items: [table] });
    cut(a, 'Score > 2');
    saves(a, true);
    const early = a.button('Save for everyone', a.db());
    act(a);
    saves(a, false, 'before the database is there');
    early.click();
    unwritten(a);
    says(a, FILTER, 'the person still sees it');
    a.tree();
    a.page();
    table.definition.sort = by(['title', 'desc']);
    a.schema();
    saves(a, false, 'before the last rows');
    a.rows();
    saves(a, true);
    share(a);
    assert.deepEqual([written(a), sortOf(writes(a)[0])], [[TODO], ['title desc']], 'the sort of the others stays');
  });
});

test('Save and Reset keep the focus when the line is drawn again', async (t) => {
  await each(t, [['the save', 'Save for everyone'], ['the reset', 'Reset']], async (t, label) => {
    const table = view('table', { filter: [TODO, HIGH] });
    const a = await open(t, { items: [table] });
    const stays = (message) => a.focused(a.button(label, a.db()), message);
    cut(a, 'Score > 2');
    a.button(label, a.db()).focus();
    theirs(a, { filter: [TODO, HIGH], sort: by(['title', 'desc']) });
    stays('someone else sorts');
    a.socket().drop();
    stays('without a connection');
    a.timers.advance(60000);
    a.socket().open();
    a.welcome();
    a.tree();
    a.page();
    stays('while the database loads');
    a.schema();
    a.rows();
    stays('with the database');
  });
});

test('the focus does not go from Save to Reset when the save goes', async (t) => {
  await each(t, [
    ['on a wide screen', 1360, (a) => inBar(a, 'Add filter')],
    ['on a phone', 400, (a) => a.db().querySelector('.chip-fold')],
  ], async (t, width, next) => {
    const a = await open(t, { ...both([TODO]), width });
    menu(a, 'number', 'Sort descending');
    a.button('Save for everyone', a.db()).focus();
    a.gone(P.number);
    says(a, 'Something in your sort was deleted or changed.');
    a.focused(next(a));
  });
});

// ---- Undo ----

test('the undo keys take back a personal change before an edit', async (t) => {
  const a = await open(t, both([TODO, HIGH]));
  change(a);
  a.ack();
  cut(a, 'Score > 2');
  cut(a, 'Status is Todo');
  assert.equal(key(a).defaultPrevented, true);
  assert.equal(chips(a)[0], 'Status is Todo');
  says(a, FILTER);
  key(a);
  assert.deepEqual(chips(a), TWO);
  says(a, '');
  assert.deepEqual(steps(a), []);
  redo(a);
  assert.deepEqual(chips(a)[1], 'Add filter');
  key(a, 'z', { shiftKey: true });
  assert.deepEqual(chips(a)[0], 'Add filter', 'both ways to redo');
  redo(a);
  assert.deepEqual([steps(a), offers()], [[], ['Nothing to redo.']]);
  key(a);
  key(a);
  key(a);
  assert.deepEqual([steps(a), chips(a)], [['undo'], TWO], 'then the edits, as without a personal change');
  redo(a);
  assert.deepEqual([steps(a), chips(a)], [['undo', 'redo'], TWO]);
});

test('the redo keys bring back no edit that is older than the last change', async (t) => {
  const reversed = (a, answer) => { key(a); answer(a); };
  await each(t, [
    ['nothing', () => {}, ['redo']],
    ['a personal change', (a) => cut(a, 'Status is Todo'), []],
    ['a rollback', (a) => { a.resync(); a.all(); }, ['redo']], // the host has none then
    ['an edit that the host refused', (a) => { menu(a, 'url', 'Hide in this view'); a.reject(); }, ['redo']],
    ['a redo that the host refused', (a) => { redo(a); a.reject(); }, ['redo', 'redo']],
    ['an undo that left nothing to redo', (a) => reversed(a, () => a.ack('ignored')), ['undo', 'redo']],
    ['an undo that the host refused', (a) => reversed(a, () => a.reject()), ['undo', 'redo']],
    ['a personal change, and nothing more to undo', (a) => { cut(a, 'Status is Todo'); key(a); reversed(a, () => a.ack('ignored')); }, ['undo']],
  ], async (t, act, want) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    change(a);
    a.ack();
    key(a);
    a.ack();
    act(a);
    redo(a);
    assert.deepEqual(steps(a), ['undo', ...want]);
    redo(a);
    assert.deepEqual(steps(a), ['undo', ...want], 'there was one');
    assert.equal(offers().at(-1), 'Nothing to redo.');
  });
  await t.test('and the next one also after keys that came before an answer', async (t) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    change(a);
    key(a);
    key(a);
    redo(a);
    a.ack();
    a.ack();
    a.ack('ignored');
    a.ack();
    change(a);
    a.ack();
    key(a);
    a.ack();
    redo(a);
    assert.equal(steps(a).at(-1), 'redo');
  });
});

test('an edit is newer than the personal changes before it', async (t) => {
  await each(t, [
    ['a cell', change],
    ['a view', (a) => menu(a, 'url', 'Hide in this view')],
    ['the page title', (a) => { a.app.titleEl.textContent = 'New name'; fire(a.app.titleEl, 'input'); }],
    ['a save', share],
  ], async (t, act) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    assert.deepEqual(offers(), ['Filter “Score > 2” removed.']);
    act(a);
    assert.deepEqual(offers(), [], 'the notice would take back something else');
    key(a);
    assert.deepEqual(steps(a), ['undo']);
    assert.equal(chips(a)[0], 'Status is Todo');
    assert.equal(cross(a, 'Score > 2'), undefined, 'the personal change stays');
  });
});

test('a rollback clears the personal changes before it', async (t) => {
  await each(t, [
    ['the undo keys', () => {}, key, ['undo']],
    ['the redo keys', key, redo, []],
  ], async (t, before, act, want) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    before(a);
    const last = [chips(a), ownLine(a)];
    a.resync();
    assert.deepEqual(offers(), [], 'the notice would take back something else');
    a.all();
    act(a);
    assert.deepEqual(steps(a), want, 'the keys ask the host for an edit');
    assert.deepEqual([chips(a), ownLine(a)], last, 'the personal filter is as it was');
  });
  await t.test('and those before a save that the host refuses', async (t) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    share(a);
    a.resync();
    a.all();
    a.ack('refused');
    says(a, FILTER);
    key(a);
    assert.deepEqual([steps(a), ownLine(a)], [['undo'], FILTER]);
  });
});

test('a change of the redo keys ends with the next personal change', async (t) => {
  const a = await open(t, both([TODO, HIGH]));
  cut(a, 'Score > 2');
  key(a);
  menu(a, 'title', 'Sort ascending');
  redo(a);
  assert.deepEqual(steps(a), []);
  assert.deepEqual(chips(a).slice(0, 3), ['Name ↑', 'Status is Todo', 'Score > 2']);
  const b = await open(t, both([TODO, HIGH]));
  cut(b, 'Score > 2');
  key(b);
  change(b);
  redo(b);
  assert.deepEqual([steps(b), chips(b)], [[], TWO], 'and with the next edit');
});

test('the undo keys leave a part alone that ended meanwhile', async (t) => {
  await each(t, [
    ['because everyone has it now', (a) => { menu(a, 'title', 'Sort descending'); theirs(a, { filter: [HIGH] }); says(a, SORT); }],
    ['because it was saved', (a) => { share(a); menu(a, 'title', 'Sort descending'); theirs(a, { filter: [HIGH] }); a.ack(); says(a, SORT); }],
  ], async (t, act) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Status is Todo');
    act(a);
    theirs(a, { filter: [] }, '30');
    says(a, SORT);
    key(a);
    assert.deepEqual([chips(a), shown(a).length], [['Add filter', 'Sort'], 4]);
    says(a, '');
    redo(a);
    assert.equal(chips(a)[0], 'Name ↓');
    says(a, SORT);
  });
});

test('a form without a change is no change', async (t) => {
  await each(t, [
    ['a shared sort', () => {}, 'Name ↑'],
    ['an own sort', (a) => { inBar(a, 'Name ↑').click(); choose(a, 'Direction', 'desc'); apply(a); }, 'Name ↓'],
  ], async (t, act, label) => {
    const a = await open(t, both([], by(['title'])));
    change(a);
    a.ack();
    act(a);
    const line = ownLine(a);
    inBar(a, label).click();
    apply(a);
    assert.equal(pop(a), null);
    a.focused(inBar(a, label));
    assert.equal(ownLine(a), line);
    key(a);
    assert.deepEqual([chips(a)[0], steps(a)], ['Name ↑', line ? [] : ['undo']]);
  });
  const a = await open(t, both([HIGH], by(['title'])));
  cut(a, 'Score > 2');
  inBar(a, 'Name ↑').click();
  apply(a);
  assert.deepEqual(offers(), ['Filter “Score > 2” removed.'], 'so the last one can still go back');
});

test('what went says so and offers Undo', async (t) => {
  await each(t, [
    ['a filter', (a) => cut(a, 'Score > 2'), 'Filter “Score > 2” removed.'],
    ['all filters', (a) => inBar(a, 'Clear all').click(), 'All filters removed.'],
    ['a sort', (a) => { inBar(a, 'Name ↑').click(); press(a, 'Remove sort'); }, 'Sort by Name removed.'],
    ['a personal filter', (a) => { cut(a, 'Score > 2'); a.button('Reset', a.db()).click(); }, 'Your filter was reset.', ['Name ↑', 'Status is Todo', 'Add filter', 'Add sort']],
    ['a personal sort', (a) => { menu(a, 'title', 'Sort descending'); a.button('Reset', a.db()).click(); }, 'Your sort was reset.', ['Name ↓', 'Status is Todo', 'Score > 2', 'Clear all', 'Add filter', 'Add sort']],
    ['both', (a) => { cut(a, 'Score > 2'); menu(a, 'title', 'Sort descending'); a.button('Reset', a.db()).click(); }, 'Your filter and sort were reset.', ['Name ↓', 'Status is Todo', 'Add filter', 'Add sort']],
  ], async (t, act, text, back) => {
    const a = await open(t, both([TODO, HIGH], by(['title'])));
    const before = chips(a);
    act(a);
    assert.deepEqual(offers(), [text]);
    assert.equal(document.querySelector('.toast').getAttribute('role'), 'status');
    undoIn(a, text);
    assert.deepEqual(chips(a), back ?? before);
    assert.deepEqual([steps(a), offers()], [[], []]);
    redo(a);
    assert.notDeepEqual(chips(a), back ?? before, 'and the redo keys take it away again');
    unwritten(a);
  });
});

test('a notice with Undo stands for the newest change', async (t) => {
  await each(t, [
    ['another one', (a) => cut(a, 'Status is Todo'), ['Filter “Status is Todo” removed.']],
    ['one without a notice', (a) => menu(a, 'title', 'Sort ascending'), []],
    ['the undo keys', (a) => key(a), []],
    ['an undo of the host', (a) => { key(a); key(a); }, []],
  ], async (t, act, want) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    act(a);
    assert.deepEqual(offers(), want);
  });
  const a = await open(t, both([TODO, HIGH]));
  a.press(a.cell('one'), 'Delete', { shiftKey: true });
  a.ack();
  assert.deepEqual(offers(), ['Row deleted.']);
  cut(a, 'Score > 2');
  assert.deepEqual(offers(), ['Filter “Score > 2” removed.'], 'also that of an edit');
  a.reconnect({ session_id: 'another' });
  a.all();
  assert.deepEqual(offers(), ['Filter “Score > 2” removed.'], 'a new session changes nothing of what is personal');
  a.stop();
  undoIn(a, 'Filter “Score > 2” removed.');
  assert.deepEqual(chips(a), TWO);
});

test('the undo keys go over the views and the pages', async (t) => {
  const CHANGED = 'Your filter or sort of the view “All” changed.';
  await t.test('another view', async (t) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    a.tab('By score').click();
    menu(a, 'title', 'Sort ascending');
    key(a);
    assert.deepEqual([chips(a)[0], offers()], ['Score ↓', []], 'the open one, which shows it');
    key(a);
    assert.deepEqual(offers(), [CHANGED]);
    a.tab('All').click();
    assert.deepEqual(chips(a), TWO);
    unwritten(a);
  });
  await t.test('another page', async (t) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    await visit(address(null, 'b'));
    a.press(document.body, 'z', { ctrlKey: true });
    assert.deepEqual(offers(), [CHANGED]);
    await visit(address());
    a.all();
    assert.deepEqual(chips(a), TWO);
    unwritten(a);
  });
  await t.test('two databases of a page', async (t) => {
    const a = await openBoth(t);
    const sorts = () => [a.db(), a.db2()].map((db) => db.querySelector('.chips').textContent.replace('Filter and sort', ''));
    const none = sorts();
    menu(a, 'title', 'Sort ascending');
    a.db2().querySelector('th .th-name').click();
    a.button('Sort descending', a.db2()).click();
    const [first, second] = sorts();
    assert.match(first, /Name ↑/);
    assert.match(second, /Name ↓/);
    key(a);
    assert.deepEqual(sorts(), [first, none[1]], 'the newest one, wherever the focus is');
    key(a);
    assert.deepEqual([sorts(), offers()], [none, []]);
    unwritten(a);
  });
  await t.test('a deleted view', async (t) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    a.tab('By score').click();
    menu(a, 'title', 'Sort ascending');
    a.tab('All').click();
    a.gone(V.sorted);
    key(a);
    assert.deepEqual([chips(a), offers()], [TWO, []], 'its change is passed over');
    cut(a, 'Score > 2');
    a.tab('Open').click();
    a.gone(V.table);
    key(a);
    assert.deepEqual([steps(a), offers()], [['undo'], []]);
  });
});

test('a reader has the undo keys for the own filter and sort', async (t) => {
  for (const more of [{ access: 'public' }, { readOnly: 'disk_quota' }]) {
    const a = await open(t, { ...both([TODO, HIGH]), ...more });
    assert.equal(key(a).defaultPrevented, false, 'the browser can use the key');
    cut(a, 'Score > 2');
    assert.equal(redo(a).defaultPrevented, false);
    assert.equal(key(a).defaultPrevented, true);
    assert.deepEqual(chips(a), TWO);
    assert.equal(redo(a).defaultPrevented, true);
    assert.equal(chips(a)[1], 'Add filter');
    unwritten(a);
  }
});

// ---- Where it is kept ----

test('a personal filter lives in the storage of the tab', async (t) => {
  const storage = new Storage();
  const a = await open(t, { ...both([TODO, HIGH]), storage, hash: address() });
  const before = location.hash;
  cut(a, 'Score > 2');
  menu(a, 'title', 'Sort descending');
  const mine = chips(a);
  assert.equal(location.hash, before, 'and not in the address');
  assert.deepEqual([...storage.items.keys()], ['flats-notebook-own-views-1']);
  await visit(address(null, 'b'));
  await visit(address());
  a.all();
  assert.deepEqual(chips(a), mine, 'after another page');
  a.reconnect();
  a.all();
  assert.deepEqual(chips(a), mine, 'after a new connection');

  const b = await open(t, { ...both([HIGH]), storage });
  assert.deepEqual(chips(b), mine, 'after a reload');
  says(b, `${BOTH} ${SINCE}`, 'which others have used for a change');
  b.reconnect();
  assert.equal(key(b).defaultPrevented, true);
  assert.deepEqual(steps(b), ['undo'], 'the undo keys do not go back before a reload');
  b.button('Reset', b.db()).click();
  assert.deepEqual(chips(b).slice(0, 2), ['Score > 2', 'Add filter']);

  const c = await open(t, { ...both([TODO, HIGH]), storage });
  assert.deepEqual(chips(c), TWO, 'nothing is left of it');
  const d = await open(t, both([TODO, HIGH]));
  assert.deepEqual(chips(d), TWO, 'another tab has a storage of its own');
});

test('a browser that refuses the storage keeps the personal parts until a reload', async (t) => {
  const refuses = { getItem() { throw new Error('refused'); }, setItem() { throw new Error('full'); } };
  for (const storage of [null, refuses]) {
    const a = await open(t, { ...both([TODO, HIGH]), storage });
    cut(a, 'Score > 2');
    says(a, FILTER);
    await visit(address(null, 'b'));
    await visit(address());
    a.all();
    says(a, FILTER);
    const b = await open(t, { ...both([TODO, HIGH]), storage });
    assert.deepEqual(chips(b), TWO);
  }
});

test('an entry that cannot be read is ignored', async (t) => {
  const part = { now: [HIGH], from: [], types: { [P.number]: 'number' } };
  const entry = (parts) => JSON.stringify([[V.table, parts]]);
  await each(t, [
    ['no JSON', 'x'],
    ['another form', '{}'],
    ['a number', '3'],
    ['no parts', JSON.stringify([[V.table]])],
    ['another part', entry({ filter: part, width: part })],
    ['no list', entry({ filter: { ...part, now: 3 } })],
    ['no property', entry({ filter: { ...part, now: [{ op: '>' }] } })],
    ['no operator', entry({ filter: { ...part, now: [{ property: P.number }] } })],
    ['no types', entry({ filter: { now: [HIGH], from: [] } })],
    ['nothing of before', entry({ filter: { now: [HIGH], types: {} } })],
    ['one that can be read', entry({ filter: part }), ['Score > 2', 'Add filter', 'Sort']],
  ], async (t, text, want = TWO) => {
    const storage = new Storage();
    storage.setItem('flats-notebook-own-views-1', text);
    const a = await open(t, { ...both([TODO, HIGH]), storage });
    assert.deepEqual(chips(a), want);
  });
});

// ---- Rows and views that a person makes ----

test('a new row takes its values from the filter that the person sees', async (t) => {
  const cells = (o) => o.cells.map((c) => [keyOf(P, c.property.id), plain(c.value)]);
  await each(t, [
    ['the shared one', (a) => {}, [['select', O.todo]], V.table],
    ['with a sort of the own', (a) => menu(a, 'title', 'Sort ascending'), [['select', O.todo]], V.table],
    ['none', (a) => cut(a, 'Status is Todo'), [], undefined],
    ['another one, with the title', (a) => {
      cut(a, 'Status is Todo');
      inBar(a, 'Add filter').click();
      choose(a, 'Property', P.title);
      choose(a, 'Condition', 'is');
      a.press(a.type(null, 'Plan', bound(a, 0)), 'Enter');
    }, [['title', 'Plan']], undefined],
    ['conditions that contradict each other', (a) => {
      inBar(a, 'Add filter').click();
      choose(a, 'Property', P.select);
      choose(a, 'Condition', 'is none of');
      mark(a, 'Todo');
      apply(a);
    }, [], undefined],
  ], async (t, act, want, named) => {
    const a = await open(t, filtered(TODO));
    act(a);
    unwritten(a);
    a.button('New row', a.db()).click();
    const [made] = a.ops();
    assert.deepEqual([made.op, cells(made), 'view' in made, made.view?.id], ['create_row', want, !!named, named]);
  });
});

test('a new view and a copy have the shared filter and sort', async (t) => {
  await each(t, [
    ['Duplicate', (a) => { a.tab('All').click(); a.button('Duplicate', pop(a)).click(); }, [TODO, HIGH]],
    ['a new one', (a) => { a.button('Add view', a.db()).click(); a.button('Table', pop(a)).click(); }, []],
  ], async (t, act, want) => {
    const a = await open(t, both([TODO, HIGH]));
    cut(a, 'Score > 2');
    menu(a, 'title', 'Sort ascending');
    act(a);
    const made = a.ops().at(-1);
    assert.deepEqual([made.op, filterOf(made.definition), made.definition.sort], ['create_view', want, []]);
  });
});

test('another change of the view keeps the shared filter and sort', async (t) => {
  const a = await open(t, both([TODO, HIGH]));
  cut(a, 'Score > 2');
  menu(a, 'title', 'Sort ascending');
  menu(a, 'url', 'Hide in this view');
  assert.deepEqual([written(a), sortOf(writes(a)[0])], [[TODO, HIGH], []]);
  says(a, BOTH);
});

// ---- Notes and the phone ----

test('the notes say whose filter and sort it is', async (t) => {
  const a = await open(t, both([TODO, HIGH], by(['title'])));
  const note = () => a.db().querySelector('.db-sorted').textContent;
  const row = () => a.db().querySelector('.hidden-by-filter .note').textContent;
  a.press(a.cell('one', 'number'), 'Enter');
  a.press(a.type(null, '1', a.cellInput('one', 'number')), 'Enter');
  assert.match(note(), /this view’s sort/);
  assert.match(row(), /this view’s filter/);
  menu(a, 'title', 'Sort descending');
  assert.match(note(), /your sort/);
  assert.match(row(), /this view’s filter/);
  cut(a, 'Status is Todo');
  assert.match(row(), /your filter/);
  cut(a, 'Score > 2');
  assert.equal(a.db().querySelector('.hidden-by-filter'), null, 'the own one has no such condition');
  a.button('Reset', a.db()).click();
  assert.match(note(), /this view’s sort/);

  a.tab('Board').click();
  inBar(a, 'Sort').click();
  apply(a);
  a.press(a.card('one'), 'ArrowDown', { altKey: true });
  assert.match(a.db().textContent, /Cards follow your sort, so reordering is off here\./);
});

test('an own filter relative to today follows the day', async (t) => {
  const rows = [['one', '2026-07-05'], ['two', '2026-07-06']].map(([name, date]) => row(name, { title: name, date }));
  const a = await open(t, { rows, now: '2026-07-05T23:59:30' });
  inBar(a, 'Add filter').click();
  choose(a, 'Property', P.date);
  choose(a, 'Condition', 'is relative to today');
  apply(a);
  assert.deepEqual([chips(a)[0], shown(a)], ['Due is today', ['one']]);
  task(() => t.mock.timers.tick(60_000));
  assert.deepEqual(shown(a), ['two']);
});

test('a sort form that is open while its key goes changes nothing', async (t) => {
  await each(t, [
    ['from the sort', 'title', 'Name ↑', (a) => theirs(a, { sort: [] })],
    ['with its property', 'number', 'Score ↑', (a) => a.delta([{ deleted: { id: P.number, inc: '5' } }, view('table', { sort: [] }, { ver: '20' })])],
  ], async (t, k, label, act) => {
    const a = await open(t, both([], by([k])));
    inBar(a, label).click();
    act(a);
    press(a, 'Remove sort');
    assert.equal(pop(a), null);
    says(a, '');
    assert.deepEqual(offers(), []);
  });
});

test('the line stays in sight at phone width and takes no room without a text', async (t) => {
  const a = await open(t, { ...both([TODO, HIGH]), width: 400 });
  const line = a.db().querySelector('.db-own');
  assert.equal(line.querySelector('button'), null);
  assert.equal(line.firstChild.getAttribute('role'), 'status');
  a.db().querySelector('.chip-fold').click();
  cut(a, 'Score > 2');
  a.db().querySelector('.chip-fold').click();
  assert.equal(line.closest('.chips'), null);
  says(a, FILTER);
  a.button('Reset', a.db()).focus();
  a.button('Reset', a.db()).click();
  a.focused(a.db().querySelector('.chip-fold'));
});
