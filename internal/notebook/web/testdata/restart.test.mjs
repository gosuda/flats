'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { startApp, FakeSocket, page, block, para, run, bid, caretAt } from './page.mjs';
import { fire } from './dom.mjs';

const content = { pages: [page('a')], blocks: [block('x', 'a', para('original'))] };
const welcome = (session = 'tok') => ({ type: 'welcome', access: 'private', session, session_id: session + '-editor' });

function type(app, timers) {
  fire(caretAt(app, 'x', 0), 'beforeinput', { inputType: 'insertText', data: 'unsaved ', getTargetRanges: () => [] });
  timers.advance(200);
}

function close(socket) {
  socket().onclose({ code: 1001, reason: '', wasClean: true });
}

test('an ordinary host close reconnects and resends a pending action exactly once', async () => {
  const { app, socket, timers } = await startApp(content);
  type(app, timers);
  const original = socket().frames('action')[0];
  close(socket);
  assert.equal(app.net.stopped, null);
  assert.equal(app.statusEl.textContent, 'Disconnected · 1 unsaved edit');
  timers.advance(999);
  assert.equal(FakeSocket.all.length, 1);
  timers.advance(1);
  assert.equal(FakeSocket.all.length, 2);
  const hello = socket().open();
  assert.equal(hello.session, 'tok');
  assert.deepEqual(hello.pending, { count: 1, first_n: original.n });
  socket().recv(welcome());
  app.net.flush();
  timers.advance(30000);
  assert.deepEqual(socket().frames('action'), [original]);
  socket().recv({ type: 'ack', n: original.n, seq: '11' });
  timers.advance(30000);
  assert.deepEqual(socket().frames('action'), [original]);
  assert.equal(app.store.pending.size, 0);
  assert.equal(app.statusEl.textContent, 'Saved');
});

test('a new session after a host close continues when all edits were confirmed', async () => {
  const { app, socket, timers } = await startApp(content);
  type(app, timers);
  socket().recv({ type: 'ack', n: '1', seq: '11' });
  close(socket);
  assert.equal(app.statusEl.textContent, 'Disconnected');
  timers.advance(1000);
  socket().open();
  socket().recv(welcome('new-token'));
  assert.equal(app.net.stopped, null);
  assert.equal(app.net.sessionId, 'new-token-editor');
  assert.equal(app.statusEl.textContent, 'Saved');
  type(app, timers);
  assert.equal(socket().frames('action')[0].n, '1');
});

test('an unknown session without pending edits reconnects without the expired token', async () => {
  const { app, socket, timers } = await startApp(content);
  type(app, timers);
  socket().recv({ type: 'ack', n: '1', seq: '11' });
  close(socket);
  timers.advance(1000);
  assert.equal(socket().open().session, 'tok');
  const expired = socket();
  expired.recv({ type: 'fatal', code: 'session_expired' });
  expired.drop();
  assert.equal(app.net.stopped, null);
  assert.equal(app.statusEl.textContent, 'Disconnected');
  assert.equal(app.banners.querySelector('textarea'), null);
  timers.advance(2000);
  assert.equal(FakeSocket.all.length, 3);
  const hello = socket().open();
  assert.equal(hello.session, undefined);
  assert.deepEqual(hello.pending, { count: 0 });
  socket().recv(welcome('new-token'));
  assert.equal(app.statusEl.textContent, 'Saved');
  type(app, timers);
  assert.equal(socket().frames('action')[0].n, '1');
});

for (const response of ['new session', 'session_expired']) {
  test(`${response} after a host close stops pending edits with a copy-out notice`, async () => {
    const { app, socket, timers } = await startApp(content);
    type(app, timers);
    const pending = socket().frames('action')[0];
    close(socket);
    timers.advance(1000);
    socket().open();
    socket().recv(response === 'new session' ? welcome('new-token') : { type: 'fatal', code: 'session_expired' });
    timers.advance(120000);
    assert.equal(FakeSocket.all.length, 2);
    assert.equal(app.net.stopped.code, 'session_expired');
    assert.equal(app.statusEl.textContent, 'Editing stopped');
    assert.equal(app.banners.querySelector('textarea').textContent, 'unsaved original');
    assert.match(app.banners.textContent, /server no longer knows this tab/);
    assert.deepEqual(app.store.pending.actions.map((a) => a.n), [pending.n]);
    assert.deepEqual(socket().frames('action'), []);
    assert.equal(app.historyBtn.hidden, true);
  });
}

const readOnly = { type: 'welcome', access: 'private', read_only: 'disk_quota' };

function assertReadOnly(app) {
  assert.equal(app.titleEl.textContent, 'Page a');
  assert.equal(app.titleEl.getAttribute('contenteditable'), null);
  assert.equal(app.editableOf(bid('x')).textContent, 'original');
  assert.equal(app.editableOf(bid('x')).getAttribute('contenteditable'), null);
  assert.equal(app.newPageBtn.hidden, true);
  assert.match(app.banners.textContent, /over its disk quota.*can read it, but not edit it.*reload/);
}

test('a notebook over its quota opens read-only and becomes editable when it gets a session', async () => {
  const { app, socket, timers } = await startApp({ ...content, readOnly: 'disk_quota' });
  assertReadOnly(app);
  assert.equal(app.statusEl.textContent, 'Read only');
  assert.equal(app.historyBtn.hidden, false);
  assert.equal(app.historyBtn.classList.contains('priv-only'), false, 'the style sheet hides priv-only outside editing');
  const announced = document.querySelector('#announce');
  assert.match(announced.textContent, /^Read only\. This notebook is over its disk quota/);
  announced.textContent = '';
  socket().recv({ type: 'presence', editors: [] });
  assert.equal(announced.textContent, '', 'a later render does not announce it again');
  assert.equal(app.banners.querySelector('[role=status]'), null, 'a banner that renders again is no live region');
  close(socket);
  assertReadOnly(app);
  assert.equal(app.statusEl.textContent, 'Disconnected');
  timers.advance(1000);
  const hello = socket().open();
  assert.equal(hello.session, undefined);
  assert.deepEqual(hello.pending, { count: 0 });
  socket().recv(welcome());
  assert.equal(announced.textContent, '');
  assert.equal(app.banners.textContent, '');
  assert.equal(app.newPageBtn.hidden, false);
  type(app, timers);
  assert.equal(socket().frames('action')[0].n, '1');
});

test('edits typed between a hello and the welcome of a new session keep their numbers', async () => {
  const { app, socket, timers } = await startApp(content);
  close(socket);
  timers.advance(1000);
  socket().open();
  socket().recv({ type: 'fatal', code: 'session_expired' });
  timers.advance(2000);
  assert.deepEqual(socket().open().pending, { count: 0 });
  type(app, timers);
  socket().recv(welcome('new-token'));
  assert.equal(app.net.stopped, null);
  app.closeRun();
  type(app, timers);
  socket().recv({ type: 'ack', n: '1', seq: '11' });
  assert.deepEqual(socket().frames('action').map((a) => a.n), ['1', '2']);
});

test('an edit typed before a read-only welcome comes back, and the next session counts from 1', async () => {
  const { app, socket, timers } = await startApp(content);
  close(socket);
  timers.advance(1000);
  socket().open();
  socket().recv({ type: 'fatal', code: 'session_expired' });
  timers.advance(2000);
  assert.deepEqual(socket().open().pending, { count: 0 });
  type(app, timers);
  assert.equal(app.store.pending.size, 1);
  socket().recv(readOnly);
  assert.equal(socket().frames('action')[0].n, '1');
  socket().recv({ type: 'reject', n: '1', code: 'notebook_capacity', retry: false, detail: { reason: 'disk_quota', message: '' } });
  assert.equal(app.net.stopped, null);
  assert.equal(app.store.pending.size, 0);
  assert.match(app.banners.querySelector('[data-notice]').textContent, /was refused.*unsaved original/);
  assertReadOnly(app);
  close(socket);
  timers.advance(1000);
  socket().open();
  socket().recv(welcome('new-token'));
  type(app, timers);
  assert.equal(socket().frames('action')[0].n, '1');
});

// reconnectWithoutSession stops at the hello of a tab whose old session has
// expired. The welcome is left to the caller.
function reconnectWithoutSession(socket, timers) {
  close(socket);
  timers.advance(1000);
  socket().open();
  socket().recv({ type: 'fatal', code: 'session_expired' });
  timers.advance(2000);
  socket().open();
}

function compose(app, text, field, during) {
  const el = app.editableOf(bid('x'), field);
  fire(el, 'compositionstart');
  el.textContent = text;
  during();
  assert.equal(el.textContent, text, 'the composing text stays in place');
  fire(el, 'compositionend', { data: text });
}

for (const [name, end] of [
  ['a read-only welcome', (socket) => socket().recv(readOnly)],
  ['a stop', (socket) => socket().recv({ type: 'fatal', code: 'deleted' })],
]) {
  test(`text composed across ${name} stays copyable`, async () => {
    const { app, socket, timers } = await startApp(content);
    reconnectWithoutSession(socket, timers);
    compose(app, 'original 한글', 'text', () => end(socket));
    timers.advance(200);
    const notice = app.banners.querySelector('[data-notice]');
    assert.match(notice.textContent, /was not saved.*original 한글/);
    assert.doesNotMatch(notice.textContent, /Keep my text/);
    assert.equal(app.editableOf(bid('x')).textContent, 'original');
    assert.equal(app.store.pending.size, 0);
    assert.deepEqual(socket().frames('action'), []);
  });
}

test('a composition that changed nothing leaves no notice on a read-only page', async () => {
  const { app, socket, timers } = await startApp(content);
  reconnectWithoutSession(socket, timers);
  compose(app, 'original', 'text', () => socket().recv(readOnly));
  assert.equal(app.banners.querySelector('[data-notice]'), null);
});

const image = { kind: 'image', asset: 'a'.repeat(64), alt: 'Photo', caption: [run('old')] };
for (const [field, original] of [['text', para('original')], ['caption', image]]) {
  test(`Keep my text saves a composed ${field} once the page is editable again`, async () => {
    const { app, socket, timers } = await startApp({ pages: [page('a')], blocks: [block('x', 'a', original), block('y', 'a', para('last'))] });
    reconnectWithoutSession(socket, timers);
    compose(app, '한글', field, () => socket().recv(readOnly));
    close(socket);
    timers.advance(1000);
    socket().open();
    socket().recv(welcome('new-token'));
    app.banners.querySelectorAll('button').find((b) => b.textContent === 'Keep my text').click();
    const [action] = socket().frames('action');
    assert.equal(action.n, '1');
    assert.equal(action.ops.length, 1);
    assert.equal(action.ops[0].op, 'create_block');
    assert.deepEqual(action.ops[0].content, para('한글'));
    assert.equal(action.ops[0].place.after.id, bid('x'));
    assert.equal(app.editableOf(action.ops[0].proposed_id).textContent, '한글');
  });
}

const refuse = (socket, n, reason) => socket().recv({ type: 'reject', n, code: 'unavailable', retry: true, detail: { reason, message: '' } });

test('an edit without room in the disk quota says that it is not saved until the host takes it', async () => {
  const { app, socket, timers } = await startApp(content);
  const announced = document.querySelector('#announce');
  type(app, timers);
  const [first] = socket().frames('action');
  announced.textContent = '';
  refuse(socket, '1', 'receipt_headroom');
  assert.equal(app.statusEl.textContent, 'Saving…', 'one refusal may be a short overrun');
  assert.equal(app.banners.textContent, '');
  timers.advance(1000);
  refuse(socket, '1', 'receipt_headroom');
  assert.equal(app.statusEl.textContent, 'Not saved');
  assert.match(app.banners.textContent, /no room left in its disk quota\. Raise the quota or free space\. This page keeps 1 unsaved edit and tries again/);
  assert.match(announced.textContent, /^Not saved\. This notebook has no room left/);
  announced.textContent = '';
  const unsent = app.banners.querySelector('textarea.unsent');
  timers.advance(2000);
  refuse(socket, '1', 'receipt_headroom');
  socket().recv({ type: 'presence', editors: [] });
  assert.equal(app.banners.querySelector('textarea.unsent'), unsent, 'a selection in the unsaved text survives');

  app.closeRun();
  type(app, timers);
  timers.advance(4000);
  refuse(socket, '1', 'receipt_headroom');
  assert.equal(announced.textContent, '', 'a later refusal does not announce it again');
  assert.match(app.banners.textContent, /2 unsaved edits/);
  assert.equal(app.banners.querySelector('textarea.unsent').textContent, 'unsaved original\n\nunsaved unsaved original');
  assert.deepEqual(app.banners.querySelectorAll('button').map((b) => b.textContent), [' Copy unsaved text', ' Download']);
  assert.equal(app.editableOf(bid('x')).textContent, 'unsaved unsaved original', 'the edits stay on screen');
  assert.equal(app.editableOf(bid('x')).getAttribute('contenteditable'), 'true');

  timers.advance(8000);
  assert.deepEqual(socket().frames('action'), [first, first, first, first, first], 'the same edit is sent again');
  socket().recv({ type: 'ack', n: '1', seq: '11' });
  assert.equal(app.statusEl.textContent, 'Saving…', 'the next edit has not been refused');
  assert.equal(app.banners.textContent, '');
  socket().recv({ type: 'ack', n: '2', seq: '12' });
  assert.equal(app.statusEl.textContent, 'Saved');
});

test('the unsaved state survives a reconnect of the same session', async () => {
  const { app, socket, timers } = await startApp(content);
  type(app, timers);
  refuse(socket, '1', 'receipt_headroom');
  timers.advance(1000);
  refuse(socket, '1', 'receipt_headroom');
  close(socket);
  assert.equal(app.statusEl.textContent, 'Disconnected · 1 unsaved edit');
  assert.match(app.banners.textContent, /^Reconnecting/);
  timers.advance(1000);
  assert.deepEqual(socket().open().pending, { count: 1, first_n: '1' });
  socket().recv(welcome());
  assert.equal(app.statusEl.textContent, 'Not saved');
  socket().recv({ type: 'ack', n: '1', seq: '11' });
  assert.equal(app.statusEl.textContent, 'Saved');
});

test('only two refusals in a row for lack of room say that the edit is not saved', async () => {
  const { app, socket, timers } = await startApp(content);
  type(app, timers);
  for (const [reason, status] of [
    ['measurement', 'Saving…'], ['storage', 'Saving…'], ['receipt_headroom', 'Saving…'],
    ['outbox_backpressure', 'Saving…'], ['receipt_headroom', 'Saving…'], ['receipt_headroom', 'Not saved'],
    ['measurement', 'Saving…'], ['receipt_headroom', 'Saving…'],
  ]) {
    refuse(socket, '1', reason);
    assert.equal(app.statusEl.textContent, status, reason);
    assert.equal(app.banners.textContent === '', status === 'Saving…', reason);
    timers.advance(30000);
  }
  refuse(socket, '1', 'receipt_headroom');
  assert.equal(app.statusEl.textContent, 'Not saved');
  app.closeRun();
  type(app, timers);
  socket().recv({ type: 'reject', n: '1', code: 'invalid', retry: false, detail: { reason: 'content', message: '' } });
  assert.equal(app.statusEl.textContent, 'Saving…', 'the next edit has not been refused');
});

for (const code of ['deleted', 'renamed']) {
  test(`a ${code} notebook still stops the tab without reconnecting`, async () => {
    const { app, socket, timers } = await startApp(content);
    socket().recv({ type: 'fatal', code });
    timers.advance(120000);
    assert.equal(FakeSocket.all.length, 1);
    assert.equal(app.statusEl.textContent, 'Editing stopped');
    assert.match(app.banners.textContent, new RegExp(code));
  });
}

for (const [reason, text] of [
  ['session_expired', /server no longer knows this tab/],
  ['receipt_expired', /no longer has the receipt of an earlier edit/],
  ['action_conflict', /conflicts with what the server recorded/],
]) {
  test(`an edit refused as ${reason} stops the connected tab and says why`, async () => {
    const { app, socket, timers } = await startApp(content);
    type(app, timers);
    socket().recv({ type: 'reject', n: '1', code: 'conflict', retry: false, detail: { reason, message: '' } });
    timers.advance(120000);
    assert.equal(FakeSocket.all.length, 1);
    assert.equal(app.statusEl.textContent, 'Editing stopped');
    assert.match(app.banners.textContent, text);
    assert.equal(app.banners.querySelector('textarea').textContent, 'unsaved original');
  });
}
