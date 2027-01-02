// The text of a row in the row panel (rowbody.js): when it is asked for, how it
// is edited with the editor of the page, and what becomes of it when the row
// goes.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, address, settled, row, text, ROWS, R, P, V, DB } from './rows.mjs';
import { page, block, para, pid, bid, run, editable, caretAt, queued, Storage } from './page.mjs';
import { fire, resize } from './dom.mjs';
import { each } from './filters.mjs';

const WRITTEN = ROWS.map((r) => (r.ref.id === R.one ? { ...r, body: true } : r));
const TEXT = [
  text('first', 'one', para('First line'), { position: 'A' }),
  text('list', 'one', para('A point', 'bullet'), { position: 'B' }),
  text('inner', 'one', para('Below it', 'bullet'), { position: 'A', parent: 'list' }),
  text('last', 'one', para('Last line'), { position: 'C' }),
];
// written opens the panel of a row that holds TEXT.
async function written(t, more = {}) {
  const a = await open(t, { hash: address('one'), rows: WRITTEN, ...more });
  a.body('one', more.text ?? TEXT);
  return a;
}
const body = (a) => a.app.body;
const shown = (a) => body(a).root.querySelectorAll('.blk').map((b) => b.dataset.id.slice(2).replace(/a+$/, ''));
const buttons = (a) => (body(a).start.hidden ? [] : body(a).start.children.map((b) => b.textContent));
const ops = (a, name) => a.ops().filter((o) => o.op === name);
const key = (a, el, k, props) => a.press(el, k, props);
const menu = (a, host) => host.querySelectorAll('.menu .mi').map((b) => b.textContent);
const choose = (host, label) => host.querySelectorAll('.menu .mi').find((b) => b.textContent === label).click();

test('the panel asks for the text of its row and shows it below the properties', async (t) => {
  const a = await open(t, { hash: address('one'), rows: WRITTEN });
  const watch = a.watches().at(-1);
  assert.equal(watch.row, R.one);
  assert.deepEqual(watch.have, [{ kind: 'tree', seq: '10' }, { kind: 'page', id: pid('a'), seq: '10' }], 'what the tab holds is not sent again');
  assert.equal(body(a).note.hidden, false, 'it says that the text is loading');
  assert.deepEqual(buttons(a), []);
  a.body('one', TEXT);
  assert.equal(body(a).note.hidden, true);
  assert.deepEqual(shown(a), ['first', 'list', 'inner', 'last']);
  assert.ok(a.panel.contains(editable(a.app, 'first')));
  assert.equal(a.app.pageEl.contains(editable(a.app, 'first')), false, 'the page does not show it');
  assert.equal(body(a).start.hidden, true);
});

test('a block that comes before the rest of the text does not hide that it is loading', async (t) => {
  const a = await open(t, { hash: address('one'), rows: WRITTEN });
  const moved = { ...text('x', 'one', para('From the page')), ver: '11' };
  a.delta([moved]);
  assert.deepEqual([shown(a), body(a).note.hidden, buttons(a)], [['x'], false, []]);
  a.body('one', [moved, ...TEXT]);
  assert.equal(body(a).note.hidden, true);
});

test('a row without text offers writers to start one, and shows readers nothing', async (t) => {
  const a = await open(t, { hash: address('one') });
  assert.deepEqual(buttons(a), ['Write something', 'Move a page here…'], 'at once, because the row says that it has no text');
  assert.equal(body(a).el.hidden, false);
  a.button('Write something').click();
  const [made] = ops(a, 'create_block');
  assert.deepEqual(made.place, { page: { id: R.one, inc: '5' }, parent: null, before: null });
  assert.deepEqual(made.content, para(''));
  const el = a.app.editableOf(made.proposed_id);
  a.focused(el, 'the new block');
  assert.deepEqual(buttons(a), []);
  a.delta([{ ...text('made', 'one', para('')), ref: { id: made.proposed_id, inc: '11' }, ver: '11' }], { from: { session_id: 'me', n: '1' } });
  a.ack();
  assert.ok(a.app.editableOf(made.proposed_id) === el, 'the host has confirmed it, and it is the same one');
  a.focused(el, 'the new block');

  for (const more of [{ access: 'public' }, { readOnly: 'disk_quota' }]) {
    const b = await open(t, { hash: address('one'), ...more });
    assert.equal(body(b).el.hidden, true);
    const c = await open(t, { hash: address('one'), rows: WRITTEN, ...more });
    assert.deepEqual([body(c).el.hidden, body(c).note.hidden, buttons(c)], [false, false, []], 'a reader waits for the text too');
  }
});

test('the editor of the page works in a row', async (t) => {
  const a = await written(t);
  const el = caretAt(a.app, 'first', 5);
  fire(el, 'beforeinput', { inputType: 'insertText', data: '!' });
  assert.deepEqual(queued(a.app).ops, [{ op: 'set_block', block: { id: bid('first'), inc: '5' }, content: para('First! line'), base_v: '5' }]);
  a.timers.advance(200);
  a.ack();
  key(a, editable(a.app, 'first'), 'Enter');
  const [made] = ops(a, 'create_block');
  assert.deepEqual(made.place, { page: { id: R.one, inc: '5' }, parent: null, after: { id: bid('first'), inc: '5' } });
  a.focused(a.app.editableOf(made.proposed_id));
  a.ack();
  // Tab, a shortcut and the arrows look at the blocks of the row only.
  const last = caretAt(a.app, 'last', 0);
  key(a, last, 'Tab');
  assert.deepEqual(ops(a, 'move_blocks')[0].place, { page: { id: R.one, inc: '5' }, parent: { id: bid('list'), inc: '5' }, before: null });
  a.ack();
  caretAt(a.app, 'first', 0);
  key(a, editable(a.app, 'first'), 'ArrowUp');
  a.focused(editable(a.app, 'first'), 'the first block of a row has nothing above it');
});

test('Escape selects the block, ends the selection, and closes the panel', async (t) => {
  const a = await written(t);
  const el = caretAt(a.app, 'first', 2);
  key(a, el, 'Escape');
  assert.ok(a.app.body.blocks.entryOf(bid('first')).el.classList.contains('sel'));
  a.focused(body(a).root, 'the list of the row');
  a.isOpen('one');
  key(a, body(a).root, 'Escape');
  assert.equal(a.app.selection.active, false);
  a.isOpen('one');
  key(a, body(a).root, 'Escape');
  await settled();
  a.isClosed();
  assert.equal(body(a).blocks.entryOf(bid('first')), null, 'a closed panel keeps no blocks');
});

test('leaving a row ends what was begun in it', async (t) => {
  const a = await written(t);
  const el = caretAt(a.app, 'last', 9);
  fire(el, 'beforeinput', { inputType: 'insertText', data: ' /' });
  assert.ok(a.panel.querySelector('.menu.slash'));
  assert.ok(a.app.run);
  // Not every browser tells that the focus left when its element goes.
  document.activeElement = document.body;
  location.hash = address('two');
  assert.equal(a.app.slashMenu.open, false);
  assert.equal(a.app.run, null, 'what is typed later is another step of undo');

  a.app.openRow(R.one);
  a.app.body.blocks.entryOf(bid('first')).el.querySelector('.grip').click();
  a.app.openRow(R.two);
  assert.deepEqual(a.panel.querySelectorAll('.menu').length, 0);

  for (const access of ['private', 'public']) {
    const b = await written(t, { access });
    b.app.selectBlocks([bid('first'), bid('list')]);
    location.hash = address('two');
    assert.equal(b.app.selection.active, false, `${access}: a copy takes nothing of the row that is left`);
  }
});

test('the host names the blocks that an agent changed', async (t) => {
  const a = await written(t);
  a.socket().recv({ t: 'activity', message: 'The agent updated the notebook', changed: [bid('list'), bid('x')] });
  for (const e of [a.app.body.blocks.entryOf(bid('list')), a.app.pageView.entryOf(bid('x'))]) assert.ok(e.el.classList.contains('flash'));
});

test('a selection of blocks stays in its list and takes the keys there', async (t) => {
  const a = await written(t);
  a.app.selectBlocks([bid('first'), bid('list')]);
  assert.deepEqual(a.panel.querySelectorAll('.blk.sel').length, 2);
  const copied = {};
  fire(document, 'copy', { clipboardData: { setData: (k, v) => { copied[k] = v; } } });
  assert.equal(copied['text/plain'], 'First line\nA point');
  key(a, body(a).root, 'ArrowDown', { shiftKey: true });
  assert.deepEqual([...a.panel.querySelectorAll('.blk.sel')].length, 3);
  key(a, a.app.pageEl, 'Delete');
  assert.deepEqual(a.ops(), [], 'the keys of the page do not reach it');
  // The focus in the other list ends it.
  editable(a.app, 'x').focus();
  assert.equal(a.app.selection.active, false);
  // A drag from the page into the panel selects no blocks.
  const sel = getSelection();
  sel.setBaseAndExtent(editable(a.app, 'x').firstChild, 1, editable(a.app, 'first').firstChild, 2);
  fire(document, 'mouseup');
  assert.equal(a.app.selection.active, false);
  sel.setBaseAndExtent(editable(a.app, 'first').firstChild, 1, editable(a.app, 'last').firstChild, 2);
  fire(document, 'mouseup');
  assert.equal(a.app.selection.active, true);
  a.focused(body(a).root);
  key(a, body(a).root, 'Delete');
  assert.deepEqual(ops(a, 'delete_blocks')[0].blocks.map((b) => b.id), [bid('first'), bid('list'), bid('last')]);
  assert.deepEqual(shown(a), []);
  assert.deepEqual(buttons(a), ['Write something', 'Move a page here…']);
});

test('the slash menu of a row has no database, and that of a page has one', async (t) => {
  const a = await written(t, { text: [text('first', 'one', para(''))] });
  const keys = () => document.querySelectorAll('.slash .mi').map((m) => m.dataset.key);
  for (const [tag, has] of [['first', false], ['x', true]]) {
    const el = caretAt(a.app, tag, 0);
    fire(el, 'beforeinput', { inputType: 'insertText', data: '/' });
    assert.equal(keys().includes('database'), has, tag);
    assert.ok(keys().includes('image'), tag);
    key(a, editable(a.app, tag), 'Escape');
  }
  const el = caretAt(a.app, 'first', 1);
  fire(el, 'beforeinput', { inputType: 'insertText', data: 'new' });
  key(a, editable(a.app, 'first'), 'Enter');
  const [made] = ops(a, 'create_page');
  assert.equal(made.parent.id, pid('a'), 'a page that is made in a row stands under the page of its table');
});

test('the menu of a block in a row', async (t) => {
  const a = await written(t);
  const open = () => { a.app.body.blocks.entryOf(bid('first')).el.querySelector('.grip').click(); return a.panel; };
  assert.ok(menu(a, open()).includes('Duplicate'), 'it stands in the panel');
  key(a, a.panel.querySelector('.menu .mi'), 'Escape');
  a.isOpen('one');
  assert.deepEqual(a.panel.querySelectorAll('.menu').length, 0, 'Escape closes the menu and not the panel');
  choose(open(), 'Copy link');
  await settled();
  assert.equal(globalThis.__clipboard, 'https://nb.test/' + address('one'), 'an address names a row');
  choose(open(), 'Move to page…');
  assert.deepEqual(menu(a, a.panel), ['Home', 'Plans'], 'also the page that is shown');
  choose(a.panel, 'Plans');
  assert.deepEqual(ops(a, 'move_blocks')[0], { op: 'move_blocks', blocks: [{ id: bid('first'), inc: '5' }], place: { page: { id: pid('b'), inc: '5' }, parent: null, before: null } });
  assert.deepEqual(shown(a), ['list', 'inner', 'last']);
});

test('a block of a page moves to another page', async (t) => {
  const a = await open(t);
  a.app.pageView.entryOf(bid('x')).el.querySelector('.grip').click();
  choose(a.app.article, 'Move to page…');
  assert.deepEqual(menu(a, a.app.article), ['Plans']);
  choose(a.app.article, 'Plans');
  assert.deepEqual(ops(a, 'move_blocks')[0].place, { page: { id: pid('b'), inc: '5' }, parent: null, before: null });
});

test('no page is offered where there is no other one', async (t) => {
  const a = await open(t, { hash: address('one'), pages: [page('a', { title: 'Home', position: 'A' })] });
  a.button('Move a page here…').click();
  assert.deepEqual(menu(a, a.panel), ['There is no other page.']);
});

test('a page moves into a row that has no text', async (t) => {
  const pages = [page('a', { title: 'Home', position: 'A' }), page('b', { title: 'Plans', position: 'B' }), page('c', { title: 'Sub', parent: 'b' })];
  const a = await open(t, { hash: address('one'), pages });
  a.button('Move a page here…').click();
  const items = a.panel.querySelectorAll('.menu .mi');
  assert.deepEqual(items.map((b) => [b.querySelector('.lbl').textContent.trim(), b.disabled]), [['PlansIt has subpages.', true], ['Sub', false]]);
  items[1].click();
  assert.deepEqual(a.ops(), [{ op: 'move_page_into_row', page: { id: pid('c'), inc: '5' }, row: { id: R.one, inc: '5' } }]);
  a.ack();
  assert.ok(document.querySelector('.toast').textContent.startsWith('“Sub” is in this row now.'));
  assert.ok(document.querySelector('.toast').querySelectorAll('button').some((b) => b.textContent === 'Undo'));
});

test('the page says why a page did not move into a row', async (t) => {
  for (const [reason, says] of [['database_in_row', 'A row cannot hold a table.'], ['has_subpages', 'It has subpages.'], ['item_limit', 'The row cannot hold that much.'], ['deleted', 'Reason: deleted.']]) {
    const a = await open(t, { hash: address('one') });
    a.button('Move a page here…').click();
    choose(a.panel, 'Plans');
    const m = a.socket().frames('action').at(-1);
    a.socket().recv({ t: 'ack', n: m.n, seq: '10', outcomes: [{ indexes: [0], status: 'refused', reason }], summary: {}, results: [] });
    assert.equal(document.querySelector('.toast.error .toast-text').textContent, `The page was not moved. ${says}`);
  }
});

test('a person who goes through the rows asks for one text in 300 ms', async (t) => {
  const a = await open(t, { hash: address('one'), rows: ROWS.map((r) => ({ ...r, body: true })) });
  const asked = () => a.watches().map((w) => w.row);
  a.timers.advance(1000);
  const before = asked().length;
  a.button('Next row').click();
  assert.deepEqual(asked().slice(before), [R.two], 'the first one at once');
  a.button('Next row').click();
  a.timers.advance(299);
  a.button('Next row').click();
  a.isOpen('four');
  assert.deepEqual(asked().slice(before), [R.two]);
  a.timers.advance(1);
  assert.deepEqual(asked().slice(before), [R.two, R.four], 'then the last one');
  a.timers.advance(5000);
  assert.deepEqual(asked().slice(before), [R.two, R.four]);
  a.button('Previous row').click();
  a.button('Previous row').click();
  a.app.closeRow();
  a.timers.advance(5000);
  assert.deepEqual(asked().slice(before), [R.two, R.four, R.three], 'a closed panel asks for nothing');
});

test('what a person writes in a row is there for the host, also right after a step to it', async (t) => {
  const write = (a) => { const el = caretAt(a.app, 'first', 10); fire(el, 'beforeinput', { inputType: 'insertText', data: '!' }); a.timers.advance(200); };
  await each(t, [
    ['a first block', [], (a) => a.button('Write something').click()],
    ['typing into its text', TEXT, write],
  ], async (t, list, act) => {
    const a = await open(t, { hash: address('three') });
    a.body('three', list.map((b) => ({ ...b, page: R.three })));
    a.timers.advance(1000);
    a.button('Previous row').click();
    a.button('Next row').click();
    a.isOpen('three');
    assert.equal(a.watches().at(-1).row, R.two, 'the last one waits');
    act(a);
    const sent = a.socket().sent.filter((m) => ['watch', 'action'].includes(m.type));
    assert.deepEqual(sent.slice(-2).map((m) => [m.type, m.row]), [['watch', R.three], ['action', undefined]]);
    const before = a.watches().length;
    a.timers.advance(5000);
    assert.equal(a.watches().length, before, 'once');
  });
});

test('the row of another page is asked for once, with its page', async (t) => {
  for (const access of ['private', 'public']) {
    const a = await open(t, { hash: address(null, 'b'), access });
    const before = a.watches().length;
    a.app.go(`${pid('a')}/${R.one}`);
    assert.deepEqual(a.watches().slice(before).map((w) => [w.page, w.row]), [[pid('a'), R.one]], access);
  }
});

test('a watched row names what the tab holds, and a reconnect asks for the row again', async (t) => {
  const a = await written(t);
  a.timers.advance(1000);
  const first = a.watches().length;
  location.hash = `${address('one')}?view=${V.board}`;
  assert.equal(a.watches().length, first, 'another view of the same row needs no text');
  a.button('Next row').click();
  const names = (w) => w.have.map((s) => s.kind + (s.id ? ':' + s.id : ''));
  assert.deepEqual(names(a.watches().at(-1)), ['tree', `page:${pid('a')}`, `database:${DB}`]);
  a.timers.advance(1000);
  a.button('Previous row').click();
  assert.deepEqual(names(a.watches().at(-1)), ['tree', `page:${pid('a')}`, `row:${R.one}`, `database:${DB}`]);
  assert.deepEqual(shown(a), ['first', 'list', 'inner', 'last'], 'the text that the tab holds is there at once');

  const el = caretAt(a.app, 'first', 0);
  fire(el, 'beforeinput', { inputType: 'insertText', data: 'x' });
  a.socket().drop();
  a.timers.advance(60000);
  const hello = a.socket().open();
  assert.deepEqual(hello.pending_scopes, [{ kind: 'row', id: R.one }], 'the host takes no row for a page');
  a.welcome();
  const again = a.watches().at(-1);
  assert.equal(again.row, R.one);
  assert.deepEqual(names(again), []);
  assert.deepEqual(again.pending_scopes, [{ kind: 'row', id: R.one }]);
  a.app.render();
  assert.deepEqual([shown(a), body(a).note.hidden], [['first', 'list', 'inner', 'last'], true], 'the text stays while the host sends it again');
  const step = (button) => { a.timers.advance(1000); a.button(button).click(); return names(a.watches().at(-1)); };
  a.tree();
  assert.deepEqual(step('Next row'), ['tree']);
  a.page();
  assert.deepEqual(step('Previous row'), ['tree', `page:${pid('a')}`]);
});

test('an edit that waits keeps its row among the held scopes', async (t) => {
  const a = await written(t);
  fire(caretAt(a.app, 'first', 0), 'beforeinput', { inputType: 'insertText', data: 'x' });
  a.app.closeRow();
  a.app.go(pid('b'));
  const watch = a.watches().at(-1);
  assert.equal(watch.row, undefined);
  assert.deepEqual(watch.pending_scopes, [{ kind: 'row', id: R.one }]);
  assert.ok(watch.have.some((s) => s.kind === 'row' && s.id === R.one));
});

test('text typed into a row that someone deletes is offered back in the panel', async (t) => {
  const a = await written(t);
  const el = caretAt(a.app, 'first', 10);
  fire(el, 'beforeinput', { inputType: 'insertText', data: ' and more' });
  a.gone(R.one);
  assert.deepEqual(shown(a), [], 'the blocks go with their row');
  assert.equal(body(a).el.hidden, true);
  a.focused(a.panel);
  a.timers.advance(1000);
  a.ack('ignored');
  assert.deepEqual(a.notices(), [['The row you were editing was deleted.', 'First line and more']]);
  a.button('Keep my text').click();
  const [made] = ops(a, 'create_block');
  assert.deepEqual(made.place, { page: { id: pid('a'), inc: '5' }, parent: null, after: { id: bid('db'), inc: '5' } }, 'below the table');
});

test('text that was typed into a deleted row has its place below the table after the panel went on', async (t) => {
  for (const [name, leave] of [['another row', (a) => a.app.openRow(R.two)], ['a closed panel', (a) => a.app.closeRow()]]) {
    for (const answer of ['ignored', 'reject']) {
      const a = await written(t);
      fire(caretAt(a.app, 'first', 10), 'beforeinput', { inputType: 'insertText', data: ' and more' });
      a.timers.advance(1000);
      leave(a);
      a.gone(R.one);
      if (answer === 'reject') a.reject(); else a.ack(answer);
      assert.equal(a.notices()[0][1], 'First line and more', `${name}, ${answer}`);
      a.button('Keep my text', document.body).click();
      assert.deepEqual(ops(a, 'create_block')[0].place, { page: { id: pid('a'), inc: '5' }, parent: null, after: { id: bid('db'), inc: '5' } }, `${name}, ${answer}`);
    }
  }
});

test('a row that is back shows its text again', async (t) => {
  const a = await written(t);
  a.gone(R.one);
  a.timers.advance(1000);
  const before = a.watches().length;
  a.delta([{ ...row('one', { title: 'One' }, { inc: '12' }), body: true }], { scopes: [{ kind: 'row', id: R.one, invalidated: true, ver: '12' }] });
  assert.equal(a.watches().length, before + 1);
  assert.deepEqual([body(a).note.hidden, buttons(a)], [false, []], 'the text is not here yet');
  a.timers.advance(1000);
  a.delta([], { scopes: [{ kind: 'row', id: R.two, invalidated: true, ver: '13' }] });
  assert.equal(a.watches().length, before + 1, 'another row is not asked for');
  const watch = a.watches().at(-1);
  assert.equal(watch.row, R.one);
  assert.equal(watch.have.some((s) => s.kind === 'row'), false, 'the host has to send it');
  a.body('one', TEXT.map((b) => ({ ...b, ref: { ...b.ref, inc: '12' } })));
  assert.deepEqual(shown(a), ['first', 'list', 'inner', 'last']);
});

test('a row that came back while the panel was closed is asked for when it opens', async (t) => {
  const a = await written(t);
  a.button('Delete row').click();
  a.isClosed();
  a.gone(R.one, { from: { session_id: 'me', n: '1' } });
  a.ack();
  a.timers.advance(1000);
  const before = a.watches().length;
  a.delta([{ ...row('one', { title: 'One' }, { inc: '12' }), body: true }], { scopes: [{ kind: 'row', id: R.one, invalidated: true, ver: '12' }] });
  assert.equal(a.watches().length, before, 'nobody sees it');
  a.app.openRow(R.one);
  assert.equal(a.watches().length, before + 1);
  assert.equal(a.watches().at(-1).row, R.one);
  assert.equal(a.watches().at(-1).have.some((s) => s.kind === 'row'), false, 'the host has to send it');
  assert.deepEqual([shown(a), body(a).note.hidden, buttons(a)], [[], false, []], 'it has text, which is not here yet');
  a.body('one', TEXT.map((b) => ({ ...b, ref: { ...b.ref, inc: '12' } })));
  assert.deepEqual([shown(a), body(a).note.hidden], [['first', 'list', 'inner', 'last'], true]);
  a.timers.advance(1000);
  a.app.closeRow();
  await settled();
  a.app.openRow(R.one);
  a.isOpen('one');
  assert.equal(a.watches().length, before + 1, 'a text that is here is not asked for again');
});

test('a block that the person leaves with its page or row was not removed', async (t) => {
  const a = await written(t);
  caretAt(a.app, 'first', 2);
  a.app.openRow(R.two, { focus: false });
  assert.doesNotMatch(a.spoken(), /removed|selected/, 'another row');
  assert.ok(document.activeElement !== a.app.titleEl);
  a.app.openRow(R.one, { focus: false });
  caretAt(a.app, 'first', 2);
  a.app.closeRow();
  assert.doesNotMatch(a.spoken(), /removed|selected/, 'the closed panel');
  assert.ok(document.activeElement !== a.app.titleEl, 'the row has the focus');

  caretAt(a.app, 'x', 2);
  a.app.go(pid('b'));
  assert.equal(a.app.page, pid('b'));
  assert.doesNotMatch(a.spoken(), /removed|selected/, 'another page');
  assert.ok(document.activeElement !== a.app.titleEl);
  const there = block('there', 'b', para('Over there'), { position: 'A' });
  a.app.go(pid('a'));
  caretAt(a.app, 'x', 2);
  a.app.go(`${pid('b')}/${bid('there')}`);
  a.pageOf('b', [there]);
  a.focused(editable(a.app, 'there'), 'the block that the link names');
});

test('a block of the row that goes leaves the focus in the row', async (t) => {
  const a = await written(t);
  caretAt(a.app, 'list', 0);
  a.delta([{ deleted: { id: bid('list'), inc: '5' } }, { deleted: { id: bid('inner'), inc: '5' } }]);
  a.focused(editable(a.app, 'last'), 'the next block of the row');
  a.delta([{ deleted: { id: bid('last'), inc: '5' } }]);
  a.focused(editable(a.app, 'first'), 'the one before');
  a.delta([{ deleted: { id: bid('first'), inc: '5' } }]);
  a.focused(a.panel, 'the panel, not the title of the page');
  assert.deepEqual(buttons(a), ['Write something', 'Move a page here…']);

  const b = await written(t);
  caretAt(b.app, 'inner', 0);
  b.delta([{ deleted: { id: bid('list'), inc: '5' } }, { deleted: { id: bid('inner'), inc: '5' } }, { ...block('last', 'a', para('Last line'), { position: 'Z' }), ver: '11' }]);
  b.focused(editable(b.app, 'first'), 'not a neighbor that went to the page');
});

test('text of a block that someone deletes is offered back and has its place in the row', async (t) => {
  const keep = (a, holder) => {
    a.button('Keep my text', document.body).click();
    assert.deepEqual(ops(a, 'create_block')[0].place, { page: { id: holder, inc: '5' }, parent: null, before: null });
    return document.querySelector('.toasts').lastChild.querySelector('.toast-text').textContent;
  };
  const a = await written(t);
  fire(caretAt(a.app, 'first', 10), 'beforeinput', { inputType: 'insertText', data: '!' });
  a.delta([{ deleted: { id: bid('first'), inc: '5' } }]);
  a.timers.advance(1000);
  a.ack('ignored');
  assert.deepEqual(a.notices(), [['The block you edited was deleted, so your edit was not applied.', 'First line!']], 'the row is still there');
  assert.equal(keep(a, R.one), 'Your text was added as a new block. Nothing else changed.');
  assert.equal(shown(a).length, 4);
  a.focused(editable(a.app, 'list'), 'where the person went on');

  const b = await written(t);
  compose(b, 'first', '한First line');
  b.delta([{ deleted: { id: bid('first'), inc: '5' } }]);
  b.app.closeRow();
  assert.deepEqual(b.notices().map((n) => n[1]), ['한First line'], 'also what an input method composes');
  assert.equal(keep(b, R.one), 'Your text was added as a new block in its row. Nothing else changed.');
  assert.equal(b.app.selection.active, false, 'nothing that the page does not show is selected');

  const c = await written(t);
  fire(caretAt(c.app, 'x', 5), 'beforeinput', { inputType: 'insertText', data: '!' });
  c.delta([{ deleted: { id: bid('x'), inc: '5' } }]);
  c.timers.advance(1000);
  c.ack('ignored');
  keep(c, pid('a')); // the open row has nothing to do with it

  const d = await written(t);
  fire(caretAt(d.app, 'first', 10), 'beforeinput', { inputType: 'insertText', data: '!' });
  d.timers.advance(1000);
  const { n } = d.ack();
  const by = (text, ver) => ({ ...TEXT[0], content: para(text), ver, v: { content: ver } });
  d.delta([by('Theirs', '12')], { overwrote: [{ source: { session_id: 'me', n }, block: { id: bid('first'), inc: '5' }, by: { label: 'Bob' } }] });
  assert.deepEqual(d.notices(), [['Bob changed this text after you.', 'First line!']]);
  d.gone(bid('first'));
  keep(d, R.one);

  const e = await written(t);
  const typed = compose(e, 'first', '한First line');
  e.reconnect({ session: undefined, session_id: undefined, read_only: 'disk_quota' });
  typed.end();
  assert.match(e.notices()[0][0], /stopped taking edits/);
  e.reconnect({ session: 'tok', session_id: 'me' });
  e.all();
  e.gone(bid('first'));
  keep(e, R.one);

  const f = await written(t);
  f.gone(R.one);
  f.app.notice('Moved before.', para('a'), bid('x'), R.one);
  f.app.render();
  f.button('Keep my text').click();
  assert.deepEqual(ops(f, 'create_block')[0].place.after, { id: bid('x'), inc: '5' }, 'the block left the row before it was deleted');
  f.app.go(pid('b'));
  f.app.notice('Unknown.', para('b'), bid('nothing'), R.three.replace('three', 'other'));
  f.app.render();
  f.button('Keep my text', document.body).click();
  assert.equal(ops(f, 'create_block')[1].place.page.id, pid('b'), 'a place that nobody knows is the end of the open page');
});

test('a block that moves between the page and the row keeps the focus', async (t) => {
  const a = await written(t);
  caretAt(a.app, 'x', 2);
  a.delta([{ ...text('x', 'one', para('hello'), { position: 'D' }), ver: '11' }]);
  assert.deepEqual(shown(a), ['first', 'list', 'inner', 'last', 'x']);
  a.focused(a.app.body.blocks.editableOf(bid('x')));
  a.delta([{ ...block('x', 'a', para('hello'), { position: 'A' }), ver: '12' }]);
  a.focused(a.app.pageView.editableOf(bid('x')));
  assert.deepEqual(shown(a), ['first', 'list', 'inner', 'last']);
});

// compose types text with an input method, and end completes it.
function compose(a, tag, whole) {
  const el = caretAt(a.app, tag, 0);
  fire(el, 'compositionstart');
  el.firstChild.data = whole;
  getSelection().setBaseAndExtent(el.firstChild, 1, el.firstChild, 1);
  return { el, end: () => fire(el, 'compositionend') };
}
const written1 = (a) => ops(a, 'set_block').map((o) => [o.block.id, o.content.text.map((r) => r.text).join('')]);

test('a composition holds back only the list that it stands in', async (t) => {
  const a = await written(t);
  const typed = compose(a, 'first', '한First line');
  a.delta([{ ...block('x', 'a', para('changed', 'heading1'), { position: 'A' }), ver: '11' }, { ...text('new', 'one', para('New'), { position: 'E' }), ver: '11' }]);
  assert.equal(editable(a.app, 'x').tagName, 'H2', 'the page goes on');
  assert.deepEqual(shown(a), ['first', 'list', 'inner', 'last'], 'the row waits');
  typed.end();
  assert.deepEqual(shown(a), ['first', 'list', 'inner', 'last', 'new']);
  a.timers.advance(1000);
  assert.deepEqual(written1(a), [[bid('first'), '한First line']]);
  a.ack();

  const other = compose(a, 'x', '글changed');
  a.delta([{ deleted: { id: bid('new'), inc: '5' } }]);
  assert.deepEqual(shown(a), ['first', 'list', 'inner', 'last'], 'the row goes on');
  a.app.closeRow();
  assert.equal(a.app.store.composing.block, bid('x'), 'also when the panel closes');
  other.end();
  a.timers.advance(1000);
  assert.deepEqual(written1(a).at(-1), [bid('x'), '글changed']);
});

test('what an input method composes is kept when the row is left or goes', async (t) => {
  const moves = (a) => a.delta([{ ...block('first', 'a', para('First line'), { position: 'Z' }), ver: '11' }]);
  for (const [name, leave] of [
    ['the next row', (a) => a.app.openRow(R.two)], ['close', (a) => a.app.closeRow()], ['back', async (a) => { location.hash = address(); await settled(); }], ['another page', (a) => a.app.go(pid('b'))],
  ]) {
    await t.test(name, async (t) => {
      const a = await written(t);
      let whole;
      compose(a, 'first', '한First line').el.addEventListener('blur', () => { whole ??= !!a.app.store.composing; });
      await leave(a);
      assert.equal(whole, true, 'the browser ends its composition first');
      assert.equal(a.app.store.composing, null);
      a.timers.advance(1000);
      assert.deepEqual(written1(a), [[bid('first'), '한First line']]);
      assert.deepEqual(shown(a), []);
      assert.equal(a.panel.contains(document.activeElement) && a.app.row !== R.two, false);
    });
    await t.test(`${name}, after someone moved the block to the page`, async (t) => {
      const a = await written(t);
      const typed = compose(a, 'first', '한First line');
      moves(a);
      assert.notEqual(editable(a.app, 'first'), typed.el, 'the page draws the block anew');
      await leave(a);
      assert.equal(a.app.store.composing, null);
      assert.notEqual(document.activeElement, a.app.editableOf(bid('first'), 'text') ?? null, 'the person has gone on');
      a.timers.advance(1000);
      assert.deepEqual(written1(a), [[bid('first'), '한First line']]);
    });
  }
  await t.test('another page, from the text of the page', async (t) => {
    const a = await open(t, { hash: address() });
    compose(a, 'x', '글changed');
    a.app.go(pid('b'));
    await settled();
    assert.deepEqual([a.app.page, location.hash], [pid('b'), address(null, 'b')]);
    assert.equal(a.app.store.composing, null);
    a.timers.advance(1000);
    assert.deepEqual(written1(a), [[bid('x'), '글changed']]);
  });
  await t.test('someone deletes the row', async (t) => {
    const a = await written(t);
    const typed = compose(a, 'first', '한First line');
    a.gone(R.one);
    assert.ok(typed.el.isConnected, 'the text stays until it is complete');
    typed.end();
    assert.deepEqual(shown(a), []);
    assert.deepEqual(a.notices().map((n) => n[1]), ['한First line']);
    a.button('Keep my text').click();
    assert.deepEqual(ops(a, 'create_block')[0].place.after, { id: bid('db'), inc: '5' });
  });
  await t.test('someone moves the block to the page', async (t) => {
    const a = await written(t);
    const typed = compose(a, 'first', '한First line');
    moves(a);
    typed.end();
    a.timers.advance(1000);
    assert.deepEqual(written1(a), [[bid('first'), '한First line']]);
  });
});

test('no table gets into a row by a drop, and text does', async (t) => {
  const a = await written(t, { more: [block('fold2', 'a', para('Tables', 'toggle'), { position: 'D' }), block('inside', 'a', { kind: 'database', database: 'd_' + 'x'.repeat(26) }, { position: 'A', parent: 'fold2' })] });
  const drop = (ids) => fire(a.app.body.blocks.entryOf(bid('first')).el, 'drop', { clientX: 0, clientY: 20, dataTransfer: { types: ['application/x-notebook-blocks'], getData: () => JSON.stringify(ids.map(bid)) } });
  for (const tag of ['db', 'fold2']) {
    drop([tag]);
    assert.deepEqual(a.ops(), [], tag);
    assert.equal(document.querySelector('.toasts').lastChild.querySelector('.toast-text').textContent, 'The blocks were not moved. A row cannot hold a table.');
  }
  fire(a.app.pageView.entryOf(bid('x')).el, 'drop', { clientX: 0, clientY: 2, dataTransfer: { types: ['application/x-notebook-blocks'], getData: () => JSON.stringify([bid('fold2')]) } });
  assert.deepEqual(a.ops().at(-1).place.page, { id: pid('a'), inc: '5' }, 'a table moves on its page');
  a.timers.advance(1000);
  a.ack();
  const before = a.ops().length;
  drop(['first']);
  assert.equal(a.ops().length, before, 'a block does not move to itself');
  drop(['x']);
  assert.deepEqual(a.ops().at(-1).place, { page: { id: R.one, inc: '5' }, parent: null, after: { id: bid('first'), inc: '5' } });
  assert.deepEqual(shown(a), ['first', 'x', 'list', 'inner', 'last']);
});

test('blocks can be dropped on a row without text', async (t) => {
  const a = await open(t, { hash: address('one') });
  const { start } = body(a);
  const transfer = (ids, types = ['application/x-notebook-blocks']) => ({ clientX: 0, clientY: 2, dataTransfer: { types, getData: () => JSON.stringify(ids) } });
  assert.equal(fire(start, 'dragover', transfer([], ['Files'])).defaultPrevented, false);
  assert.equal(start.dataset.drop, undefined, 'a file has no place here');
  assert.equal(fire(start, 'dragover', transfer([])).defaultPrevented, true);
  assert.equal(start.dataset.drop, 'inside');
  fire(start, 'dragleave');
  assert.equal(start.dataset.drop, undefined);
  fire(start, 'dragover', transfer([]));
  fire(start, 'drop', transfer([bid('db')]));
  assert.equal(start.dataset.drop, undefined);
  assert.deepEqual(a.ops(), [], 'a table stays on its page');
  fire(start, 'drop', transfer([]));
  assert.deepEqual(a.ops(), []);
  fire(start, 'drop', transfer([bid('x')]));
  assert.deepEqual(a.ops(), [{ op: 'move_blocks', blocks: [{ id: bid('x'), inc: '5' }], place: { page: { id: R.one, inc: '5' }, parent: null, before: null } }]);
  assert.deepEqual([shown(a), start.hidden], [['x'], true]);
});

test('a paste says that its place is a row', async (t) => {
  const sent = [];
  const fetch = async (url, { body: data } = {}) => {
    if (url.endsWith('/paste')) sent.push(JSON.parse(data));
    return { ok: true, json: async () => ({ markdown: '| a |\n| - |', refs: [{ ref: 'x', kind: 'block' }], warnings: [{ message: 'A row holds no table, so this one became text.' }], revisions: [] }) };
  };
  const a = await written(t, { fetch });
  for (const tag of ['first', 'x']) {
    const el = caretAt(a.app, tag, 0);
    fire(el, 'paste', { clipboardData: { types: ['text/plain'], files: [], getData: () => '| a |\n| - |\n\nb' } });
    await settled();
  }
  assert.deepEqual(sent, [{ markdown: '| a |\n| - |\n\nb', row: true }, { markdown: '| a |\n| - |\n\nb' }]);
  assert.deepEqual(ops(a, 'markdown_to_blocks').map((o) => o.place.page.id), [R.one, pid('a')]);
  assert.match(document.querySelector('.toast').textContent, /A row holds no table/);
});

test('a paste into a block that someone moves between the page and a row is converted for its new place', async (t) => {
  const sent = [];
  let move = null;
  const fetch = async (url, { body: data } = {}) => {
    if (!url.endsWith('/paste')) return { ok: true, json: async () => ({ revisions: [] }) };
    const inRow = !!JSON.parse(data).row;
    sent.push(inRow);
    move?.();
    move = null;
    return { ok: true, json: async () => ({ markdown: '| a |', refs: [{ ref: inRow ? 'code' : 'table', kind: 'block' }], warnings: [] }) };
  };
  const a = await written(t, { fetch });
  const paste = async (tag, moved) => {
    sent.length = 0;
    move = () => a.delta([moved]);
    fire(caretAt(a.app, tag, 0), 'paste', { clipboardData: { types: ['text/plain'], files: [], getData: () => '| a |\n| - |' } });
    await settled();
    const op = ops(a, 'markdown_to_blocks').at(-1);
    return [[...sent], op.place.page.id, op.proposed_ids.map((p) => p.ref)];
  };
  assert.deepEqual(await paste('first', { ...block('first', 'a', para('First line'), { position: 'Z' }), ver: '11' }), [[true, false], pid('a'), ['table']]);
  assert.deepEqual(await paste('x', { ...text('x', 'one', para('hello'), { position: 'D' }), ver: '12' }), [[false, true], R.one, ['code']]);
});

test('the panel takes the place of the page, and the browser remembers it', async (t) => {
  const a = await written(t);
  const wide = () => a.button('Full width');
  assert.equal(wide().getAttribute('aria-pressed'), 'false');
  assert.equal(a.app.scroll.inert, false);
  wide().click();
  assert.equal(wide().getAttribute('aria-pressed'), 'true');
  assert.ok(a.panel.classList.contains('wide'));
  assert.equal(a.app.scroll.inert, true, 'the covered page takes no focus');
  a.button('Close').click();
  assert.equal(a.app.scroll.inert, false);

  const b = await open(t, { hash: address('two'), device: a.device });
  assert.ok(b.panel.classList.contains('wide'));
  assert.equal(b.app.scroll.inert, true);
  b.button('Full width').click();
  assert.equal(b.app.scroll.inert, false);
  const c = await open(t, { hash: address('two'), device: a.device });
  assert.equal(c.panel.classList.contains('wide'), false);
  const d = await open(t, { hash: address('two'), device: null });
  d.button('Full width').click();
  assert.equal(d.app.scroll.inert, true, 'also in a browser that refuses its storage');
});
