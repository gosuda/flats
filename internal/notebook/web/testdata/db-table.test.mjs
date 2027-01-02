'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { dataTransfer, installDOM, mount } from './db-dom.mjs';
import { setup, schema, views, id, V, P, O, row, cellOf, renderedRows } from './db-fixture.mjs';
import { sortedTableNote } from '../table.js';

const SORTED_TABLE_NOTE = sortedTableNote('this view’s');
import { createVirtualRows } from '../virtual.js';

const labelled = (el, tag, label) => el.querySelectorAll(tag).find((n) => n.getAttribute('aria-label') === label) ?? null;
const NOTES = id('pr_', 9);
const button = (el, text) => el.querySelectorAll('button').find((b) => b.textContent === text || b.getAttribute('aria-label') === text);
const submitForm = (el) => el.querySelector('.db-pop form').dispatch('submit');

function drag(from, to) {
  const dt = dataTransfer();
  const start = from.dispatch('dragstart', { dataTransfer: dt });
  return { start, drop: to.dispatch('drop', { dataTransfer: dt }) };
}

test('the table exposes row count and row index to assistive technology', () => {
  const { el } = setup({ count: 500 });
  const table = el.querySelector('table');
  assert.equal(table.getAttribute('aria-rowcount'), '501', 'rows plus the header row');
  const shown = renderedRows(el);
  assert.ok(shown.length < 60, `only the viewport and overscan render, got ${shown.length}`);
  assert.equal(shown[0].getAttribute('aria-rowindex'), '2');
  assert.equal(shown[3].getAttribute('aria-rowindex'), '5');
  assert.equal(el.querySelector('thead tr').getAttribute('aria-rowindex'), '1');
});

test('keyboard navigation materializes off-screen rows', () => {
  const { el } = setup({ count: 500 });
  cellOf(el, row(0), P.title).focus();
  cellOf(el, row(0), P.title).dispatch('keydown', { key: 'End', ctrlKey: true });
  const last = cellOf(el, row(499), P.title);
  assert.ok(last, 'the last row is rendered');
  assert.equal(document.activeElement, last);
  assert.equal(last.parentNode.getAttribute('aria-rowindex'), '501');
  last.dispatch('keydown', { key: 'ArrowUp' });
  assert.equal(document.activeElement, cellOf(el, row(498), P.title));
  document.activeElement.dispatch('keydown', { key: 'ArrowRight' });
  assert.equal(document.activeElement, cellOf(el, row(498), P.status));
});

test('virtualization keeps the focused row while it scrolls out of view', () => {
  const { el } = setup({ count: 500 });
  const cell = cellOf(el, row(2), P.title);
  cell.focus();
  const scroller = el.querySelector('.tablewrap');
  scroller.scrollTop = 36 * 300;
  scroller.dispatch('scroll');
  const ids = renderedRows(el).map((r) => r.dataset.row);
  assert.ok(ids.includes(row(300)), 'the new viewport is rendered');
  assert.ok(ids.includes(row(2)), 'the focused row stays rendered');
  assert.ok(!ids.includes(row(100)), 'rows between are not');
  assert.equal(cellOf(el, row(2), P.title), cell, 'the same element, so focus survives');
  assert.equal(document.activeElement, cell);
  assert.equal(cell.parentNode.getAttribute('aria-rowindex'), '4');
});

test('an open cell editor survives a remote change to another row', () => {
  const { el, ctx, data, db, sent } = setup({ count: 50 });
  const cell = cellOf(el, row(1), P.title);
  cell.focus();
  cell.dispatch('keydown', { key: 'Enter' });
  const input = cell.querySelector('.cell-input');
  assert.equal(document.activeElement, input);
  input.value = 'Renamed';
  data.rows = data.rows.map((r) => (r.ref.id === row(5) ? { ...r, cells: { ...r.cells, [P.title]: { type: 'title', value: 'Remote' } } } : r));
  db.update(ctx);
  assert.equal(document.activeElement, input, 'the editor kept focus');
  assert.equal(document.moved, 0, 'the focused row was not moved in the DOM');
  assert.equal(cellOf(el, row(5), P.title).textContent, 'Remote');
  input.dispatch('keydown', { key: 'Enter' });
  assert.deepEqual(sent.at(-1), [{ op: 'set_cell', row: { id: row(1), inc: '7' }, cell: { property: { id: P.title, inc: '7' }, value: 'Renamed' } }]);
});

test('typed cell editors refuse invalid input and write canonical values', () => {
  const { el, sent } = setup();
  const edit = (prop, text) => {
    const cell = cellOf(el, row(0), prop);
    cell.focus();
    cell.dispatch('keydown', { key: 'Enter' });
    const host = prop === P.due ? el.querySelector('.db-pop') : cell; // a date opens at its cell
    const input = host.querySelector('.cell-input');
    input.value = text;
    input.dispatch('keydown', { key: 'Enter' });
    return host;
  };
  const bad = edit(P.score, '12abc');
  assert.equal(bad.querySelector('input').getAttribute('aria-invalid'), 'true');
  assert.match(bad.querySelector('.db-error').textContent, /number/);
  assert.equal(sent.length, 0);
  bad.querySelector('input').dispatch('keydown', { key: 'Escape' });
  edit(P.score, '+001.50e1');
  assert.equal(sent.at(-1)[0].cell.value, '15');
  const impossible = edit(P.due, '2023-02-29');
  assert.equal(sent.length, 1, 'an impossible date is refused');
  impossible.querySelector('.cell-input').dispatch('keydown', { key: 'Escape' });
  edit(P.due, '2024-02-29T23:59:59');
  assert.equal(sent.at(-1)[0].cell.value, '2024-02-29T23:59:59');
  cellOf(el, row(0), P.done).querySelector('input').dispatch('change', { target: { checked: true } });
  assert.deepEqual(sent.at(-1)[0].cell, { property: { id: P.done, inc: '7' }, value: true });
});

const LINES = 'first line\nsecond line\n\nthird line';

// linesSetup renders the table with a text column whose first cell, like the
// title beside it, holds text with line breaks.
function linesSetup(text = LINES) {
  const all = schema();
  all.properties.push({ ref: { id: NOTES, inc: '7' }, definition: { name: 'Notes', type: 'text' }, options: [] });
  const shown = views();
  shown[0].definition.display.visible.push({ id: NOTES, inc: '7' });
  const t = setup({ schema: all, views: shown });
  t.data.rows[0].cells[NOTES] = { type: 'text', value: text };
  t.data.rows[0].cells[P.title] = { type: 'title', value: text };
  t.db.update(t.ctx);
  return t;
}

function openEditor(el, prop) {
  const cell = cellOf(el, row(0), prop);
  cell.focus();
  cell.dispatch('keydown', { key: 'Enter' });
  return cell.querySelector('.cell-input');
}

test('a cell that is opened and left without typing is not written', () => {
  for (const text of [LINES, 'windows\r\nline', 'old\rmac', 'one line']) {
    for (const prop of [NOTES, P.title]) {
      for (const leave of [(field) => field.dispatch('keydown', { key: 'Enter' }), (field) => field.dispatch('blur'), (field) => field.dispatch('keydown', { key: 'Escape' })]) {
        const { el, sent } = linesSetup(text);
        leave(openEditor(el, prop));
        assert.deepEqual(sent, [], `${JSON.stringify(text)} is not written`);
        assert.equal(cellOf(el, row(0), prop).textContent, text);
      }
    }
  }
});

test('an edit of a text or title cell keeps its line breaks', () => {
  for (const prop of [NOTES, P.title]) {
    const { el, sent } = linesSetup();
    const field = openEditor(el, prop);
    assert.equal(field.value, LINES, 'the editor shows the line breaks');
    field.value = field.value.replace('second', '2nd');
    field.dispatch('keydown', { key: 'Enter' });
    assert.equal(sent.length, 1);
    assert.equal(sent[0][0].cell.value, 'first line\n2nd line\n\nthird line');
  }
});

test('Shift+Enter adds a line to a text cell and Enter saves it', () => {
  const { el, sent } = linesSetup();
  const field = openEditor(el, NOTES);
  const shifted = field.dispatch('keydown', { key: 'Enter', shiftKey: true });
  assert.equal(shifted.defaultPrevented, false, 'the browser adds the line');
  assert.equal(sent.length, 0);
  field.value = `${LINES}\nfourth`;
  field.dispatch('input');
  assert.equal(field.parentNode.dataset.text, field.value, 'the copy that sizes the editor follows the text');
  assert.equal(field.dispatch('keydown', { key: 'Enter' }).defaultPrevented, true);
  assert.equal(sent[0][0].cell.value, `${LINES}\nfourth`);
  // A number holds one line, so Shift+Enter saves it as before.
  const score = openEditor(el, P.score);
  score.value = '12';
  score.dispatch('keydown', { key: 'Enter', shiftKey: true });
  assert.equal(sent.at(-1)[0].cell.value, '12');
});

test('Escape discards what was typed in a cell and leaving the cell saves it', () => {
  for (const [prop, typed] of [[NOTES, `${LINES}\nfourth`], [P.score, '12']]) {
    const { el, sent } = linesSetup();
    const dropped = openEditor(el, prop);
    dropped.value = typed;
    dropped.dispatch('keydown', { key: 'Escape' });
    assert.ok(!dropped.isConnected, 'the editor is closed');
    assert.equal(sent.length, 0);
    const left = openEditor(el, prop);
    left.value = typed;
    left.dispatch('blur');
    assert.deepEqual(sent.map(([o]) => o.cell.value), [typed]);
  }
});

test('Enter and Escape that belong to an input method neither save nor discard a cell', () => {
  for (const composing of [{ isComposing: true }, { keyCode: 229 }]) {
    const { el, sent } = linesSetup();
    const field = openEditor(el, NOTES);
    field.value = '한';
    for (const key of ['Enter', 'Escape']) {
      assert.equal(field.dispatch('keydown', { key, ...composing }).defaultPrevented, false);
      assert.equal(sent.length, 0);
      assert.ok(field.isConnected, 'the editor stays open');
    }
    field.value = '한국어';
    field.dispatch('keydown', { key: 'Enter' });
    assert.equal(sent[0][0].cell.value, '한국어');
  }
});

test('one Enter after a composition saves the text and adds no line', () => {
  const line = (field) => field.dispatch('beforeinput', { inputType: 'insertLineBreak' });
  for (const [order, enter] of [
    ['a second key follows the one of the input method', (field) => field.dispatch('keydown', { key: 'Enter' })],
    ['only the line break follows it', line],
  ]) {
    const { el, sent } = linesSetup();
    const field = openEditor(el, NOTES);
    field.value = '한국어';
    field.dispatch('keydown', { key: 'Enter', keyCode: 229 });
    assert.equal(sent.length, 0, order);
    assert.ok(enter(field).defaultPrevented, order);
    assert.equal(sent.length, 1, order);
    assert.equal(sent[0][0].cell.value, '한국어', order);
    assert.ok(!field.isConnected, 'the editor is closed');
  }
  const { el, sent } = linesSetup();
  const field = openEditor(el, NOTES);
  field.dispatch('keydown', { key: 'Enter', keyCode: 229, shiftKey: true });
  assert.ok(!line(field).defaultPrevented, 'Shift+Enter still adds a line');
  assert.equal(sent.length, 0);
});

test('a line break without the Enter key adds a line', () => {
  const { el, sent } = linesSetup();
  const field = openEditor(el, NOTES);
  const add = (why) => {
    assert.equal(field.dispatch('beforeinput', { inputType: 'insertLineBreak' }).defaultPrevented, false, why);
    assert.deepEqual([sent.length, field.isConnected], [0, true], why);
  };
  add('dictation in an editor that saw no key');
  field.dispatch('keydown', { key: 'o', ctrlKey: true });
  add('Control+O on a Mac');
  field.dispatch('keyup', { key: 'o', ctrlKey: true });
  field.dispatch('keydown', { key: 'ㅎ', keyCode: 229 });
  field.dispatch('keyup', { key: 'ㅎ', keyCode: 229 });
  add('dictation after a composition');
});

test('an equal value that is typed differently is not written', () => {
  const { el, sent } = setup();
  const cell = cellOf(el, row(1), P.score);
  cell.focus();
  cell.dispatch('keydown', { key: 'Enter' });
  const field = cell.querySelector('.cell-input');
  field.value = field.value + '.0';
  field.dispatch('keydown', { key: 'Enter' });
  assert.ok(!field.isConnected);
  assert.equal(sent.length, 0);
});

test('a select cell writes an option reference; a new option and its use are one unit', () => {
  const { el, sent } = setup();
  cellOf(el, row(0), P.status).click();
  const pop = el.querySelector('.db-pop');
  pop.querySelectorAll('button').find((b) => b.textContent === 'Done').click();
  assert.deepEqual(sent.at(-1)[0].cell.value, { id: O.done, inc: '7' });
  cellOf(el, row(0), P.status).click();
  const input = el.querySelector('.db-pop input');
  input.value = 'Blocked';
  input.dispatch('keydown', { key: 'Enter' });
  const [create, set] = sent.at(-1);
  assert.equal(create.op, 'create_option');
  assert.match(create.proposed_id, /^o_[a-z2-7]{26}$/);
  assert.deepEqual(set.cell.value, { tmp: create.ref });
  assert.ok(create.unit_id && create.unit_id === set.unit_id);
});

test('the filter form refuses an empty value', () => {
  const { el, sent } = setup();
  button(el, 'Add filter').click();
  const form = el.querySelector('.db-pop form');
  const [prop, op] = form.querySelectorAll('select');
  prop.value = P.title;
  prop.dispatch('change');
  op.value = 'contains';
  op.dispatch('change');
  const value = form.querySelector('.db-value textarea');
  value.value = '   ';
  form.dispatch('submit');
  assert.equal(sent.length, 0, 'nothing is written');
  assert.equal(value.getAttribute('aria-invalid'), 'true');
  assert.match(form.querySelector('.db-error').textContent, /Enter a value/);
  // Choosing "is empty" needs no value.
  op.value = 'is empty';
  op.dispatch('change');
  assert.equal(form.querySelector('.db-value'), null);
  form.dispatch('submit');
  button(el, 'Save for everyone').click();
  assert.equal(sent.length, 1);
  assert.deepEqual(sent[0][0].definition.filter, [{ property: { id: P.title, inc: '7' }, op: 'is empty' }]);
});

test('the filter form offers only the operators of the property type', () => {
  const { el, sent } = setup();
  button(el, 'Add filter').click();
  const form = el.querySelector('.db-pop form');
  const [prop, op] = form.querySelectorAll('select');
  prop.value = P.status;
  prop.dispatch('change');
  assert.deepEqual(op.children.map((o) => o.textContent), ['is', 'is not', 'is any of', 'is none of', 'is empty', 'is not empty']);
  assert.equal(op.value, 'is any of');
  form.dispatch('submit');
  assert.equal(sent.length, 0, 'an empty option set is refused');
  for (const box of form.querySelectorAll('.db-value input').slice(0, 2)) { box.checked = true; box.dispatch('change'); }
  form.dispatch('submit');
  button(el, 'Save for everyone').click();
  assert.deepEqual(sent[0][0].definition.filter[0], { property: { id: P.status, inc: '7' }, op: 'is any of', value: [O.todo, O.doing].map((id) => ({ id, inc: '7' })) });
  prop.value = P.score;
  prop.dispatch('change');
  assert.deepEqual(op.children.map((o) => o.textContent), ['=', '≠', '<', '≤', '>', '≥', 'is between', 'is empty', 'is not empty']);
  form.querySelector('.db-value input').value = 'ten';
  form.dispatch('submit');
  assert.equal(sent.length, 1, 'a non-number is refused');
});

test('a sorted view blocks reorder and says why', () => {
  const { el, sent } = setup({ view: V.sorted });
  assert.ok(el.textContent.includes(SORTED_TABLE_NOTE));
  const handle = el.querySelector(`tr[data-row=${row(0)}] .row-handle`);
  assert.equal(handle.getAttribute('draggable'), null, 'rows cannot be dragged');
  const { start } = drag(handle, el.querySelector(`tr[data-row=${row(1)}]`));
  assert.ok(start.defaultPrevented, 'a drag that starts anyway is cancelled');
  const cell = cellOf(el, row(0), P.title);
  cell.focus();
  cell.dispatch('keydown', { key: 'ArrowDown', altKey: true });
  assert.equal(sent.length, 0, 'no move is written');
  assert.equal(el.querySelector('[aria-live]').textContent, SORTED_TABLE_NOTE);
});

test('an unsorted table reorders by drag and by keyboard', () => {
  const { el, sent } = setup();
  drag(el.querySelector(`tr[data-row=${row(3)}] .row-handle`), el.querySelector(`tr[data-row=${row(1)}]`));
  assert.deepEqual(sent.at(-1), [{ op: 'move_rows', rows: [{ id: row(3), inc: '7' }], before: { id: row(1), inc: '7' } }]);
  const cell = cellOf(el, row(1), P.title);
  cell.focus();
  cell.dispatch('keydown', { key: 'ArrowDown', altKey: true });
  assert.deepEqual(sent.at(-1), [{ op: 'move_rows', rows: [{ id: row(1), inc: '7' }], before: { id: row(3), inc: '7' } }]);
});

test('column resize commits one whole view write on release', () => {
  const { el, sent } = setup();
  const grip = el.querySelector(`th[data-prop=${P.score}] .col-resize`);
  grip.dispatch('pointerdown', { clientX: 100 });
  for (let x = 110; x <= 200; x += 10) document.dispatch('pointermove', { clientX: x });
  assert.equal(sent.length, 0, 'moving writes nothing');
  assert.equal(el.querySelector(`col[data-prop=${P.score}]`).style.width, '280px');
  document.dispatch('pointerup', {});
  assert.equal(sent.length, 1);
  const [op] = sent[0];
  assert.equal(op.op, 'set_view');
  assert.deepEqual(op.view, { id: V.table, inc: '7' });
  assert.equal(op.definition.name, 'All');
  assert.equal(op.definition.display.visible.length, 5, 'the whole definition is written');
  assert.deepEqual(op.definition.display.widths, [{ property: { id: P.score, inc: '7' }, px: 280 }]);
  grip.dispatch('pointerdown', { clientX: 0 });
  document.dispatch('pointermove', { clientX: -5000 });
  document.dispatch('pointerup', {});
  assert.equal(sent.at(-1)[0].definition.display.widths[0].px, 80, 'clamped to the minimum');
});

test('a row created in a filtered view gets matching defaults and stays marked when it stops matching', () => {
  const { el, ctx, data, db, sent } = setup({ view: V.filtered });
  button(el, 'New row').click();
  const [create] = sent.at(-1);
  assert.equal(create.op, 'create_row');
  assert.deepEqual(create.view, { id: V.filtered, inc: '7' });
  assert.deepEqual(create.cells, [], '“is not checked” already holds for an empty checkbox');
  // Mark Task 0 finished: it no longer matches "Open" but stays for this tab.
  cellOf(el, row(0), P.done).querySelector('input').dispatch('change', { target: { checked: true } });
  data.rows = data.rows.map((r) => (r.ref.id === row(0) ? { ...r, cells: { ...r.cells, [P.done]: { type: 'checkbox', value: true } } } : r));
  db.update(ctx);
  const tr = el.querySelector(`tr[data-row=${row(0)}]`);
  assert.ok(tr, 'the row is retained');
  assert.ok(tr.className.includes('hidden-by-filter'));
  assert.match(tr.textContent, /Hidden by this view’s filter/);
  ctx.openView(V.table);
  ctx.openView(V.filtered);
  assert.equal(el.querySelector(`tr[data-row=${row(0)}]`), null, 'leaving the view drops it');
});

for (const visible of [[P.title], []]) {
  test(`adding a property shows its column in only the clicked view${visible.length ? '' : ' when the title needs restoring'}`, () => {
    const { el, ctx, db, sent } = setup();
    const target = ctx.views.find((v) => v.ref.id === V.table);
    target.definition.display.visible = visible.map((id) => ({ id, inc: '7' }));
    target.definition.display.widths = visible.length ? [{ property: { id: P.title, inc: '7' }, px: 320 }] : [];
    target.definition.sort = [{ property: { id: P.score, inc: '7' }, direction: 'desc' }];
    target.definition.filter = [{ property: { id: P.done, inc: '7' }, op: 'is not checked' }];
    db.update(ctx);
    const before = structuredClone(ctx.views);

    button(el, 'Add property').click();
    assert.equal(sent.length, 0, 'the form asks first');
    submitForm(el);
    assert.equal(sent.length, 1, 'creation and visibility are submitted as one action');
    assert.equal(sent[0].length, 2);
    const [create, set] = sent[0];
    assert.equal(create.op, 'create_property');
    assert.deepEqual(create.definition, { name: 'Property', type: 'text' });
    assert.ok(create.unit_id && create.unit_id === set.unit_id, 'one undo unit');
    assert.equal(set.op, 'set_view');
    assert.deepEqual(set.view, target.ref);
    assert.deepEqual(set.definition, {
      ...before[0].definition,
      display: {
        ...before[0].definition.display,
        visible: [{ id: P.title, inc: '7' }, { tmp: create.ref }],
      },
    });
    assert.deepEqual(ctx.views, before, 'creating the action does not mutate saved views');

    const fresh = { id: create.proposed_id, inc: '8' };
    ctx.schema.properties.push({ ref: fresh, definition: create.definition, options: [] });
    target.definition = {
      ...set.definition,
      display: { ...set.definition.display, visible: [{ id: P.title, inc: '7' }, fresh] },
    };
    db.update(ctx);
    assert.deepEqual(el.querySelectorAll('th[data-prop]').map((th) => th.dataset.prop), [P.title, fresh.id]);
    assert.equal(el.querySelector(`th[data-prop=${fresh.id}] .th-name`).textContent, 'Property');
    assert.deepEqual(ctx.views.slice(1), before.slice(1), 'all other saved views stay unchanged');
    ctx.openView(V.sorted);
    assert.equal(el.querySelector(`th[data-prop=${fresh.id}]`), null);
    db.stop();
  });
}

test('adding a property preserves view changes received since the header rendered', () => {
  const { el, ctx, db, sent } = setup({ view: V.sorted });
  const add = button(el, 'Add property');
  const target = ctx.views.find((v) => v.ref.id === V.sorted);
  target.definition.name = 'Current tasks';
  target.definition.filter = [{ property: { id: P.done, inc: '7' }, op: 'is not checked' }];
  db.update(ctx);
  assert.equal(button(el, 'Add property'), add, 'the header is reused');
  add.click();
  submitForm(el);
  const [create, set] = sent[0];
  assert.ok(set, 'the action also updates the view');
  assert.deepEqual(set.view, target.ref);
  assert.deepEqual(set.definition, {
    ...target.definition,
    display: { ...target.definition.display, visible: [...target.definition.display.visible, { tmp: create.ref }] },
  });
  db.stop();
});

test('rows, properties and views can be added and deleted', () => {
  const { el, sent } = setup();
  button(el, 'Add property').click();
  submitForm(el);
  const [prop] = sent.at(-1);
  assert.equal(prop.op, 'create_property');
  assert.deepEqual(prop.definition, { name: 'Property', type: 'text' });
  assert.match(prop.proposed_id, /^pr_/);
  const handle = el.querySelector(`tr[data-row=${row(2)}] .row-handle`);
  handle.click();
  button(el, 'Delete row').click();
  assert.deepEqual(sent.at(-1), [{ op: 'delete_rows', rows: [{ id: row(2), inc: '7' }] }]);
  button(el, 'Add view').click();
  button(el, 'Kanban').click();
  const [view] = sent.at(-1);
  assert.equal(view.op, 'create_view');
  assert.equal(view.definition.display.layout, 'kanban');
  assert.deepEqual(view.definition.display.group_by, { id: P.status, inc: '7' });
  button(el, 'View settings').click();
  button(el, 'Delete view').click();
  assert.deepEqual(sent.at(-1), [{ op: 'delete_view', view: { id: V.table, inc: '7' } }]);
});

test('property settings rename, delete and manage options', async () => {
  const { el, sent } = setup();
  el.querySelector(`th[data-prop=${P.status}] .th-name`).click();
  const pop = el.querySelector('.db-pop');
  const name = labelled(pop, 'input', 'Property name');
  name.value = 'Name';
  name.dispatch('change');
  assert.equal(sent.length, 0, 'a duplicate name is refused');
  name.value = 'State';
  name.dispatch('change');
  assert.deepEqual(sent.at(-1), [{ op: 'set_property', property: { id: P.status, inc: '7' }, definition: { name: 'State', type: 'select' } }]);
  button(pop, 'Add option').click();
  assert.equal(sent.at(-1)[0].op, 'create_option');
  button(pop, 'Delete option Doing').click();
  await agree(el);
  assert.deepEqual(sent.at(-1), [{ op: 'delete_option', option: { id: O.doing, inc: '7' } }]);
  assert.equal(el.querySelector('.db-pop'), null, 'the menu that still lists the option closes');
  el.querySelector(`th[data-prop=${P.status}] .th-name`).click();
  button(el, 'Delete property').click();
  await agree(el);
  assert.deepEqual(sent.at(-1), [{ op: 'delete_property', property: { id: P.status, inc: '7' } }]);
  el.querySelector(`th[data-prop=${P.title}] .th-name`).click();
  const title = el.querySelector('.db-pop');
  assert.equal(labelled(title, 'select', 'Type'), null, 'the title type cannot change');
  assert.equal(button(title, 'Delete property'), undefined, 'the title cannot be deleted');
});

const tick = () => new Promise((r) => setTimeout(r, 0));

test('a type change previews what it empties and re-confirms when that changes', async () => {
  const previews = [
    { preview: 'p1', emptied: 2, options_created: 0 },
    { preview: 'p2', emptied: 3, options_created: 0 },
    { preview: 'p2', emptied: 3, options_created: 0 },
  ];
  const asked = [];
  const { el, sent } = setup({ preview: async (property, definition) => { asked.push({ property, definition }); return previews.shift(); } });
  el.querySelector(`th[data-prop=${P.score}] .th-name`).click();
  const type = labelled(el.querySelector('.db-pop'), 'select', 'Type');
  type.value = 'checkbox';
  type.dispatch('change');
  await tick();
  assert.match(el.querySelector('.db-confirm').textContent, /2 values will be emptied/);
  assert.equal(sent.length, 0, 'nothing is written before confirmation');
  button(el, 'Change type').click();
  await tick();
  assert.equal(sent.length, 0, 'changed inputs need another confirmation');
  assert.match(el.querySelector('.db-confirm').textContent, /3 values will be emptied/);
  assert.match(el.querySelector('.db-status').textContent, /changed/);
  button(el, 'Change type').click();
  await tick();
  assert.deepEqual(sent, [[{ op: 'set_property', property: { id: P.score, inc: '7' }, definition: { name: 'Score', type: 'checkbox' }, confirmed_preview: 'p2' }]]);
  assert.deepEqual(asked[0], { property: { id: P.score, inc: '7' }, definition: { name: 'Score', type: 'checkbox' } });
});

test('cancelling a type change writes nothing and restores the type', async () => {
  const { el, sent } = setup({ preview: async () => ({ preview: 'p', emptied: 0, options_created: 0 }) });
  el.querySelector(`th[data-prop=${P.score}] .th-name`).click();
  const type = labelled(el.querySelector('.db-pop'), 'select', 'Type');
  type.value = 'text';
  type.dispatch('change');
  await tick();
  assert.match(el.querySelector('.db-confirm').textContent, /No values will be emptied/);
  button(el, 'Cancel').click();
  await tick();
  assert.equal(sent.length, 0);
  assert.equal(type.value, 'number');
});

// ask opens the settings of prop and presses a deletion there.
function ask(el, prop, label = 'Delete property') {
  if (!el.querySelector('.db-pop')) el.querySelector(`th[data-prop=${prop}] .th-name`).click();
  const asked = button(el.querySelector('.db-pop'), label);
  asked.click();
  return asked;
}
const question = (el) => el.querySelector('.db-confirm p')?.textContent;
async function agree(el) {
  button(el.querySelector('.db-confirm'), 'Delete').click();
  await tick();
}

test('deleting a property or an option says first how many rows lose a value', async () => {
  for (const [prop, label, text] of [
    [P.status, 'Delete property', 'Delete “Status”? 5 rows lose a value.'],
    [P.status, 'Delete option Todo', 'Delete “Todo”? 2 rows lose a value.'],
    [P.status, 'Delete option Done', 'Delete “Done”? 1 row loses a value.'],
    [P.done, 'Delete property', 'Delete “Finished”? 1 row loses a value.'],
    [P.due, 'Delete property', 'Delete “Due”? No rows lose a value.'],
  ]) {
    const { el, sent, data, db, ctx } = setup();
    data.rows = data.rows.map((r, i) => (i === 3 ? { ...r, cells: { ...r.cells, [P.done]: { type: 'checkbox', value: true } } } : r));
    db.update(ctx);
    ask(el, prop, label);
    assert.equal(question(el), text);
    await tick();
    assert.equal(sent.length, 0, 'nothing is written before the answer');
    await agree(el);
    assert.equal(sent.length, 1);
    assert.equal(el.querySelector('.db-pop'), null, 'the menu closes');
  }
});

test('an option of a multi-select counts every row that holds it', () => {
  const { el, data, db, ctx } = setup();
  ctx.schema.properties[1].definition.type = 'multi_select';
  const held = [[O.todo], [O.todo, O.done], [O.done], [], [O.doing], [O.done, O.todo]];
  data.rows = data.rows.map((r, i) => ({ ...r, cells: { ...r.cells, [P.status]: { type: 'multi_select', value: held[i] } } }));
  db.update(ctx);
  ask(el, P.status, 'Delete option Todo');
  assert.equal(question(el), 'Delete “Todo”? 3 rows lose a value.');
  ask(el, P.status);
  assert.equal(question(el), 'Delete “Status”? 5 rows lose a value.');
});

test('the count says when rows are still loading', () => {
  const { el } = setup({ loading: true });
  ask(el, P.status);
  assert.equal(question(el), 'Delete “Status”? 5 rows lose a value. Rows are still loading, so there may be more.');
});

test('a count that changed while the person was deciding is asked again', async () => {
  const { el, sent, data, db, ctx } = setup();
  ask(el, P.status, 'Delete option Todo');
  data.rows = data.rows.filter((r) => r.ref.id !== row(0));
  db.update(ctx);
  await agree(el);
  assert.equal(sent.length, 0, 'the person agreed to another number');
  assert.equal(question(el), 'Delete “Todo”? 1 row loses a value.');
  assert.match(el.querySelector('.db-status').textContent, /changed/);
  await agree(el);
  assert.deepEqual(sent, [[{ op: 'delete_option', option: { id: O.todo, inc: '7' } }]]);
});

test('Cancel keeps the property and gives the focus back to the button that asked', async () => {
  const { el, sent } = setup();
  for (const label of ['Delete property', 'Delete option Todo']) {
    const asked = ask(el, P.status, label);
    assert.equal(document.activeElement, button(el.querySelector('.db-confirm'), 'Delete'));
    button(el.querySelector('.db-confirm'), 'Cancel').click();
    await tick();
    assert.equal(question(el), undefined);
    assert.equal(document.activeElement, asked);
  }
  assert.equal(sent.length, 0);
});

test('a property menu has one open question at a time', async () => {
  const { el, sent } = setup({ preview: async () => ({ preview: 'p', emptied: 2, options_created: 0 }) });
  el.querySelector(`th[data-prop=${P.score}] .th-name`).click();
  const type = labelled(el.querySelector('.db-pop'), 'select', 'Type');
  type.value = 'checkbox';
  type.dispatch('change');
  await tick();
  assert.match(question(el), /2 values will be emptied/);
  ask(el, P.score);
  await tick();
  assert.equal(question(el), 'Delete “Score”? 6 rows lose a value.', 'the new question stays');
  assert.equal(type.value, 'number', 'the type change was not made');
  type.value = 'text';
  type.dispatch('change');
  await tick();
  assert.match(question(el), /from Number to Text/);
  button(el, 'Change type').click();
  await tick();
  assert.deepEqual(sent.map(([o]) => o.op), ['set_property'], 'the deletion was answered with no');
});

test('a type preview that arrives late does not replace a newer question', async () => {
  let answer;
  const { el, sent } = setup({ preview: () => new Promise((resolve) => { answer = resolve; }) });
  el.querySelector(`th[data-prop=${P.score}] .th-name`).click();
  const type = labelled(el.querySelector('.db-pop'), 'select', 'Type');
  type.value = 'checkbox';
  type.dispatch('change');
  ask(el, P.score);
  answer({ preview: 'p', emptied: 2, options_created: 0 });
  await tick();
  assert.equal(el.querySelectorAll('.db-confirm p').length, 1, 'the late question is not shown');
  assert.equal(question(el), 'Delete “Score”? 6 rows lose a value.');
  assert.equal(type.value, 'number', 'the type field shows the stored type');
  button(el.querySelector('.db-confirm'), 'Cancel').click();
  await tick();
  assert.equal(sent.length, 0);
});

// agreed opens the menu of Score and agrees to make it a checkbox. The host
// has not counted again: arrive gives its answer, or its failure.
async function agreed(t) {
  const waiting = [];
  const { el, sent } = setup({ preview: () => new Promise((resolve, reject) => waiting.push({ resolve, reject })) });
  const toasts = document.createElement('div');
  toasts.className = 'toasts';
  document.body.append(toasts);
  t.after(() => toasts.remove());
  const open = (p) => { el.querySelector(`th[data-prop=${p}] .th-name`).click(); return el.querySelector('.db-pop'); };
  const pick = (menu, value) => { const type = labelled(menu, 'select', 'Type'); type.value = value; type.dispatch('change'); return type; };
  const arrive = async (emptied) => { const w = waiting.shift(); if (emptied == null) w.reject(new Error('offline')); else w.resolve({ preview: `p${emptied}`, emptied, options_created: 0 }); await tick(); };
  const menu = open(P.score);
  const type = pick(menu, 'checkbox');
  await arrive(2);
  button(menu, 'Change type').click();
  await tick();
  return { el, sent, menu, type, open, pick, arrive, told: () => toasts.querySelectorAll('.toast-text').map((n) => n.textContent) };
}
const NOT_CHANGED = 'The type of “Score” was not changed.';

test('a type change that is made closes its menu and says nothing', async (t) => {
  const m = await agreed(t);
  await m.arrive(2);
  assert.deepEqual(m.sent.map(([o]) => [o.op, o.definition.type]), [['set_property', 'checkbox']]);
  assert.equal(m.el.querySelector('.db-pop'), null);
  assert.deepEqual(m.told(), []);
});

test('a newer question takes the place of a type change that is not made yet', async (t) => {
  for (const [what, answer] of [['the same numbers', 2], ['other numbers', 3], ['no answer', null]]) await t.test(what, async (t) => {
    const m = await agreed(t);
    button(m.menu, 'Delete property').click();
    await m.arrive(answer);
    assert.equal(m.sent.length, 0);
    assert.deepEqual(m.told(), [NOT_CHANGED]);
    assert.equal(question(m.el), 'Delete “Score”? 6 rows lose a value.');
    assert.equal(m.el.querySelector('.db-status').textContent, '');
    button(m.el.querySelector('.db-confirm'), 'Cancel').click();
    await tick();
    assert.equal(m.type.value, 'number', 'the field shows the stored type');
    assert.equal(m.el.querySelector('.db-pop'), m.menu, 'the menu stays');
  });
  await t.test('another type', async (t) => {
    const m = await agreed(t);
    m.pick(m.menu, 'text');
    await m.arrive(null);
    assert.deepEqual(m.told(), [NOT_CHANGED]);
    assert.equal(m.type.value, 'text', 'the field shows the type that is asked about');
    await m.arrive(1);
    assert.match(question(m.el), /from Number to Text/);
  });
});

test('a type change goes on when its menu closes, and leaves other menus alone', async (t) => {
  for (const [what, p] of [['another property', P.status], ['the same property', P.score]]) await t.test(what, async (t) => {
    const m = await agreed(t);
    m.menu.dispatch('keydown', { key: 'Escape' });
    const other = m.open(p);
    button(other, 'Delete property').click();
    const asked = question(m.el);
    await m.arrive(2);
    assert.deepEqual(m.sent.map(([o]) => [o.op, o.definition.type]), [['set_property', 'checkbox']]);
    assert.equal(m.el.querySelector('.db-pop'), other);
    assert.equal(question(m.el), asked);
    assert.deepEqual(m.told(), []);
  });
  for (const [what, answer] of [['other numbers', 3], ['no answer', null]]) await t.test(`${what} after the menu closed`, async (t) => {
    const m = await agreed(t);
    m.menu.dispatch('keydown', { key: 'Escape' });
    await m.arrive(answer);
    assert.equal(m.sent.length, 0);
    assert.deepEqual(m.told(), [NOT_CHANGED]);
  });
  await t.test('a person who did not agree is told nothing', async (t) => {
    const m = await agreed(t);
    await m.arrive(3);
    m.pick(m.menu, 'text');
    await m.arrive(null);
    m.pick(m.menu, 'date');
    m.menu.dispatch('keydown', { key: 'Escape' });
    await m.arrive(null);
    assert.deepEqual(m.told(), []);
  });
});

test('a deletion counts the values that are there now, whatever their type is', async (t) => {
  for (const [type, values, text] of [
    ['select', [O.todo, null, O.done], '2 rows lose a value'],
    ['number', ['0', null, null], '1 row loses a value'],
    ['text', ['', 'x', 'y'], '2 rows lose a value'],
    ['checkbox', [true, false, false], '1 row loses a value'],
  ]) await t.test(type, () => {
    const { el, data, db, ctx } = setup({ count: 3 });
    const fill = (type, list) => {
      ctx.schema.properties[1].definition.type = type;
      data.rows = data.rows.map((r, i) => ({ ...r, cells: { ...r.cells, [P.status]: { type, value: list[i] } } }));
      db.update(ctx);
    };
    fill('multi_select', [[O.todo], [], []]);
    ask(el, P.status);
    assert.equal(question(el), 'Delete “Status”? 1 row loses a value.');
    fill(type, values);
    button(el.querySelector('.db-pop'), 'Delete property').click();
    assert.equal(question(el), `Delete “Status”? ${text}.`, 'someone changed the type while the menu was open');
  });
});

test('a type that is picked while another type is asked about replaces that question', async (t) => {
  for (const [when, early] of [['after the first question', true], ['before the first preview arrives', false]]) await t.test(when, async () => {
    const waiting = [];
    const { el, sent } = setup({ preview: (_, def) => new Promise((resolve) => waiting.push([def.type, () => resolve({ preview: def.type, emptied: 2, options_created: 0 })])) });
    const arrive = async (type) => { for (const [t, go] of waiting) if (t === type) go(); await tick(); };
    el.querySelector(`th[data-prop=${P.score}] .th-name`).click();
    const type = labelled(el.querySelector('.db-pop'), 'select', 'Type');
    const pick = async (value) => { type.value = value; type.dispatch('change'); await tick(); };
    await pick('checkbox');
    if (early) await arrive('checkbox');
    await pick('text');
    await arrive('checkbox');
    await arrive('text');
    assert.equal(el.querySelectorAll('.db-confirm p').length, 1, 'one question is open');
    assert.match(question(el), /from Number to Text/);
    assert.equal(type.value, 'text', 'the field shows the type that is asked about');
    button(el, 'Change type').click();
    await tick();
    await arrive('text');
    assert.deepEqual(sent.map(([o]) => [o.op, o.definition.type]), [['set_property', 'text']]);
  });
});

test('a preview that fails or changes speaks only for the question that is open', async (t) => {
  // start opens the menu of Score, where the test answers each preview.
  const start = () => {
    const waiting = [];
    const { el, sent } = setup({ preview: (_, def) => new Promise((resolve, reject) => waiting.push({ type: def.type, resolve, reject })) });
    el.querySelector(`th[data-prop=${P.score}] .th-name`).click();
    const type = labelled(el.querySelector('.db-pop'), 'select', 'Type');
    return {
      el, sent, type,
      pick: async (value) => { type.value = value; type.dispatch('change'); await tick(); },
      answer: async (name, emptied) => { const i = waiting.findIndex((w) => w.type === name); const [w] = waiting.splice(i, 1); if (emptied == null) w.reject(new Error('offline')); else w.resolve({ preview: name + emptied, emptied, options_created: 0 }); await tick(); },
      status: () => el.querySelector('.db-status').textContent,
    };
  };
  await t.test('the newest preview fails', async () => {
    const m = start();
    await m.pick('checkbox');
    await m.answer('checkbox');
    assert.equal(m.status(), 'The change could not be previewed. Try again.');
    assert.equal(m.type.value, 'number', 'the field shows the stored type');
    assert.equal(question(m.el), undefined);
  });
  await t.test('an older preview fails', async () => {
    const m = start();
    await m.pick('checkbox');
    await m.pick('text');
    await m.answer('checkbox');
    assert.equal(m.status(), '');
    assert.equal(m.type.value, 'text');
    await m.answer('text', 1);
    assert.match(question(m.el), /from Number to Text/);
  });
  await t.test('a preview fails after another question came', async () => {
    const m = start();
    await m.pick('checkbox');
    ask(m.el, P.score);
    await tick();
    await m.answer('checkbox');
    assert.equal(m.status(), '');
    assert.equal(m.type.value, 'number');
    assert.equal(question(m.el), 'Delete “Score”? 6 rows lose a value.');
  });
  await t.test('the numbers of an older question change', async () => {
    const m = start();
    await m.pick('checkbox');
    await m.answer('checkbox', 2);
    button(m.el, 'Change type').click();
    await tick();
    await m.pick('text');
    await m.answer('checkbox', 3);
    assert.equal(m.status(), '');
    await m.answer('text', 1);
    assert.match(question(m.el), /from Number to Text/);
    assert.equal(m.status(), '');
    assert.equal(m.sent.length, 0);
  });
});

test('presence names who is editing a cell, not only a color', () => {
  const { el } = setup({ presence: [{ label: 'Joon', edit: { database: { id: 'x', inc: '1' }, row: { id: row(1), inc: '7' }, property: { id: P.score, inc: '7' } } }] });
  assert.match(cellOf(el, row(1), P.score).textContent, /Joon editing/);
});

test('a loading database says so', () => {
  const { el } = setup({ loading: true });
  assert.match(el.querySelector('.db-loading').textContent, /Loading rows/);
});

test('read-only views render no editing controls', () => {
  const { el } = setup({ readOnly: true });
  for (const label of ['View settings', 'Add view', 'New row', 'Add property']) assert.equal(button(el, label), undefined, label);
  assert.equal(el.querySelector('.col-resize'), null);
  assert.equal(el.querySelector('.row-handle'), null);
});

test('user text is rendered as text, never markup', () => {
  const { el, ctx, data, db } = setup();
  data.rows[0].cells[P.title] = { type: 'title', value: '<img src=x onerror=alert(1)>' };
  db.update(ctx);
  const cell = cellOf(el, row(0), P.title);
  assert.equal(cell.textContent, '<img src=x onerror=alert(1)>');
  assert.equal(cell.querySelector('img'), null);
});

test('the first row takes the tab stop again after a scroll away and back', () => {
  const { el } = setup({ count: 500 });
  const scroller = el.querySelector('.tablewrap');
  const stops = () => el.querySelectorAll('tbody td').filter((td) => td.getAttribute('tabindex') === '0');
  for (const top of [36 * 300, 0]) {
    scroller.scrollTop = top;
    scroller.dispatch('scroll');
  }
  assert.deepEqual(stops(), [cellOf(el, row(0), P.title)]);
});

test('a box that grows with its rows shows as many as fit', () => {
  installDOM();
  const box = mount();
  const body = document.createElement('tbody');
  box.append(body);
  const element = (id) => { const el = document.createElement('tr'); el.className = id ? '' : 'spacer'; if (id) el.dataset.row = id; return el; };
  const drawn = () => body.children.filter((c) => c.dataset.row).length;
  // The box is as tall as its content, but at most 400 px.
  Object.defineProperty(box, 'clientHeight', { get: () => Math.min(400, 30 + body.children.reduce((sum, c) => sum + (c.offsetHeight || parseFloat(c.style.height) || 0), 0)) });
  const list = createVirtualRows({ scroller: box, body, renderRow: element, spacer: () => element() });
  list.setRows(Array.from({ length: 14 }, (_, i) => `r${i}`));
  assert.equal(drawn(), 14);
  list.setRows(Array.from({ length: 200 }, (_, i) => `r${i}`));
  assert.ok(drawn() < 30, 'and no more');
});

test('rows of different heights stay where they are when the order changes', () => {
  // In this list every third row is tall. The box and the rows get real places.
  const ids = Array.from({ length: 120 }, (_, i) => `r${i}`);
  const heightOf = (id) => (Number(id.slice(1)) % 3 ? 36 : 150);
  const build = (head = 0) => {
    installDOM();
    const box = mount(400);
    const body = document.createElement('tbody');
    box.append(body);
    box.clientHeight = 400;
    const heightIn = (el) => (el.dataset.row ? heightOf(el.dataset.row) : parseFloat(el.style.height) || 0);
    const above = (el) => body.children.slice(0, body.children.indexOf(el)).reduce((sum, c) => sum + heightIn(c), 0);
    let top = 0;
    Object.defineProperty(box, 'scrollTop', { get: () => top, set: (v) => { top = Math.max(0, Math.min(v, body.children.reduce((sum, c) => sum + heightIn(c), 0) - 400)); } });
    body.getBoundingClientRect = () => ({ top: head - top });
    const element = (id) => {
      const el = document.createElement('tr');
      if (id) el.dataset.row = id;
      Object.defineProperty(el, 'offsetHeight', { get: () => heightIn(el) });
      el.getBoundingClientRect = () => ({ top: head + above(el) - top });
      return el;
    };
    const list = createVirtualRows({ scroller: box, body, renderRow: element, spacer: () => element() });
    list.setRows(ids);
    const y = (id) => list.element(id)?.getBoundingClientRect().top;
    // The row r60 has the focus and stands in the middle of the box.
    list.reveal(60);
    for (let i = 0; i < 5; i++) { box.scrollTop += y('r60') - 180; list.paint(); }
    assert.equal(y('r60'), 180);
    return { list, y };
  };
  const without = (id) => ids.filter((x) => x !== id);

  // The focused row goes up or down over rows that were never drawn.
  for (const to of [20, 100]) {
    const { list, y } = build();
    list.setRows(without('r60').toSpliced(to, 0, 'r60'));
    assert.ok(Math.abs(y('r60') - 180) <= 1, `${to}: ${y('r60')}`);
  }
  // At an end the box cannot scroll that far, and the row is in sight.
  for (const to of [0, 119]) {
    const { list, y } = build();
    list.setRows(without('r60').toSpliced(to, 0, 'r60'));
    assert.ok(y('r60') >= 0 && y('r60') + heightOf('r60') <= 400, `${to}: ${y('r60')}`);
  }
  // A focused row that is out of sight moves nothing, wherever it goes.
  for (const [id, to] of [['r2', 30], ['r2', 100], ['r110', 100], ['r110', 20]]) {
    const { list, y } = build();
    list.focused = id;
    list.paint();
    const before = y('r59');
    list.setRows(without(id).toSpliced(to, 0, id));
    assert.ok(Math.abs(y('r59') - before) <= 1, `${to}: ${y('r59')}, not ${before}`);
  }
  // A focused row that goes away moves nothing.
  const { list, y } = build();
  const before = y('r57');
  list.setRows(without('r60'));
  assert.equal(y('r57'), before);
  // Another list with a higher head brings a row to the same place below it.
  const [low, high] = [build(40), build(60)];
  high.list.reveal(0);
  high.list.scrollTo(low.list.place());
  assert.equal(high.y('r60') - 60, low.y('r60') - 40);
});

test('the title of a row with text of its own has a mark, which comes and goes', () => {
  const { el, ctx, db, data } = setup();
  const mark = (n) => cellOf(el, row(n), P.title).querySelector('.has-text');
  assert.equal(mark(1), null);
  const cells = data.rows[1].cells;
  data.rows = data.rows.map((r, i) => (i === 1 ? { ...r, body: true } : r));
  db.update(ctx);
  assert.equal(mark(1).querySelector('svg').getAttribute('aria-label'), 'Has text');
  assert.equal(cellOf(el, row(1), P.title).textContent.startsWith('Task 1'), true, 'the mark adds no text to the cell');
  assert.equal(mark(0), null);
  assert.equal(el.querySelectorAll('.has-text').length, 1, 'no other cell has it');
  data.rows = data.rows.map((r, i) => (i === 1 ? { ...r, body: undefined, cells } : r));
  db.update(ctx);
  assert.equal(mark(1), null);
});
