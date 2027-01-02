// The quick search of a database: what a text finds, what counts while a
// syllable is composed, the count, and the rows that stay in sight.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, openBoth, view, row, property, option, keyOf, address, settled, DB, O, P, R, V, ROWS } from './rows.mjs';
import { block, bid } from './page.mjs';
import { fire } from './dom.mjs';
import { answer, normalizeRows, normalizeSchema, normalizeView, searcher } from '../query-worker.js';
import { each, on, any, TODO, HIGH, filtered, unwritten, chips, inBar, cross, pop, choose, mark, bound, apply, menu, share, theirs, offers, press } from './filters.mjs';

const field = (a, db = a.db()) => db.querySelector('.db-find');
const count = (a) => a.db().querySelector('.db-search .note').textContent;
const seek = (a, text, el = field(a)) => { el.focus(); el.value = text; fire(el, 'input'); };
const shown = (a) => a.db().querySelectorAll('tr[data-row]').map((tr) => keyOf(R, tr.dataset.row));
const cards = (a) => a.db().querySelectorAll('.card').map((c) => keyOf(R, c.dataset.row));
const notes = (a, name) => a.cell(name).querySelectorAll('.note').map((n) => n.textContent);
const total = (a) => a.db().querySelector('.db-count').textContent;
const visit = async (hash) => { location.hash = hash; await settled(); };
const MISS = 'Does not match your search.';

// ---- What a text finds ----

const schemaOf = (format = 'plain') => normalizeSchema({
  database: { id: DB, inc: '5' },
  properties: Object.keys(P).map((k) => ({
    ...property(k, k === 'number' ? { format } : {}),
    options: ({ select: [['todo', 'Todo'], ['doing', 'ÉTAT doing']], multi: [['red', 'Red'], ['blue', 'Blue sky']] }[k] ?? []).map(([ref, name]) => ({ ref: { id: O[ref], inc: '5' }, name, color: 'gray' })),
  })),
});
const find = (text, cells, { hidden = [], format } = {}) => searcher(schemaOf(format), {
  text, shown: Object.keys(P).filter((k) => !hidden.includes(k)).map((k) => P[k]), hidden: hidden.map((k) => P[k]),
})({ cells: Object.fromEntries(Object.entries(cells).map(([k, v]) => [P[k], v])) });

test('a text is looked for in what a row shows', async (t) => {
  await each(t, [
    ['the title', 'lan', { title: 'Plan' }, true],
    ['a text', 'note', { text: 'First note' }, true],
    ['over a line break', 'a\nb', { text: 'a\nb' }, true],
    ['a URL', 'one.test', { url: 'https://one.test/' }, true],
    ['a day', '2026-12', { date: '2026-12-31' }, true],
    ['a time', '08:30', { date: '2026-12-31T08:30:00' }, true],
    ['an option', 'tod', { select: O.todo }, true],
    ['one of several options', 'sky', { multi: [O.red, O.blue] }, true],
    ['another option', 'sky', { multi: [O.red] }, false],
    ['the id of an option', 'o_todo', { select: O.todo }, false],
    ['letter case', 'PLAN', { title: 'plan' }, true],
    ['letter case of an option', 'état', { select: O.doing }, true],
    ['the folding of the filters', 'οδοσ', { title: 'ΟΔΌΣ ΟΔΟΣ' }, true],
    ['no accent is left out', 'etat', { select: O.doing }, false],
    ['a checkbox', 'checked', { checkbox: true }, false],
    ['its value', 'true', { checkbox: true }, false],
    ['nothing', 'x', {}, false],
    ['empty values', 'null', { title: null, text: null, number: null, select: null, multi: [], date: null, url: null }, false],
    ['a syllable', '하나', { title: '그것 하나' }, true],
    ['a letter of a syllable', 'ㅎ', { title: '하나' }, false],
    ['another syllable with the same letters', '일', { title: '이름' }, false],
  ], (t, text, cells, want) => assert.deepEqual(find(text, cells), want ? [] : null));
});

test('a number is found as it is shown, and without its commas', async (t) => {
  await each(t, [
    ['plain', 'plain', '1234.5', ['1234', '234.5', '.5'], ['1,234']],
    ['with commas', 'comma', '1234567', ['1,234', '1234567', '4567', '34,5'], ['12345,67', '1234.']],
    ['a percentage', 'percent', '0.125', ['12.5%', '12.5', '%'], ['0.125']],
    ['negative', 'comma', '-1234', ['-1', '-1,2', '1234'], ['+1']],
  ], (t, format, number, found, not) => {
    for (const text of found) assert.deepEqual(find(text, { number }, { format }), [], text);
    for (const text of not) assert.equal(find(text, { number }, { format }), null, text);
  });
});

test('a row that matches only in hidden properties names them', () => {
  const cells = { title: 'Plan', text: 'red plan', multi: [O.red] };
  const hidden = ['text', 'multi'];
  assert.deepEqual(find('red', cells, { hidden }), [P.text, P.multi]);
  assert.deepEqual(find('plan', cells, { hidden }), [], 'the title matches too');
  assert.equal(find('blue', cells, { hidden }), null);
});

test('a search applies after the filter and keeps the order', () => {
  const schema = schemaOf();
  const rows = normalizeRows(ROWS);
  const ask = (over, search, keep = []) => {
    const { order, found } = answer({ schema, view: normalizeView(view('table', over)).def, rows, keep, search });
    return [order.map((id) => keyOf(R, id)), [...found].map(([id, at]) => [keyOf(R, id), at])];
  };
  const all = (text, more) => ({ text, shown: Object.values(P), hidden: [], keep: [], ...more });
  const sort = [{ property: P.number, direction: 'desc' }];
  assert.deepEqual(ask({ sort }, all('t')), [['two', 'three', 'one'], []]);
  assert.deepEqual(ask({ sort, filter: [TODO] }, all('t')), [['three', 'one'], []]);
  assert.deepEqual(ask({ filter: [TODO] }, all('two')), [[], []]);
  assert.deepEqual(ask({ filter: [TODO] }, null), [['one', 'three'], []]);
  assert.deepEqual(ask({ filter: [TODO] }, all('three', { keep: [R.two] }), [R.two, R.four]), [['two', 'three'], [['two', null]]], 'kept for the filter and for the search');
  assert.deepEqual(ask({}, all('three', { keep: [R.three, R.four] })), [['three', 'four'], [['four', null]]], 'one that matches is as any other');
});

// ---- The field ----

test('the field narrows the rows for everyone who sees the page', async (t) => {
  for (const more of [{}, { access: 'public' }, { readOnly: 'disk_quota' }]) {
    const a = await open(t, more);
    assert.equal(field(a).closest('[role=search]').contains(field(a)), true);
    assert.equal(field(a).getAttribute('aria-label'), 'Search this database');
    assert.deepEqual([count(a), total(a)], ['', '4 rows']);
    seek(a, ' o ');
    assert.deepEqual(shown(a), ['one', 'two', 'three', 'four']);
    assert.equal(count(a), '4 of 4');
    seek(a, 'one');
    assert.deepEqual([shown(a), count(a), total(a)], [['one'], '1 of 4', '1 of 4 rows']);
    seek(a, 'nowhere');
    assert.deepEqual([shown(a), count(a)], [[], '0 of 4']);
    seek(a, '   ');
    assert.deepEqual([shown(a).length, count(a), total(a)], [4, '', '4 rows']);
    a.focused(field(a));
    assert.equal(location.hash.includes('one'), false);
    unwritten(a);
  }
});

test('the count is what matches the filter and the search', async (t) => {
  const a = await open(t, filtered(TODO));
  assert.equal(total(a), '2 of 4 rows');
  seek(a, 'three');
  assert.deepEqual([shown(a), count(a), total(a)], [['three'], '1 of 4', '1 of 4 rows']);
  cross(a, 'Status is Todo').click();
  seek(a, 't');
  assert.deepEqual([shown(a), count(a)], [['one', 'two', 'three'], '3 of 4']);
  assert.equal(a.db().querySelector('.db-search .note').getAttribute('role'), 'status');
});

test('the count is empty while rows load', async (t) => {
  const a = await open(t, { load: false });
  a.welcome();
  a.tree();
  a.page();
  a.schema();
  seek(a, 'o');
  assert.deepEqual([count(a), total(a)], ['', '']);
  a.rows();
  assert.equal(count(a), '4 of 4');
});

test('a composed syllable counts, and a single letter on the way to one does not', async (t) => {
  const rows = ['하나', '과일', '검토 중', '김철', '이름', 'ㅋㅋ'].map((title, i) => row(`r_k${'abcdef'[i]}${'q'.repeat(23)}a`, { title }));
  const names = (a) => a.db().querySelectorAll('tr[data-row]').map((tr) => tr.querySelector('td[data-prop]').firstChild.textContent);
  const every = ['하나', '과일', '검토 중', '김철', '이름', 'ㅋㅋ'];
  const compose = async (t) => {
    const a = await open(t, { rows });
    const el = field(a);
    el.focus();
    fire(el, 'compositionstart');
    return { a, step: (text) => { el.value = text; fire(el, 'input', { isComposing: true }); return names(a); }, end: () => { fire(el, 'compositionend'); return names(a); } };
  };
  await each(t, [
    ['하나', [['ㅎ', every], ['하', ['하나']], ['한', []], ['하나', ['하나']]], ['하나']],
    ['과일', [['ㄱ', every], ['고', []], ['과', ['과일']], ['괄', []], ['과이', []], ['과일', ['과일']]], ['과일']],
    ['검토 중', [['검ㅌ', ['검토 중']], ['검토', ['검토 중']], ['검토 ㅈ', ['검토 중']], ['검토 주', []], ['검토 중', ['검토 중']]], ['검토 중']],
    ['김철수', [['김처', []], ['김철', ['김철']], ['김철ㅅ', ['김철']], ['김철수', []]], []],
    ['일', [['ㅇ', every], ['이', ['이름']], ['일', ['과일']]], ['과일']],
    ['ㅋㅋ', [['ㅋ', every], ['ㅋㅋ', ['ㅋㅋ']]], ['ㅋㅋ']],
    ['ㅌ', [['ㅌ', every]], []],
  ], async (t, steps, last) => {
    const { step, end } = await compose(t);
    for (const [text, want] of steps) assert.deepEqual(step(text), want, text);
    assert.deepEqual(end(), last, 'at the end');
  });
  const a = await open(t, { rows });
  seek(a, 'ㅎ');
  assert.deepEqual(names(a), [], 'a letter that nobody composes counts');
});

test('Esc clears the field, but not during a composition', async (t) => {
  const a = await open(t);
  seek(a, 'one');
  for (const props of [{ isComposing: true }, { keyCode: 229 }]) {
    assert.equal(a.press(field(a), 'Escape', props).defaultPrevented, true, 'or Chrome clears it');
    assert.deepEqual([field(a).value, count(a)], ['one', '1 of 4']);
  }
  assert.equal(a.press(field(a), 'Escape').defaultPrevented, true);
  assert.deepEqual([field(a).value, shown(a).length, count(a)], ['', 4, '']);
  a.focused(field(a));
  assert.equal(a.press(field(a), 'Escape').defaultPrevented, false, 'there is nothing to clear');
});

test('the field is not touched while others edit', async (t) => {
  const a = await open(t);
  const el = field(a);
  seek(a, 't');
  el.setSelectionRange?.(1, 1);
  a.delta([row('two', { title: 'Renamed', number: '9' }, { inc: '5', ver: '20' }), view('table', { name: 'Other', filter: [HIGH] }, { ver: '20' })]);
  assert.equal(field(a), el);
  a.focused(el);
  assert.equal(el.value, 't');
  assert.deepEqual([shown(a), count(a)], [['one', 'three'], '2 of 4']);
});

test('the text stays with the database on this page', async (t) => {
  const a = await openBoth(t);
  const other = field(a, a.db2());
  seek(a, 'three');
  assert.equal(other.value, '');
  a.tab('By score').click();
  assert.deepEqual([field(a).value, shown(a), count(a)], ['three', ['three'], '1 of 4'], 'another view keeps it');
  a.tab('Board').click();
  assert.deepEqual([field(a).value, cards(a)], ['three', ['three']]);
  a.reconnect();
  a.all();
  assert.deepEqual([field(a).value, cards(a)], ['three', ['three']], 'after a new connection');
  a.delta([{ deleted: { id: bid('db'), inc: '5' } }]);
  a.delta([block('db', 'a', { kind: 'database', database: DB }, { position: 'C', inc: '30' })]);
  assert.deepEqual([field(a).value, cards(a), count(a)], ['three', ['three'], '1 of 4'], 'and when the database comes back');
  await visit(address(null, 'b'));
  await visit(address());
  a.all();
  assert.equal(field(a).value, '', 'another page forgets it');
  assert.deepEqual([...a.storage.items], [], 'and it is never stored');
  unwritten(a);
});

test('a text is looked for again when the view or a value changes', async (t) => {
  const a = await open(t);
  seek(a, 'todo');
  assert.deepEqual(shown(a), ['one', 'three']);
  a.delta([option('select', 'Later', { ref: O.todo, ver: '20' })]);
  assert.deepEqual([shown(a), count(a)], [[], '0 of 4']);
  seek(a, 'later');
  assert.deepEqual(shown(a), ['one', 'three']);
  a.delta([property('number', { format: 'percent' })]);
  seek(a, '300%');
  assert.deepEqual(shown(a), ['one']);
});

// ---- Hidden properties ----

test('a row found in a hidden property says so', async (t) => {
  const a = await open(t);
  seek(a, 'first');
  assert.deepEqual([shown(a), notes(a, 'one')], [['one'], ['Found in Notes']]);
  assert.equal(a.cell('one').closest('tr').classList.contains('hidden-by-filter'), false, 'it counts');
  seek(a, 're');
  assert.deepEqual([shown(a), notes(a, 'one'), notes(a, 'three')], [['one', 'three'], ['Found in Tags'], []]);
  a.delta([property('text', { name: 'Remarks' }), row('one', { title: 'One', text: 'more', select: O.todo, multi: [O.red] }, { inc: '5', ver: '20' })]);
  assert.deepEqual(notes(a, 'one'), ['Found in Remarks, Tags']);
  a.tab('Board').click();
  seek(a, 'more');
  assert.equal(a.card('one').querySelector('.note').textContent, 'Found in Remarks');
  seek(a, 'todo');
  assert.deepEqual([cards(a), a.card('one').querySelector('.note')], [['one', 'three'], null], 'a board shows what it groups by');
});

test('a visitor searches only what the view shows', async (t) => {
  const a = await open(t, { access: 'public' });
  for (const [text, want] of [['first', []], ['red', []], ['one.test', ['one']], ['doing', ['two']]]) {
    seek(a, text);
    assert.deepEqual([shown(a), count(a)], [want, `${want.length} of 4`], text);
  }
  a.tab('Board').click();
  seek(a, '2026');
  assert.deepEqual(cards(a), []);
  seek(a, 'todo');
  assert.deepEqual(cards(a), ['one', 'three']);
  a.delta([view('table', { display: { layout: 'table', visible: [P.select], widths: [] } }, { ver: '20' })]);
  a.tab('All').click();
  seek(a, 'one');
  assert.deepEqual(shown(a), ['one'], 'the title counts, also if the view does not name it');
});

test('a visitor chooses only among what the view shows', async (t) => {
  const HIDDEN = on('text', 'contains', 'note');
  const names = (a, label) => pop(a).querySelectorAll('select').find((s) => s.getAttribute('aria-label') === label).children.map((o) => o.textContent);
  const SHOWN = ['Name', 'Score', 'Status', 'Due', 'Site'];
  const a = await open(t, { access: 'public', items: [view('table', { filter: [HIDDEN, TODO], sort: [{ property: P.text, direction: 'asc' }] })] });
  assert.deepEqual(chips(a), ['Notes ↑', 'Notes contains note', 'Status is Todo', 'Clear all', 'Add filter', 'Add sort']);
  assert.deepEqual(shown(a), ['one']);
  for (const [open, label] of [['Add filter', 'Property'], ['Add sort', 'Sort by']]) {
    inBar(a, open).click();
    assert.deepEqual(names(a, label), SHOWN);
    a.press(a.active(), 'Escape');
  }
  const [sort, filter] = a.db().querySelectorAll('.chip.pair');
  for (const chip of [sort, filter]) assert.deepEqual(chip.querySelectorAll('button').map((b) => b.textContent), ['×'], 'only to take away');
  cross(a, 'Notes contains note').click();
  assert.deepEqual(shown(a), ['one', 'three']);
  a.button('Remove sort by Notes', a.db()).click();
  assert.deepEqual(chips(a), ['Status is Todo', 'Add filter', 'Sort']);
  theirs(a, { filter: [TODO], display: { layout: 'table', visible: [P.title], widths: [] } });
  assert.deepEqual(a.db().querySelector('.chip.pair').querySelectorAll('button').length, 1, 'one of the own that the owner has hidden');
  a.tab('Board').click();
  inBar(a, 'Add filter').click();
  assert.deepEqual(names(a, 'Property'), ['Name', 'Score', 'Status', 'Site'], 'and what groups the cards');
  unwritten(a);

  const [MORE, MIXED] = [on('text', 'is not empty'), any(TODO, on('text', 'contains', 'note'))];
  const c = await open(t, { access: 'public', items: [view('table', { filter: [HIDDEN, MORE, MIXED], sort: [{ property: P.title, direction: 'asc' }] })] });
  assert.equal(c.db().querySelectorAll('.chip.pair button').length, 3, 'also in a group with one that the view shows');
  cross(c, 'Notes contains note').focus();
  cross(c, 'Notes contains note').click();
  c.focused(cross(c, 'Notes is not empty'));
  inBar(c, 'Add sort').click();
  assert.equal(pop(c).querySelector('select').value, P.number, 'the next one that the view shows');
  const b = await open(t, { items: [view('table', { filter: [HIDDEN] })] });
  assert.ok(b.button('Filter Notes contains note. Edit', b.db()), 'someone who can edit has every property');
  inBar(b, 'Add filter').click();
  assert.equal(names(b, 'Property').length, 8);
});

test('a visitor names nothing that went out of sight while a form was open', async (t) => {
  const hide = (a, def = {}) => theirs(a, { ...def, display: { layout: 'table', visible: [P.title], widths: [] } });
  const said = 'This property was deleted or hidden. Nothing was changed.';
  await each(t, [
    ['a filter', (a) => { inBar(a, 'Add filter').click(); choose(a, 'Property', P.number); choose(a, 'Condition', '>'); hide(a); a.press(a.type(null, '2', bound(a, 0)), 'Enter'); }],
    ['a sort', (a) => { inBar(a, 'Sort').click(); choose(a, 'Sort by', P.number); hide(a); apply(a); }],
  ], async (t, act) => {
    const a = await open(t, { access: 'public' });
    act(a);
    assert.deepEqual([chips(a), shown(a).length, offers()], [['Add filter', 'Sort'], 4, [said]]);
    assert.equal(pop(a), null);
  });
  // The same with a form of what the view already has.
  const SCORE = on('number', '>', '2');
  const sort = [{ property: P.title, direction: 'asc' }, { property: P.number, direction: 'asc' }];
  await each(t, [
    ['a filter chip', { filter: [SCORE] }, 'Filter Score > 2. Edit', (a) => a.press(a.type(null, '4', bound(a, 0)), 'Enter')],
    ['a second part', { filter: [SCORE] }, 'Filter Score > 2. Edit', (a) => { press(a, 'Or…'); choose(a, 'Property', P.title, 1); a.press(a.type(null, 'one', bound(a, 1)), 'Enter'); }],
    ['a sort chip', { sort }, 'Sorted by Score, ascending. Edit', (a) => { choose(a, 'Direction', 'desc'); apply(a); }],
    ['the place of a sort', { sort }, 'Sorted by Score, ascending. Edit', (a) => press(a, 'Move up'), true],
    ['a sort from a heading', { sort }, null, (a) => press(a, 'Sort descending')],
    ['a filter from a heading', { sort }, null, (a) => press(a, 'Filter by this property')],
  ], async (t, def, chip, act, stays = false) => {
    const a = await open(t, { access: 'public', items: [view('table', def)] });
    const before = shown(a);
    if (chip) a.button(chip, a.db()).click();
    else menu(a, 'number');
    hide(a, def);
    act(a);
    assert.deepEqual([shown(a), offers(), a.db().querySelector('.db-own').textContent, pop(a) !== null], [before, [said], '', stays]);
  });
  const a = await open(t);
  inBar(a, 'Add filter').click();
  choose(a, 'Property', P.number);
  choose(a, 'Condition', '>');
  hide(a);
  a.press(a.type(null, '2', bound(a, 0)), 'Enter');
  assert.equal(chips(a)[0], 'Score > 2', 'someone who can edit has every property');
});

// ---- Rows that stay ----

const rename = (a, name, title) => { a.press(a.cell(name), 'Enter'); a.press(a.type(null, title, a.cellInput(name, 'title')), 'Enter'); };

test('a row that this person edits stays until the text changes', async (t) => {
  const a = await open(t);
  seek(a, 'three');
  rename(a, 'three', 'Four and a half');
  assert.deepEqual([shown(a), notes(a, 'three'), count(a), total(a)], [['three'], [MISS], '0 of 4', '0 of 4 rows']);
  a.delta([row('three', { title: 'Four and a half', number: '5', select: O.todo }, { inc: '5', ver: '15' })]);
  a.ack();
  assert.deepEqual([shown(a), notes(a, 'three')], [['three'], [MISS]]);
  seek(a, 'three ');
  assert.deepEqual([shown(a), notes(a, 'three')], [['three'], [MISS]], 'a space at the end is no other text');
  seek(a, 'half');
  assert.deepEqual([shown(a), notes(a, 'three'), count(a)], [['three'], [], '1 of 4']);
  seek(a, 'one');
  assert.deepEqual(shown(a), ['one']);
  seek(a, '');
  assert.deepEqual([shown(a).length, notes(a, 'three')], [4, []]);
  a.delta([row('one', { title: 'Other' }, { inc: '5', ver: '20' })]);
  seek(a, 'other');
  a.delta([row('one', { title: 'One' }, { inc: '5', ver: '21' })]);
  assert.deepEqual(shown(a), [], 'an edit of someone else keeps nothing');
});

test('a new row stays too, and gets no value from the text', async (t) => {
  const a = await open(t);
  seek(a, 'three');
  a.button('New row', a.db()).click();
  const [made] = a.ops();
  assert.deepEqual(made.cells, []);
  assert.equal(shown(a).length, 2);
  assert.equal(count(a), '1 of 5');
  assert.deepEqual(a.db().querySelector(`tr[data-row="${made.proposed_id}"]`).querySelectorAll('.note').map((n) => n.textContent), [MISS]);
  seek(a, 'thre');
  assert.deepEqual(shown(a), ['three']);
});

test('a row kept for the filter and one kept for the search are two things', async (t) => {
  const a = await open(t, filtered(HIGH));
  a.press(a.cell('two', 'number'), 'Enter');
  a.press(a.type(null, '1', a.cellInput('two', 'number')), 'Enter');
  const FILTER = 'Hidden by this view’s filter. It stays here until you leave the view.';
  assert.deepEqual([shown(a), notes(a, 'two'), total(a)], [['one', 'two', 'three'], [FILTER], '2 of 4 rows']);
  seek(a, 'three');
  assert.deepEqual(shown(a), ['three'], 'the search hides it');
  seek(a, 'two');
  assert.deepEqual([shown(a), notes(a, 'two'), count(a)], [['two'], [FILTER], '0 of 4']);
  rename(a, 'two', 'Zwei');
  assert.deepEqual(notes(a, 'two'), [FILTER, MISS]);
  seek(a, '');
  assert.deepEqual([shown(a), notes(a, 'two')], [['one', 'two', 'three'], [FILTER]], 'and without a text it is there again');
});

// ---- Groups, boards and the row panel ----

test('groups and columns count what matches', async (t) => {
  const display = { layout: 'table', visible: [P.title, P.number], widths: [], group_by: P.select, show_empty: true };
  const a = await open(t, { items: [view('table', { display })] });
  const groups = () => a.db().querySelectorAll('tr.group .count').map((c) => c.textContent);
  assert.deepEqual(groups(), ['2', '1', '1']);
  seek(a, 'three');
  assert.deepEqual([groups(), count(a)], [['1', '0', '0'], '1 of 4']);
  rename(a, 'three', 'Drei');
  assert.deepEqual([groups(), shown(a)], [['0', '0', '0'], ['three']]);
  a.ack();
  seek(a, '');
  a.tab('Board').click();
  const columns = () => a.db().querySelectorAll('.col .count').map((c) => c.textContent);
  assert.deepEqual(columns(), ['2', '1', '1']);
  seek(a, 'one');
  assert.deepEqual([columns(), cards(a), count(a)], [['1', '0', '0'], ['one'], '1 of 4']);
  assert.match(a.db().querySelector('.col').getAttribute('aria-label'), /1 card$/);
  seek(a, 'todo');
  a.press(a.card('one'), 'ArrowRight', { altKey: true });
  assert.deepEqual([columns(), cards(a), a.card('one').querySelector('.note').textContent], [['1', '0', '0'], ['three', 'one'], MISS], 'a card that only stays does not count');
});

test('Previous and Next go through the rows that show', async (t) => {
  const a = await open(t);
  seek(a, 't');
  a.app.openRow(R.one);
  a.button('Next row').click();
  a.isOpen('two');
  a.button('Next row').click();
  a.isOpen('three');
  assert.equal(a.button('Next row').getAttribute('aria-disabled'), 'true', 'Four has no t');
});

test('a row is moved among the rows that show', async (t) => {
  const a = await open(t);
  seek(a, 't');
  assert.deepEqual(shown(a), ['one', 'two', 'three']);
  a.press(a.cell('three'), 'ArrowUp', { altKey: true });
  const [move] = a.ops();
  assert.deepEqual([move.op, move.rows.map((r) => keyOf(R, r.id)), keyOf(R, move.before.id)], ['move_rows', ['three'], 'two']);
});

test('a new text starts at the first row', async (t) => {
  const a = await open(t);
  const wrap = a.db().querySelector('.tablewrap');
  a.cell('three').focus();
  wrap.scrollTop = 300;
  seek(a, 't');
  assert.equal(wrap.scrollTop, 0);
  assert.equal(a.db().querySelector('td[tabindex="0"]').closest('tr').dataset.row, R.one);
  wrap.scrollTop = 200;
  a.delta([row('two', { title: 'Two t', number: '9' }, { inc: '5', ver: '20' })]);
  assert.equal(wrap.scrollTop, 200, 'an edit of someone else scrolls nothing');
});
