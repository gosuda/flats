// Tables that do not wrap, the fixed title and what has the focus beside it,
// the width of the title, and the chips at phone width.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, view, row, keyOf, O, P } from './rows.mjs';
import { fire, resize, resized, task } from './dom.mjs';
import { share } from './filters.mjs';

const each = async (t, cases, run) => { for (const [name, ...args] of cases) await t.test(name, (t) => run(t, ...args)); };
const ALL = [P.title, P.number, P.select, P.date, P.url];
const shape = (over = {}) => ({ display: { layout: 'table', visible: ALL, widths: [], ...over } });
const ONE_LINE = shape({ wrap: false });
const pop = (a) => a.db().querySelector('.db-pop');
const table = (a) => a.db().querySelector('.tablewrap');
const oneLine = (a) => table(a).classList.contains('oneline');
const written = (a) => a.ops().filter((o) => ['set_view', 'create_view'].includes(o.op)).map((o) => o.definition.display);
const wrapBox = (a) => pop(a).querySelectorAll('label').find((l) => l.textContent === 'Wrap text')?.querySelector('input');
const settings = (a) => a.button('View settings', a.db()).click();
const press = (el, checked) => { el.checked = checked; fire(el, 'change'); };

test('a view says whether it wraps, and one that says nothing wraps', async (t) => {
  await each(t, [['nothing', {}, true], ['wrap: true', { wrap: true }, true], ['wrap: false', { wrap: false }, false]], async (t, display, wraps) => {
    const a = await open(t, { items: [view('table', shape(display))] });
    assert.equal(oneLine(a), !wraps);
    settings(a);
    assert.equal(wrapBox(a).checked, wraps);
    press(wrapBox(a), !wraps);
    assert.equal(oneLine(a), wraps, 'it shows at once');
    const [display2] = written(a);
    assert.equal(display2.wrap, wraps ? false : undefined, 'and wrap: true is not written');
    assert.equal('wrap' in display2, wraps);
  });
});

test('a board has no setting for it', async (t) => {
  const a = await open(t);
  a.tab('Board').click();
  settings(a);
  assert.ok(wrapBox(a).closest('label').hidden);
});

test('every other change of a view keeps the setting', async (t) => {
  const heading = (a, k) => a.db().querySelector(`th[data-prop="${P[k]}"]`);
  const menu = (a, k, item) => { heading(a, k).querySelector('.th-name').click(); a.button(item, pop(a)).click(); };
  await each(t, [
    ['a sort', (a) => { menu(a, 'number', 'Sort ascending'); share(a); }],
    ['a hidden column', (a) => menu(a, 'number', 'Hide in this view')],
    ['a moved column', (a) => menu(a, 'number', 'Move right')],
    ['a width', (a) => { const grip = heading(a, 'number').querySelector('.col-resize'); grip.focus(); a.press(grip, 'ArrowRight'); a.press(grip, 'Enter'); }],
    ['a removed filter', (a) => { a.button('Remove filter Status is Todo', a.db()).click(); share(a); }, { filter: [{ property: P.select, op: 'is', value: O.todo }] }],
    ['a grouping', (a) => { settings(a); const by = pop(a).querySelectorAll('select').find((s) => s.getAttribute('aria-label') === 'Group by'); by.value = P.select; fire(by, 'change'); }],
    ['a new name', (a) => { settings(a); const name = pop(a).querySelector('input'); name.value = 'Other'; fire(name, 'change'); }],
    ['a copy', (a) => { a.tab('All').click(); a.button('Duplicate', pop(a)).click(); }],
  ], async (t, act, over = {}) => {
    const a = await open(t, { items: [view('table', { ...ONE_LINE, ...over })] });
    act(a);
    const [display, ...more] = written(a);
    assert.equal(display?.wrap, false, JSON.stringify(a.ops()));
    assert.equal(more.length, 0);
    const b = await open(t, { items: [view('table', over)] });
    act(b);
    assert.ok(!('wrap' in written(b)[0]), 'and a view that wraps still says nothing');
  });
});

test('a table that a person adds does not wrap', async (t) => {
  const a = await open(t);
  a.button('Add view', a.db()).click();
  a.button('Table', pop(a)).click();
  assert.equal(written(a)[0].wrap, false);
  assert.equal(oneLine(a), true);
});

test('what stands at the end of a cell is one part, with Open first', async (t) => {
  const a = await open(t, { items: [view('table', ONE_LINE)] });
  a.presence('Joon', 'one', 'title');
  const end = a.cell('one').querySelector('.cell-end');
  assert.deepEqual(end.children.map((x) => x.className), ['row-open', 'presence']);
  a.presence('Joon', 'one', 'number');
  assert.deepEqual(a.cell('one', 'number').querySelector('.cell-end').children.map((x) => x.className), ['presence']);
  assert.equal(a.cell('two', 'number').querySelector('.cell-end'), null);
});

// ---- Places ----

// layout gives the parts of the table the places of a box that is box px wide
// inside. The handles are 32 px wide and stay at the left edge. The title stays
// beside them, or at the right edge, as in the style sheet.
function layout(a, box, part = 0.6) {
  const proto = Object.getPrototypeOf(document.body);
  const plain = proto.getBoundingClientRect;
  // A table that is drawn anew starts at its left end.
  const lefts = new WeakMap();
  const leftOf = () => lefts.get(table(a)) ?? 0;
  const columns = () => {
    const list = table(a).querySelectorAll('col[data-prop]').map((c) => {
      const [, px, most] = /^(?:min\()?(\d+)px(, var\(--title-most\)\))?$/.exec(c.style.width);
      return { id: c.dataset.prop, title: !!most, width: most ? Math.min(px, Math.floor(box * part)) : Number(px) };
    });
    let x = 32;
    for (const c of list) { c.x = x; x += c.width; }
    return Object.assign(list, { most: Math.max(0, x + 44 - box) });
  };
  Object.defineProperty(proto, 'clientWidth', { configurable: true, get() { return this.matches('.tablewrap, .db-body') ? box : 0; } });
  Object.defineProperty(proto, 'scrollLeft', { configurable: true, get() { return lefts.get(this) ?? 0; }, set(v) { if (this !== table(a)) return; assert.ok(Number.isFinite(v), `scrolled to ${v}`); lefts.set(this, Math.max(0, Math.min(v, columns().most))); } });
  proto.getBoundingClientRect = function () {
    const left = leftOf();
    const rect = (x, width) => ({ left: x, right: x + width, width, top: 0, bottom: 24, height: 24 });
    if (!table(a)?.contains(this) || this === table(a)) return rect(0, box);
    if (this.matches('.handle-col')) return rect(0, 32);
    const cell = this.closest('[data-prop]');
    const c = cell && columns().find((x) => x.id === cell.dataset.prop);
    if (!c) return rect(-left, 32);
    const x = c.title ? Math.max(32, Math.min(c.x - left, box - c.width)) : c.x - left;
    return this.matches('.col-resize') ? rect(x + c.width - 4, 7) : rect(x, c.width);
  };
  a.scrolled = () => Math.round(table(a).scrollLeft);
  a.scroll = (v) => { table(a).scrollLeft = v; };
  // where tells how much of the focused column is hidden at its start and its
  // end. A column that is wider than the free part has to show its start.
  a.where = () => {
    const at = document.activeElement;
    const cols = columns();
    const c = cols.find((x) => x.id === at.closest('[data-prop]')?.dataset.prop);
    if (!c) return 'outside';
    if (c.title) return 'ok';
    const title = cols.find((x) => x.title);
    const [from, to] = c.x < title.x ? [32, box - title.width] : [32 + title.width, box];
    const start = c.x - leftOf();
    if (c.width > to - from) {
      if (at.matches('.col-resize')) return start + c.width - 4 >= from && start + c.width + 3 <= to ? 'ok' : `the edge is at ${start + c.width}`;
      return start === from ? 'ok' : `it starts at ${start}, not at ${from}`;
    }
    return start >= from && start + c.width <= to ? 'ok' : `${keyOf(P, c.id)} is at ${start} to ${start + c.width}, free is ${from} to ${to}`;
  };
  return () => { proto.getBoundingClientRect = plain; delete proto.clientWidth; delete proto.scrollLeft; };
}
const sizes = (over) => Object.entries(over).map(([k, px]) => ({ property: P[k], px }));
const ORDERS = {
  first: ['title', 'text', 'url', 'number', 'select', 'date', 'checkbox'],
  third: ['text', 'url', 'title', 'number', 'select', 'date', 'checkbox'],
  last: ['number', 'select', 'date', 'checkbox', 'url', 'text', 'title'],
};
const placed = async (t, order, box, { widths = { text: 420, url: 420 }, groups = {}, ...more } = {}) => {
  const a = await open(t, { items: [view('table', shape({ visible: ORDERS[order].map((k) => P[k]), widths: sizes(widths), wrap: false, ...groups }))], ...more });
  t.after(layout(a, box, more.width ? 0.5 : 0.6));
  return a;
};
const places = async (t, run) => each(t, Object.keys(ORDERS).flatMap((order) => [1000, 700, 342].map((box) => [`the title is ${order}, ${box} px`, order, box])), run);

test('the focus shows beside the title after every key', async (t) => {
  await places(t, async (t, order, box) => {
    const a = await placed(t, order, box);
    const steps = ORDERS[order].length - 1;
    a.cell('two', ORDERS[order][0]).focus();
    const walk = (...keys) => { for (const key of keys) { a.press(a.active(), key); assert.equal(a.where(), 'ok', `after ${key} at ${a.active().dataset.prop && keyOf(P, a.active().dataset.prop)}`); } };
    walk(...Array(steps).fill('ArrowRight'), ...Array(steps).fill('ArrowLeft'), 'End', 'ArrowDown', 'Home', 'ArrowUp', 'End');
  });
});

test('the focus shows beside the title in a table with groups too', async (t) => {
  await places(t, async (t, order, box) => {
    const a = await placed(t, order, box, { groups: { group_by: P.select, show_empty: true } });
    const [title, far] = [ORDERS[order][0], ORDERS[order].at(-1)];
    const stops = () => a.db().querySelectorAll('tr[data-row], tr.group').length;
    const walk = (keys, until) => {
      const seen = [];
      for (const key of keys) {
        a.press(a.active(), key);
        // The arrow keys stop at the line of a group, which is as wide as the table.
        if (!a.active().matches('.fold')) assert.equal(a.where(), 'ok', `after ${key} at ${keyOf(P, a.active().dataset.prop)}`);
        seen.push(a.active().matches('.fold') ? 'line' : a.active().closest('tr').dataset.row);
      }
      assert.equal(keyOf(P, a.active().dataset.prop), until);
      return seen;
    };
    a.db().querySelector(`tr[data-row] td[data-prop="${P[title]}"]`).focus();
    walk(Array(ORDERS[order].length - 1).fill('ArrowRight'), far);
    const down = walk(Array(stops() - 2).fill('ArrowDown'), far);
    assert.ok(down.includes('line') && new Set(down).size > 2, down.join());
    walk(['Home'], title);
    walk(Array(stops() - 2).fill('ArrowUp'), title);
    walk(['End'], far);
  });
});

test('a key shows the focus also if it was scrolled away before', async (t) => {
  await places(t, async (t, order, box) => {
    const a = await placed(t, order, box);
    const hide = () => { a.scroll(0); if (a.where() === 'ok') a.scroll(1e6); assert.notEqual(a.where(), 'ok', 'it is hidden first'); };
    a.cell('two', 'text').focus();
    hide();
    a.press(a.active(), 'Enter');
    assert.ok(a.active().matches('.cell-input'));
    assert.equal(a.where(), 'ok', 'an editor');
    hide();
    a.press(a.active(), 'x');
    assert.equal(a.where(), 'ok', 'a letter in it');
    hide();
    for (const key of ['Shift', 'Control', 'Alt', 'Meta']) a.press(a.active(), key);
    assert.notEqual(a.where(), 'ok', 'Shift, Ctrl, Alt and Cmd alone scroll nothing');
    a.press(a.active(), 'Escape');
    assert.equal(a.where(), 'ok', 'the cell again');
  });
});

test('Tab shows the headings and their edges', async (t) => {
  await places(t, async (t, order, box) => {
    const a = await placed(t, order, box);
    const stops = () => a.db().querySelectorAll('th button.th-name, th .col-resize');
    // The browser moves the focus between the press and the next task.
    const tab = (el) => task(() => { fire(a.active(), 'keydown', { key: 'Tab' }); el.focus(); });
    stops()[0].focus();
    t.mock.timers.tick(1);
    for (const el of [...stops().slice(1), ...stops().toReversed().slice(1)]) {
      tab(el);
      assert.equal(a.where(), 'ok', el.getAttribute('aria-label'));
      t.mock.timers.tick(1);
    }
  });
});

test('a press and a focus of the page itself scroll nothing, a double-click shows the editor', async (t) => {
  const a = await placed(t, 'first', 700);
  a.scroll(300);
  const cell = a.cell('two', 'text');
  fire(cell, 'pointerdown');
  cell.focus({ preventScroll: true });
  fire(document.body, 'pointerup');
  cell.click();
  t.mock.timers.tick(1);
  assert.equal(a.scrolled(), 300);
  assert.notEqual(a.where(), 'ok');
  fire(cell, 'dblclick');
  assert.ok(a.active().matches('.cell-input'));
  assert.equal(a.where(), 'ok');
  a.press(a.active(), 'Escape');
  t.mock.timers.tick(1);
  a.scroll(300);
  fire(a.cell('two', 'checkbox'), 'dblclick');
  assert.equal(a.scrolled(), 300, 'a cell without an editor');
});

test('a focus on the title does not scroll sideways', async (t) => {
  for (const order of Object.keys(ORDERS)) {
    const a = await placed(t, order, 700);
    a.scroll(300);
    a.cell('two').focus();
    a.press(a.active(), 'ArrowDown');
    a.press(a.active(), 'Enter');
    assert.equal(a.scrolled(), 300, order);
  }
});

test('after a change of the columns the focus still shows, unless the person scrolled away from it', async (t) => {
  const change = (a, over, ver) => a.delta([view('table', shape({ visible: ORDERS.first.map((k) => P[k]), widths: sizes({ text: 420, url: 420, ...over }), wrap: false }), { ver })]);
  const a = await placed(t, 'first', 700);
  document.under = null;
  a.cell('two', 'number').focus();
  a.press(a.active(), 'ArrowLeft');
  a.press(a.active(), 'ArrowRight');
  assert.equal(a.where(), 'ok');
  document.under = a.cell('two', 'number'); // it is in sight
  change(a, { text: 800 }, '20');
  t.mock.timers.tick(1);
  assert.equal(a.where(), 'ok', 'someone else made a column wider');
  a.focused(a.cell('two', 'number'));
  document.under = null; // the title stands over it
  a.scroll(0);
  change(a, { text: 700 }, '21');
  t.mock.timers.tick(1);
  assert.equal(a.scrolled(), 0, 'the person was somewhere else');
  document.under = a.cell('two', 'number');
  a.scroll(250);
  change(a, { text: 700, checkbox: 300 }, '22');
  assert.equal(a.where(), 'ok');
});

// The title is 240 px wide, so what stands behind it begins at 272 px.
test('only what a key does and what others do to the columns shows the focus', async (t) => {
  const columns = (over) => shape({ visible: ORDERS.first.map((k) => P[k]), widths: sizes({ text: 420, url: 420, ...over }), wrap: false });
  const start = async () => {
    const a = await placed(t, 'first', 1000);
    a.cell('two', 'number').focus();
    a.press(a.active(), 'ArrowLeft');
    a.press(a.active(), 'ArrowRight');
    t.mock.timers.tick(1);
    assert.equal(a.where(), 'ok');
    document.under = a.active(); // it is in sight
    return a;
  };
  const inSight = (a) => { a.focused(a.cell('two', 'number')); document.under = a.active(); };

  await t.test('a width that the mouse changes', async () => {
    const a = await start();
    const at = a.scrolled();
    fire(grip(a, 'text'), 'pointerdown', { clientX: 500 });
    fire(document, 'pointermove', { clientX: 900, buttons: 1 });
    fire(document, 'pointerup', { clientX: 900 });
    t.mock.timers.tick(1);
    assert.equal(a.ops().length, 1);
    assert.equal(a.scrolled(), at, 'the table stands still under the mouse');
    assert.notEqual(a.where(), 'ok');
    a.delta([view('table', columns({ text: 820 }), { ver: '20' })]);
    a.ack();
    inSight(a);
    a.delta([view('table', columns({ text: 700 }), { ver: '21' })]);
    t.mock.timers.tick(1);
    assert.equal(a.where(), 'ok', 'a change of someone else after it');
  });

  await t.test('a change of someone else that leaves the columns alone', async () => {
    const a = await start();
    a.scroll(1e6);
    const at = a.scrolled();
    assert.match(a.where(), /^number is at 236 /, 'a part of the cell is behind the title');
    a.delta([row('one', { title: 'Other', number: '3' }, { ver: '20' })]);
    t.mock.timers.tick(1);
    assert.equal(a.scrolled(), at);
  });

  await t.test('a column that moves with the keys', async () => {
    const a = await start();
    const heading = () => a.db().querySelector(`th[data-prop="${P.number}"] .th-name`);
    heading().focus();
    document.under = heading();
    a.queries.slow = true; // the table is drawn after the key
    for (const key of ['ArrowRight', 'ArrowRight', 'ArrowRight', 'ArrowLeft', 'ArrowLeft', 'ArrowLeft', 'ArrowLeft']) {
      a.press(a.active(), key, { altKey: true });
      t.mock.timers.tick(1);
      a.queries.answer();
      a.focused(heading());
      assert.equal(a.where(), 'ok', `after ${key}`);
      document.under = heading();
    }
  });

  await t.test('a column that moves with a space on its menu', async () => {
    const a = await start();
    a.scroll(0);
    a.db().querySelector(`th[data-prop="${P.number}"] .th-name`).click();
    const item = a.button('Move right', pop(a));
    item.focus();
    fire(item, 'keydown', { key: ' ' });
    t.mock.timers.tick(1);
    a.queries.slow = true;
    document.under = a.db().querySelector(`th[data-prop="${P.number}"] .th-name`);
    fire(item, 'keyup', { key: ' ' });
    item.click(); // the browser presses the button after the key
    t.mock.timers.tick(1);
    a.queries.answer();
    a.focused(a.db().querySelector(`th[data-prop="${P.number}"] .th-name`));
    assert.equal(a.where(), 'ok');
  });

  await t.test('an edge that the keys move', async () => {
    const a = await start();
    grip(a, 'number').focus();
    for (let i = 0; i < 60; i++) {
      a.press(a.active(), 'ArrowRight');
      assert.equal(a.where(), 'ok', `after ${i + 1} steps`);
    }
  });

  await t.test('a double-click on a date', async () => {
    const a = await start();
    const date = a.cell('two', 'date');
    a.scroll(600);
    date.focus({ preventScroll: true });
    assert.notEqual(a.where(), 'ok');
    fire(date, 'dblclick');
    assert.ok(pop(a), 'the pickers are open');
    date.focus({ preventScroll: true });
    assert.equal(a.where(), 'ok', 'and stand at the whole cell');
  });
});

test('the table stays where it was scrolled to when its columns change', async (t) => {
  const many = Array.from({ length: 60 }, (_, i) => row(`r_${'abcdefghijklmnopqrstuvwxyz'[i % 26]}${i < 26 ? 'a' : i < 52 ? 'b' : 'c'}${'q'.repeat(23)}a`, { title: `Row ${i}`, number: String(i) }, { position: `V${String(i).padStart(3, '0')}` }));
  const a = await placed(t, 'first', 700, { rows: many });
  const change = (over, ver, more) => a.delta([view('table', { ...shape({ visible: ORDERS.first.map((k) => P[k]), widths: sizes({ text: 420, url: 420, ...over }), wrap: false }), ...more }, { ver })]);
  Object.assign(table(a), { clientHeight: 400, scrollTop: 720 });
  fire(table(a), 'scroll');
  a.scroll(120);
  change({ number: 300 }, '20');
  assert.equal(table(a).scrollTop, 720);
  assert.equal(a.scrolled(), 120);
  change({ number: 300 }, '21', { sort: [{ property: P.number, direction: 'desc' }] });
  assert.equal(table(a).scrollTop ?? 0, 0, 'a first sort starts at the top');
  assert.equal(a.scrolled(), 120, 'and stays at its columns');
  Object.assign(table(a), { clientHeight: 400, scrollTop: 720 });
  fire(table(a), 'scroll');
  a.delta([view('table', { ...shape({ visible: ORDERS.first.map((k) => P[k]), widths: [], wrap: false, group_by: P.select, show_empty: true }), sort: [{ property: P.number, direction: 'desc' }] }, { ver: '22' })]);
  assert.equal(table(a).scrollTop ?? 0, 0, 'another grouping too');
});

test('a cell with the focus that is out of sight keeps it when the columns change', async (t) => {
  const many = Array.from({ length: 60 }, (_, i) => row(`r_${String(i).padStart(2, '0')}${'q'.repeat(22)}a`, { title: `Row ${i}` }, { position: `V${String(i).padStart(3, '0')}` }));
  const a = await placed(t, 'first', 700, { rows: many });
  const cell = () => a.db().querySelector(`tr[data-row="${many[2].ref.id}"] td.title`);
  cell().focus();
  Object.assign(table(a), { clientHeight: 400, scrollTop: 1440 });
  fire(table(a), 'scroll');
  a.focused(cell());
  document.under = null;
  a.delta([view('table', shape({ visible: ORDERS.first.map((k) => P[k]), widths: sizes({ number: 300 }), wrap: false }), { ver: '20' })]);
  a.focused(cell());
  assert.equal(table(a).scrollTop, 1440);
});

// ---- The width of the title ----

const grip = (a, k = 'title') => a.db().querySelector(`th[data-prop="${P[k]}"] .col-resize`);
const now = (a, k) => ['aria-valuenow', 'aria-valuemax'].map((x) => Number(grip(a, k).getAttribute(x)));
const drag = (a, dx, k) => {
  fire(grip(a, k), 'pointerdown', { clientX: 500 });
  fire(document, 'pointermove', { clientX: 500 + dx, buttons: 1 });
  const [seen] = now(a, k);
  fire(document, 'pointerup', { clientX: 500 + dx });
  return seen;
};
const saved = (a, k = 'title') => written(a).map((d) => d.widths.find((w) => w.property.id === P[k])?.px);

test('a resize of the title starts at what it can have and stops there', async (t) => {
  await each(t, [
    ['stored wider: a press', 1200, (a) => drag(a, 0), []],
    ['stored wider: past the limit', 1200, (a) => assert.equal(drag(a, 90), 600), []],
    ['stored wider: narrower', 1200, (a) => assert.equal(drag(a, -100), 500), [500]],
    ['stored wider: Enter without a step', 1200, (a) => { grip(a).focus(); a.press(grip(a), 'Enter'); }, []],
    ['stored wider: a step past the limit, and away', 1200, (a) => { grip(a).focus(); a.press(grip(a), 'ArrowRight'); a.cell('one').focus(); }, []],
    ['stored wider: a step back', 1200, (a) => { grip(a).focus(); a.press(grip(a), 'ArrowLeft'); a.press(grip(a), 'Enter'); }, [590]],
    ['stored wider: a step back and Escape', 1200, (a) => { grip(a).focus(); a.press(grip(a), 'ArrowLeft'); a.press(grip(a), 'Escape'); a.cell('one').focus(); }, []],
    ['stored narrower: past the limit', 300, (a) => assert.equal(drag(a, 900), 600), [600]],
    ['stored narrower: wider', 300, (a) => assert.equal(drag(a, 40), 340), [340]],
    ['stored narrower: there and back', 300, (a) => { grip(a).focus(); a.press(grip(a), 'ArrowRight'); a.press(grip(a), 'ArrowLeft'); a.press(grip(a), 'Enter'); }, []],
    ['two drags', 1200, (a) => { drag(a, -100); drag(a, -50); }, [500, 450]],
  ], async (t, title, act, want) => {
    const a = await placed(t, 'first', 1000, { widths: { title } });
    resized(a.app.scroll); // the box has its size only now
    assert.deepEqual(now(a), [Math.min(title, 600), 600]);
    act(a);
    assert.deepEqual(saved(a), want);
    assert.deepEqual(now(a), [want.at(-1) ?? Math.min(title, 600), 600]);
    const col = a.db().querySelector(`col[data-prop="${P.title}"]`);
    assert.equal(col.style.width, `min(${want.at(-1) ?? title}px, var(--title-most))`, 'the stored width stays, and the box limits what shows');
  });
});

test('the limit of the title follows the box, and other columns have none', async (t) => {
  const a = await placed(t, 'first', 342, { widths: { title: 240, number: 900 }, width: 400 });
  resized(a.app.scroll);
  assert.deepEqual(now(a), [171, 171], 'half of the box on a phone');
  assert.deepEqual(now(a, 'number'), [900, 1200]);
  assert.equal(drag(a, 50, 'number'), 950);
  assert.deepEqual(saved(a, 'number'), [950]);
  assert.deepEqual(saved(a, 'title'), [240], 'the title keeps what is stored');
});

// ---- Chips ----

const two = { filter: [{ property: P.select, op: 'is', value: O.todo }, { property: P.number, op: '>', value: '1' }], sort: [{ property: P.number, direction: 'asc' }] };
const fold = (a) => { const b = a.db().querySelector('.chip-fold'); return b && [b.textContent, b.getAttribute('aria-expanded'), a.db().querySelector('.chips').classList.contains('open')]; };

test('one button stands for the chips on a phone', async (t) => {
  await each(t, [
    ['nothing', {}, 'Filter and sort'],
    ['a filter', { filter: two.filter.slice(1) }, '1 filter'],
    ['a sort', { sort: two.sort }, '1 sort'],
    ['both', two, '2 filters, 1 sort'],
  ], async (t, over, text) => {
    const a = await open(t, { width: 400, items: [view('table', over)] });
    assert.deepEqual(fold(a), [text, 'false', false]);
    a.db().querySelector('.chip-fold').click();
    assert.deepEqual(fold(a), [text, 'true', true]);
    a.delta([view('table', { ...over, name: 'New name' }, { ver: '20' })]);
    assert.deepEqual(fold(a), [text, 'true', true], 'they stay open when the view changes');
    a.tab('By score').click();
    assert.deepEqual(fold(a), ['1 sort', 'false', false], 'each view has its own');
    a.tab('New name').click();
    assert.deepEqual(fold(a), [text, 'true', true]);
    a.db().querySelector('.chip-fold').click();
    assert.deepEqual(fold(a), [text, 'false', false]);
    const r = await open(t, { width: 400, access: 'public', items: [view('table', over)] });
    assert.deepEqual(fold(r), [text, 'false', false], 'a reader can add one too');
  });
});

test('the chips open when the focus has to go to one', async (t) => {
  for (const [width, opens] of [[400, true], [1360, false]]) {
    const a = await open(t, { width, items: [view('table', two)] });
    a.db().querySelector(`th[data-prop="${P.number}"] .th-name`).click();
    a.button('Filter by this property', pop(a)).click();
    const value = pop(a).querySelector('input, textarea');
    value.value = '7';
    fire(value, 'input');
    fire(pop(a).querySelector('form'), 'submit');
    assert.equal(a.ops().length, 0);
    assert.equal(fold(a)[2], opens, `${width} px`);
    assert.ok(a.active().matches('.chip-edit'), a.active().outerHTML);
  }
  const a = await open(t, { width: 400, items: [view('table', two)] });
  resize(1360);
  a.db().querySelector(`th[data-prop="${P.number}"] .th-name`).click();
  assert.equal(fold(a)[2], false);
});

test('a filter from the menu of a column that someone else hides opens the chips', async (t) => {
  const a = await open(t, { width: 400, items: [view('table')] });
  a.db().querySelector(`th[data-prop="${P.number}"] .th-name`).click();
  a.delta([view('table', shape({ visible: [P.title, P.select] }), { ver: '20' })]);
  assert.equal(fold(a)[2], false);
  a.button('Filter by this property', pop(a)).click();
  assert.equal(fold(a)[2], true, 'the form stands at the button there');
  assert.equal(pop(a).getAttribute('aria-label'), 'Add filter');
});

test('the chips stay open when the host sends everything again', async (t) => {
  const a = await open(t, { width: 400, items: [view('table', two)] });
  a.db().querySelector('.chip-fold').click();
  a.resync();
  a.all();
  assert.deepEqual(fold(a), ['2 filters, 1 sort', 'true', true]);
});
