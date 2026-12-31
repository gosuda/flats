// The open row: how it opens and closes, its address and the browser history,
// what the panel says while the row is not there, the order of previous and
// next, and where the focus goes.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, address, settled, row, property, ROWS, R, P, O, V, DB } from './rows.mjs';
import { page, block, para, pid, bid, editable } from './page.mjs';
import { fire, resize } from './dom.mjs';

const each = async (t, cases, run) => { for (const [name, ...args] of cases) await t.test(name, (t) => run(t, ...args)); };

test('a row opens from the table and from a card with the mouse and the keyboard', async (t) => {
  await each(t, [
    ['the Open button', (a) => a.button('Open One', a.cell('one')).click()],
    ['the row menu', (a) => { a.db().querySelector(`tr[data-row="${R.one}"] .row-handle`).click(); a.button('Open', a.db().querySelector('.db-pop')).click(); }],
    ['Ctrl+Enter in a cell', (a) => { a.cell('one', 'number').focus(); a.press(a.active(), 'Enter', { ctrlKey: true }); }],
    ['Cmd+Enter in a cell', (a) => { a.cell('one').focus(); a.press(a.active(), 'Enter', { metaKey: true }); }],
    ['a click on a card', (a) => { a.tab('Board').click(); a.card('one').click(); }],
    ['Enter on a card', (a) => { a.tab('Board').click(); a.card('one').focus(); a.press(a.active(), 'Enter'); }],
  ], async (t, opens) => {
    const a = await open(t);
    assert.equal(a.panel.hidden, true);
    opens(a);
    a.isOpen('one');
    a.focused(a.panel, 'the panel has the focus, and no field that would open a keyboard');
    assert.deepEqual(a.ops(), [], 'opening a row changes nothing');
  });
});

test('a click counts when the database changes between the press and the release', async (t) => {
  const changed = (n) => (a) => a.delta([row(n, { title: `${n} changed`, select: O.todo, number: '7' }, { ver: '11' })]);
  await each(t, [
    ['a card, another row changes', (a) => { a.tab('Board').click(); return a.card('one'); }, changed('three')],
    ['a card, its row changes', (a) => { a.tab('Board').click(); return a.card('one'); }, changed('one')],
    ['the Open button, a person moves', (a) => a.button('Open One', a.cell('one')), (a) => a.presence('Minji', 'two', 'number')],
  ], async (t, target, change) => {
    for (const release of ['pointerup', 'pointercancel', 'contextmenu']) {
      const a = await open(t);
      const el = target(a);
      fire(el, 'pointerdown');
      change(a);
      change(a);
      assert.ok(el.isConnected, 'the element under the pointer stays');
      fire(document.body, release);
      if (release === 'pointerup') { el.click(); a.isOpen('one'); }
      t.mock.timers.tick(1);
      assert.ok(!el.isConnected, 'the change shows after the release');
      const card = a.card('one') ?? a.cell('one');
      a.delta([row('one', { title: 'Later', select: O.todo }, { ver: '12' })]);
      assert.ok(!card.isConnected, 'and the next one at once');
    }
  });
  await t.test('only the rows that changed are drawn anew, whatever else is pressed', async (t) => {
    const a = await open(t);
    const [one, two, three] = [a.cell('one'), a.cell('two'), a.cell('three')];
    fire(one, 'pointerdown');
    changed('three')(a);
    fire(one, 'pointerdown');
    changed('two')(a);
    fire(one, 'pointerup');
    t.mock.timers.tick(1);
    assert.deepEqual([one, two, three].map((c) => c.isConnected), [true, false, false]);
  });
  const released = (t) => { fire(document.body, 'pointerup'); t.mock.timers.tick(1); };
  const cellsOf = (a) => a.db().querySelectorAll('tr[data-row]').map((tr) => tr.dataset.row);
  await t.test('a row that someone deletes keeps its place until the release', async (t) => {
    for (const name of ['one', 'two']) { // a row above, and the pressed row
      const a = await open(t);
      const rows = cellsOf(a);
      const button = a.button('Open Two', a.cell('two'));
      fire(button, 'pointerdown');
      a.gone(R[name]);
      fire(a.db().querySelector('.tablewrap'), 'scroll');
      assert.deepEqual(cellsOf(a), rows);
      assert.ok(button.isConnected);
      fire(document.body, 'pointerup');
      button.click();
      if (name === 'one') a.isOpen('two'); else assert.match(a.note(), /may have been deleted/);
      t.mock.timers.tick(1);
      assert.deepEqual(cellsOf(a), rows.filter((id) => id !== R[name]));
    }
  });
  await t.test('a deleted row is not drawn when its place is drawn again during the press', async (t) => {
    const many = Array.from({ length: 80 }, (_, i) => row('r_' + 'abcdefghijklmnopqrstuvwxyz234567'[i >> 5] + 'abcdefghijklmnopqrstuvwxyz234567'[i & 31] + 'q'.repeat(23) + 'a', { title: `Row ${i}` }));
    const a = await open(t, { rows: many });
    const wrap = a.db().querySelector('.tablewrap');
    assert.ok(cellsOf(a).length < 80, 'only a part of the rows is drawn');
    fire(a.db().querySelector('.row-open'), 'pointerdown');
    a.gone(many[70].ref.id);
    wrap.scrollTop = 70 * 36;
    fire(wrap, 'scroll');
    assert.equal(a.db().querySelector(`tr[data-row="${many[70].ref.id}"]`).textContent, '');
    released(t);
    assert.equal(a.db().querySelector(`tr[data-row="${many[70].ref.id}"]`), null);
    assert.ok(a.db().textContent.includes('Row 71'));
  });
  await t.test('the tabs, the chips and New row wait for the release too', async (t) => {
    for (const [get, done] of [
      [(a) => a.tab('Board'), (a) => assert.ok(a.card('one'))],
      [(a) => a.button('Add filter', a.db()), (a) => assert.ok(a.db().querySelector('.db-pop form'))],
      [(a) => a.button('New row', a.db()), (a) => assert.equal(a.ops().at(-1).op, 'create_row')],
    ]) {
      const a = await open(t);
      const el = get(a);
      fire(el, 'pointerdown');
      a.delta([property('text', { name: 'Remarks' })]);
      assert.ok(el.isConnected, el.textContent);
      fire(document.body, 'pointerup');
      el.click();
      t.mock.timers.tick(1);
      assert.ok(!el.isConnected);
      done(a);
    }
  });
  await t.test('a press in an open form too, but not one that has ended unseen', async (t) => {
    const a = await open(t);
    const shows = (text) => a.db().textContent.includes(text);
    a.button('Add filter', a.db()).click();
    fire(a.db().querySelector('.db-pop select'), 'pointerdown');
    changed('three')(a);
    assert.ok(!shows('three changed'));
    released(t);
    assert.ok(shows('three changed'));
    fire(a.cell('one'), 'pointerdown');
    changed('two')(a);
    fire(document.body, 'pointermove', { buttons: 1 });
    t.mock.timers.tick(1);
    assert.ok(!shows('two changed'), 'the button is still down');
    fire(document.body, 'pointermove', { buttons: 0 });
    t.mock.timers.tick(1);
    assert.ok(shows('two changed'));
  });
  await t.test('and nothing is drawn in a view that went away', async (t) => {
    const a = await open(t);
    const db = a.db();
    fire(a.cell('one'), 'pointerdown');
    changed('three')(a);
    location.hash = '#/' + pid('b');
    released(t);
    assert.equal(a.app.page, pid('b'));
    assert.match(db.textContent, /Three/);
    assert.doesNotMatch(db.textContent, /three changed/);
  });
});

test('a change by someone else does not scroll back to the focused row', async (t) => {
  await each(t, [
    ['a cell', () => {}, (a) => a.cell('one')],
    ['a card', (a) => a.tab('Board').click(), (a) => a.card('one')],
  ], async (t, before, target) => {
    const a = await open(t);
    before(a);
    target(a).focus();
    const change = (n) => { document.scrolledTo = null; a.delta([row('one', { title: 'One', select: O.todo, number: String(n) }, { ver: String(n) })]); a.focused(target(a)); };
    document.under = a.app.article;
    change(11);
    assert.equal(document.scrolledTo, null, 'the person looks at another part of the page');
    document.under = target(a);
    change(12);
    a.focused(document.scrolledTo, 'a row in sight stays in sight');
  });
});

test('the keys and gestures of cells and cards keep their meaning', async (t) => {
  const a = await open(t);
  fire(a.cell('one'), 'dblclick', {});
  assert.ok(a.cell('one').querySelector('.cell-input'), 'a double-click edits the cell');
  a.press(a.active(), 'Escape');
  a.press(a.cell('one'), 'Enter');
  assert.ok(a.cell('one').querySelector('.cell-input'), 'Enter edits the cell');
  a.press(a.active(), 'Escape');
  const button = a.button('Open One', a.cell('one'));
  fire(button, 'dblclick', {});
  a.press(button, 'Enter');
  assert.equal(a.db().querySelector('.cell-input'), null, 'the Open button does not edit the cell');
  a.db().querySelector(`tr[data-row="${R.one}"] .row-handle`).click();
  assert.deepEqual(a.db().querySelectorAll('.db-pop [role=menuitem]').map((b) => b.textContent), ['Open', 'Insert row above', 'Delete row']);
  assert.match(button.getAttribute('title'), /^Open \((Ctrl\+|⌘)Enter\)$/);

  a.tab('Board').click();
  a.card('one').querySelector('a').click();
  assert.equal(a.panel.hidden, true, 'a link in a card is followed');
  assert.match(a.card('one').getAttribute('aria-label'), /^One\. Enter opens it\. Left and right arrows change Status/);
  a.press(a.card('one'), 'ArrowRight');
  assert.deepEqual(a.edits(), [['one', 'select', O.doing]], 'an arrow key moves the card');
  assert.equal(a.card('one').getAttribute('draggable'), 'true');
});

test('cards show the name of each property before its value', async (t) => {
  const a = await open(t);
  a.tab('Board').click();
  assert.deepEqual(a.card('one').querySelector('.meta').children.map((n) => n.textContent), ['Score 3', 'Site https://one.test/']);
  assert.deepEqual(a.card('two').querySelector('.meta').children.map((n) => n.textContent), ['Score 9']);
});

test('a row link opens the row when it arrives, in whatever window', async (t) => {
  const a = await open(t, { hash: address('three'), load: false });
  assert.equal(a.panel.hidden, false, 'the panel waits for the row');
  const steps = [() => a.welcome(), () => a.tree(), () => a.page(), () => a.schema(), () => a.window(1, ROWS.slice(0, 2), false)];
  for (const step of steps) {
    step();
    assert.equal(a.note(), 'Loading…');
    assert.notEqual(a.active(), a.panel);
  }
  a.window(2, ROWS.slice(2, 3), false);
  assert.ok(a.db().querySelector('.db-loading'), 'more rows are still coming');
  a.isOpen('three');
  assert.equal(a.note(), '');
  a.focused(a.panel, 'the link gives the focus to the row');
  a.window(3, ROWS.slice(3), true);
  a.isOpen('three');
});

test('a row link leaves the focus where the person put it meanwhile', async (t) => {
  const a = await open(t, { hash: address('one'), load: false });
  a.welcome(); a.tree(); a.page(); a.schema();
  editable(a.app, 'x').focus();
  a.rows();
  a.isOpen('one');
  a.focused(editable(a.app, 'x'));
});

test('a link to a block waits for its page, and a malformed second part opens the page', async (t) => {
  await t.test('a block', async (t) => {
    const a = await open(t, { hash: `#/${pid('a')}/${bid('x')}`, load: false });
    a.welcome(); a.tree();
    a.focused(document.body);
    a.page();
    a.focused(editable(a.app, 'x'));
  });
  await t.test('a block that is gone', async (t) => {
    const a = await open(t, { hash: `#/${pid('a')}/${bid('gone')}`, load: false });
    a.welcome(); a.all();
    a.focused(document.body);
    a.delta([block('gone', 'a', para('late'), { position: 'D' })]);
    a.focused(document.body, 'a block that comes later does not take the focus');
  });
  for (const second of ['x', 'r_short', `${R.one}/${R.two}`, '%', 'd_' + 'a'.repeat(26)]) {
    await t.test(`the second part ${second}`, async (t) => {
      const a = await open(t, { hash: `#/${pid('a')}/${second}` });
      assert.equal(a.app.page, pid('a'));
      assert.equal(a.panel.hidden, true);
      assert.ok(a.cell('one'), 'the page is there');
    });
  }
});

const NONE = 'This page has no such row. It may have been deleted, or moved to another page with its database.';

test('the panel says that a row loads, was deleted or is not on the page', async (t) => {
  await each(t, [
    ['the database is stale', (a) => a.delta([{ deleted: { id: R.one, inc: '5' } }], { scopes: [{ kind: 'database', id: DB }] }), 'Loading…'],
    ['the page is stale', (a) => a.delta([{ deleted: { id: R.one, inc: '5' } }], { scopes: [{ kind: 'page', id: pid('a') }] }), 'Loading…'],
    ['a rollback', (a) => a.delta([], { reset: true }), 'Loading…'],
    ['a resync that lost the row', (a) => { a.resync(); a.isOpen('one'); a.gone(R.one); }, 'Loading…'],
    ['and its new snapshot', (a) => { a.resync(); a.all(); a.isOpen('one'); a.resync(); a.tree(); a.page(); a.schema(); a.isOpen('one'); a.rows(ROWS.slice(1)); }, 'This row was deleted.'],
    ['someone deletes the row', (a) => a.gone(R.one), 'This row was deleted.'],
    ['the database moves to another page', (a) => a.delta([block('db', 'b', { kind: 'database', database: DB })]), NONE],
    ['the database is deleted', (a) => a.gone(bid('db')), NONE],
  ], async (t, change, text) => {
    const a = await open(t, { hash: address('one') });
    a.isOpen('one');
    change(a);
    assert.equal(a.note(), text);
    assert.deepEqual(a.fields().flat(), []);
    a.focused(a.panel);
    assert.equal(a.button('Delete row').hidden, true);
    if (text !== 'Loading…') assert.equal(a.spoken(), text);
    // No state is final.
    a.all();
    a.delta([block('db', 'a', { kind: 'database', database: DB }, { position: 'C' }), ROWS[0]]);
    a.isOpen('one');
  });
  await t.test('a link to a row that is not there', async (t) => {
    const a = await open(t, { hash: address('r_' + 'z'.repeat(26)) });
    assert.equal(a.note(), NONE);
    for (const lost of [() => a.resync(), () => a.reconnect()]) {
      lost();
      assert.equal(a.note(), 'Loading…', 'changes may have been missed');
      a.all();
      assert.equal(a.note(), NONE);
    }
    assert.ok(a.button('Close'));
    a.button('Close').click();
    a.isClosed();
  });
});

test('a row stays in the open panel while its database loads again', async (t) => {
  const a = await open(t, { hash: address('two') });
  a.unfold();
  const input = a.type('text', 'half a sen');
  a.resync();
  a.isOpen('two');
  a.tree(); a.page(); a.schema(); a.window(1, ROWS.slice(0, 1), false);
  a.isOpen('two');
  a.window(2, ROWS.slice(1), true);
  a.reconnect();
  a.isOpen('two');
  a.focused(input);
  assert.equal(input.value, 'half a sen');
  assert.deepEqual(a.notices(), []);
});

test('a reconnect without a new snapshot of the page keeps the page as loaded', async (t) => {
  const a = await open(t, { hash: '#/' + pid('b') });
  const plans = { kind: 'page', id: pid('b') };
  a.socket().recv({ t: 'snapshot', generation: a.app.net.generation, seq: '10', scope: plans, spill: 's', spill_part: 1, part: 0, parts: 1, data: { items: [] } });
  assert.ok(a.app.store.canonical.hasScope(plans));
  a.reconnect();
  assert.ok(a.app.store.canonical.hasScope(plans), 'the host goes on where it stopped');
});

test('a row link to a page that does not exist shows only the message of the page', async (t) => {
  await t.test('on a cold load', async (t) => {
    const a = await open(t, { hash: address('one', 'gone') });
    assert.equal(a.app.titleEl.textContent, 'This page does not exist');
    assert.equal(a.panel.hidden, true);
  });
  await t.test('when the page is deleted', async (t) => {
    const a = await open(t, { hash: address('one') });
    a.type('number', '77');
    a.delta([], { tree: [{ deleted: { id: pid('a'), inc: '5' } }] });
    assert.equal(a.app.titleEl.textContent, 'This page does not exist');
    assert.equal(a.panel.hidden, true);
  });
});

test('Back, Esc and Close close the panel and leave the history as it was', async (t) => {
  await each(t, [
    ['Back', () => history.back()],
    ['Esc', (a) => a.press(a.panel, 'Escape')],
    ['Esc held down', (a) => { a.press(a.panel, 'Escape'); for (let i = 0; i < 5; i++) a.press(document.body, 'Escape', { repeat: true }); }],
    ['Esc twice', (a) => { a.press(a.panel, 'Escape'); a.press(a.panel, 'Escape'); }],
    ['Close', (a) => a.button('Close').click()],
  ], async (t, close) => {
    const a = await open(t, { hash: '#/' + pid('b') });
    location.hash = address();
    a.page(); a.schema(); a.rows();
    a.button('Open One', a.cell('one')).click();
    assert.equal(history.length, 3, 'an opened row adds one entry');
    a.button('Next row').click();
    a.button('Next row').click();
    a.button('Open Four', a.cell('four')).click();
    a.isOpen('four');
    assert.equal(history.length, 3, 'another row takes the place of the first');
    close(a);
    await settled();
    a.isClosed();
    history.back();
    await settled();
    assert.equal(location.hash, '#/' + pid('b'), 'one step before the page');
  });
});

test('closing a row that a link opened stays in the notebook', async (t) => {
  const a = await open(t, { hash: address('one') });
  a.button('Next row').click();
  a.isOpen('two');
  a.button('Close').click();
  await settled();
  a.isClosed();
  assert.equal(history.length, 1);
});

test('an address change right after Close is the one that counts', async (t) => {
  await each(t, [
    ['a page link', (a) => fire(a.app.side.querySelector(`[data-id="${pid('b')}"] a`), 'click', {}), (a) => assert.equal(a.app.page, pid('b'))],
    ['another row', (a) => a.button('Open Two', a.cell('two')).click(), (a) => a.isOpen('two')],
  ], async (t, go, check) => {
    const a = await open(t);
    a.button('Open One', a.cell('one')).click();
    a.button('Close').click();
    go(a);
    await settled();
    await settled();
    check(a);
    assert.equal(history.length, 2, 'the entry of the closed row is gone');
    history.back();
    await settled();
    a.isClosed();
  });
});

test('a link with a row opens it, and a link without one closes the panel', async (t) => {
  const a = await open(t);
  a.button('Open One', a.cell('one')).click();
  a.type('number', '12');
  location.hash = address('two');
  a.isOpen('two');
  assert.deepEqual(a.edits(), [['one', 'number', '12']], 'the row that was open is saved');
  assert.equal(history.length, 3);
  location.hash = address();
  a.isClosed();
  history.back();
  await settled();
  a.isOpen('two');
  history.back();
  await settled();
  a.isOpen('one');
});

test('closing the panel returns the focus to the row in the view', async (t) => {
  await each(t, [
    ['its title cell', {}, () => {}, (a) => a.cell('one')],
    ['its card', {}, (a) => a.tab('Board').click(), (a) => a.card('one')],
    ['the first row when the view hides it', {}, (a) => a.tab('By score').click(), (a) => a.cell('one')],
    ['the row that was opened last', {}, () => {}, (a) => a.cell('two'), 'two'],
    ['the first row of a filtered view', { hash: address('two') }, (a) => a.tab('Open').click(), (a) => a.cell('one'), 'two'],
    ['the view tab when nothing is left', { hash: address('two'), rows: [ROWS[1]] }, (a) => a.tab('Open').click(), (a) => a.tab('Open'), 'two'],
    ['the toggle that hides the database', { hash: address('two'), inToggle: true }, () => {}, (a) => a.fold(), 'two'],
  ], async (t, options, before, target, name = 'one') => {
    for (const close of [(a) => a.press(a.panel, 'Escape'), (a) => a.button('Close').click(), () => history.back()]) {
      await t.test('', async (t) => {
        const a = await open(t, options);
        before(a);
        if (!options.hash) a.app.openRow(R[name]);
        else if (close.toString().includes('back')) return; // Back leaves the notebook
        a.isOpen(name);
        a.panel.focus();
        close(a);
        await settled();
        a.isClosed();
        a.focused(target(a));
      });
    }
  });
});

test('a toggle that is closed again hides the view from the open row', async (t) => {
  const steps = (a) => ['Previous row', 'Next row'].map((label) => a.button(label).getAttribute('aria-disabled'));
  await each(t, [
    ['Esc', (a) => a.press(a.panel, 'Escape')],
    ['Close', (a) => a.button('Close').click()],
    ['Back', () => history.back()],
  ], async (t, close) => {
    const a = await open(t, { inToggle: true });
    a.fold().click();
    a.app.openRow(R.two);
    assert.deepEqual(steps(a), [null, null]);
    a.fold().click();
    assert.deepEqual(steps(a), ['true', 'true'], 'a view that nobody sees gives no order');
    a.fold().click();
    assert.deepEqual(steps(a), [null, null]);
    a.fold().click();
    a.panel.focus();
    close(a);
    await settled();
    a.isClosed();
    a.focused(a.fold());
  });
  await t.test('the outermost closed toggle takes the focus', async (t) => {
    const a = await open(t, { inToggle: true });
    a.delta([
      block('outer', 'a', para('All of it', 'toggle'), { position: 'B' }),
      block('fold', 'a', para('Details', 'toggle'), { position: 'B', parent: 'outer', ver: '11' }),
    ]);
    a.fold('outer').click();
    a.fold().click();
    a.app.openRow(R.two);
    a.fold().click();
    a.fold('outer').click();
    a.panel.focus();
    a.button('Close').click();
    await settled();
    a.focused(a.fold('outer'));
  });
  await t.test('a Public visitor keeps the properties of the open view', async (t) => {
    const a = await open(t, { access: 'public', inToggle: true });
    a.fold().click();
    a.tab('Board').click();
    a.app.openRow(R.one);
    assert.ok(!a.fields().flat().includes('Due'));
    a.fold().click();
    assert.ok(!a.fields().flat().includes('Due'));
    assert.ok(a.fields().flat().includes('Site'));
  });
});

test('Open on the row that is open moves the focus into the panel', async (t) => {
  const a = await open(t);
  a.button('Open One', a.cell('one')).click();
  a.press(a.type('number', '12'), 'Enter');
  a.cell('one').focus();
  a.press(a.active(), 'Enter', { ctrlKey: true });
  a.focused(a.panel);
  a.isOpen('one');
  assert.equal(history.length, 2);
  assert.deepEqual(a.edits(), [['one', 'number', '12']]);
});

test('closing the panel leaves the focus with a person who works elsewhere', async (t) => {
  const a = await open(t);
  a.button('Open One', a.cell('one')).click();
  editable(a.app, 'x').focus();
  history.back();
  await settled();
  a.isClosed();
  a.focused(editable(a.app, 'x'));
});

test('closing the panel does not go to the block of the address behind it', async (t) => {
  for (const tag of ['x', 'db']) {
    for (const close of [(a) => a.button('Close').click(), () => history.back()]) {
      await t.test(tag, async (t) => {
        const hash = `#/${pid('a')}/${bid(tag)}`;
        const a = await open(t, { hash });
        a.button('Open Two', a.cell('two')).click();
        close(a);
        await settled();
        a.isClosed(hash);
        a.focused(a.cell('two'));
        assert.equal(a.app.selection.active, false, 'the database block is not selected, so Delete cannot remove it');
      });
    }
  }
  await t.test('but a link to the block does', async (t) => {
    const a = await open(t);
    a.button('Open Two', a.cell('two')).click();
    a.app.go(`${pid('a')}/${bid('x')}`);
    a.isClosed(`#/${pid('a')}/${bid('x')}`);
    a.focused(editable(a.app, 'x'));
  });
  await t.test('and an address of the block that the person types does, but not a step back to it', async (t) => {
    const a = await open(t);
    a.button('Open Two', a.cell('two')).click();
    a.type('number', '12');
    const hash = `#/${pid('a')}/${bid('x')}`;
    location.hash = hash;
    a.isClosed(hash);
    a.focused(editable(a.app, 'x'));
    assert.deepEqual(a.edits(), [['two', 'number', '12']]);
    history.back();
    await settled();
    a.isOpen('two');
    a.panel.focus();
    history.forward();
    await settled();
    a.isClosed(hash);
    a.focused(a.cell('two'));
  });
  await t.test('also while the page loads again', async (t) => {
    const a = await open(t);
    a.button('Open Two', a.cell('two')).click();
    a.resync();
    location.hash = `#/${pid('a')}/${bid('new')}`;
    a.tree();
    a.page([block('new', 'a', para('new'), { position: 'A' })]);
    a.focused(editable(a.app, 'new'));
  });
  await t.test('and an address of the page returns to the row', async (t) => {
    const a = await open(t);
    a.button('Open Two', a.cell('two')).click();
    location.hash = address();
    a.isClosed();
    a.focused(a.cell('two'));
  });
});

test('previous and next follow the rows of the view and keep the focus', async (t) => {
  const walk = (a, label) => {
    const seen = [];
    const button = a.button(label);
    button.focus();
    for (let i = 0; i < 6; i++) {
      seen.push(Object.keys(R).find((k) => R[k] === a.app.row));
      a.focused(button, 'the button keeps the focus');
      if (button.getAttribute('aria-disabled') === 'true') break;
      button.click();
    }
    button.click();
    assert.equal(a.app.row, R[seen.at(-1)], 'at an end the button does nothing');
    return seen;
  };
  await each(t, [
    ['a table', 'All', ['one', 'two', 'three', 'four']],
    ['a sorted table', 'By score', ['two', 'three', 'one', 'four']],
    ['a filtered table', 'Open', ['one', 'three']],
    ['a board, column by column', 'Board', ['one', 'three', 'two', 'four']],
  ], async (t, tab, order) => {
    const a = await open(t);
    a.tab(tab).click();
    a.app.openRow(R[order[0]]);
    assert.deepEqual(walk(a, 'Next row'), order);
    assert.deepEqual(walk(a, 'Previous row'), [...order].reverse());
  });
});

test('previous and next go on from the last place of a row that left the view', async (t) => {
  const a = await open(t);
  a.app.openRow(R.two);
  a.gone(R.two);
  assert.equal(a.note(), 'This row was deleted.');
  a.button('Next row').click();
  a.isOpen('three');
  a.button('Previous row').click();
  a.isOpen('one');
  await t.test('without a known place they are off', async (t) => {
    const b = await open(t, { hash: address('two'), inToggle: true });
    for (const label of ['Previous row', 'Next row']) assert.equal(b.button(label).getAttribute('aria-disabled'), 'true');
  });
});

test('a read-only board opens every card with the keyboard alone', async (t) => {
  await each(t, [['a full notebook', { readOnly: 'disk_quota' }], ['a Public route', { access: 'public' }]], async (t, options) => {
    const a = await open(t, options);
    a.tab('Board').click();
    const stops = a.db().querySelectorAll('.card').filter((c) => c.getAttribute('tabindex') === '0');
    assert.deepEqual(stops, [a.card('one')], 'the board is one tab stop');
    assert.match(a.card('one').getAttribute('aria-label'), /^One\. Enter opens it\. Arrows move between cards\.$/);
    a.card('one').focus();
    for (const [key, name] of [['ArrowDown', 'three'], ['ArrowRight', 'two'], ['ArrowRight', 'four'], ['ArrowLeft', 'two'], ['ArrowLeft', 'one']]) {
      a.press(a.active(), key);
      a.focused(a.card(name), `${key} goes to ${name}`);
      a.press(a.active(), 'Enter');
      a.isOpen(name);
      a.press(a.active(), 'Escape');
      await settled();
      a.focused(a.card(name));
    }
    assert.deepEqual(a.ops(), []);
  });
});

test('nothing behind a panel that covers the page takes the focus', async (t) => {
  for (const width of [400, 900, 1100]) {
    await t.test(`${width} px`, async (t) => {
      const a = await open(t, { width });
      a.button('Open One', a.cell('one')).click();
      assert.equal(a.app.scroll.inert, true);
      a.focused(a.panel);
      a.button('Close').click();
      assert.equal(a.app.scroll.inert, false);
      await settled();
      a.focused(a.cell('one'));
    });
  }
  await t.test('1101 px', async (t) => {
    const a = await open(t, { width: 1101 });
    a.button('Open One', a.cell('one')).click();
    assert.equal(a.app.scroll.inert, false);
    editable(a.app, 'x').focus();
    resize(900);
    assert.equal(a.app.scroll.inert, true, 'the window became narrow');
    a.focused(a.panel);
    resize(1360);
    assert.equal(a.app.scroll.inert, false);
  });
});

test('the panel and History take turns', async (t) => {
  const a = await open(t);
  a.app.historyBtn.click();
  assert.equal(a.app.historyEl.hidden, false);
  a.button('Open One', a.cell('one')).click();
  a.isOpen('one');
  assert.equal(a.app.historyEl.hidden, true);
  assert.equal(a.app.historyBtn.getAttribute('aria-expanded'), 'false');
  a.type('number', '4');
  a.app.historyBtn.click();
  await settled();
  a.isClosed();
  assert.equal(a.app.historyEl.hidden, false);
  assert.deepEqual(a.edits(), [['one', 'number', '4']]);
});

test('a Public visitor sees only the properties that the view shows', async (t) => {
  const shown = ['Name', 'Score', 'Status', 'Due', 'Site'];
  const list = (a) => { const [main, rest] = a.fields(); if (a.button('Close') && !rest.length && !a.app.panel.foldBtn.hidden) a.app.panel.foldBtn.click(); return [...new Set([...main, ...a.fields().flat()])].sort(); };
  await t.test('a table, and the board after a switch', async (t) => {
    const a = await open(t, { access: 'public' });
    a.button('Open One', a.cell('one')).click();
    assert.deepEqual(list(a), [...shown].sort());
    assert.equal(a.panel.querySelector('input'), null, 'nothing can be edited');
    assert.equal(a.panel.querySelector('textarea'), null);
    assert.equal(a.button('Delete row').hidden, true);
    a.tab('Board').click();
    a.isOpen('one');
    assert.deepEqual(list(a), ['Name', 'Score', 'Site', 'Status'], 'the grouping property is the column of the card');
  });
  await t.test('a database that no table shows', async (t) => {
    const a = await open(t, { access: 'public', inToggle: true, hash: address('one'), order: [V.board, V.table] });
    assert.deepEqual(list(a), ['Name', 'Score', 'Site', 'Status'], 'the first saved view counts');
  });
  await t.test('but a full notebook lists every property to its owner', async (t) => {
    const a = await open(t, { readOnly: 'disk_quota', hash: address('one') });
    assert.equal(list(a).length, Object.keys(P).length);
    assert.equal(a.panel.querySelector('textarea'), null);
  });
});

test('Delete page and New page close the open row first', async (t) => {
  const a = await open(t);
  a.button('Open One', a.cell('one')).click();
  a.app.subpages.querySelector('button').click();
  a.app.article.querySelectorAll('button').find((b) => b.textContent.includes('Delete page')).click();
  await settled();
  a.isClosed();
  assert.match(a.app.banners.textContent, /Delete “Home”/);
  assert.equal(a.app.banners.parentNode, a.app.article, 'the question stands on the page');
  a.app.banners.querySelectorAll('button').find((b) => b.textContent === 'Cancel').click();

  resize(900); // the panel covers the title
  a.button('Open One', a.cell('one')).click();
  // A browser tells of a new address only after the click.
  const { get, set } = Object.getOwnPropertyDescriptor(location, 'hash');
  Object.defineProperty(location, 'hash', { get, set: (to) => { setImmediate(() => set.call(location, to)); } });
  a.app.newPageBtn.click();
  a.focused(a.app.titleEl);
  for (let i = 0; i < 4; i++) await settled();
  assert.equal(a.panel.hidden, true);
  assert.notEqual(a.app.page, pid('a'));
  a.focused(a.app.titleEl);
});

test('Copy link gives the address of the row', async (t) => {
  const a = await open(t);
  a.button('Open Two', a.cell('two')).click();
  a.button('Copy link').click();
  assert.equal(globalThis.__clipboard, `https://nb.test/${address('two')}`);
});

test('Delete row deletes, closes and goes on to the next row, and Undo brings it back', async (t) => {
  await each(t, [
    ['the next row', 'two', (a) => a.cell('three')],
    ['the one before the last row', 'four', (a) => a.cell('three')],
  ], async (t, name, target) => {
    const a = await open(t);
    a.app.openRow(R[name]);
    a.type('number', '42');
    a.button('Delete row').click();
    await settled();
    a.isClosed();
    a.focused(target(a));
    assert.deepEqual(a.ops().map((o) => o.op), ['set_cell', 'delete_rows'], 'Undo brings back the newest value');
    assert.notEqual(a.spoken(), 'This row was deleted.', 'the person knows');
    a.ack(); a.ack();
    assert.ok(a.button('Undo', document.querySelector('.toasts')));
    assert.deepEqual(a.notices(), [], 'the person deleted the row, so nothing is offered back');
  });
  await t.test('the view tab after the only row', async (t) => {
    const a = await open(t, { rows: ROWS.slice(0, 1) });
    a.app.openRow(R.one);
    a.button('Delete row').click();
    await settled();
    a.focused(a.tab('All'));
  });
  await t.test('an open row that comes back shows again', async (t) => {
    const a = await open(t, { hash: address('two') });
    a.gone(R.two);
    assert.equal(a.note(), 'This row was deleted.');
    a.delta([row('two', { title: 'Two', number: '9' }, { inc: '12' })]);
    a.isOpen('two');
    assert.equal(a.note(), '');
    assert.equal(a.input('number').value, '9');
  });
});

test('other people see which property a person edits in the panel, and the other way around', async (t) => {
  const a = await open(t, { hash: address('two') });
  a.unfold();
  a.input('date').focus();
  a.timers.advance(50);
  const edit = { database: { id: DB, inc: '5' }, row: { id: R.two, inc: '5' }, property: { id: P.date, inc: '5' } };
  assert.deepEqual(a.socket().frames('presence').at(-1), { type: 'presence', page: pid('a'), edit });
  a.presence('Minji', 'two', 'number');
  assert.match(a.field('number').textContent, /Minji editing/);
  assert.doesNotMatch(a.field('date').textContent, /editing/);
  assert.match(a.cell('two', 'number').textContent, /Minji editing/);
  a.presence('Minji', 'one', 'number');
  assert.doesNotMatch(a.panel.textContent, /Minji editing/);
});

test('the open row stays open while its page and its properties change', async (t) => {
  const a = await open(t);
  a.button('Open One', a.cell('one')).click();
  a.delta([], { tree: [page('a', { title: 'Renamed', position: 'A', ver: '11' })] });
  a.isOpen('one');
  a.delta([property('number', { name: 'Points' })]);
  assert.equal(a.field('number').querySelector('.rowpanel-name').textContent, 'Points');
});
