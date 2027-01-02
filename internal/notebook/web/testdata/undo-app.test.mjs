// Undo outside a text block: the keys work wherever no field has its own
// undo, and a deletion in a database offers Undo while it is still the last
// thing this tab did.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { startApp, page, block, para, pid, bid, editable, caretAt, FakeSocket } from './page.mjs';
import { fire } from './dom.mjs';

const id = (prefix, tag) => prefix + tag.repeat(25) + 'a';
const DB = id('d_', 'd'), NAME = id('pr_', 'n'), STATUS = id('pr_', 's'), DONE = id('pr_', 'c');
const TODO = id('o_', 't'), TABLE = id('v_', 't'), OTHER = id('v_', 'u'), ROW = id('r_', 'r'), ROW2 = id('r_', 's');
const item = (kind, id, fields) => ({ kind, ref: { id, inc: '5' }, ver: '5', v: {}, page: pid('a'), ...fields });
const display = { layout: 'table', visible: [NAME, STATUS, DONE], widths: [] };
const schema = [
  item('database', DB, { block: bid('db'), title: 'Tasks', property_order: [NAME, STATUS, DONE], view_order: [TABLE, OTHER] }),
  item('property', NAME, { database: DB, definition: { name: 'Name', type: 'title' }, option_order: [] }),
  item('property', STATUS, { database: DB, definition: { name: 'Status', type: 'select' }, option_order: [TODO] }),
  item('property', DONE, { database: DB, definition: { name: 'Done', type: 'checkbox' }, option_order: [] }),
  item('option', TODO, { property: STATUS, name: 'Todo', color: 'gray' }),
  item('view', TABLE, { database: DB, definition: { name: 'Table', display, sort: [], filter: [{ property: STATUS, op: 'is', value: TODO }] } }),
  item('view', OTHER, { database: DB, definition: { name: 'Board', display: { layout: 'kanban', group_by: STATUS, visible: [DONE], show_empty: true }, sort: [], filter: [] } }),
];
const row = (id, name) => item('row', id, {
  database: DB, position: 'V',
  cells: { [NAME]: { type: 'title', value: name }, [STATUS]: { type: 'select', value: TODO }, [DONE]: { type: 'checkbox', value: false } },
});

// open starts a page with a text block and a database of two rows. Node's
// timers are mocked, so a notice's ten seconds never hold the test.
async function open(t, { readOnly = null } = {}) {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const posts = [];
  // The History panel lists one deleted page. A restore waits for answer.
  let answer;
  const fetch = (url, init) => {
    if (init?.method === 'POST') { posts.push(url); return new Promise((resolve, reject) => { answer = { resolve, reject }; }); }
    return Promise.resolve({ ok: true, json: async () => (url.includes('?limit=') ? { revisions: [] } : { tree: [page('old', { title: 'Earlier' })], complete: true }) });
  };
  const a = await startApp({ fetch, readOnly, pages: [page('a', { title: 'Home' }), page('b', { title: 'Plans' })], blocks: [block('x', 'a', para('hello')), block('db', 'a', { kind: 'database', database: DB }), ...schema] });
  t.after(() => { for (const m of a.app.databases.values()) m.handle.stop(); a.app.net.stop('test'); });
  const window = (n, items, final) => a.socket().recv({
    t: 'snapshot', generation: a.app.net.generation, seq: '10', scope: { kind: 'database', id: DB }, spill: 'db', window: n,
    rows: items.filter((i) => i.kind === 'row').length, final_window: final, spill_part: n, part: 0, parts: 1, data: { items },
  });
  window(0, schema, false);
  window(1, [row(ROW, 'One'), row(ROW2, 'Two')], true);
  a.posts = posts;
  a.restored = async (ok) => {
    if (ok) answer.resolve({ ok: true, json: async () => ({}) }); else answer.reject(new Error('offline'));
    await settled();
  };
  a.db = () => a.app.pageView.entryOf(bid('db')).db;
  a.cell = (prop, r = ROW) => a.db().querySelector(`tr[data-row="${r}"] td[data-prop="${prop}"]`);
  a.button = (label, host = a.db()) => host.querySelectorAll('button').find((b) => b.textContent === label || b.getAttribute('aria-label') === label);
  a.press = (el, key, props = {}) => fire(el, 'keydown', { key, ...props });
  // steps are the undo and redo actions sent or waiting, in order.
  const seen = new Map();
  a.steps = () => {
    for (const s of FakeSocket.all) for (const m of s.frames('action')) seen.set(m.n, m.ops);
    for (const p of a.app.store.pending.actions) seen.set(p.n, p.ops);
    return [...seen.values()].flat().map((o) => o.op).filter((op) => op === 'undo' || op === 'redo');
  };
  a.ack = (status = 'applied', extra = {}) => {
    const m = a.socket().frames('action').at(-1);
    a.socket().recv({
      t: 'ack', n: m.n, seq: '10', outcomes: [{ indexes: m.ops.map((_, i) => i), status }],
      summary: { applied: 0, ignored: 0, refused: 0, copied_roots: [], complete: true }, results: [], results_sample: { total: 0, complete: true }, ...extra,
    });
    return m;
  };
  a.notice = () => {
    const toasts = document.querySelector('.toasts').querySelectorAll('.toast').filter((x) => a.button('Undo', x));
    assert.ok(toasts.length <= 1, 'at most one notice offers Undo');
    return toasts[0] || null;
  };
  return a;
}

const settled = () => new Promise((resolve) => setImmediate(resolve));

const targets = {
  'a table cell': (a) => a.cell(NAME),
  'a cell checkbox': (a) => a.cell(DONE).querySelector('input'),
  'a kanban card': (a) => { a.db().querySelectorAll('[role=tab]')[1].click(); return a.db().querySelector('.card'); },
  'a filter chip': (a) => a.db().querySelector('.chip-edit'),
  'a view tab': (a) => a.db().querySelector('[role=tab]'),
  'the sidebar': (a) => a.app.side.querySelector('a'),
  'the page body': () => document.body,
};

test('the undo and redo keys work wherever no text field is open', async (t) => {
  for (const [where, target] of Object.entries(targets)) {
    await t.test(where, async (t) => {
      const a = await open(t);
      const el = target(a);
      assert.ok(el, 'the target is on the page');
      for (const [key, props, want] of [
        ['z', { ctrlKey: true }, 'undo'], ['z', { metaKey: true }, 'undo'],
        ['Z', { ctrlKey: true, shiftKey: true }, 'redo'], ['Z', { metaKey: true, shiftKey: true }, 'redo'], ['y', { ctrlKey: true }, 'redo'],
      ]) {
        const before = a.steps().length;
        const e = a.press(el, key, props);
        assert.deepEqual(a.steps().slice(before), [want], `${JSON.stringify(props)} ${key}`);
        assert.ok(e.defaultPrevented, 'the browser does not undo as well');
      }
    });
  }
});

test('one undo key in a text block sends one undo', async (t) => {
  const a = await open(t);
  caretAt(a.app, 'x', 2);
  a.press(editable(a.app, 'x'), 'z', { ctrlKey: true });
  a.press(editable(a.app, 'x'), 'Z', { ctrlKey: true, shiftKey: true });
  assert.deepEqual(a.steps(), ['undo', 'redo']);
});

test('undo says when it left later changes of other people alone', async (t) => {
  const a = await open(t);
  a.press(a.cell(NAME), 'z', { ctrlKey: true });
  a.ack('applied', { undo: { applied: 0, skipped_later: 1, skipped_gone: 0, skipped_structure: 0 } });
  assert.match(document.querySelector('.toasts').textContent, /Changes other people made later were not undone\./);
});

test('undo says when the history has no more room for older edits', async (t) => {
  for (const [key, want] of [['z', /^Nothing more can be undone\. The undo history keeps up to 100 edits, and fewer when there are large ones\.$/], ['y', /^Nothing to redo\.$/]]) {
    const a = await open(t);
    a.press(a.cell(NAME), key, { ctrlKey: true });
    const nothing = { applied: 0, skipped_later: 0, skipped_gone: 0, skipped_structure: 0 };
    a.ack('ignored', { undo: nothing, outcomes: [{ indexes: [0], status: 'ignored', reason: 'undo_evicted' }] });
    assert.match(document.querySelector('.toasts .toast-text').textContent, want);
    a.app.net.stop('test');
    t.mock.timers.reset();
  }
});

test('a field that is being edited keeps its own undo', async (t) => {
  const a = await open(t);
  const kept = (el, where) => {
    assert.ok(el, where);
    for (const [key, props] of [['z', { ctrlKey: true }], ['Z', { metaKey: true, shiftKey: true }], ['y', { ctrlKey: true }]]) {
      assert.ok(!a.press(el, key, props).defaultPrevented, `${where} keeps the browser's ${key}`);
    }
    assert.deepEqual(a.steps(), [], where);
  };
  kept(a.app.titleEl, 'the page title');
  a.press(a.cell(NAME), 'Enter');
  kept(a.cell(NAME).querySelector('input, textarea'), 'a cell editor');
  a.button('View settings').click();
  kept(a.db().querySelector('.db-pop input'), 'a name field');
});

test('the undo keys do nothing with Alt, during a composition, or for another key', async (t) => {
  const a = await open(t);
  for (const [key, props] of [
    ['z', { ctrlKey: true, altKey: true }], ['z', { ctrlKey: true, isComposing: true }], ['z', { ctrlKey: true, keyCode: 229 }],
    ['z', {}], ['x', { ctrlKey: true }], ['y', { metaKey: true }],
  ]) assert.ok(!a.press(a.cell(NAME), key, props).defaultPrevented, `${JSON.stringify(props)} ${key}`);
  assert.deepEqual(a.steps(), []);
});

test('the undo keys do nothing in a read-only tab', async (t) => {
  const a = await open(t, { readOnly: 'disk_quota' });
  assert.ok(!a.press(a.cell(NAME), 'z', { ctrlKey: true }).defaultPrevented);
  assert.deepEqual(a.steps(), []);
});

const deleteRow = (a) => a.press(a.cell(NAME), 'Delete', { shiftKey: true });
const confirmed = async (a, open, ask) => {
  a.button(open).click();
  a.button(ask).click();
  a.button('Delete', a.db().querySelector('.db-confirm')).click();
  await settled();
};
// The last field is what a host answers: a deletion that also repairs a view
// comes back as adjusted.
const deletions = [
  ['a row with the keyboard', deleteRow, 'delete_rows', 'Row deleted.'],
  ['a row from its menu', (a) => { a.db().querySelector('.row-handle').click(); a.button('Delete row').click(); }, 'delete_rows', 'Row deleted.'],
  ['a property', (a) => confirmed(a, 'Status, Select. Sort, filter and settings', 'Delete property'), 'delete_property', 'Property “Status” deleted.', 'adjusted'],
  ['an option', (a) => confirmed(a, 'Status, Select. Sort, filter and settings', 'Delete option Todo'), 'delete_option', 'Option “Todo” deleted.', 'adjusted'],
  ['a view', (a) => { a.button('View settings').click(); a.button('Delete view').click(); }, 'delete_view', 'View “Table” deleted.'],
];

test('a deletion in a database offers Undo once the host has applied it', async (t) => {
  for (const [what, act, op, text, answer] of deletions) {
    await t.test(what, async (t) => {
      const a = await open(t);
      await act(a);
      assert.deepEqual(a.app.store.pending.actions.at(-1).ops.map((o) => o.op), [op]);
      assert.equal(a.notice(), null, 'nothing is offered before the host answers');
      a.ack(answer);
      assert.equal(a.notice()?.querySelector('.toast-text').textContent, text);
      a.button('Undo', a.notice()).click();
      assert.deepEqual(a.steps(), ['undo']);
      assert.equal(a.notice(), null);
    });
  }
});

test('a deletion that the host did not apply offers no Undo', async (t) => {
  for (const status of ['ignored', 'refused']) {
    await t.test(status, async (t) => {
      const a = await open(t);
      deleteRow(a);
      a.ack(status);
      assert.equal(a.notice(), null, 'Undo would undo an older action');
    });
  }
});

test('a deletion that is no longer the last action offers no Undo', async (t) => {
  const a = await open(t);
  deleteRow(a);
  a.app.queue([{ op: 'set_page_title', page: { id: pid('a'), inc: '5' }, title: 'Later' }]);
  a.ack();
  assert.equal(a.notice(), null);
  a.ack();
  assert.equal(a.notice(), null);
});

const session = (a, session_id, extra = {}) => a.socket().recv({ t: 'welcome', access: 'private', session: 'tok-' + session_id, session_id, me: { label: 'Ann', verified: true }, ...extra });
const reconnect = (a) => { a.socket().drop(); a.timers.advance(60000); a.socket().open(); };
const restore = async (a) => {
  a.app.historyBtn.click();
  await settled();
  await a.app.history._openRevision(2);
  a.button('Restore page', a.app.historyEl).click();
  a.app.history._confirmRestore();
  assert.deepEqual(a.posts, ['/_notebook/api/recover'], 'the host has not answered yet');
};
const endings = [
  ['another action', (a) => a.app.queue([{ op: 'set_page_title', page: { id: pid('a'), inc: '5' }, title: 'Later' }])],
  ['typing in a block', (a) => { const el = caretAt(a.app, 'x', 5); fire(el, 'beforeinput', { inputType: 'insertText', data: '!', getTargetRanges: () => [] }); }],
  ['typing in the page title', (a) => { a.app.titleEl.textContent = 'New name'; fire(a.app.titleEl, 'input'); }],
  ['an undo key', (a) => a.press(document.body, 'z', { ctrlKey: true })],
  ['a rollback', (a) => a.socket().recv({ t: 'resync', generation: a.app.net.generation + 1, seq: '11' })],
  ['a page restore that is sent', restore],
  ['a new session', (a) => { reconnect(a); session(a, 'other'); }],
  ['a session that can no longer write', (a) => { reconnect(a); a.socket().recv({ t: 'welcome', access: 'private', read_only: 'disk_quota', me: { label: 'Ann', verified: true } }); }],
  ['a tab that stopped', (a) => a.app.net.stop('session_expired')],
  ['ten seconds', (a, t) => t.mock.timers.tick(10000)],
];

test('the Undo notice goes away when it would undo something else or nothing', async (t) => {
  for (const [what, end] of endings) {
    await t.test(what, async (t) => {
      const a = await open(t);
      deleteRow(a);
      a.ack();
      assert.ok(a.notice(), 'the notice was there');
      await end(a, t);
      assert.equal(a.notice(), null);
    });
  }
});

test('a page restore is newer than an own filter or sort', async (t) => {
  const a = await open(t);
  a.button('Remove filter Status is Todo').click();
  await restore(a);
  await a.restored(true);
  a.press(document.body, 'z', { ctrlKey: true });
  assert.deepEqual(a.steps(), ['undo']);
  assert.equal(a.button('Remove filter Status is Todo'), undefined, 'the own filter stays');
});

test('the Undo notice stays for ten seconds and over a reconnect of the same session', async (t) => {
  const a = await open(t);
  deleteRow(a);
  a.ack();
  t.mock.timers.tick(9999);
  assert.ok(a.notice());
  a.socket().drop();
  a.timers.advance(60000);
  a.socket().open();
  a.socket().recv({ t: 'welcome', access: 'private', session: 'tok', session_id: 'me', me: { label: 'Ann', verified: true } });
  assert.ok(a.notice(), 'the host still has this undo entry');
});

test('a deletion without a notice is spoken once', async (t) => {
  const spoken = () => document.querySelector('#announce').textContent;
  await t.test('when another action comes before the answer', async (t) => {
    const a = await open(t);
    deleteRow(a);
    assert.equal(spoken(), '', 'the notice will say it');
    a.press(a.cell(NAME, ROW2), 'Delete', { shiftKey: true });
    assert.equal(spoken(), 'Row deleted.');
  });
  await t.test('without a connection', async (t) => {
    const a = await open(t);
    a.socket().drop();
    deleteRow(a);
    assert.equal(spoken(), 'Row deleted.');
    reconnect(a);
    session(a, 'me', { session: 'tok' });
    a.ack();
    assert.ok(a.notice(), 'the offer comes with the connection');
  });
  await t.test('without a connection, and then another action', async (t) => {
    const a = await open(t);
    a.socket().drop();
    deleteRow(a);
    document.querySelector('#announce').textContent = '';
    a.app.queue([{ op: 'set_page_title', page: { id: pid('a'), inc: '5' }, title: 'Later' }]);
    assert.equal(spoken(), '');
  });
  await t.test('but not when nobody knows whether it was done', async (t) => {
    for (const end of [(a) => { a.socket().drop(); reconnect(a); session(a, 'other'); }, (a) => a.app.net.stop('session_expired')]) {
      const a = await open(t);
      deleteRow(a);
      end(a);
      assert.doesNotMatch(spoken(), /Row deleted/);
      assert.equal(a.notice(), null);
      t.mock.timers.reset();
    }
  });
  await t.test('when someone else had deleted it', async (t) => {
    const a = await open(t);
    deleteRow(a);
    a.ack('ignored');
    assert.equal(spoken(), 'Row deleted.');
  });
  for (const [how, refuse] of [
    ['in its answer', (a) => a.ack('refused')],
    ['as a whole', (a) => a.socket().recv({ t: 'reject', n: a.socket().frames('action').at(-1).n, code: 'quota', retry: false, detail: {} })],
  ]) {
    await t.test(`but not when the host refused it ${how}`, async (t) => {
      const a = await open(t);
      deleteRow(a);
      refuse(a);
      a.app.queue([{ op: 'set_page_title', page: { id: pid('a'), inc: '5' }, title: 'Later' }]);
      assert.equal(a.notice(), null);
      assert.equal(spoken(), '');
    });
  }
  await t.test('and the notice is not spoken twice', async (t) => {
    const a = await open(t);
    deleteRow(a);
    a.ack();
    a.press(document.body, 'z', { ctrlKey: true });
    assert.equal(spoken(), '');
  });
});

test('the count before a deletion follows the edits of other people', async (t) => {
  const a = await open(t);
  a.button('Done, Checkbox. Sort, filter and settings').click();
  a.button('Delete property').click();
  const question = () => a.db().querySelector('.db-confirm p').textContent;
  assert.equal(question(), 'Delete “Done”? No rows lose a value.');
  const checked = row(ROW, 'One');
  checked.cells[DONE] = { type: 'checkbox', value: true };
  a.socket().recv({ t: 'delta', generation: a.app.net.generation, seq: '11', tree: [], changes: [{ ...checked, ver: '11', v: { ['cell:' + DONE]: '11' } }] });
  a.button('Delete', a.db().querySelector('.db-confirm')).click();
  await settled();
  assert.equal(question(), 'Delete “Done”? 1 row loses a value.');
  assert.equal(a.app.store.pending.size, 0, 'nothing is deleted for the old number');
});

test('a deletion during a restore offers no Undo, because the restore may be the last action', async (t) => {
  for (const [what, ok] of [['a restore that succeeds', true], ['a restore without an answer', false]]) {
    await t.test(what, async (t) => {
      const a = await open(t);
      await restore(a);
      deleteRow(a);
      a.ack();
      assert.equal(a.notice(), null, 'the host may have the restore already');
      assert.equal(document.querySelector('#announce').textContent, 'Row deleted.');
      a.press(a.cell(NAME, ROW2), 'Delete', { shiftKey: true });
      await a.restored(ok);
      a.ack();
      assert.equal(a.notice(), null, 'sent before the answer');
      deleteRow(a);
      a.ack();
      assert.ok(a.notice(), 'after the answer a deletion is the last action again');
    });
  }
});

test('a second deletion replaces the notice of the first', async (t) => {
  const a = await open(t);
  deleteRow(a);
  a.ack();
  const first = a.notice();
  a.press(a.cell(NAME, ROW2), 'Delete', { shiftKey: true });
  assert.equal(a.notice(), null, 'the first is no longer the last action');
  a.ack();
  assert.ok(a.notice() && a.notice() !== first);
});

test('the answer to an earlier deletion offers no Undo while a later one waits', async (t) => {
  const a = await open(t);
  deleteRow(a);
  a.press(a.cell(NAME, ROW2), 'Delete', { shiftKey: true });
  assert.deepEqual(a.ack().ops[0].rows.map((r) => r.id), [ROW]);
  assert.equal(a.notice(), null);
  assert.deepEqual(a.ack().ops[0].rows.map((r) => r.id), [ROW2]);
  assert.ok(a.notice());
});
