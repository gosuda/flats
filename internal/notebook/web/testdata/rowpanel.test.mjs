// The fields of the row panel: editing every type, what is saved when the row
// is left, and what is offered back because it could not be saved.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, address, settled, row, property, ROWS, NAMES, R, P, O, V, DB } from './rows.mjs';
import { page, pid, bid } from './page.mjs';
import { fire, removals } from './dom.mjs';

const each = async (t, cases, run) => { for (const [name, ...args] of cases) await t.test(name, (t) => run(t, ...args)); };

// Per typed type: a value that fits, how it is stored, one that does not fit
// and its message.
const TYPED = {
  title: ['Renamed', 'Renamed', 'x'.repeat(8001), 'Use at most 8000 characters.'],
  text: ['line 1\nline 2', 'line 1\nline 2', 'x'.repeat(8001), 'Use at most 8000 characters.'],
  number: ['12.50', '12.5', 'twelve', /number/i],
  date: ['2027-01-31', '2027-01-31', '2027-02-30', /date/i],
  url: ['https://two.test/a', 'https://two.test/a', 'two', /https?/i],
};
const errorOf = (a, k) => a.field(k).querySelector('.db-error').textContent;
// choose picks an option in the open picker of a select or a multi-select.
const choose = (a, label) => {
  const item = a.panel.querySelectorAll('.db-pop .mi').find((n) => n.textContent === label);
  const box = item.querySelector('input');
  if (!box) { item.click(); return; }
  box.checked = !box.checked;
  fire(box, 'change');
};
const refused = (k) => [`Your edit of ${NAMES[k]} was not saved.`, TYPED[k][2]];

test('every type of property is edited in the panel with the checks of a cell', async (t) => {
  for (const [k, [text, stored, bad, message]] of Object.entries(TYPED)) {
    await t.test(k, async (t) => {
      const a = await open(t, { hash: address('one') });
      const input = a.type(k, bad);
      a.press(input, 'Enter');
      if (typeof message === 'string') assert.equal(errorOf(a, k), message); else assert.match(errorOf(a, k), message);
      assert.equal(input.getAttribute('aria-invalid'), 'true');
      assert.deepEqual(a.edits(), []);
      a.type(k, text);
      a.press(input, 'Enter');
      assert.equal(errorOf(a, k), '');
      assert.deepEqual(a.edits(), [['one', k, stored]]);
      a.focused(input, 'Enter saves and the field stays open');
      a.type(k, '');
      a.press(input, 'Enter');
      assert.deepEqual(a.edits().at(-1), ['one', k, k === 'title' ? '' : a.edits().at(-1)[2]]);
      assert.ok(!a.edits().at(-1)[2], 'an empty field clears the value');
      assert.equal(input.getAttribute('aria-label'), NAMES[k]);
    });
  }
  await t.test('checkbox', async (t) => {
    const a = await open(t, { hash: address('one') });
    const box = a.field('checkbox').querySelector('input');
    assert.equal(box.checked, true);
    box.checked = false;
    fire(box, 'change');
    assert.deepEqual(a.edits(), [['one', 'checkbox', false]]);
  });
  await t.test('select', async (t) => {
    const a = await open(t, { hash: address('one') });
    const button = a.field('select').querySelector('button');
    assert.equal(button.textContent, 'Todo');
    button.click();
    choose(a, 'Doing');
    assert.deepEqual(a.edits(), [['one', 'select', O.doing]]);
    assert.equal(button.textContent, 'Doing');
    a.focused(button, 'the choice closes the picker');
  });
  await t.test('multi-select', async (t) => {
    const a = await open(t, { hash: address('one') });
    a.field('multi').querySelector('button').click();
    choose(a, 'Blue');
    assert.deepEqual(a.edits(), [['one', 'multi', [O.red, O.blue]]]);
    assert.equal(a.field('multi').querySelector('button').textContent, 'RedBlue');
  });
});

test('the panel lists every property in order and edits one that the view hides', async (t) => {
  const a = await open(t, { hash: address('one') });
  assert.deepEqual(a.fields()[0], Object.values(NAMES));
  assert.equal(a.cell('one', 'text'), null, 'the view hides the notes');
  a.press(a.type('text', 'Second note'), 'Enter');
  assert.deepEqual(a.edits(), [['one', 'text', 'Second note']]);
});

test('a URL field links to a valid address only', async (t) => {
  const a = await open(t, { hash: address('one') });
  const link = () => a.field('url').querySelector('a');
  assert.equal(link().getAttribute('href'), 'https://one.test/');
  assert.equal(link().getAttribute('aria-label'), 'Open https://one.test/');
  a.delta([row('one', { title: 'One', url: 'javascript:alert(1)' }, { ver: '11' })]);
  assert.equal(link(), null);
});

test('one change is one write, however the field is left', async (t) => {
  await each(t, [
    ['Enter, then leaving the field', (a, i) => { a.press(i, 'Enter'); a.panel.focus(); }],
    ['leaving the field', (a) => a.panel.focus()],
    ['Close', (a) => a.button('Close').click()],
    ['Next row, then Previous row', (a) => { a.button('Next row').click(); a.button('Previous row').click(); }],
    ['the line break of an input method', (a, i) => fire(i, 'beforeinput', { inputType: 'insertLineBreak' })],
  ], async (t, leave) => {
    for (const k of ['title', 'number']) {
      const a = await open(t, { hash: address('one') });
      leave(a, a.type(k, '12'));
      await settled();
      assert.deepEqual(a.edits(), [['one', k, '12']]);
      assert.equal(a.ops().length, 1);
      assert.deepEqual(a.notices(), []);
    }
  });
  await t.test('a field that shows the saved text writes nothing', async (t) => {
    const a = await open(t, { hash: address('one') });
    for (const k of Object.keys(TYPED)) a.input(k).focus();
    a.type('number', '3.0');
    a.panel.focus();
    a.button('Close').click();
    assert.deepEqual(a.ops(), []);
  });
});

test('Enter and Esc in a field belong to the field first', async (t) => {
  const a = await open(t, { hash: address('one') });
  const input = a.type('text', 'draft');
  assert.ok(!a.press(input, 'Enter', { shiftKey: true }).defaultPrevented, 'Shift+Enter adds a line');
  a.press(input, 'Escape', { isComposing: true });
  a.press(input, 'Escape', { keyCode: 229 });
  assert.equal(input.value, 'draft', 'Esc of an input method does nothing here');
  a.press(input, 'Escape');
  assert.equal(input.value, 'First note', 'the first Esc puts the saved text back');
  a.isOpen('one');
  a.press(input, 'Escape', { repeat: true });
  a.isOpen('one');
  a.press(input, 'Escape');
  a.isClosed();
  assert.deepEqual(a.ops(), []);

  const b = await open(t, { hash: address('one') });
  const button = b.field('select').querySelector('button');
  button.click();
  b.press(b.active(), 'Escape');
  assert.equal(b.panel.querySelector('.db-pop'), null, 'Esc closes the picker first');
  b.focused(button);
  b.press(button, 'Escape', { repeat: true });
  b.isOpen('one'); // a key that is held down is one step
});

test('Esc closes a picker that the focus has left before anything else', async (t) => {
  const a = await open(t, { hash: address('one') });
  const pop = () => a.panel.querySelector('.db-pop');
  const pick = () => { a.field('select').querySelector('button').click(); assert.ok(pop()); };
  pick();
  const input = a.type('number', '12');
  a.press(input, 'Escape');
  assert.equal(pop(), null);
  a.focused(input);
  assert.equal(input.value, '12', 'the text is still there');
  a.press(input, 'Escape');
  assert.equal(input.value, '3');
  a.isOpen('one');
  pick();
  a.panel.focus();
  a.press(a.panel, 'Escape');
  assert.equal(pop(), null);
  a.isOpen('one');
  a.press(a.panel, 'Escape');
  a.isClosed();
  assert.deepEqual(a.ops(), []);
});

test('a picker closes when its value can no longer be changed', async (t) => {
  await each(t, [
    ['the tab stops taking edits', (a) => a.app.net.stop('session_expired')],
    ['the property has another type', (a) => a.delta([property('select', { type: 'text' })])],
  ], async (t, change) => {
    const a = await open(t, { hash: address('one') });
    a.field('select').querySelector('button').click();
    change(a);
    assert.equal(a.panel.querySelector('.db-pop'), null);
    a.focused(a.panel);
  });
  await t.test('and one of another property stays', async (t) => {
    const a = await open(t, { hash: address('one') });
    a.field('select').querySelector('button').click();
    a.delta([property('multi', { type: 'text' })]);
    assert.ok(a.panel.querySelector('.db-pop').contains(a.active()));
  });
  await t.test('in the table too', async (t) => {
    const a = await open(t);
    a.press(a.cell('one', 'select'), 'Enter');
    assert.ok(a.db().querySelector('.db-pop').contains(a.active()));
    a.app.net.stop('session_expired');
    assert.equal(a.db().querySelector('.db-pop'), null);
  });
});

test('a cell saves its text once when the view takes the editor away', async (t) => {
  const kanban = { layout: 'kanban', group_by: P.select, visible: [P.number], show_empty: true };
  await each(t, [
    ['someone renames a property', (a) => a.delta([property('number', { name: 'Points' })]), (a) => a.cell('one')],
    ['someone turns the view into a board', (a) => { const v = a.app.view().get(V.table); a.delta([{ ...v, ver: '11', definition: { ...v.definition, display: kanban } }]); }, (a) => a.card('one')],
    ['the filter no longer shows the row', (a) => a.delta([row('one', { title: 'One', number: '3', select: O.doing }, { ver: '11' })]), (a) => a.cell('one'), 'Open'],
    ['another page', () => { location.hash = '#/' + pid('b'); }, () => null],
  ], async (t, change, target, tab = 'All') => {
    for (const tells of [true, false]) {
      const a = await open(t);
      removals.tell = tells;
      a.tab(tab).click();
      a.press(a.cell('one'), 'Enter');
      a.type('title', 'half typ', a.active());
      change(a);
      assert.deepEqual(a.edits(), [['one', 'title', 'half typ']]);
      assert.deepEqual(a.notices(), []);
      if (target(a)) a.focused(target(a));
    }
  });
});

// Every way to leave the row. The step that puts a field back is not one.
const WAYS = [
  ['Close', (a) => a.button('Close').click()],
  ['Esc on the panel', (a) => { a.panel.focus(); a.press(a.panel, 'Escape'); }],
  ['Previous row', (a) => a.button('Previous row').click()],
  ['Next row', (a) => a.button('Next row').click()],
  ['another row', (a) => a.button('Open Four', a.cell('four')).click()],
  ['History', (a) => a.app.historyBtn.click()],
  ['a page link', (a) => a.app.go(pid('b'))],
  ['a link to another row', () => { location.hash = address('four'); }],
  ['Back', () => history.back()],
];

test('every way to leave the row saves a value that fits and offers back one that does not', async (t) => {
  await each(t, WAYS, async (t, leave) => {
    for (const [k, [text, stored]] of Object.entries(TYPED)) {
      const a = await open(t);
      a.app.openRow(R.two);
      a.type(k, text);
      leave(a);
      await settled();
      assert.notEqual(a.app.row, R.two);
      assert.deepEqual(a.edits(), [['two', k, stored]], k);
      assert.deepEqual(a.notices(), []);
    }
    for (const k of Object.keys(TYPED)) {
      const a = await open(t);
      a.app.openRow(R.two);
      a.type(k, TYPED[k][2]);
      leave(a);
      await settled();
      assert.notEqual(a.app.row, R.two);
      assert.deepEqual(a.edits(), [], k);
      assert.deepEqual(a.notices(), [refused(k)]);
    }
  });
});

test('Delete row offers nothing back that fits and keeps a text that does not', async (t) => {
  const a = await open(t);
  a.app.openRow(R.two);
  a.type('number', 'many');
  a.type('text', 'kept in the deleted row');
  a.button('Delete row').click();
  assert.deepEqual(a.ops().map((o) => o.op), ['set_cell', 'delete_rows']);
  assert.deepEqual(a.notices(), [['Your edit of Score was not saved.', 'many']]);
});

test('a value of a row, a property or a type that is gone is offered back once with the reason', async (t) => {
  await each(t, [
    ['someone deletes the row', (a) => a.gone(R.one), 'The row you were editing was deleted.'],
    ['someone deletes the property', (a, k) => a.delta([{ deleted: { id: P[k], inc: '5' } }]), 'The property you were editing was deleted.'],
    ['someone changes its type', (a, k) => a.delta([property(k, { type: 'checkbox', format: undefined })]), null],
    ['the row was deleted and restored', (a) => a.delta([{ ...ROWS[0], ref: { id: R.one, inc: '12' }, ver: '12' }]), null],
    ['the property was deleted and restored', (a, k) => a.delta([{ ...property(k), ref: { id: P[k], inc: '12' }, ver: '12' }]), null],
    ['the tab stops taking edits', (a) => a.app.net.stop('session_expired'), null],
    ['the notebook is full', (a) => a.reconnect({ session: undefined, session_id: undefined, read_only: 'disk_quota' }), null],
  ], async (t, change, message) => {
    for (const k of Object.keys(TYPED)) {
      for (const text of [TYPED[k][0], TYPED[k][2]]) {
        if (k === 'title' && message === null && change.toString().includes('checkbox')) continue; // a title keeps its type
        if (k === 'title' && /property/.test(message)) continue; // and nobody can delete it
        const a = await open(t, { hash: address('one') });
        a.type(k, text);
        change(a, k);
        assert.deepEqual(a.notices(), [[message ?? `Your edit of ${NAMES[k]} was not saved.`, text]], k);
        assert.deepEqual(a.edits(), []);
        assert.ok(a.panel.contains(a.active()), 'the focus stays in the panel');
        a.button('Close').click();
        assert.equal(a.notices().length, 1);
        assert.deepEqual(a.edits(), []);
      }
    }
  });
  await each(t, [
    ['someone deletes the row', (a) => a.gone(R.one), 'The row you were editing was deleted.'],
    ['someone deletes the property', (a, k) => a.delta([{ deleted: { id: P[k], inc: '5' } }]), 'The property you were editing was deleted.'],
    ['someone changes its type', (a, k) => a.delta([property(k, { type: 'checkbox', format: undefined })]), null],
    ['the tab stops taking edits', (a) => a.app.net.stop('session_expired'), null],
    ['the notebook is full', (a) => a.reconnect({ session: undefined, session_id: undefined, read_only: 'disk_quota' }), null],
  ], async (t, change, message) => {
    for (const tells of [true, false]) for (const k of ['title', 'number', 'date', 'url']) {
      for (const text of [TYPED[k][0], TYPED[k][2]]) {
        if (k === 'title' && change.toString().includes('P[k]')) continue;
        if (k === 'title' && change.toString().includes('checkbox')) continue;
        const a = await open(t);
        removals.tell = tells;
        a.press(a.cell('one', k), 'Enter');
        a.type(k, text, a.active());
        change(a, k);
        assert.deepEqual(a.notices(), [[message ?? `Your edit of ${NAMES[k]} was not saved.`, text]], `${k} in a cell`);
        assert.deepEqual(a.edits(), []);
        assert.equal(a.db().querySelector('.cell-input'), null);
      }
    }
  });
  await t.test('a cell offers only what was typed and not taken back', async (t) => {
    const a = await open(t);
    a.press(a.cell('one'), 'Enter');
    a.press(a.type('title', 'draft', a.active()), 'Escape');
    a.press(a.cell('one', 'number'), 'Enter');
    a.app.net.stop('session_expired');
    assert.deepEqual(a.notices(), []);
  });
  await t.test('an empty field is not offered', async (t) => {
    const a = await open(t, { hash: address('one') });
    a.type('text', '  ');
    a.gone(R.one);
    assert.deepEqual(a.notices(), []);
  });
});

test('a typed value that the host does not apply is offered back', async (t) => {
  const answers = {
    refused: [(a) => a.ack('refused'), (k) => `Your edit of ${NAMES[k]} was not saved.`],
    rejected: [(a) => a.reject(), (k) => `Your edit of ${NAMES[k]} was not saved.`],
    'the row is gone': [(a) => { a.gone(R.one); a.ack('ignored'); }, () => 'The row you were editing was deleted.'],
    'the property is gone': [(a, k) => { a.gone(P[k]); a.ack('ignored'); }, () => 'The property you were editing was deleted.'],
  };
  for (const [what, [answer, message]] of Object.entries(answers)) {
    for (const k of Object.keys(TYPED)) {
      if (k === 'title' && what === 'the property is gone') continue;
      await t.test(`${what}: ${k} in the panel`, async (t) => {
        const a = await open(t, { hash: address('one') });
        a.press(a.type(k, TYPED[k][0]), 'Enter');
        assert.equal(a.edits().length, 1);
        answer(a, k);
        assert.deepEqual(a.notices(), [[message(k), TYPED[k][1]]]);
      });
      if (k === 'text') continue; // the view hides it
      await t.test(`${what}: ${k} in a cell`, async (t) => {
        const a = await open(t);
        fire(a.cell('one', k), 'dblclick', {});
        a.press(a.type(k, TYPED[k][0], a.cell('one', k).querySelector('.cell-input')), 'Enter');
        assert.equal(a.edits().length, 1);
        answer(a, k);
        assert.deepEqual(a.notices(), [[message(k), TYPED[k][1]]]);
      });
    }
  }
  await t.test('but not a choice, a checkbox or a cleared value', async (t) => {
    const a = await open(t, { hash: address('one') });
    a.field('select').querySelector('button').click();
    choose(a, 'Doing');
    a.reject();
    const box = a.field('checkbox').querySelector('input');
    box.checked = false;
    fire(box, 'change');
    a.reject();
    assert.equal(box.checked, true, 'the control shows the saved value again');
    a.press(a.type('text', ''), 'Enter');
    a.reject();
    assert.deepEqual(a.notices(), []);
    assert.equal(a.input('text').value, 'First note');
  });
});

test('a rollback keeps unsaved text in its field until the row is known', async (t) => {
  await each(t, [
    ['the same row comes back', (a) => a.rows(), (a, input) => {
      assert.equal(input.value, 'draft');
      a.focused(input);
      a.panel.focus();
      assert.deepEqual(a.edits(), [['one', 'text', 'draft']]);
      assert.deepEqual(a.notices(), []);
    }],
    ['another row with this id comes back', (a) => a.rows([{ ...ROWS[0], ref: { id: R.one, inc: '12' }, ver: '12' }]), (a, input) => {
      assert.equal(input.value, 'First note');
      a.panel.focus();
      assert.deepEqual(a.edits(), []);
      assert.deepEqual(a.notices(), [['Your edit of Notes was not saved.', 'draft']]);
    }],
    ['the row is gone', (a) => a.rows(ROWS.slice(1)), (a) => {
      assert.deepEqual(a.edits(), []);
      assert.deepEqual(a.notices(), [['The row you were editing was deleted.', 'draft']]);
      assert.equal(a.note(), 'This row was deleted.');
      a.focused(a.panel);
    }],
  ], async (t, back, check) => {
    const a = await open(t, { hash: address('one') });
    const input = a.type('text', 'draft');
    a.delta([], { reset: true, tree: [page('a', { title: 'Home', position: 'A' }), page('b', { title: 'Plans', position: 'B' })] });
    assert.equal(a.note(), 'Loading…');
    assert.equal(input.value, 'draft');
    a.press(input, 'Enter');
    assert.deepEqual(a.edits(), [], 'nothing is written while the row is not there');
    assert.equal(input.value, 'draft');
    a.tree(); a.page(); a.schema();
    assert.deepEqual(a.notices(), []);
    back(a);
    check(a, input);
  });
});

test('edits of other people show at once and leave unsaved text alone', async (t) => {
  const a = await open(t, { hash: address('one') });
  const input = a.type('text', 'mine');
  const theirs = { title: 'Uno', text: 'theirs', number: '30', checkbox: false, select: O.doing, multi: [O.blue], date: '2027-05-05', url: 'https://uno.test/' };
  a.delta([row('one', theirs, { ver: '11' })]);
  a.isOpen('one');
  assert.equal(input.value, 'mine');
  a.focused(input);
  assert.deepEqual(['title', 'number', 'date', 'url'].map((k) => a.input(k).value), ['Uno', '30', '2027-05-05', 'https://uno.test/']);
  assert.equal(a.field('checkbox').querySelector('input').checked, false);
  assert.equal(a.field('select').querySelector('button').textContent, 'Doing');
  assert.equal(a.field('multi').querySelector('button').textContent, 'Blue');
  a.press(input, 'Escape');
  assert.equal(input.value, 'theirs', 'Esc goes back to what is saved now');
});

test('another format of a number leaves what a person types alone and shows for a reader', async (t) => {
  const format = (a) => a.delta([property('number', { type: 'number', format: 'comma' })]);
  await t.test('while a person types', async (t) => {
    const a = await open(t, { hash: address('one') });
    const input = a.input('number');
    input.focus();
    a.type('number', '12345');
    format(a);
    a.focused(input);
    assert.deepEqual([input.value, a.notices(), a.edits()], ['12345', [], []]);
    a.press(input, 'Enter');
    assert.deepEqual(a.edits(), [['one', 'number', '12345']]);
  });
  await t.test('for a reader', async (t) => {
    const a = await open(t, { hash: address('one'), access: 'public' });
    a.delta([row('one', { number: '12345' }, { ver: '11' })]);
    const shown = () => a.field('number').querySelector('.rowpanel-value').textContent;
    assert.equal(shown(), '12345');
    format(a);
    assert.equal(shown(), '12,345');
  });
});

test('a value can go back to the one before, also when someone else saved the same text', async (t) => {
  for (const [k, before, after] of [['title', 'One', 'Uno'], ['text', null, 'mine'], ['number', '3', '4'], ['date', null, '2027-05-05'], ['url', null, 'https://uno.test/']]) await t.test(k, async (t) => {
    const a = await open(t, { hash: address('one') });
    const cells = { title: 'One', number: '3' };
    a.delta([row('one', { ...cells, [k]: before }, { ver: '11' })]);
    const enter = (text) => { a.press(a.type(k, text), 'Enter'); };
    a.type(k, after);
    a.delta([row('one', { ...cells, [k]: after }, { ver: '12' })]);
    enter(after);
    enter(before ?? '');
    assert.deepEqual(a.edits().map(([, , value]) => value), [after, before ?? (k === 'text' ? '' : null)]);
    assert.equal(a.input(k).value, before ?? '');
  });
});

test('a row that this tab made keeps the text of its fields when the host confirms it', async (t) => {
  const a = await open(t);
  a.db().querySelectorAll('button').find((b) => b.textContent === 'New row').click();
  const { n, ops: [{ proposed_id: id }] } = a.socket().frames('action').at(-1);
  a.app.openRow(id);
  const input = a.type('title', 'Fresh');
  a.delta([row(id, { title: '' }, { inc: '11' })], { from: { session_id: 'me', n } });
  a.ack();
  assert.equal(input.value, 'Fresh');
  a.focused(input);
  assert.deepEqual(a.notices(), []);
  a.press(input, 'Enter');
  assert.deepEqual(a.edits(), [[id, 'title', 'Fresh']]);
});

test('a save does not write into the field, so the caret stays', async (t) => {
  const a = await open(t, { hash: address('one') });
  const input = a.type('text', 'Second note');
  let writes = 0;
  Object.defineProperty(input, 'value', { get: () => 'Second note', set: () => { writes++; } });
  a.press(input, 'Enter');
  a.delta([row('one', { title: 'One', text: 'Second note' }, { ver: '11' })]);
  a.ack();
  assert.deepEqual(a.edits(), [['one', 'text', 'Second note']]);
  assert.equal(writes, 0);
});

test('empty properties fold, and stay where they are while the person fills them in', async (t) => {
  const a = await open(t, { hash: address('two') });
  const fold = a.app.panel.foldBtn;
  assert.deepEqual(a.fields(), [['Name', 'Score', 'Done', 'Status'], []], 'an unchecked box is not empty');
  assert.equal(fold.textContent, '4 empty properties');
  assert.equal(fold.getAttribute('aria-expanded'), 'false');
  a.delta([row('two', { title: 'Two', number: '9', select: O.doing, date: '2027-01-01' }, { ver: '11' })]);
  assert.deepEqual(a.fields(), [['Name', 'Score', 'Done', 'Status', 'Due'], []], 'someone filled one in');
  assert.equal(fold.textContent, '3 empty properties');
  fold.click();
  assert.equal(fold.getAttribute('aria-expanded'), 'true');
  assert.deepEqual(a.fields()[1], ['Notes', 'Tags', 'Site'], 'and it stays above the line');
  const input = a.type('text', 'now filled');
  a.press(input, 'Enter');
  assert.deepEqual(a.fields()[1], ['Notes', 'Tags', 'Site']);
  a.focused(input);
  a.press(a.type('number', ''), 'Enter');
  assert.ok(a.fields()[0].includes('Score'), 'a cleared property does not jump away');
  a.button('Next row').click();
  assert.deepEqual(a.fields()[1], [], 'every row starts folded');
  a.button('Previous row').click();
  assert.ok(a.fields()[0].includes('Notes'));
});

test('a field keeps the focus and its text while other people change what stands around it', async (t) => {
  const two = (cells, ver) => row('two', { title: 'Two', number: '9', select: O.doing, ...cells }, { ver });
  await each(t, [['a browser that tells of a lost focus', true], ['one that does not', false]], async (t, tells) => {
    const a = await open(t, { hash: address('two') });
    removals.tell = tells;
    a.delta([two({ text: 'theirs' }, '11')]);
    assert.deepEqual(a.fields()[0], ['Name', 'Notes', 'Score', 'Done', 'Status']);
    const input = a.type('text', 'half typ');
    a.delta([two({}, '12')]);
    a.focused(input, 'the text of the other person went away again');
    a.delta([two({ multi: [O.red] }, '13')]);
    a.focused(input, 'a property came up below');
    const db = a.app.view().get(DB);
    a.delta([{ ...db, property_order: [...db.property_order].reverse(), ver: '14' }]);
    assert.deepEqual(a.fields()[0], ['Name', 'Tags', 'Status', 'Done', 'Score', 'Notes']);
    a.focused(input, 'every property has another place');
    a.delta([{ ...db, ver: '15' }]);
    assert.deepEqual(a.fields()[0], ['Name', 'Notes', 'Score', 'Done', 'Status', 'Tags']);
    a.focused(input, 'and is back in its first one');
    a.delta([two({ url: 'https://two.test/', multi: [O.red] }, '16')]);
    a.focused(input, 'a property came up below');
    assert.equal(input.value, 'half typ');
    assert.deepEqual(a.edits(), []);
    assert.deepEqual(a.notices(), []);
    a.press(input, 'Enter');
    assert.deepEqual(a.edits(), [['two', 'text', 'half typ']]);
  });
});

test('the name of a picker tells what is chosen', async (t) => {
  const a = await open(t, { hash: address('one') });
  const label = (k) => a.field(k).querySelector('.rowpanel-pick').getAttribute('aria-label');
  assert.equal(label('select'), 'Status: Todo');
  a.delta([row('one', { title: 'One', multi: [O.red, O.blue] }, { ver: '11' })]);
  assert.equal(label('select'), 'Status: Empty');
  assert.equal(label('multi'), 'Tags: Red, Blue');
  a.delta([{ ...a.app.view().get(O.red), name: 'Crimson', ver: '12' }, property('multi', { name: 'Labels' })]);
  assert.equal(label('multi'), 'Labels: Crimson, Blue');
});

test('an edit in the panel keeps the row in a filtered view', async (t) => {
  const a = await open(t);
  a.tab('Open').click();
  a.app.openRow(R.one);
  a.field('select').querySelector('button').click();
  choose(a, 'Doing');
  a.isOpen('one');
  assert.match(a.cell('one').textContent, /Hidden by this view’s filter/);
  a.button('Next row').click();
  a.isOpen('three');
});

test('Keep my text puts the text below the database and the focus into the panel', async (t) => {
  await t.test('while a row is open', async (t) => {
    const a = await open(t, { hash: address('one') });
    a.type('number', 'many');
    a.button('Next row').click();
    assert.equal(a.app.banners.parentNode, a.app.panel.notices, 'the notice stands in the open panel');
    const keep = a.button('Keep my text');
    keep.focus();
    keep.click();
    const [op] = a.ops();
    assert.equal(op.op, 'create_block');
    assert.deepEqual(op.place.after, { id: bid('db'), inc: '5' });
    assert.deepEqual(op.content, { kind: 'paragraph', text: [{ text: 'many', marks: [] }] });
    assert.deepEqual(a.notices(), []);
    a.focused(a.panel);
    a.isOpen('two');
  });
  await t.test('after the row closed', async (t) => {
    const a = await open(t, { hash: address('one') });
    a.type('number', 'many');
    a.button('Close').click();
    assert.equal(a.app.banners.parentNode, a.app.article);
    a.button('Keep my text', a.app.article).click();
    assert.equal(a.active().textContent, 'many', 'the new block has the focus, as after every such notice');
  });
  await t.test('Dismiss leaves the focus in the panel', async (t) => {
    const a = await open(t, { hash: address('one') });
    a.type('number', 'many');
    a.button('Next row').click();
    a.button('Dismiss').focus();
    a.active().click();
    assert.equal(a.app.banners.children.length, 0);
    a.focused(a.panel);
  });
});

test('Keep my text splits a text that is too long for one block', async (t) => {
  const long = '가'.repeat(8000) + '😀'.repeat(8000) + 'end';
  for (const where of ['after the database', 'at the end when the database is gone']) {
    await t.test(where, async (t) => {
      const a = await open(t, { hash: address('one') });
      a.type('text', long);
      a.button('Next row').click();
      if (where.startsWith('at the end')) a.gone(bid('db'));
      a.button('Keep my text').click();
      const ops = a.ops();
      assert.deepEqual(ops.map((o) => [...o.content.text[0].text].length), [8000, 8000, 3]);
      assert.equal(ops.map((o) => o.content.text[0].text).join(''), long);
      const order = a.app.view().order(pid('a')).map((b) => (b.content.text || []).map((r) => r.text).join('')).map((text) => [...text][0]);
      assert.deepEqual(order.slice(-3), ['가', '😀', 'e'], 'the parts keep their order');
      assert.equal(new Set(ops.map((o) => o.ref)).size, 3);
      assert.equal(new Set(ops.map((o) => o.proposed_id)).size, 3);
    });
  }
});

test('the browser warns before a reload while a field has unsaved text', async (t) => {
  const a = await open(t, { hash: address('one') });
  const warns = () => fire(document.body, 'beforeunload', {}).defaultPrevented;
  assert.equal(warns(), false);
  a.type('number', 'many');
  assert.equal(warns(), true);
  a.press(a.input('number'), 'Escape');
  assert.equal(warns(), false);
});

test('the focus stays in the panel when a change takes the focused element away', async (t) => {
  const a = await open(t, { hash: address('one') });
  a.field('multi').querySelector('button').focus();
  a.delta([{ deleted: { id: P.multi, inc: '5' } }]);
  a.focused(a.panel);
  a.field('select').querySelector('button').click();
  a.gone(R.one);
  a.focused(a.panel);
  assert.equal(a.panel.querySelector('.db-pop'), null, 'the open picker is gone too');
  for (const label of ['Delete row', 'Copy link']) {
    const b = await open(t, { hash: address('one') });
    b.button(label).focus();
    b.gone(R.one);
    b.focused(b.panel, `${label} is hidden`);
  }
});

test('text of a row, a property and an option only ever becomes text', async (t) => {
  const evil = '<img src=x onerror=alert(1)>';
  const a = await open(t, { hash: address('one') });
  a.delta([row('one', { title: evil, text: evil, select: O.todo }, { ver: '11' }), property('text', { name: evil })]);
  assert.equal(a.input('text').value, evil);
  assert.equal(a.field('text').querySelector('.rowpanel-name').textContent, evil);
  assert.equal(a.panel.querySelector('img'), null);
});
