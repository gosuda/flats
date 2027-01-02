// The date field: a text with pickers for the day and the time, the same in a
// filter, a table cell and the row panel. The text is the value, and one visit
// to the field is one write.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, view, row, property, address, settled, P, R, V } from './rows.mjs';
import { fire, removals } from './dom.mjs';
import { valueEntry } from '../dbschema.js';

const each = async (t, cases, run) => { for (const c of cases) await t.test(c[0], (t) => run(t, ...c.slice(1))); };
const WHEN = '2026-12-31T09:08:07';
const at = (date) => ({ rows: [row('one', { title: 'One', number: '3', select: null, date }), row('two', { title: 'Two', number: '9' })] });

const entryIn = (host) => {
  const [day, timed, time] = host.querySelectorAll('.date-parts input');
  const text = host.querySelector('.cell-input');
  const pick = (el, value) => { el.focus(); el.value = value; fire(el, 'input'); };
  return {
    text, day, time, timed, pick,
    // tick changes the Time box, and like Safari it moves no focus.
    tick: (on) => { timed.checked = on; fire(timed, 'change'); },
    shows: () => [text.value, day.value, timed.checked, time.hidden ? null : time.value],
  };
};
const pop = (a) => a.db().querySelector('.db-pop');
const inCell = (a, name = 'one') => { a.press(a.cell(name, 'date'), 'Enter'); return entryIn(pop(a)); };
const inPanel = (a) => entryIn(a.field('date'));
const written = (a) => a.edits().map((e) => e[2]);

test('the pickers show the date of the text and nothing for another text', async (t) => {
  await open(t);
  const field = (value) => {
    const e = valueEntry({ type: 'date', name: 'Due' }, value, { save() {}, cancel() {} });
    document.body.append(...e.nodes);
    return Object.assign(entryIn(e.nodes[0]), { e });
  };
  assert.deepEqual(field(null).shows(), ['', '', false, null]);
  assert.deepEqual(field('2026-12-31').shows(), ['2026-12-31', '2026-12-31', false, null]);
  assert.deepEqual(field(WHEN).shows(), [WHEN, '2026-12-31', true, '09:08:07']);
  assert.equal(field(WHEN).time.getAttribute('step'), '1', 'the field shows seconds');
  assert.equal(field('2026-12-31T09:08:00').time.getAttribute('step'), '60');
  const f = field(WHEN);
  for (const [text, day, timed, time] of [
    ['2027-01-02', '2027-01-02', false, null], ['2027-01-02T10:00:00', '2027-01-02', true, '10:00:00'],
    ['2027-01-0', '', true, ''], ['tomorrow', '', true, ''], ['2027-02-30', '', true, ''], ['', '', true, ''], [' 2027-01-03 ', '2027-01-03', false, null],
  ]) {
    f.text.value = text;
    fire(f.text, 'input');
    assert.deepEqual(f.shows(), [text, day, timed, time]);
  }
  assert.equal(f.day.getAttribute('aria-label'), 'Day');
  assert.equal(f.time.getAttribute('aria-label'), 'Time of day');
  assert.equal(f.day.getAttribute('max'), '9999-12-31', 'a year has four digits');
});

test('a picker changes only its own part of the text', async (t) => {
  await open(t);
  await each(t, [
    ['a new day keeps the time with its seconds', WHEN, (f) => f.pick(f.day, '2027-02-03'), '2027-02-03T09:08:07'],
    ['a new day without a time', '2026-12-31', (f) => f.pick(f.day, '2027-02-03'), '2027-02-03'],
    ['a new time keeps the day', WHEN, (f) => f.pick(f.time, '10:20'), '2026-12-31T10:20:00'],
    ['a new time with seconds', WHEN, (f) => f.pick(f.time, '10:20:30'), '2026-12-31T10:20:30'],
    ['a first time', '2026-12-31', (f) => { f.tick(true); assert.deepEqual(f.shows(), ['2026-12-31', '2026-12-31', true, '']); f.pick(f.time, '10:20'); }, '2026-12-31T10:20:00'],
    ['no time any more', WHEN, (f) => f.tick(false), '2026-12-31'],
    ['Time off and on again', WHEN, (f) => { f.tick(false); f.tick(true); assert.equal(f.time.value, ''); }, '2026-12-31'],
    ['a day for a time that was chosen first', null, (f) => { f.tick(true); f.pick(f.time, '10:20'); assert.equal(f.text.value, ''); f.pick(f.day, '2027-02-03'); }, '2027-02-03T10:20:00'],
    ['a day over a text that is no date', 'soon', (f) => f.pick(f.day, '2027-02-03'), '2027-02-03'],
    ['a day that is emptied', WHEN, (f) => f.pick(f.day, ''), WHEN],
    ['a year that is half typed', WHEN, (f) => { for (const y of ['0002', '0020', '0202']) f.pick(f.day, `${y}-12-31`); }, WHEN],
    ['the whole year', WHEN, (f) => { for (const y of ['0002', '0020', '0202', '2027']) f.pick(f.day, `${y}-12-31`); }, '2027-12-31T09:08:07'],
    ['a year of five digits', WHEN, (f) => f.pick(f.day, '12027-01-01'), WHEN],
    ['a time that is emptied', WHEN, (f) => f.pick(f.time, ''), WHEN],
    ['a time without a day', null, (f) => { f.tick(true); f.pick(f.time, '10:20'); }, ''],
    ['Time off without a day', 'soon', (f) => { f.tick(true); f.tick(false); }, 'soon'],
  ], (t, value, act, expected) => {
    const e = valueEntry({ type: 'date', name: 'Due' }, value === 'soon' ? null : value, { save() {}, cancel() {} });
    document.body.append(...e.nodes);
    const f = entryIn(e.nodes[0]);
    if (value === 'soon') { f.text.value = value; fire(f.text, 'input'); }
    act(f);
    assert.equal(f.text.value, expected);
    assert.equal(e.typed, expected !== (value === 'soon' ? '' : value ?? ''));
  });
});

test('a date cell opens at the cell and saves or discards with the keyboard', async (t) => {
  const a = await open(t, at('2026-12-31'));
  const f = inCell(a);
  assert.equal(pop(a).getAttribute('aria-label'), 'Due');
  a.focused(f.text, 'a date is typed as before');
  a.type('date', '2027-01-05', f.text);
  a.press(f.text, 'Enter');
  assert.equal(pop(a), null);
  assert.deepEqual(a.edits(), [['one', 'date', '2027-01-05']]);
  a.focused(a.cell('one', 'date'));
  assert.equal(a.cell('one', 'date').textContent, '2027-01-05');

  const g = inCell(a);
  g.pick(g.day, '2028-01-01');
  const esc = a.press(g.day, 'Escape');
  assert.equal(esc.defaultPrevented, true);
  assert.equal(pop(a), null);
  a.focused(a.cell('one', 'date'));
  assert.equal(a.edits().length, 1, 'Esc writes nothing');

  const h = inCell(a);
  h.pick(h.day, '2028-01-01');
  assert.equal(a.press(h.day, 'Enter').defaultPrevented, true);
  assert.deepEqual(written(a), ['2027-01-05', '2028-01-01'], 'Enter saves from every part');
  a.focused(a.cell('one', 'date'));

  const i = inCell(a);
  a.press(a.type('date', 'soon', i.text), 'Enter');
  assert.match(pop(a).querySelector('.db-error').textContent, /YYYY-MM-DD/);
  assert.equal(i.text.getAttribute('aria-invalid'), 'true');
  a.press(a.type('date', '', i.text), 'Enter');
  assert.deepEqual(written(a).at(-1), null, 'an empty text empties the cell');
});

test('leaving a date cell saves a changed date once, in every way', async (t) => {
  const ways = [
    ['the focus moves on', (a) => a.cell('two').focus()],
    ['a press outside', (a) => fire(a.cell('two'), 'pointerdown')],
    ['another view', (a) => a.tab('By score').click()],
    ['another page', async () => { location.hash = address(null, 'b'); await settled(); }],
    ['the host deletes the view', (a) => a.gone(V.table)],
    ['another popover', (a) => a.button('Add filter', a.db()).click()],
    ['the table becomes a board', (a) => a.delta([view('table', { display: { layout: 'kanban', group_by: P.select, visible: [P.date], show_empty: true } }, { ver: '20' })])],
    ['its column goes', (a) => a.delta([view('table', { display: { layout: 'table', visible: [P.title, P.text], widths: [] } }, { ver: '20' })])],
  ];
  for (const tells of [true, false]) await each(t, ways.map(([name, act]) => [`${name}${tells ? '' : ', without a blur event'}`, act]), async (t, act) => {
    const a = await open(t, at('2026-12-31'));
    removals.tell = tells;
    const f = inCell(a);
    f.pick(f.day, '2027-02-03');
    f.tick(true);
    f.pick(f.time, '10:20');
    assert.deepEqual(a.ops(), [], 'nothing is written on the way');
    await act(a);
    assert.deepEqual(a.edits(), [['one', 'date', '2027-02-03T10:20:00']]);
    assert.deepEqual(a.notices(), []);
    assert.equal(pop(a)?.querySelector('.date-entry') ?? null, null);
  });
  await t.test('nothing was changed', async (t) => {
    const a = await open(t, at(WHEN));
    const f = inCell(a);
    f.pick(f.day, '2026-12-31');
    a.cell('two').focus();
    assert.deepEqual(a.ops(), []);
  });
  await t.test('a text that is no date is dropped, as in every cell', async (t) => {
    const a = await open(t, at(WHEN));
    a.type('date', 'soon', inCell(a).text);
    a.cell('two').focus();
    assert.deepEqual([a.ops(), a.notices(), pop(a)], [[], [], null]);
  });
});

// pressOn gives the focus to what takes it when the mouse goes down on el.
const pressOn = (el) => {
  fire(el, 'pointerdown');
  while (el.getAttribute('tabindex') === null) el = el.parentNode;
  el.focus();
};

test('going from one part to another does not leave the field, also over a part that takes no focus', async (t) => {
  for (const show of [inCell, inPanel]) {
    const a = await open(t, { ...at('2026-12-31'), hash: show === inPanel ? address('one') : undefined });
    const f = show(a);
    f.pick(f.day, '2027-02-03');
    // Safari gives no focus to a checkbox on a click, so the day loses it to nothing.
    fire(f.timed, 'pointerdown');
    f.day.blur();
    f.tick(true);
    assert.deepEqual(a.ops(), []);
    f.day.focus();
    pressOn(f.timed.parentNode); // the word Time
    assert.deepEqual(a.ops(), []);
    f.pick(f.time, '10:20');
    f.text.focus();
    assert.deepEqual(a.ops(), []);
    a.app.titleEl.focus();
    assert.deepEqual(a.edits(), [['one', 'date', '2027-02-03T10:20:00']], 'one write for one visit');
  }
});

test('a press outside leaves the field when the focus is on nothing', async (t) => {
  const a = await open(t, { ...at('2026-12-31'), hash: address('one') });
  const f = inPanel(a);
  f.pick(f.day, '2027-02-03');
  f.day.blur();
  fire(f.timed, 'pointerdown');
  assert.deepEqual(a.ops(), []);
  fire(a.field('number'), 'pointerdown');
  assert.deepEqual(a.edits(), [['one', 'date', '2027-02-03']]);
});

test('a press on the frame of the popover keeps the date open', async (t) => {
  const a = await open(t, at('2026-12-31'));
  const f = inCell(a);
  f.pick(f.day, '2027-02-03');
  fire(pop(a), 'pointerdown');
  assert.equal(fire(pop(a), 'mousedown').defaultPrevented, true, 'the browser moves no focus');
  assert.equal(fire(f.day, 'mousedown').defaultPrevented, false);
  a.focused(f.day);
  a.press(f.day, 'Escape');
  assert.deepEqual([pop(a), a.ops()], [null, []]);
});

test('the undo keys take back a picked date first, and then the last edit', async (t) => {
  const undo = (a, el) => { el.focus(); return a.press(el, 'z', { metaKey: true }); };
  for (const show of [inCell, inPanel]) {
    const a = await open(t, { ...at(WHEN), hash: show === inPanel ? address('one') : undefined });
    const f = show(a);
    for (const [part, value] of [['day', '2027-02-03'], ['time', '10:20'], ['timed', null]]) {
      if (value) f.pick(f[part], value); else f.tick(false);
      assert.notEqual(f.text.value, WHEN);
      assert.equal(undo(a, f[part]).defaultPrevented, true);
      assert.deepEqual(f.shows(), [WHEN, '2026-12-31', true, '09:08:07']);
      assert.deepEqual(a.ops(), [], 'nothing was saved yet');
    }
    for (const [part, props] of [['day', { metaKey: true }], ['time', { ctrlKey: true }], ['timed', { metaKey: true, shiftKey: true }]]) {
      f[part].focus();
      a.press(f[part], 'z', props);
    }
    assert.deepEqual(a.ops().map((o) => o.op), ['undo', 'undo', 'redo']);
    f.pick(f.day, '2027-02-03');
    a.press(f.day, 'z', { metaKey: true, shiftKey: true });
    assert.equal(f.text.value, '2027-02-03T09:08:07', 'redo takes nothing back');
    assert.equal(undo(a, f.text).defaultPrevented, false, 'the text has its own undo');
    assert.equal(a.ops().filter((o) => o.op === 'undo').length, 2);
  }
});

test('an open date follows its cell, and the undo key shows the date of now', async (t) => {
  let ver = 30;
  const theirs = (a, date, cells) => a.delta([row('one', { title: 'One', number: '3', select: null, date, ...cells }, { ver: String(++ver) })]);
  for (const show of [inCell, inPanel]) {
    const a = await open(t, { ...at(WHEN), hash: show === inPanel ? address('one') : undefined });
    const f = show(a);
    f.day.focus();
    theirs(a, '2027-02-03');
    assert.deepEqual(f.shows(), ['2027-02-03', '2027-02-03', false, null], 'as after an undo');
    a.focused(f.day);
    f.pick(f.day, '2027-02-04');
    theirs(a, '2030-05-05T06:07:00');
    assert.equal(f.text.value, '2027-02-04');
    a.press(f.day, 'z', { metaKey: true });
    assert.deepEqual(f.shows(), ['2030-05-05T06:07:00', '2030-05-05', true, '06:07:00']);
    theirs(a, WHEN);
    assert.equal(f.text.value, WHEN, 'also back to a date that it showed before');
    theirs(a, '2030-05-05');
    f.timed.checked = true;
    f.pick(f.time, '10:00');
    a.press(f.time, 'Enter');
    assert.deepEqual(written(a), ['2030-05-05T10:00:00']);
    assert.deepEqual(a.ops().map((o) => o.op), ['set_cell'], 'nothing was undone');
  }
  const a = await open(t, { rows: [row('one', { title: 'One' })] });
  const f = inCell(a);
  f.day.focus();
  let [writes, day] = [0, ''];
  const { set, get } = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(f.day), 'value') ?? {};
  Object.defineProperty(f.day, 'value', { configurable: true, get() { return get ? get.call(this) : day; }, set(v) { writes++; day = v; set?.call(this, v); } });
  a.delta([row('one', { title: 'Another' }, { ver: '20' })]);
  assert.equal(writes, 0, 'a half typed day stays, because the browser clears it with every new value');
  theirs(a, '2027-02-03');
  theirs(a, '2027-02-03', { title: 'Third' });
  assert.equal(writes, 1);
  theirs(a, null);
  assert.equal(f.text.value, '', 'also back to what it was at first');
  a.gone(R.one);
  assert.deepEqual([pop(a), a.ops(), a.notices()], [null, [], []], 'the row is gone and nothing was entered');
});

test('a time that is picked before its day stays when someone else changes the date', async (t) => {
  for (const show of [inCell, inPanel]) {
    const start = async () => {
      const a = await open(t, { ...at(null), hash: show === inPanel ? address('one') : undefined });
      if (show === inPanel) a.app.panel.foldBtn.click();
      const f = show(a);
      f.tick(true);
      f.pick(f.time, '10:20');
      a.delta([row('one', { title: 'One', number: '3', select: null, date: '2030-05-05' }, { ver: '30' })]);
      assert.deepEqual(f.shows(), ['', '', true, '10:20']);
      a.focused(f.time);
      return { a, f };
    };
    const { a, f } = await start();
    f.pick(f.day, '2027-02-03');
    a.press(f.day, 'Enter');
    assert.deepEqual(written(a), ['2027-02-03T10:20:00']);
    const b = await start();
    b.a.press(b.f.time, 'z', { metaKey: true });
    assert.deepEqual(b.f.shows(), ['2030-05-05', '2030-05-05', false, null], 'the undo key takes it back');
    const c = await start();
    c.a.press(c.f.time, 'Enter');
    if (show === inPanel) assert.deepEqual(c.f.shows(), ['2030-05-05', '2030-05-05', false, null]);
    assert.deepEqual([b.a.ops(), c.a.ops(), c.a.notices()], [[], [], []], 'a time alone is no date');
    if (show === inCell) continue;
    const d = await start();
    d.a.delta([row('one', { title: 'One', number: '3', select: null, date: '2031-01-01' }, { inc: '40', ver: '40' })]);
    assert.deepEqual(d.f.shows(), ['2031-01-01', '2031-01-01', false, null], 'the row was deleted and came back');
    assert.deepEqual(d.a.notices(), []);
  }
});

test('nothing listens for a press after a date was left', async (t) => {
  const a = await open(t, at('2026-12-31'));
  const count = () => document.listeners.get('pointerdown')?.length ?? 0;
  const before = count();
  inCell(a);
  assert.ok(count() > before);
  fire(a.cell('two'), 'pointerdown');
  fire(a.cell('two'), 'pointerup');
  assert.equal(count(), before);
});

test('a date cell that was closed does not close what opens after it', async (t) => {
  const a = await open(t, at('2026-12-31'));
  a.press(inCell(a).text, 'Enter');
  a.press(a.cell('one', 'select'), 'Enter');
  const option = pop(a).querySelector('button');
  fire(option, 'pointerdown');
  assert.ok(option.isConnected, 'the options stay under the pointer');
  a.delta([view('table', { display: { layout: 'table', visible: [P.title, P.text, P.date], widths: [] } }, { ver: '20' })]);
  assert.ok(option.isConnected, 'also when the table gets another column');
});

test('the panel keeps a date that is typed over the changes of others and offers back what is no date', async (t) => {
  const a = await open(t, { ...at('2026-12-31'), hash: address('one') });
  const f = inPanel(a);
  f.pick(f.day, '2027-02-03');
  a.delta([row('one', { title: 'One', date: '2030-01-01' }, { inc: '5', ver: '20' })]);
  assert.equal(f.text.value, '2027-02-03');
  a.press(f.day, 'Escape');
  assert.deepEqual(f.shows(), ['2030-01-01', '2030-01-01', false, null], 'Esc shows the value of now');
  a.press(f.day, 'Escape', { repeat: true });
  assert.ok(a.app.row, 'and leaves the panel open, also when the key is held');
  a.type('date', 'soon', f.text);
  a.app.titleEl.focus();
  assert.match(a.field('date').querySelector('.db-error').textContent, /YYYY-MM-DD/);
  a.press(f.text, 'Escape');
  a.type('date', 'later', f.text);
  a.button('Close').click();
  assert.deepEqual(a.notices(), [['Your edit of Due was not saved.', 'later']]);
  assert.deepEqual(a.edits(), []);
});

test('a filter takes a date from the pickers', async (t) => {
  const a = await open(t, { items: [view('table', { filter: [{ property: P.date, op: 'after', value: WHEN }] })] });
  a.db().querySelector('.chip-edit').click();
  const f = entryIn(pop(a));
  assert.deepEqual(f.shows(), [WHEN, '2026-12-31', true, '09:08:07']);
  f.pick(f.day, '2027-02-03');
  a.press(f.day, 'Enter');
  assert.deepEqual(a.ops(), []);
  a.button('Save for everyone', a.db()).click();
  assert.deepEqual(a.ops().map((o) => o.definition.filter[0].value), ['2027-02-03T09:08:07']);
  assert.equal(pop(a), null);
});

test('the undo key in a filter takes back what was typed or picked, and then the last edit', async (t) => {
  const a = await open(t, { items: [view('table', { filter: [{ property: P.date, op: 'after', value: WHEN }] })] });
  const undone = (f, start, act, el) => {
    act();
    assert.notDeepEqual(f.shows(), start);
    el.focus();
    assert.equal(a.press(el, 'z', { metaKey: true }).defaultPrevented, true);
    assert.deepEqual(f.shows(), start);
    assert.ok(pop(a), 'the form stays open');
  };
  a.db().querySelector('.chip-edit').click();
  let f = entryIn(pop(a));
  let start = f.shows();
  undone(f, start, () => f.pick(f.day, '2027-02-03'), f.day);
  undone(f, start, () => f.pick(f.time, '10:20'), f.time);
  undone(f, start, () => a.type(null, '2030-01-01', f.text), f.timed);
  a.press(f.day, 'Escape');
  a.button('Add filter', a.db()).click();
  const property = pop(a).querySelector('select');
  property.value = P.date;
  fire(property, 'change');
  f = entryIn(pop(a));
  start = f.shows();
  assert.equal(start[0], '');
  undone(f, start, () => f.pick(f.day, '2027-02-03'), f.day);
  undone(f, start, () => { f.tick(true); f.pick(f.time, '10:20'); }, f.time);
  undone(f, start, () => f.pick(f.day, '0002-02-03'), f.day);
  for (const el of [f.day, f.time]) {
    el.validity.badInput = true;
    assert.equal(a.press(el, 'z', { metaKey: true }).defaultPrevented, true);
    assert.deepEqual(a.ops(), []);
    el.validity.badInput = false; // the browser empties the field with its value
  }
  a.press(f.day, 'z', { metaKey: true });
  assert.deepEqual(a.ops().map((o) => o.op), ['undo']);
});

test('the undo key on a picker whose value is saved reverses the last edit', async (t) => {
  const a = await open(t, { ...at('2026-12-31T09:08:07'), hash: address('one') });
  const f = inPanel(a);
  f.pick(f.time, '10:20');
  a.press(f.time, 'Enter');
  assert.deepEqual(written(a), ['2026-12-31T10:20:00']);
  const undoes = () => {
    const before = a.ops().length;
    a.press(f.day, 'z', { metaKey: true });
    assert.deepEqual(a.ops().slice(before).map((o) => o.op), ['undo']);
  };
  undoes();
  a.ack();
  a.delta([row('one', { title: 'One', date: null }, { inc: '5', ver: '20' })]);
  assert.deepEqual(f.shows(), ['', '', true, ''], 'the Time box stays ticked when someone empties the date');
  undoes();
});

test('others see which date is edited', async (t) => {
  const a = await open(t, at('2026-12-31'));
  inCell(a);
  a.timers.advance(50);
  const { edit } = a.socket().frames('presence').at(-1);
  assert.deepEqual([edit.row.id, edit.property.id], [R.one, P.date]);
});

test('a date cell stays open when someone else changes the table around it', async (t) => {
  const shown = [P.title, P.number, P.select, P.date, P.url];
  await each(t, [
    ['the wrapping', { visible: shown, wrap: false, widths: [] }],
    ['a width', { visible: shown, widths: [{ property: P.title, px: 400 }] }],
    ['a new column', { visible: [P.title, P.text, ...shown.slice(1)], widths: [] }],
  ], async (t, display) => {
    const a = await open(t, at(null));
    const f = inCell(a);
    f.tick(true);
    f.pick(f.time, '10:20');
    const { left, top } = pop(a).style;
    Object.assign(pop(a).style, { left: '', top: '' });
    a.delta([view('table', { display: { layout: 'table', ...display } }, { ver: '20' })]);
    assert.deepEqual([pop(a)?.contains(f.time), f.time.value, a.ops()], [true, '10:20', []]);
    assert.ok(left && top);
    assert.deepEqual([pop(a).style.left, pop(a).style.top], [left, top], 'it is at its cell again');
    f.pick(f.day, '2027-02-03');
    a.press(f.day, 'Enter');
    assert.deepEqual(a.edits(), [['one', 'date', '2027-02-03T10:20:00']]);
    a.focused(a.cell('one', 'date'));
  });
  await t.test('and at its place while its row is scrolled out of sight', async (t) => {
    const a = await open(t, at(null));
    inCell(a);
    Object.assign(pop(a).style, { left: '7px', top: '7px' });
    const any = Object.getPrototypeOf(a.cell('one'));
    const rect = any.getBoundingClientRect;
    t.mock.method(any, 'getBoundingClientRect', function () { return this.tagName === 'TD' ? { ...rect.call(this), top: -100, bottom: -76 } : rect.call(this); });
    a.delta([view('table', { display: { layout: 'table', visible: shown, widths: [{ property: P.title, px: 400 }] } }, { ver: '20' })]);
    assert.deepEqual([pop(a)?.style.left, pop(a)?.style.top], ['7px', '7px']);
  });
  await t.test('but not when its column gets another type', async (t) => {
    const a = await open(t, at(null));
    inCell(a);
    a.delta([{ ...property('date', { type: 'text' }), ver: '20' }]);
    assert.equal(pop(a), null);
  });
});

test('a press that saves a date moves no row before the release', async (t) => {
  const byDate = view('table', { sort: [{ property: P.date, direction: 'asc' }] });
  const rows = [row('one', { title: 'One', date: '2026-01-01' }), row('two', { title: 'Two', date: '2026-02-01' }), row('three', { title: 'Three', date: '2026-03-01' })];
  const order = (a) => a.db().querySelectorAll('tr[data-row] td.title').map((td) => td.textContent.replace('Open', ''));
  const places = [
    ['in a cell', undefined, inCell, (a) => a.cell('three')],
    ['in a cell, pressed on that cell', undefined, inCell, (a) => a.cell('one', 'date')],
    ['in the row panel', address('one'), inPanel, (a) => a.cell('three')],
  ];
  // Without a worker the saved date sorts the rows within the press itself.
  await each(t, [true, false].flatMap((worker) => places.map(([name, ...rest]) => [worker ? name : `${name}, without a worker`, worker, ...rest])), async (t, worker, hash, show, target) => {
    const a = await open(t, { hash, rows, items: [byDate], worker });
    const f = show(a);
    f.pick(f.day, '2026-04-01');
    const el = target(a);
    fire(el, 'pointerdown');
    await settled();
    assert.deepEqual([a.edits(), order(a), el.isConnected], [[['one', 'date', '2026-04-01']], ['One', 'Two', 'Three'], true]);
    fire(el, 'pointerup');
    t.mock.timers.tick(1);
    await settled();
    assert.deepEqual(order(a), ['Two', 'Three', 'One']);
  });
});

test('the browser warns before a reload while a cell has unsaved text', async (t) => {
  const warns = () => fire(document.body, 'beforeunload', {}).defaultPrevented;
  for (const [k, text] of [['date', '2027-02-03'], ['number', '12']]) {
    const a = await open(t, at('2026-12-31'));
    a.press(a.cell('one', k), 'Enter');
    assert.equal(warns(), false, 'an open cell alone is nothing to lose');
    a.type(k, text, a.cellInput('one', k));
    assert.equal(warns(), true, k);
    a.press(a.cellInput('one', k), 'Escape');
    assert.equal(warns(), false);
  }
});

test('Esc in the panel first takes back what was only picked', async (t) => {
  const a = await open(t, { ...at(null), hash: address('one') });
  a.unfold();
  const f = inPanel(a);
  f.tick(true);
  f.pick(f.time, '10:20');
  a.press(f.time, 'Escape');
  a.isOpen('one');
  assert.deepEqual(f.shows(), ['', '', false, null]);
  a.focused(f.text, 'the time does not show any more');
  a.press(f.text, 'Escape');
  a.isClosed();
  assert.deepEqual(written(a), []);
});
