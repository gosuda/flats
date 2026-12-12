'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { fire } from './dom.mjs';
import { FakeServer, find, key, notices, shownAt, startApp, type } from './server.mjs';

const sheet = () => new FakeServer({ access: 'public', tabs: [
  { id: 1, name: 'Budget', rows: 20, cols: 4, cells: { '0,0': 'Item', '1,0': 'Venue', '1,1': '1200', '2,1': '=B2*2' } },
  { id: 2, name: 'Notes', rows: 5, cols: 3, cells: { '0,0': 'Hello' } },
] });
const sentTypes = (t) => t.server.sockets.flatMap((s) => s.sent.map((m) => m.type));

test('a Public route shows the sheet read-only, without status, people or History', async () => {
  const t = await startApp({ server: sheet() });
  assert.equal(shownAt(t, 1, 0), 'Venue');
  assert.equal(t.app.badge.hidden, false);
  assert.equal(t.app.badge.textContent, 'Public · read-only');
  assert.equal(t.app.status.el.hidden, true, 'nothing is saved on a Public route');
  assert.equal(t.app.histBtn.hidden, true);
  assert.equal(t.app.facesEl.children.length, 0);
  assert.equal(t.app.tabs.addBtn.hidden, true);
  for (const b of t.app.toolbar.el.querySelectorAll('button, select')) assert.equal(b.disabled, true, `${b.getAttribute('aria-label') || b.textContent} is off`);
  assert.equal(t.grid.el.querySelector('.handle'), null, 'no fill handle');
  assert.equal(t.app.bar.readOnly, true);
});

test('every way to edit is refused in the page before anything is sent', async () => {
  const t = await startApp({ server: sheet() });
  key(t, 'ArrowDown');
  type(t, 'x');
  assert.equal(t.editor.open, false);
  assert.equal(t.grid.input.value, '', 'the typed character is dropped');
  assert.match(notices(t)[0][1], /This sheet is Public here: it can be read, copied and downloaded, not edited\./);
  key(t, 'F2');
  key(t, 'Enter');
  key(t, 'Delete');
  key(t, 'z', { ctrlKey: true });
  key(t, 'b', { ctrlKey: true });
  key(t, 'd', { ctrlKey: true });
  key(t, 'F10', { shiftKey: true });
  t.grid.h.dbl({ zone: 'cell', r: 1, c: 0 }, {});
  t.grid.h.context({ zone: 'cell', r: 1, c: 0 }, { preventDefault() {} });
  t.grid.h.down({ zone: 'resize', r: 0, c: 0 }, { preventDefault() {}, clientX: 100 });
  t.grid.h.up({});
  const data = { 'text/plain': 'pasted' };
  fire(t.doc, 'paste', { clipboardData: { getData: (k) => data[k] } });
  fire(t.doc, 'cut', { clipboardData: { setData() {} } });
  t.app.toggleHistory();
  t.app.bar.focus();
  fire(t.app.bar, 'keydown', { key: 'Enter' });
  assert.equal(t.editor.open, false);
  assert.equal(t.app.history.open, false);
  assert.equal(t.doc.querySelector('.menu'), null, 'no editing menu opens');
  assert.deepEqual(sentTypes(t), ['hello', 'watch'], 'no action, presence or rebase leaves the page');
});

test('a Public viewer scrolls, selects, switches tabs, copies and downloads', async () => {
  const t = await startApp({ server: sheet() });
  t.grid.input.focus();
  key(t, 'ArrowDown');
  key(t, 'ArrowRight', { shiftKey: true });
  assert.deepEqual(t.sel.box(), { r1: 1, c1: 0, r2: 1, c2: 1 });
  const data = {};
  fire(t.doc, 'copy', { clipboardData: { setData: (k, v) => { data[k] = v; } } });
  assert.equal(data['text/plain'], 'Venue\t1200');
  assert.equal(find(t.app.top, 'Download this tab as CSV').disabled, false);
  t.app.tabs.list.children[1].click();
  assert.equal(shownAt(t, 0, 0), 'Hello');
  // the formula text of a cell can be read; it comes through peek
  t.app.tabs.list.children[0].click();
  t.sel.set(2, 1);
  t.app.changed();
  t.timers.advance(60);
  assert.equal(t.app.bar.value, '=B2*2');
  assert.deepEqual(sentTypes(t), ['hello', 'watch', 'watch', 'watch', 'peek']);
});

test('live changes reach a Public viewer, and a dropped connection takes a new snapshot', async () => {
  const t = await startApp({ server: sheet() });
  t.server.setCell(1, 1, 1, '1500');
  assert.equal(shownAt(t, 1, 1), '1500');
  t.server.socket.drop();
  t.server.setCell(1, 1, 1, '1600');
  t.timers.advance(1000);
  const hello = t.server.socket.open();
  assert.equal(hello.session, undefined, 'a Public connection has no session');
  assert.equal(shownAt(t, 1, 1), '1600');
});

// leftovers lists the words that some text, attribute or field value of
// the page still holds.
function leftovers(doc, words) {
  const found = new Set();
  const visit = (n) => {
    const texts = [];
    if (n.nodeType === 3) texts.push(n.data);
    if (n.attrs) texts.push(...n.attrs.values());
    if (typeof n.value === 'string') texts.push(n.value);
    for (const s of texts) for (const w of words) if (s.includes(w)) found.add(w);
    for (const c of n.childNodes || []) visit(c);
  };
  visit(doc.body);
  return [...found];
}

test('a Public sheet that is withdrawn leaves the screen', async () => {
  const t = await startApp({ server: sheet() });
  // The sheet is in the grid, the tab names, the formula bar, the last
  // copy, Find, the totals and what the page announced.
  const words = ['Item', 'Venue', '1200', '2400', '=B2*2', 'Budget', 'Notes', 'venue'];
  t.sel.set(2, 1);
  t.app.changed();
  t.timers.advance(60);
  assert.equal(t.app.bar.value, '=B2*2');
  t.grid.input.focus();
  key(t, 'ArrowDown', { shiftKey: true });
  fire(t.doc, 'copy', { clipboardData: { setData() {} } });
  t.app.find.show();
  t.app.find.input.value = 'venue';
  fire(t.app.find.input, 'input');
  // A range selected on the focused grid puts cells in the live region of
  // the cell and in the totals, while Find stays open.
  t.sel.set(1, 1);
  t.app.changed();
  t.grid.input.focus();
  key(t, 'ArrowDown', { shiftKey: true });
  const cellRegion = t.doc.querySelector('#announce-cell');
  const findRegion = t.doc.querySelector('#announce-find');
  assert.equal(cellRegion.textContent, 'B2, 1200, selected');
  assert.equal(findRegion.textContent, '1 match');
  assert.equal(t.app.status.agg.getAttribute('aria-label'), 'Sum 1200, average 600, 2 numbers');
  assert.equal(t.app.find.open, true);
  // The keyboard paths are the one popup a Public page can open: every
  // menu and the other dialogs edit the sheet or belong to a Private page.
  t.app.keysBtn.click();
  const keys = '[role="dialog"].keys';
  assert.equal(t.doc.querySelectorAll(keys).length, 1);
  // A refused tab leaves a mark and a notice that names it.
  t.server.refusedTabs.add(2);
  t.app.openTab(2);
  assert.match(notices(t).join(' '), /Notes/);
  assert.equal(t.app.refused.has(2), true);
  assert.notDeepEqual(leftovers(t.doc, words), [], 'the sheet is on the page');
  assert.equal(t.app.cover.hidden, true);
  // the host closes the socket and refuses every new one
  t.server.connect = () => { const ws = new (t.server.socket.constructor)(null); t.server.sockets.push(ws); return ws; };
  t.server.sockets[0].drop();
  assert.equal(t.app.cover.hidden, true, 'one lost connection is retried');
  for (const wait of [1000, 2000]) { t.timers.advance(wait); t.server.socket.drop(); }
  assert.equal(t.app.cover.hidden, false);
  // The browser test finds the cover by its class.
  assert.equal(t.doc.querySelector('.cover'), t.app.cover, 'the cover is the only .cover');
  assert.equal(t.app.cover.querySelector('[role="alert"] h2').textContent, 'This sheet is not available here');
  assert.match(t.app.cover.textContent, /is no longer available there\. The connection was closed and its content was removed from this screen/);
  assert.equal(t.model.tab, null, 'the content is gone from the page');
  assert.equal(t.grid.el.hidden, true);
  assert.equal(t.app.tabs.el.hidden, true);
  assert.equal(t.app.refused.size, 0);
  assert.equal(t.app.refusedPanel.hidden, true);
  assert.equal(cellRegion.textContent, '', 'the live region of the cell is empty');
  assert.equal(findRegion.textContent, '', 'the live region of Find is empty');
  assert.equal(t.app.status.agg.textContent, '');
  assert.equal(t.app.status.agg.getAttribute('aria-label'), null, 'the totals have no label');
  assert.equal(t.doc.querySelectorAll(keys).length, 0, 'the popup is closed');
  assert.deepEqual(leftovers(t.doc, words), [], 'no text, label or field holds the sheet');
  assert.equal(t.app.find.open, false);
  assert.equal(t.app.clipboard.kept, null, 'the last copy is forgotten');
  assert.equal(find(t.app.top, 'Find in this tab (Ctrl or Cmd+F)').disabled, true);
  key(t, 'f', { ctrlKey: true });
  assert.equal(t.app.find.open, false, 'Find does not open over the cover');
  assert.equal(t.doc.activeElement, find(t.app.cover, 'Try again'));
  t.timers.advance(60000);
  assert.equal(t.server.sockets.length, 3, 'it does not keep reconnecting');
  find(t.app.cover, 'Try again').click();
  assert.equal(location.reloads, 1);
});

// refusing is the sheet with tabs too large for a Public page.
const refusing = (...tabs) => { const server = sheet(); for (const id of tabs) server.refusedTabs.add(id); return server; };
const watches = (t) => t.server.sockets.flatMap((s) => s.frames('watch'));

test('a refused first tab shows a panel and is not asked for again', async () => {
  const t = await startApp({ server: refusing(1) });
  assert.equal(t.model.tab, null);
  assert.equal(t.app.refusedPanel.hidden, false);
  assert.equal(t.app.refusedPanel.querySelector('h2').textContent, 'This tab is too large to open here');
  assert.equal(t.app.refusedPanel.querySelector('p').textContent, 'A public page opens a tab only up to a set size, and “Budget” is larger. Choose another tab.');
  assert.equal(t.grid.el.hidden, true, 'the panel stands in place of the grid');
  assert.equal(t.app.tabs.el.hidden, false, 'the tab bar stays');
  assert.equal(find(t.app.top, 'Download this tab as CSV').disabled, true);
  t.timers.advance(45000);
  assert.equal(watches(t).length, 1, 'not when a head is late');
  assert.equal(t.app.awaiting, false);
  t.server.socket.recv({ type: 'resync', generation: t.net.generation + 1, seq: String(t.server.seq), date: t.server.date, tabs: t.server.tabInfo() });
  t.timers.advance(45000);
  assert.equal(watches(t).length, 1, 'not after a resync');
  t.server.socket.drop();
  t.timers.advance(1000);
  t.server.socket.open();
  t.timers.advance(45000);
  assert.equal(watches(t).length, 1, 'not after it connects again');
  assert.equal(t.app.refusedPanel.hidden, false);
  // A click on another tab opens it; a click on the refused tab asks once.
  t.app.tabs.list.children[1].click();
  assert.equal(shownAt(t, 0, 0), 'Hello');
  assert.equal(t.app.refusedPanel.hidden, true);
  assert.equal(t.grid.el.hidden, false);
  t.app.tabs.list.children[0].click();
  assert.equal(watches(t).length, 3);
  assert.deepEqual(notices(t).at(-1), ['warn', 'The tab “Budget” is too large to open on a public page.', null]);
  assert.equal(t.model.tab.id, 2, 'the tab on screen stays');
  assert.equal(t.app.refusedPanel.hidden, true);
  t.timers.advance(45000);
  assert.equal(watches(t).length, 3);
  // Nor when the tab on screen is deleted.
  t.server.deleteTab(2);
  assert.equal(watches(t).length, 3);
  assert.equal(t.app.refusedPanel.hidden, false);
  // A page whose panel shows removes it when the sheet is withdrawn.
  const u = await startApp({ server: refusing(1) });
  assert.equal(u.app.refusedPanel.hidden, false);
  u.server.socket.recv({ type: 'fatal', code: 'forbidden' });
  assert.equal(u.app.cover.hidden, false);
  assert.equal(u.app.refusedPanel.hidden, true);
});

test('an address that names a refused tab opens the first tab', async () => {
  const t = await startApp({ server: refusing(2), hash: '#/2' });
  assert.equal(t.model.tab.id, 1, 'the first tab follows the refusal at once');
  assert.equal(shownAt(t, 1, 0), 'Venue');
  assert.deepEqual(notices(t).at(-1), ['warn', 'The tab “Notes” is too large to open on a public page.', null]);
  assert.equal(t.app.refusedPanel.hidden, true);
  t.timers.advance(45000);
  assert.equal(watches(t).length, 2);
});

// resync is the frame of a connection that skipped deltas, and refusal the
// tab_refused that the host sends in place of the snapshot that follows.
const resync = (t, generation) => t.server.socket.recv({ type: 'resync', generation, seq: String(t.server.seq), date: t.server.date, tabs: t.server.tabInfo() });
const refusal = (t, generation, tab) => t.server.socket.recv({ type: 'tab_refused', generation, tab, code: 'sheet_capacity', limit: 'public_capture', max: 201326592 });

test('a tab on screen that the host then refuses leaves the screen for the first tab, or for the panel', async () => {
  // After a new connection, the tab on screen has grown past the limit.
  const t = await startApp({ server: sheet() });
  t.app.tabs.list.children[1].click();
  assert.equal(t.model.tab.id, 2);
  t.server.refusedTabs.add(2);
  t.server.socket.drop();
  t.timers.advance(1000);
  t.server.socket.open();
  assert.equal(t.model.tab.id, 1, 'the first tab takes its place');
  assert.equal(shownAt(t, 1, 0), 'Venue');
  assert.deepEqual(notices(t).at(-1), ['warn', 'The tab “Notes” is too large to open on a public page.', null]);
  assert.equal(t.app.refused.has(2), true);
  assert.equal(t.app.refusedPanel.hidden, true);
  // After a resync, the tab on screen is the first one and has grown past
  // the limit, so the panel takes its place.
  t.server.refusedTabs.add(1);
  const generation = t.net.generation + 1;
  resync(t, generation);
  refusal(t, generation, 1);
  assert.equal(t.model.tab, null);
  assert.equal(t.app.refusedPanel.hidden, false);
  assert.equal(t.grid.el.hidden, true);
  const asked = watches(t).length;
  t.timers.advance(45000);
  assert.equal(watches(t).length, asked, 'no other tab is asked for');
});

test('a tab on screen whose snapshot a refused watch cut short is asked for again at once', async () => {
  // The host is sending the first tab, one row a frame, when the viewer
  // opens a tab too large for a Public page.
  const server = refusing(2);
  server.manual.add('watch');
  const t = await startApp({ server });
  const frames = [];
  server.snapshot({ recv: (m) => frames.push(m) }, t.net.generation, 1, 1);
  for (const m of frames.splice(0, 2)) server.socket.recv(m);
  assert.equal(shownAt(t, 0, 0), 'Item');
  assert.equal(t.model.tab.loading, true);
  t.app.tabs.list.children[1].click();
  // The rest of the first tab is of an older generation than that watch.
  // The host answers the watch after it and goes on watching the first tab.
  for (const m of frames) server.socket.recv(m);
  server.manual.delete('watch');
  refusal(t, t.net.generation, 2);
  assert.deepEqual(notices(t).at(-1), ['warn', 'The tab “Notes” is too large to open on a public page.', null]);
  assert.deepEqual(watches(t).map((w) => w.tab), [1, 2, 1], 'the tab on screen is asked for again at once');
  assert.equal(t.model.tab.id, 1);
  assert.equal(t.model.tab.loading, false, 'the tab on screen is whole');
  assert.equal(t.app.awaiting, false);
  assert.equal(shownAt(t, 1, 0), 'Venue');
  assert.equal(shownAt(t, 1, 1), '1200');
  t.timers.advance(45000);
  assert.equal(watches(t).length, 3);
});

test('a tab on screen that a resync left behind is asked for again at once after a refusal', async () => {
  // A resync cuts the connection off, and the viewer opens a tab too
  // large for a Public page before the snapshot that follows it. The host
  // then sends no snapshot of the tab the page leaves.
  const t = await startApp({ server: refusing(2) });
  resync(t, t.net.generation + 1);
  assert.equal(t.model.stale, true);
  t.app.tabs.list.children[1].click();
  assert.deepEqual(notices(t).at(-1), ['warn', 'The tab “Notes” is too large to open on a public page.', null]);
  assert.deepEqual(watches(t).map((w) => w.tab), [1, 2, 1], 'the tab on screen is asked for again at once');
  assert.equal(t.model.tab.id, 1);
  assert.equal(t.model.stale, false, 'the tab on screen is current again without a wait');
  t.server.setCell(1, 1, 0, 'Hall');
  assert.equal(shownAt(t, 1, 0), 'Hall');
});

test('a tab on screen is asked for again after a refusal when another watch went out after its head', async () => {
  // The viewer opens a second tab and, before its head, a third one that
  // is too large for a Public page. The host sends the second tab, which
  // the page passes over, and goes on watching it after the refusal, so
  // it sends no change of the tab on screen.
  const server = new FakeServer({ access: 'public', tabs: [
    { id: 1, name: 'Budget', rows: 20, cols: 4, cells: { '1,0': 'Venue' } },
    { id: 2, name: 'Notes', rows: 5, cols: 3, cells: { '0,0': 'Hello' } },
    { id: 3, name: 'Large', rows: 5, cols: 3 },
  ] });
  server.refusedTabs.add(3);
  const t = await startApp({ server });
  server.paced = true;
  t.app.tabs.list.children[1].click();
  t.app.tabs.list.children[2].click();
  server.deliver();
  assert.deepEqual(notices(t).at(-1), ['warn', 'The tab “Large” is too large to open on a public page.', null]);
  assert.deepEqual(watches(t).map((w) => w.tab), [1, 2, 3, 1], 'the tab on screen is asked for again at once');
  assert.equal(t.model.tab.id, 1);
  server.setCell(1, 1, 0, 'Hall');
  assert.equal(shownAt(t, 1, 0), 'Hall', 'a change of the tab on screen reaches the page');
  // A refused watch right after the head of the tab on screen leaves the
  // host watching that tab, also the second time.
  server.paced = false;
  t.app.tabs.list.children[2].click();
  t.app.tabs.list.children[2].click();
  assert.deepEqual(watches(t).map((w) => w.tab), [1, 2, 3, 1, 3, 3]);
  server.setCell(1, 1, 0, 'Hall 2');
  assert.equal(shownAt(t, 1, 0), 'Hall 2');
});

test('a click on a refused tab clears its mark once the host sends it', async () => {
  const t = await startApp({ server: refusing(1) });
  t.server.refusedTabs.delete(1);
  t.app.tabs.list.children[0].click();
  assert.equal(t.model.tab.id, 1);
  assert.equal(shownAt(t, 1, 0), 'Venue');
  assert.equal(t.app.refused.has(1), false);
  // A page that kept the mark would ask for no tab on a new connection.
  const asked = watches(t).length;
  t.server.socket.drop();
  t.timers.advance(1000);
  t.server.socket.open();
  assert.equal(watches(t).length, asked + 1);
  assert.equal(watches(t).at(-1).tab, 1);
  assert.equal(shownAt(t, 1, 0), 'Venue');
});

test('the notice of a deleted tab on screen says that another tab shows only when one does', async () => {
  // The first tab is refused, so the panel takes the place of the deleted
  // tab: in a delta, and after a resync that skipped the deletion.
  const t = await startApp({ server: refusing(1) });
  t.app.tabs.list.children[1].click();
  t.server.deleteTab(2);
  assert.equal(t.app.refusedPanel.hidden, false);
  assert.deepEqual(notices(t).at(-1), ['warn', 'The tab “Notes” was deleted.', null]);
  const u = await startApp({ server: refusing(1) });
  u.app.tabs.list.children[1].click();
  u.server.tabs = [u.server.tab(1)];
  u.server.seq += 1;
  const generation = u.net.generation + 1;
  resync(u, generation);
  assert.deepEqual(notices(u).at(-1), ['warn', 'The tab “Notes” was deleted.', null]);
  refusal(u, generation, 1);
  assert.equal(u.app.refusedPanel.hidden, false);
  // Otherwise the first tab shows.
  const v = await startApp({ server: sheet() });
  v.app.tabs.list.children[1].click();
  v.server.deleteTab(2);
  assert.equal(v.model.tab.id, 1);
  assert.deepEqual(notices(v).at(-1), ['warn', 'The tab “Notes” was deleted. Showing another tab.', null]);
});

// shrinking is a sheet whose first tab is over the Public capture limit
// until the owner makes it smaller. Large stays over it.
const shrinking = () => {
  const server = new FakeServer({ access: 'public', tabs: [
    { id: 1, name: 'Budget', rows: 20, cols: 4, cells: { '0,0': 'Item', '1,0': 'Venue', '1,1': '1200' } },
    { id: 2, name: 'Notes', rows: 5, cols: 3, cells: { '0,0': 'Hello' } },
    { id: 3, name: 'Other', rows: 5, cols: 3, cells: { '0,0': 'More' } },
    { id: 4, name: 'Large', rows: 5, cols: 3 },
  ] });
  server.refusedTabs.add(1);
  server.refusedTabs.add(4);
  return server;
};

// sentAfterResync opens Notes on a page whose first tab was refused. The
// owner then makes the first tab smaller and deletes Notes, and the
// connection gets a resync over the deletion. The tab the host watched is
// gone, so its snapshot is of the first tab, which the page did not ask
// for again. It returns the frames of that snapshot, `per` rows a frame,
// for the test to deliver.
async function sentAfterResync(server, per) {
  const t = await startApp({ server });
  assert.equal(t.app.refusedPanel.hidden, false);
  t.app.tabs.list.children[1].click();
  assert.equal(shownAt(t, 0, 0), 'Hello');
  server.refusedTabs.delete(1);
  server.tabs = server.tabs.filter((tab) => tab.id !== 2);
  server.seq += 1;
  const generation = t.net.generation + 1;
  resync(t, generation);
  assert.equal(t.model.tab, null);
  server.watching.set(server.socket, 1);
  const frames = [];
  server.snapshot({ recv: (m) => frames.push(m) }, generation, 1, per);
  return { t, frames };
}

// asksOnNewConnection drops the connection of a page that shows the first
// tab, and checks that the next connection asks for that tab and that a
// later change of it shows.
function asksOnNewConnection(t) {
  const asked = watches(t).length;
  t.server.socket.drop();
  t.timers.advance(1000);
  t.server.socket.open();
  assert.deepEqual(watches(t).slice(asked).map((w) => w.tab), [1], 'a new connection asks for the tab on screen');
  assert.equal(t.model.stale, false, 'the tab on screen is current again');
  t.server.setCell(1, 1, 0, 'Hall');
  assert.equal(shownAt(t, 1, 0), 'Hall', 'a later change of the tab on screen reaches the page');
  t.timers.advance(45000);
  assert.equal(watches(t).length, asked + 1, 'the tab is asked for once');
}

test('a refused first tab that the host sends after a resync is asked for on a new connection', async () => {
  const server = shrinking();
  const { t, frames } = await sentAfterResync(server);
  for (const m of frames) server.socket.recv(m);
  assert.equal(t.model.tab.id, 1);
  assert.equal(shownAt(t, 1, 0), 'Venue');
  assert.equal(t.app.refusedPanel.hidden, true);
  asksOnNewConnection(t);
});

test('a refused first tab that answers a watch of a deleted tab is asked for on a new connection', async () => {
  // The panel shows and the viewer opens Notes. The owner makes the first
  // tab smaller and deletes Notes before the host takes the watch, so the
  // host answers it with the first tab.
  const server = refusing(1);
  const t = await startApp({ server });
  assert.equal(t.app.refusedPanel.hidden, false);
  server.manual.add('watch');
  t.app.tabs.list.children[1].click();
  server.manual.delete('watch');
  server.refusedTabs.delete(1);
  server.deleteTab(2);
  assert.equal(t.model.tab, null);
  const watch = watches(t).at(-1);
  assert.equal(watch.tab, 2);
  server.watching.set(server.socket, 1);
  server.snapshot(server.socket, watch.generation, watch.tab);
  assert.equal(t.model.tab.id, 1);
  assert.equal(shownAt(t, 1, 0), 'Venue');
  assert.equal(t.app.refusedPanel.hidden, true);
  asksOnNewConnection(t);
});

test('a refused first tab that the host sent is asked for again when a later refusal leaves it stale', async () => {
  // The viewer opens Other and, before its head, Large. The refusal of
  // Large does not follow the head of the tab on screen.
  const server = shrinking();
  const { t, frames } = await sentAfterResync(server);
  for (const m of frames) server.socket.recv(m);
  assert.equal(t.model.tab.id, 1);
  server.paced = true;
  t.app.tabs.list.children[1].click();
  t.app.tabs.list.children[2].click();
  server.deliver();
  server.paced = false;
  assert.deepEqual(watches(t).map((w) => w.tab), [1, 2, 3, 4, 1], 'the tab on screen is asked for again at once');
  assert.deepEqual(notices(t).at(-1), ['warn', 'The tab “Large” is too large to open on a public page.', null]);
  assert.equal(t.model.tab.id, 1);
  assert.equal(t.model.stale, false, 'the tab on screen is current again');
  server.setCell(1, 1, 0, 'Hall');
  assert.equal(shownAt(t, 1, 0), 'Hall', 'a later change of the tab on screen reaches the page');
});

test('a refused first tab that the host sent is asked for again when a later refusal cuts its snapshot short', async () => {
  // The head and the first rows of the first tab are in when the viewer
  // opens Large. The rest of the snapshot is of an older generation than
  // that watch, and the host answers the watch after it.
  const server = shrinking();
  const { t, frames } = await sentAfterResync(server, 1);
  for (const m of frames.splice(0, 2)) server.socket.recv(m);
  assert.equal(shownAt(t, 0, 0), 'Item');
  assert.equal(t.model.tab.loading, true);
  server.manual.add('watch');
  t.app.tabs.list.children[2].click();
  for (const m of frames) server.socket.recv(m);
  server.manual.delete('watch');
  refusal(t, t.net.generation, 4);
  assert.deepEqual(watches(t).map((w) => w.tab), [1, 2, 4, 1], 'the tab on screen is asked for again at once');
  assert.equal(t.model.tab.id, 1);
  assert.equal(t.model.tab.loading, false, 'the tab on screen is whole');
  assert.equal(shownAt(t, 1, 0), 'Venue', 'a row that only the new snapshot brings shows');
  server.setCell(1, 1, 0, 'Hall');
  assert.equal(shownAt(t, 1, 0), 'Hall', 'a later change of the tab on screen reaches the page');
});

test('a page whose panel shows opens the tab it wants once the tab list changes', async () => {
  // In a delta: the refused first tab is deleted.
  const t = await startApp({ server: refusing(1) });
  assert.equal(t.app.refusedPanel.hidden, false);
  t.server.deleteTab(1);
  assert.deepEqual(watches(t).map((w) => w.tab), [1, 2], 'the tab it now wants is asked for at once');
  assert.equal(t.model.tab.id, 2);
  assert.equal(shownAt(t, 0, 0), 'Hello');
  assert.equal(t.app.refusedPanel.hidden, true);
  assert.equal(t.grid.el.hidden, false);
  // In a resync whose list has another tab in front of the refused one.
  const u = await startApp({ server: refusing(1) });
  assert.equal(u.app.refusedPanel.hidden, false);
  u.server.tabs = [u.server.tab(2), u.server.tab(1)];
  u.server.seq += 1;
  resync(u, u.net.generation + 1);
  assert.deepEqual(watches(u).map((w) => w.tab), [1, 2], 'the tab it now wants is asked for at once');
  assert.equal(u.model.tab.id, 2);
  assert.equal(shownAt(u, 0, 0), 'Hello');
  assert.equal(u.app.refusedPanel.hidden, true);
  assert.equal(u.grid.el.hidden, false);
  // A list that still puts the refused tab first keeps the panel.
  const v = await startApp({ server: refusing(1) });
  v.server.renameTab(2, 'Other notes');
  v.server.seq += 1;
  resync(v, v.net.generation + 1);
  assert.deepEqual(watches(v).map((w) => w.tab), [1]);
  assert.equal(v.app.refusedPanel.hidden, false);
  // A page that waits for the head of the tab it wants asks for nothing
  // more when the list changes.
  const server = sheet();
  server.manual.add('watch');
  const w = await startApp({ server });
  assert.equal(w.model.tab, null);
  server.renameTab(2, 'Other notes');
  resync(w, w.net.generation + 1);
  assert.deepEqual(watches(w).map((x) => x.tab), [1]);
});

test('a Public page says that the host may be busy while a tab waits and when a download fails', async () => {
  const t = await startApp({ server: sheet() });
  t.server.socket.recv({ type: 'status', calculating: true });
  assert.equal(t.app.banners.textContent, 'The host is busy or the sheet is calculating. The tab shows when it is ready.');
  t.server.socket.recv({ type: 'status', calculating: false });
  assert.equal(t.app.banners.textContent, '');
  t.app.downloadCSV();
  assert.equal(notices(t).at(-1)[1], 'Downloading “Budget.csv”: a CSV file of this tab, one field per cell, up to the last filled cell. The download may fail when the host is busy or the tab is too large for a public page.');
});

test('before the first welcome the page says it is connecting, then that it cannot reach the sheet', async () => {
  const t = await startApp({ server: sheet(), open: false });
  assert.equal(t.app.status.el.lastChild.textContent, 'Connecting…');
  assert.equal(t.app.banners.children.length, 0);
  t.server.socket.drop();
  assert.match(t.app.banners.textContent, /Could not reach the sheet\. Trying again…/);
  t.timers.advance(1000);
  t.server.socket.open();
  assert.equal(t.app.banners.children.length, 0);
  assert.equal(shownAt(t, 1, 0), 'Venue');
});

test('a browser that kept a name from a Private route loads the sheet read-only once the route is Public', async () => {
  // A person gives a name on a route without a verified identity, and
  // the browser keeps it for this origin.
  const server = new FakeServer({ me: null, tabs: [{ id: 1, name: 'Budget', rows: 20, cols: 4, cells: { '1,0': 'Venue' } }] });
  const first = await startApp({ server });
  const dialog = first.doc.querySelector('.dialog');
  dialog.querySelector('input').value = 'Dana';
  find(dialog, 'Continue').click();
  assert.equal(server.socket.open().name, 'Dana');
  assert.deepEqual(first.net.me, { label: 'Dana', verified: false });
  const storage = globalThis.localStorage;
  assert.equal(storage.getItem('flats-sheet-name'), 'Dana');
  // The operator makes the same address Public, and the page is loaded
  // again there with what the browser kept.
  server.access = 'public';
  const t = await startApp({ server, storage });
  assert.deepEqual(t.server.socket.sent[0], { type: 'hello', version: 1, pending: 0, name: 'Dana' }, 'the kept name goes with the first hello');
  assert.equal(t.net.stopped, null);
  assert.equal(t.net.access, 'public');
  assert.equal(shownAt(t, 1, 0), 'Venue');
  assert.equal(t.app.badge.textContent, 'Public · read-only');
  assert.equal(t.app.cover.hidden, true);
  assert.equal(t.doc.querySelector('.dialog'), null, 'no name is asked for');
  assert.equal(t.net.me, null, 'the reader has no name');
  assert.equal(t.net.session, null);
  assert.equal(t.app.facesEl.children.length, 0);
  type(t, 'x');
  assert.equal(t.editor.open, false);
  assert.match(notices(t).at(-1)[1], /This sheet is Public here: it can be read, copied and downloaded, not edited\./);
  assert.deepEqual(t.server.socket.sent.map((m) => m.type), ['hello', 'watch'], 'no action, presence or rebase leaves the page');
  assert.equal(storage.getItem('flats-sheet-name'), 'Dana', 'the name is kept for a Private route');
});

test('the scripted server ends a Public hello that names a session, a watermark or pending actions, as the host does', () => {
  const server = sheet();
  const answer = (hello) => {
    const ws = server.connect();
    const got = [];
    ws.onmessage = (ev) => got.push(JSON.parse(ev.data));
    ws.send(JSON.stringify(hello));
    return [got.map((m) => m.code ?? m.type), ws.closed];
  };
  assert.deepEqual(answer({ type: 'hello', version: 1, pending: 0, name: 'Ann' }), [['welcome'], false], 'a name is not read');
  assert.deepEqual(answer({ type: 'hello', version: 1, pending: 0, name: 'Ann', session: '' }), [['welcome'], false], 'an empty session names none');
  assert.deepEqual(answer({ type: 'hello', version: 1, pending: 0, name: 'Ann', session: 'tok1' }), [['forbidden'], true]);
  assert.deepEqual(answer({ type: 'hello', version: 1, pending: 1, name: 'Ann' }), [['forbidden'], true]);
  assert.deepEqual(answer({ type: 'hello', version: 1, pending: 0, watermark: '10', tab: 1 }), [['forbidden'], true]);
});
