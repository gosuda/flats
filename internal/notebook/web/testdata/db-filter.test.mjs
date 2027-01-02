// Filters and sort keys in the app: the chips and their forms, the menu of a
// column, what a form does when others changed the view meanwhile, and where
// the focus goes. The views are shared, so nothing is written by looking.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, view, option, property, database, row, keyOf, address, settled, O, P, V, NAMES } from './rows.mjs';
import { fire } from './dom.mjs';
import { OPERATORS, needsValue, operandOf } from '../query-worker.js';
import { popoverAnchor } from '../dbschema.js';
import {
  each, on, TODO, HIGH, DUE, filtered, sorted, writes, plain, filterOf, sortOf, unwritten, share, written, saved,
  ownLine, undoIn, chips, chip, cross, inBar, pop, field, choose, mark, bound, marks, apply, press, said, wrong,
  offers, theirs, heading, menu,
} from './filters.mjs';

test('a click on a filter opens it and writes nothing, and only its × removes it', async (t) => {
  const a = await open(t, filtered(TODO, HIGH));
  assert.deepEqual(chips(a), ['Status is Todo', 'Score > 2', 'Clear all', 'Add filter', 'Sort']);
  assert.equal(chip(a, 'Score > 2').getAttribute('aria-label'), 'Filter Score > 2. Edit');
  chip(a, 'Status is Todo').click();
  assert.equal(pop(a).getAttribute('aria-label'), 'Edit filter');
  assert.deepEqual([field(a, 'Property').value, field(a, 'Condition').value, marks(a)], [P.select, 'is', ['todo']]);
  a.press(a.active(), 'Escape');
  assert.equal(pop(a), null);
  unwritten(a);
  cross(a, 'Status is Todo').click();
  assert.equal(pop(a), null);
  a.focused(chip(a, 'Score > 2'), 'after a removal the next filter');
  assert.deepEqual(offers(), ['Filter “Status is Todo” removed.']);
  assert.deepEqual(saved(a), [HIGH]);
});

test('a form opens right below what opened it', async (t) => {
  const a = await open(t, filtered(TODO, HIGH));
  const at = (el, left, top, width) => { el.getBoundingClientRect = () => ({ left, top, right: left + width, bottom: top + 24, width, height: 24 }); };
  chip(a, 'Score > 2').click();
  at(pop(a).parentNode, 100, -500, 900);
  a.press(a.active(), 'Escape');
  for (const [el, place] of [[chip(a, 'Score > 2'), ['60px', '628px']], [inBar(a, 'Add filter'), ['300px', '628px']]]) {
    at(el, 100 + parseInt(place[0], 10), 100, 80);
    el.click();
    assert.deepEqual([pop(a).style.left, pop(a).style.top], place);
    a.press(a.active(), 'Escape');
  }
});

test('a filter of every type and operator opens as it is, and Apply without a change writes nothing', async (t) => {
  const VALUES = {
    title: 'two\nlines ', text: ' a\nb', url: 'https://x.test/a b', number: '-3.50', date: '2026-12-31T09:08:07', select: O.doing, multi: O.blue,
  };
  const SEVERAL = { select: [O.doing, O.todo], multi: [O.blue, O.red], number: ['-3.50', '4'], date: ['2026-12-31T09:08:07', '2026-12-31'] };
  const valueOf = (k, op) => ({ none: undefined, one: VALUES[k], period: { past_days: 14 } })[operandOf(op)] ?? (needsValue(op) ? SEVERAL[k] : undefined);
  for (const k of Object.keys(NAMES)) {
    for (const op of OPERATORS[k === 'multi' ? 'multi_select' : k]) {
      const cond = on(k, op, valueOf(k, op));
      await t.test(`${k} ${op}`, async (t) => {
        const a = await open(t, filtered(HIGH, cond));
        const edit = a.db().querySelectorAll('.chip-edit')[1];
        edit.click();
        assert.deepEqual([field(a, 'Property').value, field(a, 'Condition').value], [P[k], op]);
        if (!needsValue(op)) assert.equal(pop(a).querySelector('.db-value'), null);
        else if (k === 'select' || k === 'multi') assert.deepEqual(marks(a).sort(), [cond.value].flat().map((o) => keyOf(O, o)).sort());
        else if (operandOf(op) === 'period') assert.deepEqual([field(a, 'Period').value, pop(a).querySelector('.db-days').value], ['past_days', '14']);
        else assert.deepEqual(pop(a).querySelectorAll('.cell-input').map((i) => i.value), [cond.value].flat());
        if (operandOf(op) === 'pair') assert.deepEqual(pop(a).querySelectorAll('.db-value').map((box) => [box.getAttribute('aria-label'), box.querySelector('.db-bound').textContent]), (k === 'date' ? ['First day', 'Last day'] : ['From', 'To']).map((x) => [x, x]));
        apply(a);
        assert.equal(pop(a), null, wrong.toString());
        unwritten(a);
        a.focused(edit);
      });
    }
  }
});

test('Apply replaces only its filter, in one write', async (t) => {
  const a = await open(t, { items: [view('table', { filter: [TODO, HIGH, DUE], sort: [{ property: P.title, direction: 'asc' }] })] });
  chip(a, 'Score > 2').click();
  choose(a, 'Condition', '≤');
  a.press(a.type('number', '7', pop(a).querySelector('.cell-input')), 'Enter');
  assert.deepEqual(chips(a).slice(1, 4), ['Status is Todo', 'Score ≤ 7', 'Due after 2026-01-02']);
  a.focused(chip(a, 'Score ≤ 7'), 'the changed filter');
  assert.deepEqual(offers(), [], 'a change is no deletion');
  assert.deepEqual(saved(a), [TODO, on('number', '≤', '7'), DUE]);
  const [def] = writes(a);
  assert.deepEqual([def.name, sortOf(def), def.display.visible.length], ['All', ['title asc'], 5]);
  theirs(a, { filter: [TODO, on('number', '≤', '7'), DUE] });
  a.ack();
  chip(a, 'Score ≤ 7').click();
  press(a, 'Remove filter');
  a.focused(chip(a, 'Due after 2026-01-02'));
  assert.deepEqual(offers(), ['Filter “Score ≤ 7” removed.']);
  share(a);
  assert.deepEqual(filterOf(writes(a)[1]), [TODO, DUE]);
});

test('Apply writes nothing when it comes to the same condition', async (t) => {
  for (const cond of [TODO, on('select', 'is any of', [O.todo])]) {
    const a = await open(t, filtered(cond));
    a.db().querySelector('.chip-edit').click();
    choose(a, 'Condition', 'is any of');
    apply(a);
    assert.equal(pop(a), null);
    unwritten(a);
  }
  const b = await open(t, filtered(on('select', 'is any of', [O.todo])));
  b.db().querySelector('.chip-edit').click();
  choose(b, 'Condition', 'is');
  apply(b);
  assert.deepEqual(saved(b), [TODO], 'this one also fills a new row');
});

test('what was wrong with a value goes away with another condition', async (t) => {
  const a = await open(t);
  inBar(a, 'Add filter').click();
  choose(a, 'Property', P.select);
  apply(a);
  assert.deepEqual(wrong(a), ['Choose at least one option.']);
  choose(a, 'Condition', 'is empty');
  assert.deepEqual(wrong(a), []);
});

test('the value stays when the property or the condition changes and it still fits', async (t) => {
  const text = (a) => pop(a).querySelector('.cell-input')?.value;
  const NEEDED = 'Enter a value, or choose “is empty”.';
  await each(t, [
    ['title to text', on('title', 'is', 'a\nb'), (a) => choose(a, 'Property', P.text), on('text', 'contains', 'a\nb')],
    ['text to URL', on('text', 'is', 'abc'), (a) => choose(a, 'Property', P.url), on('url', 'contains', 'abc')],
    ['another condition on a number', HIGH, (a) => choose(a, 'Condition', '='), on('number', '=', '2')],
    ['another condition on a date', DUE, (a) => choose(a, 'Condition', 'is'), on('date', 'is', '2026-01-02')],
    ['a condition without a value and back', DUE, (a) => { choose(a, 'Condition', 'is empty'); choose(a, 'Condition', 'before'); }, on('date', 'before', '2026-01-02')],
    ['another property and back', HIGH, (a) => { choose(a, 'Property', P.checkbox); choose(a, 'Property', P.number); }, on('number', '=', '2')],
    ['one option of a list', on('select', 'is any of', [O.doing]), (a) => choose(a, 'Condition', 'is'), on('select', 'is', O.doing)],
    ['is not to is', on('select', 'is not', O.doing), (a) => choose(a, 'Condition', 'is'), on('select', 'is', O.doing)],
    ['is to a list', TODO, (a) => { choose(a, 'Condition', 'is any of'); mark(a, 'Doing'); }, on('select', 'is any of', [O.todo, O.doing])],
    ['a second option under is', TODO, (a) => { mark(a, 'Doing'); assert.equal(field(a, 'Condition').value, 'is any of'); }, on('select', 'is any of', [O.todo, O.doing])],
    ['a second option under is not', on('select', 'is not', O.todo), (a) => mark(a, 'Doing'), on('select', 'is none of', [O.todo, O.doing])],
    ['a second option under contains', on('multi', 'contains', O.blue), (a) => mark(a, 'Red'), on('multi', 'contains any of', [O.red, O.blue])],
    ['a second option under does not contain', on('multi', 'does not contain', O.blue), (a) => mark(a, 'Red'), on('multi', 'contains none of', [O.red, O.blue])],
    ['one option of none', on('select', 'is none of', [O.todo, O.doing]), (a) => mark(a, 'Todo', false), on('select', 'is not', O.doing)],
    ['one option of any', on('multi', 'contains any of', [O.red, O.blue]), (a) => mark(a, 'Blue', false), on('multi', 'contains', O.red)],
    ['one option of all', on('multi', 'contains all of', [O.red, O.blue]), (a) => mark(a, 'Blue', false), on('multi', 'contains', O.red)],
    ['one option that none may contain', on('multi', 'contains none of', [O.red, O.blue]), (a) => mark(a, 'Blue', false), on('multi', 'does not contain', O.red)],
    ['a number to a range', HIGH, (a) => { choose(a, 'Condition', 'is between'); a.type('number', '4.0', bound(a, 1)); }, on('number', 'is between', ['2', '4'])],
    ['a range of one number', HIGH, (a) => { choose(a, 'Condition', 'is between'); a.type('number', '2.0', bound(a, 1)); }, on('number', 'is between', ['2', '2'])],
    ['a range to a number', on('number', 'is between', ['1.50', '4']), (a) => choose(a, 'Condition', '≥'), on('number', '≥', '1.50')],
    ['a day to a range that ends with it', on('date', 'is', '2026-01-02T10:00:00'), (a) => { choose(a, 'Condition', 'is between'); a.type('date', '2026-01-02', bound(a, 1)); }, on('date', 'is between', ['2026-01-02T10:00:00', '2026-01-02'])],
    ['a day to today', DUE, (a) => choose(a, 'Condition', 'is relative to today'), on('date', 'is relative to today', 'today')],
    ['today to another period', on('date', 'is relative to today', 'today'), (a) => choose(a, 'Period', 'next week'), on('date', 'is relative to today', 'next week')],
    ['today to some days', on('date', 'is relative to today', 'today'), (a) => { choose(a, 'Period', 'next_days'); pop(a).querySelector('.db-days').value = ' 30 '; }, on('date', 'is relative to today', { next_days: 30 })],
    ['a period, a day and back', on('date', 'is relative to today', { past_days: 3 }), (a) => { choose(a, 'Condition', 'before'); assert.equal(text(a), ''); choose(a, 'Condition', 'is relative to today'); choose(a, 'Period', 'next_days'); }, on('date', 'is relative to today', { next_days: 3 })],
    ['an operator without a value', TODO, (a) => choose(a, 'Condition', 'is not empty'), on('select', 'is not empty')],
    ['number to date', HIGH, (a) => { choose(a, 'Property', P.date); assert.equal(text(a), ''); }, NEEDED],
    ['number to text', HIGH, (a) => { choose(a, 'Property', P.text); assert.equal(text(a), ''); }, NEEDED],
    ['two options to one', on('select', 'is any of', [O.todo, O.doing]), (a) => { choose(a, 'Condition', 'is not'); assert.deepEqual(marks(a), []); }, 'Choose an option.'],
    ['options of another property', TODO, (a) => { choose(a, 'Property', P.multi); assert.deepEqual(marks(a), []); }, 'Choose an option.'],
    ['no option left', TODO, (a) => { choose(a, 'Condition', 'is any of'); mark(a, 'Todo', false); }, 'Choose at least one option.'],
    ['a range without its end', HIGH, (a) => choose(a, 'Condition', 'is between'), NEEDED, 1],
    ['a range without its start', on('number', 'is between', ['1', '2']), (a) => a.type('number', '', bound(a, 0)), NEEDED],
    ['a range turned around', on('number', 'is between', ['9', '10']), (a) => a.type('number', '8.9', bound(a, 1)), 'This number is below the first one.', 1],
    ['days turned around', on('date', 'is between', ['2026-01-02T10:00:00', '2026-01-02']), (a) => a.type('date', '2026-01-02T09:00:00', bound(a, 1)), 'This day is before the first one.', 1],
    ['a wrong end of a range', on('date', 'is between', ['2026-01-02', '2026-01-03']), (a) => a.type('date', '2026-02-30', bound(a, 1)), 'Enter a date as YYYY-MM-DD, optionally with THH:MM:SS.', 1],
    ...['0', '3651', '1.5', '-1', '', 'ten', '1e2'].map((days) => [`“${days}” days`, on('date', 'is relative to today', { past_days: 7 }), (a) => { pop(a).querySelector('.db-days').value = days; }, 'Enter a number of days from 1 to 3650.']),
    ['a text that is no number', HIGH, (a) => a.type('number', 'ten', pop(a).querySelector('.cell-input')), 'Enter a number such as 12, -3.5 or 1e3.'],
  ], async (t, cond, change, expected, at = 0) => {
    const a = await open(t, filtered(cond));
    a.db().querySelector('.chip-edit').click();
    change(a);
    apply(a);
    if (typeof expected !== 'string') { assert.deepEqual(saved(a), [expected]); return; }
    assert.deepEqual(wrong(a), [expected]);
    assert.ok(pop(a).querySelectorAll('.db-value')[at].contains(a.active()), 'the focus is on the value');
    unwritten(a);
  });
});

test('a new filter on a select starts with a list of its options, and one of them fills a new row', async (t) => {
  const a = await open(t);
  inBar(a, 'Add filter').click();
  assert.equal(pop(a).getAttribute('aria-label'), 'Add filter');
  assert.equal(a.button('Remove filter', pop(a)), undefined);
  choose(a, 'Property', P.select);
  assert.equal(field(a, 'Condition').value, 'is any of');
  assert.deepEqual(field(a, 'Condition').children.map((o) => o.value), OPERATORS.select, 'in the usual order');
  assert.deepEqual(pop(a).querySelectorAll('.db-value .opt').map((o) => [o.textContent, o.className]), [['Todo', 'opt gray'], ['Doing', 'opt blue']]);
  mark(a, 'Doing');
  apply(a);
  a.focused(chip(a, 'Status is Doing'), 'the new filter');
  assert.deepEqual(saved(a), [on('select', 'is', O.doing)]);
  a.button('New row', a.db()).click();
  const made = a.ops().at(-1);
  assert.deepEqual([made.op, made.cells.map((c) => [keyOf(P, c.property.id), plain(c.value)])], ['create_row', [['select', O.doing]]]);
  const b = await open(t);
  inBar(b, 'Add filter').click();
  choose(b, 'Property', P.select);
  choose(b, 'Condition', 'is not');
  mark(b, 'Doing');
  apply(b);
  assert.deepEqual(saved(b), [on('select', 'is not', O.doing)], 'only a list of one becomes “is”');
});

test('the form keeps apart the options of two properties', async (t) => {
  const a = await open(t, { items: [property('multi', { type: 'select' }), view('table', { filter: [TODO, on('select', 'is', 'o_gone')] })] });
  assert.equal(chips(a)[1], 'Status is deleted option');
  chip(a, 'Status is Todo').click();
  choose(a, 'Property', P.multi);
  choose(a, 'Condition', 'is');
  mark(a, 'Red');
  assert.equal(field(a, 'Condition').value, 'is', 'one option of this property');
  apply(a);
  assert.deepEqual(saved(a)[0], on('multi', 'is', O.red));
});

test('Esc in the value closes the form and writes nothing', async (t) => {
  for (const [cond, label] of [[HIGH, 'Score > 2'], [DUE, 'Due after 2026-01-02'], [on('text', 'is', 'a'), 'Notes is a']]) {
    const a = await open(t, filtered(cond));
    chip(a, label).click();
    a.press(a.type(null, '2027', pop(a).querySelector('.cell-input')), 'Escape');
    assert.equal(pop(a), null);
    unwritten(a);
    a.focused(chip(a, label));
  }
});

test('Clear all removes every filter in one write and keeps the sort', async (t) => {
  const a = await open(t, { items: [view('table', { filter: [TODO, HIGH], sort: [{ property: P.title, direction: 'desc' }] })] });
  inBar(a, 'Clear all').focus();
  a.active().click();
  a.focused(inBar(a, 'Add filter'));
  assert.deepEqual(offers(), ['All filters removed.']);
  undoIn(a, 'All filters removed.');
  assert.deepEqual(chips(a).slice(1, 3), ['Status is Todo', 'Score > 2']);
  inBar(a, 'Clear all').click();
  assert.deepEqual(saved(a), []);
  assert.deepEqual(sortOf(writes(a)[0]), ['title desc']);
  a.ack();
  theirs(a, { filter: [TODO] });
  assert.equal(inBar(a, 'Clear all'), undefined, 'one filter has its own ×');
});

test('a filter that someone changed or removed meanwhile is not written', async (t) => {
  const GONE = 'Someone changed or removed this filter. Nothing was saved.';
  const acts = [
    ['Apply after a change', (a) => { choose(a, 'Condition', '<'); apply(a); }],
    ['Apply without a change', apply],
    ['Remove filter', (a) => press(a, 'Remove filter')],
  ];
  const others = [
    ['removed', [TODO], (a) => chip(a, 'Status is Todo')],
    ['changed', [TODO, on('number', '>', '3')], (a) => chip(a, 'Score > 3')],
  ];
  for (const [what, act] of acts) for (const [how, filter, next] of others) {
    await t.test(`${what}, ${how}`, async (t) => {
      const a = await open(t, filtered(TODO, HIGH));
      chip(a, 'Score > 2').click();
      theirs(a, { filter });
      assert.ok(pop(a), 'the form stays open');
      act(a);
      unwritten(a);
      assert.equal(said(a), GONE);
      assert.equal(pop(a).querySelector('select'), null, 'the form is of no use any more');
      a.focused(a.button('Close', pop(a)));
      press(a, 'Close');
      assert.equal(pop(a), null);
      a.focused(next(a));
    });
  }
  await t.test('the next click starts from the view of now', async (t) => {
    const a = await open(t, filtered(HIGH));
    chip(a, 'Score > 2').click();
    theirs(a, { filter: [on('number', '>', '3')] });
    apply(a);
    press(a, 'Close');
    chip(a, 'Score > 3').click();
    assert.equal(pop(a).querySelector('.cell-input').value, '3');
  });
  await t.test('a filter that only moved is still found', async (t) => {
    const a = await open(t, filtered(HIGH));
    chip(a, 'Score > 2').click();
    theirs(a, { filter: [TODO, DUE, HIGH] });
    choose(a, 'Condition', '<');
    apply(a);
    assert.deepEqual(saved(a), [TODO, DUE, on('number', '<', '2')]);
  });
  await t.test('a list with its options in another order is the same filter', async (t) => {
    const a = await open(t, filtered(on('select', 'is any of', [O.todo, O.doing])));
    a.db().querySelector('.chip-edit').click();
    theirs(a, { filter: [on('select', 'is any of', [O.doing, O.todo])] });
    press(a, 'Remove filter');
    assert.deepEqual(saved(a), []);
  });
});

test('the place decides between two equal filters', async (t) => {
  const twice = filtered(HIGH, TODO, HIGH);
  const a = await open(t, twice);
  a.db().querySelectorAll('.chip-edit')[2].click();
  choose(a, 'Condition', '<');
  apply(a);
  assert.deepEqual(saved(a), [HIGH, TODO, on('number', '<', '2')]);
  const b = await open(t, twice);
  b.db().querySelectorAll('.chip-x')[2].click();
  assert.deepEqual(saved(b), [HIGH, TODO]);
  const c = await open(t, twice);
  c.db().querySelectorAll('.chip-edit')[2].click();
  c.press(c.active(), 'Escape');
  c.focused(c.db().querySelectorAll('.chip-edit')[2]);
});

test('a filter whose new property or option is gone is not written, and the old one stays', async (t) => {
  const CHANGED = 'This property or option was changed. Nothing was saved.';
  const cases = [
    ['the option was deleted', (a) => a.gone(O.doing)],
    ['the property was deleted', (a) => a.gone(P.select)],
    ['the property has another type', (a) => a.delta([property('select', { type: 'text' })])],
  ];
  for (const [what, change] of cases) for (const mode of ['changed', 'new']) {
    await t.test(`${what}, a ${mode} filter`, async (t) => {
      const a = await open(t, filtered(HIGH));
      (mode === 'new' ? inBar(a, 'Add filter') : chip(a, 'Score > 2')).click();
      choose(a, 'Property', P.select);
      mark(a, 'Doing');
      change(a);
      apply(a);
      unwritten(a);
      assert.equal(said(a), CHANGED);
      press(a, 'Close');
      assert.deepEqual(chips(a).slice(0, 1), ['Score > 2']);
      a.focused(mode === 'new' ? inBar(a, 'Add filter') : chip(a, 'Score > 2'));
    });
  }
});

test('a filter that the host could not keep says so and offers Undo', async (t) => {
  const UNSAVED = 'The filter was not saved, because its property or option was deleted or changed.';
  const start = async (t) => {
    const a = await open(t, filtered(HIGH));
    chip(a, 'Score > 2').click();
    choose(a, 'Property', P.select);
    mark(a, 'Doing');
    apply(a);
    assert.deepEqual(saved(a), [on('select', 'is', O.doing)]);
    return a;
  };
  const a = await start(t);
  a.delta([{ deleted: { id: O.doing, inc: '5' } }, view('table', { filter: [] }, { ver: '21' })]);
  a.ack('adjusted');
  assert.deepEqual(offers(), [UNSAVED]);
  a.button('Undo', document.querySelector('.toast')).click();
  assert.equal(a.ops().at(-1).op, 'undo');

  const SAVED = 'Saved for everyone.';
  const b = await start(t);
  b.delta([view('table', { filter: [on('select', 'is', O.doing)] }, { ver: '21' })]);
  b.ack('adjusted');
  assert.deepEqual(offers(), [SAVED], 'the host adjusted something else');
  const c = await start(t);
  c.ack('applied');
  assert.deepEqual(offers(), [SAVED]);
  for (const filter of [[], [on('select', 'is', O.doing)]]) {
    const d = await start(t);
    d.tab('By score').click();
    d.delta([view('table', { filter }, { ver: '21' })]);
    d.ack('adjusted');
    assert.deepEqual(offers(), [filter.length ? SAVED : UNSAVED], 'also when another view is open by then');
  }
  const wire = { property: { id: P.select, inc: '5' }, op: 'is', value: { id: O.doing, inc: '5' } };
  for (const filter of [[], [wire]]) {
    const d = await start(t);
    location.hash = address(null, 'b');
    await settled();
    d.delta([view('table', { filter }, { ver: '21' })]);
    d.ack('adjusted');
    assert.deepEqual(offers(), [filter.length ? SAVED : UNSAVED], 'also when another page is open by then');
  }
  const e = await start(t);
  e.delta([{ deleted: { id: V.table, inc: '5' } }]);
  e.ack('ignored');
  assert.deepEqual(offers(), [], 'the view is gone');
  const f = await open(t, filtered(HIGH));
  f.socket().drop();
  chip(f, 'Score > 2').click();
  choose(f, 'Condition', '<');
  apply(f);
  share(f);
  assert.equal(f.spoken(), '', 'nothing to say before the host has answered');
});

test('a form closes with its view', async (t) => {
  const a = await open(t, filtered(HIGH));
  chip(a, 'Score > 2').click();
  a.gone(V.table);
  assert.equal(pop(a), null, 'Apply would write to the view that is open now');
  const b = await open(t, filtered(HIGH));
  chip(b, 'Score > 2').click();
  b.tab('By score').click(); // Enter on the tab presses no pointer
  assert.equal(pop(b), null, 'also when the person opens another view with the keyboard');
});

test('closing a form gives the focus to what now stands for its button', async (t) => {
  const esc = (a) => a.press(a.active(), 'Escape');
  await each(t, [
    ['a filter drawn again', () => HIGH, (a) => theirs(a, { filter: [TODO, HIGH] }), (a) => chip(a, 'Score > 2')],
    ['another filter at its place', () => HIGH, (a) => theirs(a, { filter: [TODO] }), (a) => chip(a, 'Status is Todo')],
    ['no filter left', () => HIGH, (a) => theirs(a, { filter: [] }), (a) => inBar(a, 'Add filter')],
  ], async (t, _, change, next) => {
    const a = await open(t, filtered(HIGH));
    const before = chip(a, 'Score > 2');
    before.click();
    change(a);
    assert.equal(before.isConnected, false, 'the chips were drawn again');
    esc(a);
    a.focused(next(a));
    unwritten(a);
  });
  await each(t, [
    ['Add filter drawn again', 'Add filter', (a) => theirs(a, { filter: [TODO, HIGH] }), (a) => inBar(a, 'Add filter')],
    ['Sort drawn again under another name', 'Sort', (a) => theirs(a, { sort: [{ property: P.number, direction: 'asc' }] }), (a) => inBar(a, 'Add sort')],
  ], async (t, label, change, next) => {
    const a = await open(t);
    inBar(a, label).click();
    change(a);
    esc(a);
    a.focused(next(a));
  });
  await t.test('a sort key that is gone', async (t) => {
    const a = await open(t, sorted(['number', 'asc']));
    inBar(a, 'Score ↑').click();
    theirs(a, { sort: [] });
    esc(a);
    a.focused(inBar(a, 'Sort'));
  });
});

test('the focus stays on its part of the bar when others change the view', async (t) => {
  const a = await open(t, filtered(HIGH));
  for (const [get, ver] of [[() => cross(a, 'Score > 2'), '20'], [() => chip(a, 'Score > 2'), '21'], [() => inBar(a, 'Add filter'), '22'], [() => inBar(a, 'Sort'), '23']]) {
    const before = get();
    before.focus();
    theirs(a, { name: `All ${ver}`, filter: [HIGH] }, ver);
    assert.equal(before.isConnected, false, 'the bar was drawn again');
    a.focused(get());
  }
  a.cell('two').focus();
  theirs(a, { name: 'All 24', filter: [HIGH] }, '24');
  a.focused(a.cell('two'));
  chip(a, 'Score > 2').click();
  choose(a, 'Condition', '<');
  apply(a);
  a.focused(chip(a, 'Score < 2'));
  a.active().blur();
  theirs(a, { name: 'All 25', filter: [HIGH, TODO] }, '25');
  a.focused(document.body, 'the focus came to the changed filter once');
  a.button('Reset', a.db()).click();
  cross(a, 'Score > 2').click(); // Safari gives a button no focus on a click
  a.focused(chip(a, 'Status is Todo'));
  a.active().blur();
  theirs(a, { filter: [TODO, HIGH] }, '27');
  a.focused(document.body, 'also when it was on nothing before');
});

test('a change by someone else does not scroll back to a focused chip or heading', async (t) => {
  await each(t, [
    ['a chip', (a) => chip(a, 'Score > 2')],
    ['Add sort', (a) => inBar(a, 'Sort')],
    ['a heading', (a) => heading(a, 'number').querySelector('.th-name')],
  ], async (t, get) => {
    const a = await open(t, filtered(HIGH));
    get(a).focus();
    const change = (ver) => {
      const before = get(a);
      document.scrolledTo = null;
      theirs(a, { name: `All ${ver}`, filter: [HIGH, TODO].slice(0, 1 + ver % 2) }, String(ver), [property('url', { name: `Site ${ver}` })]);
      assert.equal(before.isConnected, false, 'it was drawn again');
      a.focused(get(a));
    };
    document.under = a.app.article;
    change(31);
    assert.equal(document.scrolledTo, null, 'the person looks at another part of the page');
    document.under = get(a);
    change(32);
    a.focused(document.scrolledTo, 'what was in sight stays in sight');
  });
});

test('the focus goes to the saved filter also when the view is drawn later', async (t) => {
  const start = async () => {
    const a = await open(t, filtered(HIGH, TODO));
    a.queries.slow = true;
    chip(a, 'Score > 2').click();
    choose(a, 'Condition', '<');
    apply(a);
    assert.equal(chip(a, 'Score < 2'), undefined, 'not drawn yet');
    a.focused(chip(a, 'Score > 2'), 'what is typed until then goes to no other place');
    return a;
  };
  const a = await start();
  a.queries.answer();
  a.focused(chip(a, 'Score < 2'));
  cross(a, 'Score < 2').focus();
  a.active().click();
  a.queries.answer();
  a.focused(chip(a, 'Status is Todo'));
  const b = await start();
  b.app.titleEl.focus();
  b.queries.answer();
  assert.ok(chip(b, 'Score < 2'));
  b.focused(b.app.titleEl, 'the person has gone on');
});

test('a sort key moves up and down, and nothing is written', async (t) => {
  const a = await open(t, sorted(['title', 'asc'], ['number', 'desc'], ['date', 'asc']));
  const order = () => a.db().querySelectorAll('.chips .chip.on').map((b) => b.textContent).join(', ');
  const head = () => pop(a).querySelector('.db-form-head').textContent;
  const [up, down] = ['Move up', 'Move down'].map((label) => () => a.button(label, pop(a)));
  inBar(a, 'Score ↓').click();
  assert.equal(head(), 'Sort 2 of 3');
  up().focus();
  up().click();
  assert.equal(order(), 'Score ↓, Name ↑, Due ↑');
  assert.equal(head(), 'Sort 1 of 3');
  assert.deepEqual([up().disabled, down().disabled], [true, false]);
  a.focused(down(), 'Move up is of no use any more');
  down().click();
  a.focused(down());
  assert.equal(order(), 'Name ↑, Score ↓, Due ↑');
  down().click();
  assert.equal(order(), 'Name ↑, Due ↑, Score ↓');
  assert.deepEqual([up().disabled, down().disabled], [false, true]);
  a.focused(up());
  a.press(a.active(), 'Escape');
  a.focused(inBar(a, 'Score ↓'));

  inBar(a, 'Due ↑').click();
  choose(a, 'Direction', 'desc');
  apply(a);
  assert.equal(order(), 'Name ↑, Due ↓, Score ↓', 'a changed key keeps its place');
  a.focused(inBar(a, 'Due ↓'));
  inBar(a, 'Name ↑').click();
  press(a, 'Remove sort');
  assert.equal(order(), 'Due ↓, Score ↓');
  assert.deepEqual(offers(), ['Sort by Name removed.']);
  a.focused(inBar(a, 'Due ↓'), 'the key at its place');

  inBar(a, 'Add sort').click();
  assert.equal(up(), undefined, 'a new key has no place yet');
  assert.equal(field(a, 'Sort by').value, P.title, 'the first property that is no key');
  choose(a, 'Sort by', P.date);
  apply(a);
  assert.equal(order(), 'Score ↓, Due ↑', 'a property is one key at most');
  unwritten(a);
  share(a);
  assert.deepEqual(writes(a).map(sortOf), [['number desc', 'date asc']]);

  const b = await open(t, sorted(['title', 'asc'], ['number', 'desc']));
  inBar(b, 'Score ↓').click();
  b.button('Move up', pop(b)).focus();
  press(b, 'Move up');
  b.focused(b.button('Move down', pop(b)), 'the other end of two keys');
});

test('a sort key that someone removed is not moved or written', async (t) => {
  for (const act of [(a) => press(a, 'Move up'), (a) => press(a, 'Remove sort'), apply]) {
    const a = await open(t, sorted(['title', 'asc'], ['number', 'desc']));
    inBar(a, 'Score ↓').click();
    theirs(a, { sort: [{ property: P.title, direction: 'asc' }] });
    act(a);
    unwritten(a);
    assert.equal(pop(a), null);
    a.focused(inBar(a, 'Name ↑'), 'the key before it');
  }
  const a = await open(t, sorted(['number', 'desc']));
  inBar(a, 'Score ↓').click();
  assert.equal(a.button('Move up', pop(a)), undefined, 'one key has no order');
  const b = await open(t, sorted(['title', 'asc'], ['number', 'desc'], ['date', 'asc']));
  inBar(b, 'Score ↓').click();
  theirs(b, { sort: [{ property: P.number, direction: 'desc' }] });
  b.button('Move down', pop(b)).focus();
  press(b, 'Move down');
  unwritten(b);
  b.focused(field(b, 'Sort by'));
  assert.deepEqual(['Move up', 'Move down'].map((x) => b.button(x, pop(b)).disabled), [true, true], 'the other keys are gone');
});

test('the focus goes to what is beside a removed condition or key', async (t) => {
  await each(t, [
    ['the last filter', filtered(TODO, HIGH, on('checkbox', 'is checked')), 'Done is checked', 'Remove filter', 'Score > 2'],
    ['the only filter', filtered(TODO), 'Status is Todo', 'Remove filter', 'Add filter'],
    ['the last key', sorted(['title', 'asc'], ['number', 'desc']), 'Score ↓', 'Remove sort', 'Name ↑'],
    ['the only key', sorted(['number', 'desc']), 'Score ↓', 'Remove sort', 'Sort'],
  ], async (t, items, label, remove, next) => {
    const a = await open(t, items);
    (chip(a, label) ?? inBar(a, label)).click();
    press(a, remove);
    a.focused(chip(a, next) ?? inBar(a, next));
  });
  const NOTES = on('text', 'contains', 'F');
  await each(t, [
    ['for a visitor, who can only remove the next one', [TODO, HIGH, NOTES]],
    ['for a visitor, who can only remove the one before', [TODO, NOTES, HIGH]],
  ], async (t, list) => {
    const a = await open(t, { ...filtered(...list), access: 'public' });
    assert.equal(chip(a, 'Notes contains F').tagName, 'SPAN', 'its property is not shown');
    cross(a, 'Score > 2').click();
    a.focused(cross(a, 'Notes contains F'));
  });
});

test('no sort is offered when every property has one', async (t) => {
  const all = Object.keys(P).map((k) => [k, 'asc']);
  const a = await open(t, sorted(...all.slice(1)));
  const offered = () => ['Sort', 'Add sort'].map((label) => inBar(a, label)).find(Boolean);
  offered().click();
  apply(a);
  assert.equal(a.db().querySelectorAll('.chips .chip.on').length, all.length);
  assert.equal(offered(), undefined);
  a.focused(a.db().querySelectorAll('.chips .chip.on').at(-1), 'the new key');
  a.press(a.active(), 'Enter');
  a.active().click();
  press(a, 'Remove sort');
  assert.ok(offered());
  const b = await open(t);
  inBar(b, 'Sort').click();
  theirs(b, { sort: Object.keys(P).map((k) => ({ property: P[k], direction: 'asc' })) });
  b.press(b.active(), 'Escape');
  b.focused(inBar(b, 'Add filter'), 'the button of the form is gone');
});

const directions = (a) => a.db().querySelectorAll('th[data-prop]').filter((th) => th.getAttribute('aria-sort')).map((th) => `${th.querySelector('.th-name').textContent} ${th.getAttribute('aria-sort')}`);

test('the menu of a column sorts by it and keeps the other keys behind it', async (t) => {
  const NEXT = [
    ['no key yet', [], 'Sort ascending', 'number asc'],
    ['another key', [['title', 'desc']], 'Sort descending', 'number desc, title desc'],
    ['the last key', [['title', 'asc'], ['number', 'asc']], 'Sort ascending', 'number asc, title asc'],
    ['the other direction', [['number', 'asc'], ['title', 'asc']], 'Sort descending', 'number desc, title asc'],
    ['the first key already', [['number', 'asc'], ['title', 'asc']], 'Sort ascending', null],
  ];
  await each(t, NEXT, async (t, sort, item, expected) => {
    const a = await open(t, sorted(...sort));
    menu(a, 'number', item);
    assert.equal(pop(a), null);
    a.focused(heading(a, 'number').querySelector('.th-name'));
    unwritten(a);
    if (expected) share(a);
    assert.deepEqual(writes(a).map((d) => sortOf(d).join(', ')), expected ? [expected] : []);
    if (expected) assert.equal(directions(a).length, sort.some(([k]) => k === 'number') ? sort.length : sort.length + 1);
  });
  const a = await open(t);
  menu(a, 'number');
  assert.deepEqual(pop(a).querySelectorAll('.db-actions button').map((b) => b.textContent), ['Sort ascending', 'Sort descending', 'Filter by this property', 'Move left', 'Move right', 'Hide in this view']);
  assert.match(pop(a).textContent, /Only you see a new sort or filter until you save it for everyone\./);
  menu(a, 'title');
  assert.equal(a.button('Hide in this view', pop(a)), undefined, 'a table always shows the title');
  a.delta([property('url', { name: 'Address' })]);
  a.press(a.active(), 'Escape');
  a.focused(heading(a, 'title').querySelector('.th-name'), 'the heading was drawn again');
});

test('the heading tells a screen reader the sort of now', async (t) => {
  const a = await open(t, sorted(['number', 'asc']));
  assert.deepEqual(directions(a), ['Score ascending']);
  menu(a, 'number', 'Sort descending');
  assert.deepEqual(directions(a), ['Score descending']);
  a.button('Reset', a.db()).click();
  theirs(a, { sort: [{ property: P.title, direction: 'asc' }, { property: P.number, direction: 'asc' }] });
  assert.deepEqual(directions(a), ['Name ascending', 'Score ascending']);
  theirs(a, { sort: [{ property: P.number, direction: 'desc' }] }, '21');
  assert.deepEqual(directions(a), ['Score descending']);
});

test('the menu of a column that was deleted only closes', async (t) => {
  for (const item of [null, 'Sort ascending', 'Sort descending', 'Filter by this property', 'Hide in this view']) {
    const a = await open(t);
    menu(a, 'number');
    if (item) fire(pop(a), 'pointerdown');
    a.gone(P.number);
    if (item === 'Hide in this view') a.delta([{ ...property('number'), ref: { id: P.number, inc: '8' }, ver: '30' }, database()]);
    if (item) press(a, item);
    assert.deepEqual(offers(), ['Property “Score” was deleted.'], item);
    if (item) { fire(document.body, 'pointerup'); t.mock.timers.tick(5000); } // the text goes, and the table is drawn
    assert.equal(pop(a), null, item);
    unwritten(a);
    a.focused(heading(a, item === 'Hide in this view' ? 'number' : 'select').querySelector('.th-name'));
  }
});

test('the menu of a column that was deleted only closes for a reader', async (t) => {
  for (const item of ['Sort ascending', 'Filter by this property']) {
    const a = await open(t, { readOnly: 'disk_quota' });
    menu(a, 'number');
    fire(pop(a), 'pointerdown');
    a.gone(P.number);
    press(a, item);
    assert.equal(pop(a), null, item);
    assert.deepEqual([offers(), chips(a)], [[], ['Add filter', 'Sort']], item);
    fire(document.body, 'pointerup');
    t.mock.timers.tick(1000);
  }
});

test('the filter form of a column opens at the heading that is there', async (t) => {
  const a = await open(t);
  menu(a, 'number');
  const before = popoverAnchor(pop(a).parentNode);
  a.delta([property('url', { name: 'Address' })]);
  press(a, 'Filter by this property');
  assert.equal(before.isConnected, false);
  assert.ok(popoverAnchor(pop(a).parentNode) === heading(a, 'number').querySelector('.th-name'));
  a.press(a.active(), 'Escape');
  menu(a, 'number');
  theirs(a, { display: { layout: 'table', visible: [P.title, P.date], widths: [] } });
  press(a, 'Filter by this property');
  assert.ok(popoverAnchor(pop(a).parentNode) === a.button('Add filter', a.db()), 'someone hid the column meanwhile');
  assert.equal(field(a, 'Property').value, P.number);
  a.press(a.active(), 'Escape');
  a.focused(a.button('Add filter', a.db()));
});

test('the menu of a column filters by it', async (t) => {
  const a = await open(t);
  menu(a, 'number', 'Filter by this property');
  assert.equal(pop(a).getAttribute('aria-label'), 'Add filter');
  assert.equal(field(a, 'Property').value, P.number);
  a.press(a.active(), 'Escape');
  a.focused(heading(a, 'number').querySelector('.th-name'));
  menu(a, 'number', 'Filter by this property');
  a.press(a.type('number', '4', pop(a).querySelector('.cell-input')), 'Enter');
  a.focused(chip(a, 'Score = 4'));
  assert.deepEqual(saved(a), [on('number', '=', '4')]);
});

test('hiding a column gives the focus to the next heading, else to the one before', async (t) => {
  for (const [k, next] of [['number', 'select'], ['url', 'date']]) {
    const a = await open(t);
    menu(a, k, 'Hide in this view');
    assert.equal(heading(a, k), null);
    assert.equal(writes(a).length, 1);
    assert.deepEqual(writes(a)[0].display.visible.map((r) => keyOf(P, r.id)), ['title', 'number', 'select', 'date', 'url'].filter((x) => x !== k));
    a.focused(heading(a, next).querySelector('.th-name'));
  }
});

test('the focus stays in its column when someone adds one before it or moves it', async (t) => {
  await each(t, [
    ['one is added', [P.title, P.text, P.number, P.select, P.date, P.url]],
    ['it is moved', [P.title, P.select, P.date, P.url, P.number]],
  ], async (t, visible) => {
    const a = await open(t);
    a.cell('one', 'number').focus();
    theirs(a, { display: { layout: 'table', visible, widths: [] } });
    a.focused(a.cell('one', 'number'));
  });
});

test('the focus stays on a heading, or its resize handle, when the table is drawn again', async (t) => {
  const a = await open(t);
  for (const part of ['th-name', 'col-resize']) {
    const before = heading(a, 'number').querySelector(`.${part}`);
    before.focus();
    a.delta([property('url', { name: `Site ${part}` })]);
    assert.equal(before.isConnected, false);
    a.focused(heading(a, 'number').querySelector(`.${part}`));
  }
});

test('a reader changes the filter and the sort only for the own page', async (t) => {
  for (const more of [{ access: 'public' }, { readOnly: 'disk_quota' }]) {
    const a = await open(t, { ...filtered(TODO, HIGH), ...more });
    assert.deepEqual(chips(a), ['Status is Todo', 'Score > 2', 'Clear all', 'Add filter', 'Sort']);
    const name = heading(a, 'number').querySelector('.th-name');
    assert.deepEqual([name.getAttribute('aria-label'), name.getAttribute('draggable')], ['Score, Number. Sort and filter', null]);
    menu(a, 'number');
    assert.deepEqual(pop(a).querySelectorAll('button').map((b) => b.textContent), ['Sort ascending', 'Sort descending', 'Filter by this property'], 'and nothing about the property');
    press(a, 'Sort descending');
    assert.deepEqual(directions(a), ['Score descending']);
    assert.equal(ownLine(a), 'Only you see this sort.');
    assert.equal(a.button('Save for everyone', a.db()), undefined);
    chip(a, 'Score > 2').click();
    assert.equal(pop(a).querySelector('.note').textContent, 'All conditions must hold. Only you see it.');
    a.press(a.active(), 'Escape');
    inBar(a, 'Add sort').click();
    assert.match(pop(a).querySelector('.note').textContent, /Only you see it\.$/);
    a.press(a.active(), 'Escape');
    assert.equal(a.press(name, 'ArrowRight', { altKey: true }).defaultPrevented, false, 'a column does not move');
    a.button('Reset', a.db()).click();
    assert.equal(ownLine(a), '');
    unwritten(a);
  }
});

const MANY = Array.from({ length: 40 }, (_, i) => `o_many${'abcdefghijklmnopqrstuvwxyz234567'[i >> 3]}${'abcdefgh'[i & 7]}${'q'.repeat(19)}a`);
const many = (k, n = 40) => [
  { ...property(k), option_order: MANY.slice(0, n) },
  ...MANY.slice(0, n).map((ref, i) => option(k, `Team ${i + 1}`, { ref })),
];

test('a long list of options can be narrowed, and keeps the chosen ones', async (t) => {
  const start = (t, k, n) => open(t, { hash: address('one'), rows: [row('one', { title: 'One', [k]: k === 'multi' ? [MANY[2]] : MANY[2] })], items: many(k, n) });
  const places = [
    ['a filter', 'select', (a) => { inBar(a, 'Add filter').click(); choose(a, 'Property', P.select); mark(a, 'Team 3'); return pop(a); }],
    ['a table cell', 'select', (a) => { a.press(a.cell('one', 'select'), 'Enter'); return pop(a); }],
    ['the row panel', 'multi', (a) => { a.field('multi').querySelector('.rowpanel-pick').click(); return a.panel.querySelector('.db-pop'); }],
  ];
  await each(t, places, async (t, k, show) => {
    const a = await start(t, k);
    const box = show(a);
    const names = () => box.querySelectorAll('.opt').filter((o) => !o.closest('[hidden]')).map((o) => o.textContent);
    const find = box.querySelector('.opt-find');
    assert.equal(find.getAttribute('aria-label'), 'Find an option');
    assert.equal(names().length, 40);
    a.type(null, ' TEAM 2 ', find);
    assert.deepEqual(names(), ['Team 2', 'Team 3', ...Array.from({ length: 10 }, (_, i) => `Team ${20 + i}`)]);
    a.type(null, 'nothing', find);
    assert.deepEqual(names(), ['Team 3'], 'the chosen option stays');
    const enter = a.press(find, 'Enter');
    assert.equal(enter.defaultPrevented, true, 'Enter does not send the form');
    a.type(null, '', find);
    assert.equal(names().length, 40);
    unwritten(a);
  });
  await each(t, places, async (t, k, show) => {
    assert.equal(show(await start(t, k, 9)).querySelector('.opt-find'), null);
  });
  const a = await start(t, 'select');
  a.delta([option('select', 'ΟΔΟΣ', { ref: MANY[0], ver: '20' })]);
  a.press(a.cell('one', 'select'), 'Enter');
  a.type(null, 'ΟΔΟΣ', pop(a).querySelector('.opt-find'));
  assert.equal(pop(a).querySelectorAll('.opt').find((o) => o.textContent === 'ΟΔΟΣ').closest('[hidden]'), null, 'letters compare as in a filter');
});
