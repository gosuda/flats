'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { Store, Canonical, applyLocal, byPosition, positionBetween, convertContent } from '../state.js';
import { page, block, para, pid, bid } from './page.mjs';

const rid = (tag) => 'r_' + tag.padEnd(26, 'a');
const did = 'd_' + 'd'.repeat(26);
const row = (tag, title, { position = 'V', inc = '5' } = {}) => ({ kind: 'row', ref: { id: rid(tag), inc }, ver: inc, v: {}, database: did, position, cells: { title } });
const dbScope = { kind: 'database', id: did };

test('a delta replaces whole items and a deletion record removes one', () => {
  const c = new Canonical();
  c.install({ kind: 'tree' }, '10', [page('a'), page('b', { position: 'k' })]);
  c.applyDelta({ seq: '11', tree: [{ ...page('a', { title: 'Renamed' }), ver: '11', v: { title: '11' } }], changes: [] });
  c.applyDelta({ seq: '12', tree: [{ deleted: { id: pid('b'), inc: '5' } }], changes: [] });
  assert.equal(c.get(pid('a')).title, 'Renamed');
  assert.equal(c.get(pid('b')), null);
  assert.equal(c.seq, '12');
});

test('delta values win over a base window captured earlier, and tombstones stay', () => {
  const c = new Canonical();
  c.install(dbScope, '20', [], { window: 0, final: false });
  // live deltas above the capture sequence arrive before the row windows
  c.applyDelta({ seq: '21', changes: [{ ...row('1', 'live'), ver: '21' }] });
  c.applyDelta({ seq: '22', changes: [{ deleted: { id: rid('2'), inc: '5' } }] });
  c.applyDelta({ seq: '23', changes: [row('9', 'created', { position: 'z', inc: '23' })] });
  c.install(dbScope, '20', [row('1', 'old'), row('2', 'gone'), row('3', 'kept')], { window: 1, final: true });
  const rows = [...c.items()].filter((i) => i.kind === 'row').map((i) => [i.ref.id, i.cells.title]).sort();
  assert.deepEqual(rows, [[rid('1'), 'live'], [rid('3'), 'kept'], [rid('9'), 'created']]);
  assert.equal(c.loading(dbScope), false);
});

test('a database stays loading until its final window and earlier windows stay readable', () => {
  const c = new Canonical();
  c.install(dbScope, '30', [], { window: 0, final: false });
  c.install(dbScope, '30', [row('1', 'one')], { window: 1, final: false });
  assert.equal(c.loading(dbScope), true);
  assert.equal(c.get(rid('1')).cells.title, 'one');
  c.install(dbScope, '30', [row('2', 'two')], { window: 2, final: true });
  assert.equal(c.loading(dbScope), false);
  assert.ok(c.get(rid('1')) && c.get(rid('2')));
});

test('a fresh capture subsumes older overlay entries and keeps newer ones', () => {
  const c = new Canonical();
  c.install({ kind: 'page', id: pid('a') }, '10', [block('x', 'a', para('x'))]);
  c.applyDelta({ seq: '11', changes: [block('x', 'a', para('x at 11'), { v: { content: '11' } })] });
  c.applyDelta({ seq: '13', changes: [block('y', 'a', para('y at 13'), { inc: '13' })] });
  c.install({ kind: 'page', id: pid('a') }, '12', [block('x', 'a', para('x at 12'), { v: { content: '12' } })]);
  assert.equal(c.get(bid('x')).content.text[0].text, 'x at 12');
  assert.equal(c.get(bid('y')).content.text[0].text, 'y at 13', 'created after the capture, kept from the overlay');
  assert.equal(c.overlay.has(bid('x')), false);
});

test('a page capture drops base blocks it no longer contains', () => {
  const c = new Canonical();
  c.install({ kind: 'tree' }, '10', [page('a')]);
  c.install({ kind: 'page', id: pid('a') }, '10', [block('x', 'a', para('x')), block('y', 'a', para('y'))]);
  c.install({ kind: 'page', id: pid('a') }, '14', [block('x', 'a', para('x'))]);
  assert.equal(c.get(bid('y')), null);
  assert.ok(c.get(pid('a')), 'other scopes keep their items');
});

function databaseItems(database = did, owner = bid('db')) {
  const property = { kind: 'property', ref: { id: 'pr_' + database.slice(2), inc: '5' }, database, definition: { name: 'Status', type: 'select' } };
  return [
    { kind: 'database', ref: { id: database, inc: '5' }, block: owner, title: 'Tasks' },
    property,
    { kind: 'option', ref: { id: 'o_' + database.slice(2), inc: '5' }, property: property.ref.id, name: 'Open', color: 'blue' },
    { kind: 'view', ref: { id: 'v_' + database.slice(2), inc: '5' }, database, definition: { name: 'All', display: { layout: 'table', visible: [property.ref], widths: [] }, sort: [], filter: [] } },
    { ...row('old', 'Old'), ref: { id: 'r_' + database.slice(2), inc: '5' }, database },
  ];
}

for (const kind of ['property', 'option', 'view', 'row']) {
  test(`a completed database capture removes an absent ${kind} from page and database state`, () => {
    const c = new Canonical();
    const items = databaseItems();
    const owner = block('db', 'a', { kind: 'database', database: did });
    const deleted = items.find((i) => i.kind === kind);
    const retained = items.filter((i) => i !== deleted && !(kind === 'property' && i.kind === 'option'));
    c.install({ kind: 'page', id: pid('a') }, '10', [owner, ...items.filter((i) => i.kind !== 'row')]);
    c.install(dbScope, '10', items, { window: 0, final: true });
    c.install(dbScope, '20', retained.filter((i) => i.kind !== 'row'), { window: 0, final: false });
    if (kind === 'row') assert.ok(c.get(deleted.ref.id), 'rows remain readable until their capture completes');
    else assert.equal(c.get(deleted.ref.id), null, 'the completed schema unit already conveys schema absence');
    assert.equal(c.loading(dbScope), true);
    c.install(dbScope, '20', retained.filter((i) => i.kind === 'row'), { window: 1, final: true });
    assert.equal(c.get(deleted.ref.id), null);
    assert.deepEqual([...c.items()].map((i) => i.ref.id).sort(), [owner, ...retained].map((i) => i.ref.id).sort());
    assert.equal(c.loading(dbScope), false);
  });
}

for (const scopeKind of ['page', 'database']) {
  test(`a completed ${scopeKind} capture reconciles dependent schema without losing other owners`, () => {
    const c = new Canonical();
    const items = databaseItems();
    const other = databaseItems('d_' + 'e'.repeat(26), bid('other'));
    const owner = block('db', 'a', { kind: 'database', database: did });
    const otherOwner = block('other', 'b', { kind: 'database', database: other[0].ref.id });
    c.install({ kind: 'tree' }, '10', [page('a'), page('b')]);
    c.install({ kind: 'page', id: pid('a') }, '10', [owner, ...items.filter((i) => i.kind !== 'row')]);
    c.install(dbScope, '10', items, { window: 0, final: true });
    c.install({ kind: 'page', id: pid('b') }, '10', [otherOwner, ...other.filter((i) => i.kind !== 'row')]);
    c.install({ kind: 'database', id: other[0].ref.id }, '10', other, { window: 0, final: true });
    c.install({ kind: scopeKind, id: scopeKind === 'page' ? pid('a') : did }, '20', []);
    const retained = [page('a'), page('b'), otherOwner, ...other, ...(scopeKind === 'page' ? [items.at(-1)] : [owner])];
    assert.deepEqual([...c.items()].map((i) => i.ref.id).sort(), retained.map((i) => i.ref.id).sort());
    for (const item of items.filter((i) => scopeKind !== 'page' || i.kind !== 'row')) assert.equal(c.get(item.ref.id), null);
    for (const item of other) assert.deepEqual(c.get(item.ref.id), item);
  });
}

for (const source of ['base', 'overlay']) {
  test(`a completed database capture removes absent ${source} schema despite owner deletion order`, () => {
    const c = new Canonical();
    const items = databaseItems();
    if (source === 'base') c.install(dbScope, '10', items);
    else c.applyDelta({ seq: '10', changes: items });
    c.install(dbScope, '20', []);
    for (const item of items) assert.equal(c.get(item.ref.id), null);
    assert.deepEqual([...c.items()], []);
    assert.equal(c.overlay.size, 0);
  });
}

test('a database capture preserves other database schema on the same page', () => {
  const c = new Canonical();
  const items = databaseItems();
  const other = databaseItems('d_' + 'e'.repeat(26), bid('other'));
  const owners = [block('db', 'a', { kind: 'database', database: did }), block('other', 'a', { kind: 'database', database: other[0].ref.id })];
  c.install({ kind: 'page', id: pid('a') }, '10', [...owners, ...items.slice(0, -1), ...other.slice(0, -1)]);
  c.install(dbScope, '10', items);
  c.install(dbScope, '20', [items[0]]);
  const retained = [...owners, items[0], ...other.slice(0, -1)];
  assert.deepEqual([...c.items()].map((i) => i.ref.id).sort(), retained.map((i) => i.ref.id).sort());
  for (const item of retained) assert.deepEqual(c.get(item.ref.id), item);
});

for (const kind of ['database', 'property', 'option', 'view', 'row']) {
  test(`database reconciliation preserves newer edits and creations and a ${kind} tombstone`, () => {
    const c = new Canonical();
    const items = databaseItems();
    const created = databaseItems('d_' + 'f'.repeat(26), bid('new'));
    c.install(dbScope, '10', items);
    c.install(dbScope, '20', [items[0]], { window: 0, final: false });
    const edits = items.map((i) => ({ ...i, ver: '21' }));
    const creations = created.slice(1).map((i) => i.kind === 'option' ? i : { ...i, database: did });
    c.applyDelta({ seq: '21', changes: [...edits, ...creations] });
    const deleted = items.find((i) => i.kind === kind);
    c.applyDelta({ seq: '22', changes: [{ ref: deleted.ref, deleted: true }] });
    c.install(dbScope, '20', [items.at(-1)], { window: 1, final: true });
    const retained = [...edits.filter((i) => i.kind !== kind), ...creations];
    for (const item of retained) assert.deepEqual(c.get(item.ref.id), item);
    assert.equal(c.get(deleted.ref.id), null, 'a later deletion cannot be revived by capture reconciliation');
    assert.deepEqual([...c.items()].map((i) => i.ref.id).sort(), retained.map((i) => i.ref.id).sort());
    assert.equal(c.seq, '22');
  });
}

test('pending actions overlay canonical state until their delta arrives', () => {
  const s = new Store();
  s.canonical.install({ kind: 'tree' }, '10', [page('a')]);
  s.canonical.install({ kind: 'page', id: pid('a') }, '10', [block('x', 'a', para('server'))]);
  const a = s.pending.push({ action_id: 'a1', ops: [{ op: 'set_block', block: { id: bid('x'), inc: '5' }, content: para('mine'), base_v: '5' }] });
  assert.equal(s.view().get(bid('x')).content.text[0].text, 'mine');
  // another writer's change underneath the pending one does not show yet
  s.canonical.applyDelta({ seq: '11', changes: [block('x', 'a', para('theirs'), { v: { content: '11' } })] });
  assert.equal(s.view().get(bid('x')).content.text[0].text, 'mine');
  // the delta tagged with our action settles the overlay; the ack only removes it
  s.canonical.applyDelta({ seq: '12', changes: [block('x', 'a', para('mine'), { v: { content: '12' } })], from: { session_id: 'me', n: a.n } });
  s.pending.markApplied(a.n);
  assert.equal(s.view().get(bid('x')).content.text[0].text, 'mine');
  assert.equal(s.view().get(bid('x')).v.content, '12');
  s.pending.remove(a.n);
  assert.equal(s.pending.size, 0);
  assert.equal(s.view().get(bid('x')).content.text[0].text, 'mine');
});

test('a removed pending action leaves canonical state as the server has it', () => {
  const s = new Store();
  s.canonical.install({ kind: 'page', id: pid('a') }, '10', [block('x', 'a', para('server'))]);
  const a = s.pending.push({ action_id: 'a1', ops: [{ op: 'delete_blocks', blocks: [{ id: bid('x'), inc: '5' }] }] });
  assert.equal(s.view().get(bid('x')), null);
  s.pending.remove(a.n);
  assert.equal(s.view().get(bid('x')).content.text[0].text, 'server');
});

test('pending action numbers increase and never change', () => {
  const s = new Store();
  const a = s.pending.push({ action_id: 'a', ops: [] }), b = s.pending.push({ action_id: 'b', ops: [] });
  s.pending.remove(a.n);
  const c = s.pending.push({ action_id: 'c', ops: [] });
  assert.deepEqual([a.n, b.n, c.n], ['1', '2', '3']);
});

test('optimistic split places the new block right after the split block', () => {
  const items = new Map();
  for (const it of [page('a'), block('x', 'a', para('one'), { position: 'V' }), block('y', 'a', para('two'), { position: 'k' })]) items.set(it.ref.id, it);
  const tmp = new Map();
  applyLocal(items, { op: 'create_block', ref: 'split', proposed_id: bid('n'), place: { page: { id: pid('a'), inc: '5' }, parent: null, after: { id: bid('x'), inc: '5' } }, content: para('new') }, tmp);
  const n = items.get(bid('n'));
  assert.ok(n.position > 'V' && n.position < 'k', n.position);
  assert.equal(tmp.get('split'), bid('n'));
});

test('optimistic kind change moves children out when the new kind holds none', () => {
  const items = new Map();
  for (const it of [page('a'), block('l', 'a', para('list', 'bullet')), block('c', 'a', para('child'), { parent: 'l' }), block('z', 'a', para('after'), { position: 'k' })]) items.set(it.ref.id, it);
  applyLocal(items, { op: 'turn_blocks', blocks: [{ id: bid('l'), inc: '5' }], kind: 'paragraph' }, new Map());
  const c = items.get(bid('c'));
  assert.equal(c.parent, null);
  assert.ok(c.position > 'V' && c.position < 'k');
});

test('a stale incarnation does not change the local display', () => {
  const items = new Map([[bid('x'), block('x', 'a', para('x'), { inc: '9' })]]);
  assert.equal(applyLocal(items, { op: 'set_block', block: { id: bid('x'), inc: '5' }, content: para('stale'), base_v: '5' }, new Map()), false);
  assert.equal(items.get(bid('x')).content.text[0].text, 'x');
});

test('conversions follow the kind table', () => {
  const marked = { kind: 'bullet', text: [{ text: 'a', marks: ['bold'], link: { url: 'https://x.test' } }] };
  assert.deepEqual(convertContent(marked, 'todo'), { kind: 'todo', text: marked.text, checked: false });
  assert.deepEqual(convertContent(marked, 'code'), { kind: 'code', text: 'a', language: '' });
  assert.deepEqual(convertContent({ kind: 'code', text: 'x\ny', language: 'go' }, 'quote'), { kind: 'quote', text: [{ text: 'x\ny', marks: [] }] });
  assert.equal(convertContent({ kind: 'divider' }, 'paragraph'), null);
  assert.equal(convertContent(marked, 'divider'), null);
});

test('positionBetween stays strictly between its bounds', () => {
  for (const [a, b] of [['', ''], ['V', 'W'], ['V', 'V1'], ['', '1'], ['zz', '']]) {
    const p = positionBetween(a, b);
    assert.ok((!a || p > a) && (!b || p < b), `${a} < ${p} < ${b}`);
    assert.ok(!p.endsWith('0'));
  }
});

test('pending scopes name the pages unconfirmed actions touch', () => {
  const s = new Store();
  s.canonical.install({ kind: 'tree' }, '10', [page('a'), page('b')]);
  s.canonical.install({ kind: 'page', id: pid('a') }, '10', [block('x', 'a', para('x'))]);
  s.pending.push({ action_id: 'a', ops: [{ op: 'set_block', block: { id: bid('x'), inc: '5' }, content: para('y'), base_v: '5' }] });
  s.pending.push({ action_id: 'b', ops: [{ op: 'set_page_title', page: { id: pid('b'), inc: '5' }, title: 'B' }] });
  assert.deepEqual(s.pendingScopes(), [{ kind: 'page', id: pid('a') }, { kind: 'page', id: pid('b') }]);
  assert.deepEqual(s.unsentText(), ['y', 'B']);
});

// A database with two views, and a select property with two options.
const dbId = (kind, tag) => `${kind}_${tag}`.padEnd(28, 'a');
const ref = (kind, tag, inc = '5') => ({ id: dbId(kind, tag), inc });
const database = (over = {}) => {
  const at = { ver: '5', v: {} };
  const def = (name, property) => ({ name, display: { layout: 'table', visible: property ? [property] : [], widths: [] }, sort: [], filter: [] });
  const list = [
    { kind: 'database', ref: { id: did, inc: '5' }, ...at, block: bid('db'), title: 'Tasks', property_order: [dbId('pr', 's')], view_order: [dbId('v', 'a'), dbId('v', 'b')], ...over },
    { kind: 'view', ref: ref('v', 'a'), ...at, database: did, definition: def('A') },
    { kind: 'view', ref: ref('v', 'b'), ...at, database: did, definition: def('B') },
    { kind: 'property', ref: ref('pr', 's'), ...at, database: did, definition: { name: 'Status', type: 'select' }, option_order: [dbId('o', 'x'), dbId('o', 'y')] },
    ...['x', 'y'].map((k) => ({ kind: 'option', ref: ref('o', k), ...at, property: dbId('pr', 's'), name: k, color: 'gray' })),
  ];
  return new Map(list.map((it) => [it.ref.id, it]));
};

test('a new view and a new property are there before the host has confirmed them', () => {
  const items = database();
  const tmp = new Map();
  const db = { id: did, inc: '5' };
  const definition = { name: 'Copy', display: { layout: 'table', visible: [ref('pr', 's'), { tmp: 'p' }], widths: [{ property: { tmp: 'p' }, px: 200 }] }, sort: [], filter: [] };
  assert.equal(applyLocal(items, { op: 'create_property', ref: 'p', database: db, proposed_id: dbId('pr', 'n'), definition: { name: 'Cost', type: 'number', format: 'plain' } }, tmp), true);
  assert.equal(applyLocal(items, { op: 'create_view', ref: 'v', database: db, proposed_id: dbId('v', 'n'), definition }, tmp), true);
  const view = items.get(dbId('v', 'n'));
  const property = items.get(dbId('pr', 'n'));
  assert.deepEqual([view.kind, view.ref, view.database, property.kind, property.ref, property.option_order], ['view', ref('v', 'n', '0'), did, 'property', ref('pr', 'n', '0'), []]);
  assert.deepEqual(view.definition.display, { layout: 'table', visible: [ref('pr', 's'), ref('pr', 'n', '0')], widths: [{ property: ref('pr', 'n', '0'), px: 200 }] }, 'the property of the same action has its id');
  assert.deepEqual(definition.display.visible[1], { tmp: 'p' }, 'the operation stays as it is sent');
  assert.deepEqual(items.get(did).view_order, [dbId('v', 'a'), dbId('v', 'b'), dbId('v', 'n')]);
  assert.deepEqual(items.get(did).property_order, [dbId('pr', 's'), dbId('pr', 'n')]);

  applyLocal(items, { op: 'set_view', view: ref('v', 'a'), definition: { ...definition, name: 'A2' } }, tmp);
  assert.deepEqual(items.get(dbId('v', 'a')).definition.display.visible[1], ref('pr', 'n', '0'));

  // The delta of the host can come before its answer.
  items.set(dbId('v', 'n'), { ...view, ref: ref('v', 'n', '9'), definition: { ...view.definition, name: 'Renamed by someone' } });
  applyLocal(items, { op: 'create_view', ref: 'v', database: db, proposed_id: dbId('v', 'n'), definition }, new Map());
  assert.deepEqual([items.get(dbId('v', 'n')).definition.name, items.get(did).view_order.length], ['Renamed by someone', 3]);

  for (const op of ['create_view', 'create_property']) assert.equal(applyLocal(items, { op, ref: 'z', database: { id: did, inc: '4' }, proposed_id: dbId('v', 'z'), definition }, new Map()), false, 'the database is gone');
  assert.equal(items.has(dbId('v', 'z')), false);
});

test('an order holds what the writer did not know and leaves out what is gone', () => {
  const [a, b, c] = ['a', 'b', 'c'].map((k) => dbId('v', k));
  const items = database({ view_order: [a, b, c] });
  items.set(c, { ...items.get(b), ref: ref('v', 'c') });
  const order = (...tags) => { applyLocal(items, { op: 'set_view_order', database: { id: did, inc: '5' }, views: tags.map((k) => ref('v', k)) }, new Map()); return items.get(did).view_order; };
  assert.deepEqual(order('c', 'a', 'b'), [c, a, b]);
  assert.deepEqual(order('b', 'a'), [b, a, c], 'c came from someone else and follows');
  assert.deepEqual(order('gone', 'c', 'b', 'a'), [c, b, a]);
  assert.deepEqual(order('a', 'b', 'c'), [a, b, c], 'the later order stays');
  items.set(b, { ...items.get(b), ref: ref('v', 'b', '8') });
  assert.deepEqual(order('b', 'c', 'a'), [c, a, b], 'another view with the same id is not the one that was moved');

  const [x, y] = ['x', 'y'].map((k) => dbId('o', k));
  const options = (...tags) => { applyLocal(items, { op: 'set_option_order', property: ref('pr', 's'), options: tags.map((k) => ref('o', k)) }, new Map()); return items.get(dbId('pr', 's')).option_order; };
  assert.deepEqual(options('y', 'x'), [y, x]);
  assert.deepEqual(options('x'), [x, y]);
  assert.equal(applyLocal(items, { op: 'set_view_order', database: { id: did, inc: '4' }, views: [] }, new Map()), false);
  assert.equal(applyLocal(items, { op: 'set_option_order', property: ref('pr', 's', '4'), options: [] }, new Map()), false);
});

test('moved rows are at their new place before the host has confirmed it', () => {
  const rows = () => new Map([...database(), ...[...'abcd'].map((k, i) => [dbId('r', k), { kind: 'row', ref: ref('r', k), ver: '5', v: {}, database: did, position: `B${i}`, cells: {} }]),
    [dbId('r', 'z'), { kind: 'row', ref: ref('r', 'z'), ver: '5', v: {}, database: dbId('d', 'other'), position: 'B15', cells: {} }]]);
  const order = (items) => [...items.values()].filter((r) => r.kind === 'row' && r.database === did).sort(byPosition).map((r) => r.ref.id.slice(2, 3)).join('');
  for (const [what, moved, before, want] of [
    ['up', 'c', 'b', 'acbd'], ['down', 'a', 'd', 'bcad'], ['to the start', 'd', 'a', 'dabc'], ['to the end', 'b', null, 'acdb'],
    ['several, in the order of the list', 'da', 'c', 'bdac'], ['before one of them', 'bc', 'c', 'adbc'], ['before a row that is gone', 'a', 'x', 'bcda'],
  ]) {
    const items = rows();
    assert.equal(applyLocal(items, { op: 'move_rows', rows: [...moved].map((k) => ref('r', k)), before: before && ref('r', before) }, new Map()), true);
    assert.equal(order(items), want, what);
    assert.equal(items.get(dbId('r', 'z')).position, 'B15', 'another database keeps its order');
  }
  const items = rows();
  assert.equal(applyLocal(items, { op: 'move_rows', rows: [{ id: dbId('r', 'a'), inc: '4' }], before: null }, new Map()), false, 'the row is gone');
  assert.equal(order(items), 'abcd');
});

test('a new name, color or format shows at once, and another type after the host has converted the cells', () => {
  const items = database();
  const property = (inc = '5') => ref('pr', 's', inc);
  const apply = (op) => applyLocal(items, op, new Map());
  const now = () => items.get(dbId('pr', 's')).definition;
  assert.equal(apply({ op: 'set_property', property: property(), definition: { name: 'State', type: 'select' } }), true);
  assert.deepEqual(now(), { name: 'State', type: 'select' });
  assert.equal(items.get(dbId('pr', 's')).option_order.length, 2);
  assert.equal(apply({ op: 'set_property', property: property(), definition: { name: 'State', type: 'text' } }), false);
  assert.equal(apply({ op: 'set_property', property: property('4'), definition: { name: 'Old', type: 'select' } }), false);
  assert.deepEqual(now(), { name: 'State', type: 'select' });
  assert.equal(apply({ op: 'set_option', option: ref('o', 'x'), name: 'Later', color: 'pink' }), true);
  assert.equal(apply({ op: 'set_option', option: ref('o', 'y', '4'), name: 'Old', color: 'pink' }), false);
  assert.deepEqual(['x', 'y'].map((k) => { const { name, color, property: p } = items.get(dbId('o', k)); return [name, color, p]; }), [['Later', 'pink', dbId('pr', 's')], ['y', 'gray', dbId('pr', 's')]]);
});

// ---- the blocks of a row ----

const rowScope = (tag) => ({ kind: 'row', id: rid(tag) });
const inRow = (tag, owner, content, over) => ({ ...block(tag, 'a', content, over), page: rid(owner) });
const idsOf = (c) => [...c.items()].map((i) => i.ref.id).sort();

test('a row capture replaces the blocks of that row only', () => {
  const c = new Canonical();
  c.install({ kind: 'page', id: pid('a') }, '10', [block('db', 'a', { kind: 'database', database: did }), ...databaseItems().filter((i) => i.kind !== 'row')]);
  c.install(rowScope('1'), '10', [row('1', 'One'), inRow('x', '1', para('x')), inRow('y', '1', para('y'))]);
  c.install(rowScope('2'), '10', [row('2', 'Two'), inRow('z', '2', para('z'))]);
  c.install(rowScope('1'), '12', [row('1', 'One'), inRow('y', '1', para('y'))]);
  assert.equal(c.get(bid('x')), null);
  assert.ok(c.get(bid('y')) && c.get(bid('z')) && c.get(rid('1')) && c.get(bid('db')));
  c.install({ kind: 'page', id: pid('a') }, '13', [block('db', 'a', { kind: 'database', database: did })]);
  assert.ok(c.get(bid('y')) && c.get(rid('1')), 'a capture of the page has neither rows nor their blocks');
  c.install(dbScope, '14', [row('2', 'Two')], { window: 0, final: true });
  assert.equal(c.get(rid('1')), null);
  assert.ok(c.get(bid('z')));
  c.install(rowScope('2'), '15', []);
  assert.deepEqual([c.get(rid('2')), c.get(bid('z'))], [null, null], 'a row that is gone has no blocks');
});

test('blocks go with their row, and what moved out of it stays', () => {
  for (const deletion of [{ deleted: { id: rid('1'), inc: '5' } }, { ref: { id: rid('1'), inc: '5' }, deleted: true }, { id: rid('1'), kind: 'row', deleted: true }]) {
    const c = new Canonical();
    c.install(rowScope('1'), '10', [row('1', 'One'), inRow('x', '1', para('x')), inRow('y', '1', para('y')), inRow('z', '1', para('z'))]);
    c.install(rowScope('2'), '10', [row('2', 'Two'), inRow('w', '2', para('w'))]);
    c.applyDelta({ seq: '11', changes: [inRow('v', '1', para('v'), { inc: '11' })] });
    c.applyDelta({ seq: '12', changes: [block('y', 'a', para('y')), inRow('z', '2', para('z')), deletion] });
    assert.deepEqual(idsOf(c), [bid('w'), bid('y'), bid('z'), rid('2')]);
    // The row comes back with its blocks, which have a new incarnation.
    c.applyDelta({ seq: '13', changes: [row('1', 'One', { inc: '13' })], scopes: [{ kind: 'row', id: rid('1'), invalidated: true }] });
    assert.equal(c.hasScope(rowScope('1')), false);
    c.install(rowScope('1'), '13', [row('1', 'One', { inc: '13' }), inRow('x', '1', para('x'), { inc: '13' })]);
    assert.equal(c.get(bid('x')).ref.inc, '13');
    assert.equal(c.hasScope(rowScope('1')), true);
  }
});

test('deleted rows take their blocks along before the host answers', () => {
  const items = new Map([row('1', 'One'), row('2', 'Two'), inRow('x', '1', para('x')), inRow('y', '2', para('y'))].map((i) => [i.ref.id, i]));
  assert.equal(applyLocal(items, { op: 'delete_rows', rows: [{ id: rid('1'), inc: '5' }, { id: rid('3'), inc: '5' }] }, new Map()), true);
  assert.deepEqual([...items.keys()], [rid('2'), bid('y')]);
  assert.equal(applyLocal(items, { op: 'delete_rows', rows: [{ id: rid('1'), inc: '5' }] }, new Map()), false);
});

test('blocks move between a page and a row, but not with a table', () => {
  const all = [page('a'), row('1', 'One'), block('t', 'a', para('t', 'toggle')), block('db', 'a', { kind: 'database', database: did }, { parent: 't' }), block('x', 'a', para('x', 'bullet')), block('k', 'a', para('k'), { parent: 'x' })];
  const items = new Map(all.map((i) => [i.ref.id, i]));
  const move = (tag, page) => applyLocal(items, { op: 'move_blocks', blocks: [{ id: bid(tag), inc: '5' }], place: { page, parent: null, before: null } }, new Map());
  const toRow = { id: rid('1'), inc: '5' };
  for (const tag of ['t', 'db']) assert.equal(move(tag, toRow), false, tag);
  assert.equal(move('x', toRow), true);
  assert.deepEqual([bid('x'), bid('k'), bid('t')].map((id) => items.get(id).page), [rid('1'), rid('1'), pid('a')]);
  assert.equal(move('x', { id: pid('a'), inc: '5' }), true);
  assert.equal(items.get(bid('k')).page, pid('a'));
  items.set(pid('b'), page('b'));
  assert.equal(move('t', { id: pid('b'), inc: '5' }), true, 'a page takes a table');
  assert.equal(items.get(bid('db')).page, pid('b'));
});

test('an item in a row stands on the page of its table', () => {
  const s = new Store();
  s.canonical.install({ kind: 'tree' }, '10', [page('a')]);
  s.canonical.install({ kind: 'page', id: pid('a') }, '10', [block('db', 'a', { kind: 'database', database: did }), ...databaseItems().filter((i) => i.kind !== 'row')]);
  s.canonical.install(rowScope('1'), '10', [row('1', 'One'), inRow('x', '1', para('x'))]);
  const view = s.view();
  for (const id of [bid('x'), rid('1'), bid('db'), did, pid('a')]) assert.equal(view.pageOf(id), pid('a'), id);
  assert.equal(view.pageOf(bid('none')), null);
  assert.deepEqual(view.order(rid('1')).map((b) => b.ref.id), [bid('x')]);
  assert.deepEqual(view.order(pid('a')).map((b) => b.ref.id), [bid('db')]);
});

test('pending scopes name the row whose blocks an action touches', () => {
  const target = (id) => ({ id, inc: '5' });
  const place = (id) => ({ page: target(id), parent: null, before: null });
  const create = (id) => ({ op: 'create_block', ref: 'new', proposed_id: bid('n'), place: place(id), content: para('n') });
  for (const [name, op, scopes, inBody] of [
    ['an edit in a row', { op: 'set_block', block: target(bid('x')), content: para('y') }, [rowScope('1')], rid('1')],
    ['a new block in a row', create(rid('1')), [rowScope('1'), { kind: 'page', id: pid('a') }, dbScope], rid('1')],
    ['a new block in a row that is not loaded', create(rid('9')), [rowScope('9')], rid('9')],
    ['a move out of a row', { op: 'move_blocks', blocks: [target(bid('x'))], place: place(pid('a')) }, [rowScope('1'), { kind: 'page', id: pid('a') }], rid('1')],
    ['a move into a row', { op: 'move_blocks', blocks: [target(bid('p'))], place: place(rid('1')) }, [{ kind: 'page', id: pid('a') }, dbScope, rowScope('1')], rid('1')],
    ['a page that moves into a row', { op: 'move_page_into_row', page: target(pid('b')), row: target(rid('1')) }, [{ kind: 'page', id: pid('b') }, { kind: 'page', id: pid('a') }, dbScope, rowScope('1')], rid('1')],
    ['a cell', { op: 'set_cell', row: target(rid('1')), cell: { property: target('pr_' + did.slice(2)), value: null } }, [{ kind: 'page', id: pid('a') }, dbScope], null],
  ]) {
    const s = new Store();
    s.canonical.install({ kind: 'tree' }, '10', [page('a'), page('b')]);
    s.canonical.install({ kind: 'page', id: pid('a') }, '10', [block('db', 'a', { kind: 'database', database: did }), block('p', 'a', para('p')), ...databaseItems().filter((i) => i.kind !== 'row')]);
    s.canonical.install(rowScope('1'), '10', [row('1', 'One'), inRow('x', '1', para('x'))]);
    const a = s.pending.push({ action_id: 'a', ops: [op] });
    assert.deepEqual(s.pendingScopes(), scopes, name);
    assert.equal(s.bodyOf(a), inBody, name);
    s.canonical.applyDelta({ seq: '11', changes: [{ deleted: { id: rid('1'), inc: '5' } }] });
    assert.deepEqual(s.pendingScopes(), scopes, `${name}, after the row is gone`);
  }
});
