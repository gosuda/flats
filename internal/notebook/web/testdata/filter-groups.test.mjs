// Filters with parts of which one must hold, and filters relative to today: the
// form, what the host takes away from them, and the day that passes.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { open, view, property, row, keyOf, O, P, R, V } from './rows.mjs';
import { fire, task } from './dom.mjs';
import { bid } from './page.mjs';
import {
  each, on, any, all, TODO, HIGH, filtered, writes, plain, filterOf, saved, unwritten, chips, chip, cross, inBar, pop,
  field, choose, mark, bound, apply, press, said, wrong, offers, theirs, menu,
} from './filters.mjs';
import { dayOf } from '../query-worker.js';

const DOING = on('select', 'is', O.doing), RED = on('multi', 'contains', O.red), DONE = on('checkbox', 'is checked');
const LOW = on('number', '<', '2'), WEEK = on('date', 'is relative to today', 'this week');
const GROUP = any(TODO, all(DOING, HIGH));
const LABEL = 'Status is Todo or (Status is Doing and Score > 2)';
const EVERY = [
  any(on('select', 'is none of', [O.todo, O.doing]), all(on('multi', 'contains any of', [O.red, O.blue]), on('multi', 'contains all of', [O.red, O.blue]), WEEK)),
  on('number', 'is between', ['-1.5', '20']), on('date', 'is between', ['2026-12-01', '2026-12-31T10:00:00']),
  on('date', 'is relative to today', { past_days: 7 }), on('date', 'is relative to today', { next_days: 1 }),
  any(on('multi', 'contains none of', [O.red, O.blue]), DONE),
];

const conds = (a) => pop(a).querySelectorAll('.db-cond');
const parts = (a) => pop(a).querySelectorAll('.db-part').map((el) => [el.getAttribute('aria-label'), el.querySelectorAll('.db-cond').length]);
const joins = (a) => pop(a).querySelectorAll('.db-join').map((el) => el.textContent);
const and = (a, i) => pop(a).querySelectorAll('.db-part')[i].querySelectorAll('button').at(-1).click();
const take = (a, i) => { const x = conds(a)[i].querySelector('.db-move'); assert.equal(x.hidden, false); x.click(); };
const note = (a) => pop(a).querySelector('.note').textContent;
const shown = (a) => a.db().querySelectorAll('tr[data-row]').filter((tr) => !tr.classList.contains('hidden-by-filter')).map((tr) => keyOf(R, tr.dataset.row));
const edit = async (t, ...filter) => { const a = await open(t, filtered(...filter)); a.db().querySelector('.chip-edit').click(); return a; };

test('Or… adds a part and And… a condition, and Apply writes one group in one step', async (t) => {
  const a = await edit(t, TODO, HIGH);
  assert.deepEqual([parts(a), joins(a), conds(a)[0].querySelector('.db-move').hidden], [[], [], true], 'one condition has no more than before');
  assert.equal(note(a), 'All conditions must hold. Everyone sees this view’s filter.');
  press(a, 'Or…');
  assert.deepEqual([parts(a), joins(a)], [[['Part 1 of 2', 1], ['Part 2 of 2', 1]], ['or']]);
  assert.equal(note(a), 'One part must hold, and all other filters. Everyone sees this view’s filter.');
  a.focused(field(a, 'Property', 1), 'the new condition');
  choose(a, 'Property', P.select, 1);
  mark(a, 'Doing', true, 1);
  assert.equal(a.button('Remove the condition on Status', conds(a)[1]).hidden, false);
  and(a, 1);
  a.focused(field(a, 'Property', 2));
  assert.deepEqual([parts(a).at(-1), joins(a)], [['Part 2 of 2', 2], ['or', 'and']]);
  choose(a, 'Property', P.number, 2);
  choose(a, 'Condition', '>', 2);
  a.press(a.type('number', '2', bound(a, 0)), 'Enter');
  assert.deepEqual(saved(a), [GROUP, HIGH]);
  assert.deepEqual(chips(a).slice(0, 2), [LABEL, 'Score > 2']);
  assert.deepEqual([chip(a, LABEL).getAttribute('title'), chip(a, LABEL).getAttribute('aria-label')], [LABEL, `Filter ${LABEL}. Edit`]);
  a.focused(chip(a, LABEL));
  assert.deepEqual(shown(a), ['one', 'two', 'three'], 'a row that matches one part, and the other filter');
  theirs(a, { filter: [GROUP, HIGH] });
  a.ack();
  assert.deepEqual(offers(), []);
  cross(a, LABEL).click();
  assert.deepEqual(filterOf(writes(a)[1]), [HIGH]);
  a.ack();
  assert.deepEqual(offers(), [`Filter “${LABEL}” removed.`]);
  a.button('Undo', document.querySelector('.toast')).click();
  assert.equal(a.ops().at(-1).op, 'undo');
});

test('a new filter can start with several parts or conditions', async (t) => {
  await each(t, [
    ['two parts', (a) => press(a, 'Or…'), [HIGH, any(TODO, DONE)]],
    ['two conditions, which stand in the list', (a) => { press(a, 'Or…'); and(a, 0); take(a, 2); }, [HIGH, TODO, DONE]],
  ], async (t, more, expected) => {
    const a = await open(t, filtered(HIGH));
    inBar(a, 'Add filter').click();
    choose(a, 'Property', P.select);
    mark(a, 'Todo');
    more(a);
    choose(a, 'Property', P.checkbox, 1);
    apply(a);
    assert.deepEqual(saved(a), expected);
    a.focused(a.db().querySelectorAll('.chip-edit')[1], 'the first new filter');
  });
});

test('a condition of a group goes with its ×, and what is left is written in its simplest form', async (t) => {
  const three = any(TODO, all(HIGH, DONE), RED);
  await each(t, [
    // name, filter, conditions to take away, the property that gets the focus, parts left, written
    ['the first part', three, [0], P.number, [['Part 1 of 2', 2], ['Part 2 of 2', 1]], [any(all(HIGH, DONE), RED)]],
    ['a condition of a part', three, [1], P.checkbox, [['Part 1 of 3', 1], ['Part 2 of 3', 1], ['Part 3 of 3', 1]], [any(TODO, DONE, RED)]],
    ['the last one', three, [3], P.checkbox, [['Part 1 of 2', 1], ['Part 2 of 2', 2]], [any(TODO, all(HIGH, DONE))]],
    ['all but one part', GROUP, [0], P.select, [['Part 1 of 1', 2]], [DOING, HIGH]],
    ['all but one condition', GROUP, [1, 1], P.select, [], [TODO]],
  ], async (t, filter, gone, next, left, expected) => {
    const a = await open(t, filtered(on('text', 'is empty'), filter, LOW));
    a.db().querySelectorAll('.chip-edit')[1].click();
    for (const i of gone) take(a, i);
    assert.equal(a.active().getAttribute('aria-label'), 'Property');
    assert.equal(a.active().value, next);
    assert.deepEqual(parts(a), left);
    assert.ok(conds(a).every((c) => c.querySelector('.db-move').hidden === !left.length), 'only the last condition has no ×');
    unwritten(a);
    apply(a);
    assert.deepEqual(saved(a), [on('text', 'is empty'), ...expected, LOW], 'at its place');
    a.focused(a.db().querySelectorAll('.chip-edit')[1]);
  });
});

test('what is typed in other conditions stays when one comes or goes', async (t) => {
  const a = await edit(t, any(TODO, HIGH));
  a.type('number', '7', bound(a, 0));
  mark(a, 'Doing');
  press(a, 'Or…');
  take(a, 2);
  a.focused(field(a, 'Property', 1), 'the one before the last');
  apply(a);
  assert.deepEqual(saved(a), [any(on('select', 'is any of', [O.todo, O.doing]), on('number', '>', '7'))]);
});

test('a value that is wrong in any part stops Apply and gets the focus', async (t) => {
  const a = await edit(t, any(HIGH, all(DONE, on('number', 'is between', ['1', '5']))));
  a.type('number', '0', bound(a, 2));
  apply(a);
  assert.deepEqual(wrong(a), ['This number is below the first one.']);
  a.focused(bound(a, 2));
  a.type('number', 'x', bound(a, 0));
  apply(a);
  assert.equal(wrong(a).length, 2, 'each wrong value says so');
  a.focused(bound(a, 0), 'the first one');
  a.type('number', '2', bound(a, 0));
  apply(a);
  assert.deepEqual(wrong(a), ['This number is below the first one.'], 'what is right now says nothing');
  a.type('number', '5', bound(a, 2));
  apply(a);
  assert.equal(pop(a), null);
  unwritten(a);
});

test('Apply on a filter of any form without a change writes nothing', async (t) => {
  for (const filter of [...EVERY, GROUP, any(all(TODO, HIGH), all(DONE, on('select', 'is any of', [O.doing])))]) {
    const a = await edit(t, filter);
    apply(a);
    assert.equal(pop(a), null);
    unwritten(a);
  }
});

test('another change of the view keeps filters of every form', async (t) => {
  const a = await open(t, filtered(...EVERY));
  menu(a, 'number', 'Hide in this view');
  assert.deepEqual(saved(a), EVERY);
  assert.deepEqual(writes(a)[0].filter[0].any[0].value, [O.todo, O.doing].map((id) => ({ id, inc: '5' })), 'with the full reference of each option');
});

test('a group that someone changed or removed meanwhile is not written', async (t) => {
  const GONE = 'Someone changed or removed this filter. Nothing was saved.';
  await each(t, [
    ['removed', [HIGH]],
    ['one part changed', [any(TODO, all(DOING, LOW)), HIGH]],
    ['one part gone', [TODO, HIGH]],
    ['its parts in another order', [any(all(DOING, HIGH), TODO), HIGH]],
    ['an any made an all', [any(all(TODO, DOING), HIGH), HIGH]],
  ], async (t, filter) => {
    for (const act of [apply, (a) => press(a, 'Remove filter')]) {
      const a = await edit(t, GROUP, HIGH);
      theirs(a, { filter });
      act(a);
      unwritten(a);
      assert.equal(said(a), GONE);
    }
  });
  const a = await edit(t, any(TODO, on('multi', 'contains any of', [O.red, O.blue])));
  theirs(a, { filter: [HIGH, any(TODO, on('multi', 'contains any of', [O.blue, O.red]))] });
  press(a, 'Or…');
  choose(a, 'Property', P.checkbox, 2);
  apply(a);
  assert.deepEqual(saved(a), [HIGH, any(TODO, on('multi', 'contains any of', [O.red, O.blue]), DONE)], 'the same group at another place');
});

test('a group with a new property or option that is gone is not written', async (t) => {
  for (const change of [(a) => a.gone(O.doing), (a) => a.delta([property('number', { type: 'text', format: undefined })])]) {
    const a = await edit(t, TODO);
    press(a, 'Or…');
    choose(a, 'Property', P.number, 1);
    choose(a, 'Condition', 'is not empty', 1);
    and(a, 1);
    choose(a, 'Property', P.select, 2);
    mark(a, 'Doing', true, 1);
    change(a);
    apply(a);
    unwritten(a);
    assert.equal(said(a), 'This property or option was changed. Nothing was saved.');
  }
});

test('a filter that the host could keep only in part says so', async (t) => {
  const UNSAVED = 'The filter was not saved, because its property or option was deleted.';
  const PART = 'A part of the filter was not saved, because its property or option was deleted.';
  const DAY = on('date', 'is not empty');
  await each(t, [
    // name, the view that the host stored, what the person reads
    ['a part is gone', [HIGH, any(TODO, DONE), LOW], PART],
    ['one part is left', [HIGH, TODO, LOW], PART],
    ['one part is left, whose conditions stand in the list', [HIGH, DONE, DAY, LOW], PART],
    ['nothing is left', [HIGH, LOW], UNSAVED],
    ['the host changed something else', [any(TODO, all(DONE, DAY)), LOW], undefined],
    ['the whole filter went and another one too', [LOW], UNSAVED],
    ['a part is left and another filter went', [TODO, LOW], PART],
  ], async (t, filter, text) => {
    const a = await open(t, filtered(HIGH, TODO, LOW));
    chip(a, 'Status is Todo').click();
    press(a, 'Or…');
    choose(a, 'Property', P.checkbox, 1);
    and(a, 1);
    choose(a, 'Property', P.date, 2);
    choose(a, 'Condition', 'is not empty', 2);
    apply(a);
    assert.deepEqual(saved(a), [HIGH, any(TODO, all(DONE, DAY)), LOW]);
    a.delta([view('table', { filter }, { ver: '21' })]);
    a.ack('adjusted');
    assert.deepEqual(offers(), text ? [text] : []);
  });
  await t.test('one of two conditions that stand in the list is gone', async (t) => {
    const a = await edit(t, any(TODO, all(DONE, HIGH)));
    take(a, 0);
    apply(a);
    assert.deepEqual(saved(a), [DONE, HIGH]);
    a.delta([view('table', { filter: [HIGH] }, { ver: '21' })]);
    a.ack('adjusted');
    assert.deepEqual(offers(), [PART]);
  });
});

test('a view that this page writes before the host repaired it loses the same conditions', async (t) => {
  const cases = JSON.parse(readFileSync(new URL('../../testdata/filter_repairs.json', import.meta.url)));
  const names = { Name: P.title, Score: P.number, Status: P.select, Tags: P.multi, A: O.todo, B: O.doing, X: O.red, Y: O.blue };
  const named = (f) => {
    if (f.any || f.all) return Object.fromEntries(Object.entries(f).map(([kind, list]) => [kind, list.map(named)]));
    const optional = ['Status', 'Tags'].includes(f.property) && 'value' in f;
    return { ...f, property: names[f.property], ...(optional ? { value: Array.isArray(f.value) ? f.value.map((o) => names[o]) : names[f.value] } : {}) };
  };
  assert.ok(cases.length > 15);
  await each(t, cases.map((c) => [c.name, c]), async (t, { filter, gone, want }) => {
    const a = await open(t, filtered(...filter.map(named)));
    a.gone(names[gone]);
    menu(a, 'url', 'Hide in this view');
    assert.deepEqual(saved(a), want.map(named));
  });
});

test('the notice says what went from a filter and what stayed', async (t) => {
  const S = P.select;
  await each(t, [
    ['a list lost an option', [`filter-value:${S}`], 'a deleted option in the filter on Status'],
    ['a group lost a condition', [`filter-part:${S}`], 'the condition on Status in a filter with several conditions'],
    ['several, and one of them twice', [`filter-option:${S}`, `filter-value:${S}`, `filter-value:${S}`, `filter:${P.number}`],
      'the filter on Status, which named a deleted option, a deleted option in the filter on Status and the filter on Score'],
  ], async (t, removed, text) => {
    const a = await open(t);
    a.socket().recv({ t: 'view_adjustment', view: V.table, notice_seq: '31', removed });
    assert.equal(a.app.article.querySelector('.banner.info').textContent, `A schema change removed ${text} from this view.`);
  });
});

test('a row that the next answer takes away is not marked until then', async (t) => {
  const display = { layout: 'table', visible: [P.title, P.number], widths: [], group_by: P.select, show_empty: true };
  const a = await open(t, { items: [view('table', { display })] });
  a.queries.slow = true;
  theirs(a, { display, filter: [HIGH] });
  const fold = () => a.db().querySelector('tr.group .fold').click(); // draws the table
  fold();
  fold();
  assert.deepEqual(shown(a), ['one', 'three', 'two', 'four']);
  a.queries.answer();
  assert.deepEqual(shown(a), ['one', 'three', 'two']);
});

// ---- Days ----

test('a filter relative to today', async (t) => {
  const now = '2026-07-05T23:59:30'; // a Sunday, by the clock of this device
  const rows = [['one', '2026-07-05T08:00:00'], ['two', '2026-07-06'], ['three', '2026-06-29'], ['four', '2026-07-13']].map(([name, date]) => row(name, { title: name, date }));
  const start = (t, ...filter) => open(t, { ...filtered(...filter), rows, now });
  const wait = (ms) => task(() => t.mock.timers.tick(ms));

  await t.test('shows other rows on another day, without an edit', async () => {
    const a = await start(t, WEEK, on('date', 'is not empty'));
    assert.deepEqual([shown(a), chips(a)[0]], [['one', 'three'], 'Due is this week']);
    wait(60_000);
    assert.equal(dayOf(), '2026-07-06');
    assert.deepEqual(shown(a), ['two']);
    unwritten(a);
    a.queries.slow = true;
    wait(600_000);
    assert.deepEqual(a.queries.asked, [], 'the same day asks for nothing');
    for (const ref of Object.values(V)) a.gone(ref);
    wait(24 * 3600_000 * 7);
    assert.match(a.db().textContent, /This database has no views/);
  });

  await t.test('is not looked at any more when the table is gone', async () => {
    const a = await start(t, WEEK);
    const looks = () => document.listeners.get('visibilitychange')?.length ?? 0;
    const before = looks();
    a.delta([{ deleted: { id: bid('db'), inc: '5' } }]);
    assert.equal(a.app.databases.size, 0);
    assert.equal(looks(), before - 1);
  });

  await t.test('gives the rows of the day on which they were asked for', async () => {
    const a = await start(t);
    a.queries.slow = true;
    theirs(a, { filter: [WEEK] });
    wait(40_000);
    assert.equal(dayOf(), '2026-07-06');
    a.queries.answer();
    assert.deepEqual(shown(a), ['one', 'three']);
    wait(20_000);
    a.queries.answer();
    assert.deepEqual(shown(a), ['two']);
  });

  await t.test('looks when the person comes back to the page', async () => {
    const a = await start(t, WEEK);
    t.mock.timers.reset(); // no timer runs while the computer sleeps
    t.mock.timers.enable({ apis: ['Date'], now: new Date('2026-07-13T07:00:00') });
    assert.deepEqual(shown(a), ['one', 'three']);
    fire(document, 'visibilitychange');
    assert.deepEqual(shown(a), ['four']);
  });

  await t.test('is looked at only in the open view, also in a group', async () => {
    const a = await start(t, any(TODO, all(on('date', 'is relative to today', 'tomorrow'), on('date', 'is not empty'))));
    assert.deepEqual(shown(a), ['two']);
    a.tab('By score').click();
    a.queries.slow = true;
    wait(60_000);
    fire(document, 'visibilitychange');
    assert.deepEqual(a.queries.asked, []);
    a.queries.slow = false;
    a.tab('All').click();
    assert.deepEqual(shown(a), [], 'the rows of now');
    wait(24 * 3600_000 * 5);
    assert.deepEqual(shown(a), []);
    wait(24 * 3600_000);
    assert.deepEqual([dayOf(), shown(a)], ['2026-07-12', ['four']]);
  });

  await t.test('gives a new row the day of today, and the row stays when the day passes', async () => {
    const a = await start(t, on('date', 'is relative to today', 'today'));
    assert.deepEqual(shown(a), ['one']);
    a.button('New row', a.db()).click();
    const [made] = a.ops();
    const id = made.proposed_id;
    assert.deepEqual(made.cells.map((c) => [keyOf(P, c.property.id), plain(c.value)]), [['date', '2026-07-05']]);
    a.delta([row(id, { date: '2026-07-05' }, { ver: '20', position: 'W' })]);
    a.ack();
    assert.deepEqual(shown(a), ['one', id]);
    wait(60_000);
    assert.deepEqual(shown(a), ['two']);
    assert.ok(a.db().querySelector(`tr[data-row="${id}"]`).classList.contains('hidden-by-filter'), 'the row of this tab stays in sight');
    assert.match(a.db().textContent, /1 of 5 rows/);
  });
});

test('the values that a filter gives a new row', async (t) => {
  const day = (value) => on('date', 'is relative to today', value);
  const TODAY = { date: '2026-07-05' };
  await each(t, [
    ['today is in the period', [WEEK], TODAY],
    ['today is not in the period', [day('last week')], {}],
    ['past days', [day({ past_days: 1 })], TODAY],
    ['next days and a last day that is later', [day({ next_days: 3 }), on('date', 'on or before', '2026-07-05')], TODAY],
    ['another condition that today does not match', [WEEK, on('date', 'before', '2026-07-05')], {}],
    ['a day beside the period', [WEEK, on('date', 'is', '2026-07-01')], { date: '2026-07-01' }],
    ['a day outside the period', [on('date', 'is', '2026-01-01'), WEEK], { date: '2026-01-01' }],
    ['two periods without today in both', [WEEK, day('tomorrow')], {}],
    ['a condition on another property does not matter', [WEEK, on('number', 'is empty'), TODO], { ...TODAY, select: O.todo }],
    ['a group beside them', [any(DOING, WEEK), any(all(DONE, TODO), HIGH), DONE], { checkbox: true }],
    ['none of', [on('select', 'is none of', [O.todo])], {}],
    ['a list of one', [on('select', 'is any of', [O.todo])], {}],
    ['between', [on('number', 'is between', ['1', '1'])], {}],
    ['conditions that fit together', [on('date', 'is', '2026-01-05'), on('date', 'is between', ['2026-01-01', '2026-01-05']), TODO, on('select', 'is none of', [O.doing])], { date: '2026-01-05', select: O.todo }],
    ['none of what it is', [TODO, on('select', 'is none of', [O.todo]), DONE], { checkbox: true }],
    ['outside the range', [on('date', 'is', '2026-01-05'), on('date', 'is between', ['2026-02-01', '2026-02-02'])], {}],
    ['two values', [on('text', 'is', 'a'), on('text', 'is', 'b')], {}],
    ['a title, which the host gives', [on('title', 'is', 'a'), TODO], { select: O.todo }],
  ], async (t, filter, expected) => {
    const a = await open(t, { ...filtered(...filter), now: '2026-07-05T23:59:30' });
    a.button('New row', a.db()).click();
    assert.deepEqual(Object.fromEntries(a.ops()[0].cells.map((c) => [keyOf(P, c.property.id), plain(c.value)])), expected);
  });
});

test('the chip names each period and range', async (t) => {
  const a = await open(t, filtered(...EVERY));
  assert.deepEqual(chips(a).slice(0, 6), [
    'Status is none of Todo, Doing or (Tags contains any of Red, Blue and Tags contains all of Red, Blue and Due is this week)',
    'Score is between -1.5 and 20',
    'Due is between 2026-12-01 and 2026-12-31T10:00:00',
    'Due is in the past 7 days',
    'Due is in the next 1 day',
    'Tags contains none of Red, Blue or Done is checked',
  ]);
  const b = await open(t, { ...filtered(GROUP), access: 'public' });
  assert.deepEqual(chips(b), [LABEL], 'a reader sees it too');
});
