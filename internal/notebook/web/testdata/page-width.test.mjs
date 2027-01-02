// The width of a page, and the last table that fills the window.
'use strict';

import test from 'node:test';
import assert from 'node:assert/strict';
import { open, row } from './rows.mjs';
import { block, page, para, pid, bid } from './page.mjs';
import { installDOM, resized } from './dom.mjs';
import { fill } from '../fill.js';

const narrow = (a) => a.app.article.classList.contains('narrow');
const pageButton = (a) => a.button('Page', a.app.main);
const item = (a) => { pageButton(a).click(); return document.querySelectorAll('[role=menuitemcheckbox]').find((x) => x.textContent === 'Full width'); };
// sets is the change of someone else that sets the width.
const sets = (a, on, ver) => a.delta([], { tree: [page('a', { title: 'Home', position: 'A', ver, narrow: on })] });

test('Full width in the page menu is on until someone turns it off, for everyone, and shows at once', async (t) => {
  const a = await open(t);
  assert.equal(narrow(a), false);
  const off = item(a);
  assert.equal(off.getAttribute('aria-checked'), 'true');
  assert.ok(off.querySelector('svg'), 'with a tick');
  off.click();
  assert.deepEqual(a.ops(), [{ op: 'set_page_layout', page: { id: pid('a'), inc: '5' }, narrow: true }]);
  assert.equal(narrow(a), true, 'before the host answers');
  sets(a, true, '20');
  a.ack();
  const on = item(a);
  assert.equal(on.getAttribute('aria-checked'), 'false');
  assert.equal(on.querySelector('svg'), null);
  on.click();
  assert.equal(a.ops().at(-1).narrow, false);
  assert.equal(narrow(a), false);
  assert.ok(!('narrow' in a.app.view().get(pid('a'))), 'the page has the field only if it is narrow');
});

test('a width that the host refuses goes back, and the page says so', async (t) => {
  const a = await open(t);
  item(a).click();
  assert.equal(narrow(a), true);
  a.ack('refused');
  assert.equal(narrow(a), false);
  assert.match(document.querySelector('.toast-text').textContent, /^The width of the page was not changed\./);
});

test('everyone sees the width, and only a writer changes it', async (t) => {
  for (const more of [{}, { access: 'public' }, { readOnly: 'disk_quota' }]) {
    const a = await open(t, more);
    sets(a, true, '20');
    assert.equal(narrow(a), true);
    assert.equal(!!pageButton(a), !Object.keys(more).length);
    sets(a, false, '21');
    assert.equal(narrow(a), false);
  }
});

test('another page has its own width', async (t) => {
  const a = await open(t);
  sets(a, true, '20');
  location.hash = `#/${pid('b')}`;
  assert.equal(narrow(a), false);
});

// size gives the parts of a page real places: the window is high px high, above
// px stand above the box of the last table, and foot px below it.
function size(a, { high = 846, above = 240, foot = 60, rows = 5000 }) {
  const { scroll, article } = a.app;
  scroll.clientHeight = high;
  scroll.scrollTop ??= 0;
  const box = () => {
    const wrap = a.db().querySelector('.tablewrap');
    const free = parseFloat(a.app.pageEl.lastChild.style['--free']);
    return wrap ? Math.min(rows, free || high * 0.7) : 0;
  };
  article.style.paddingBottom = '120px';
  const rect = (top, height) => ({ top, height: height(), bottom: top + height() });
  scroll.getBoundingClientRect = () => rect(54, () => high);
  const put = () => {
    const wrap = a.db().querySelector('.tablewrap');
    if (wrap) wrap.getBoundingClientRect = () => rect(54 + above - (scroll.scrollTop), box);
  };
  article.getBoundingClientRect = () => rect(54 - (scroll.scrollTop), () => above + box() + foot + 120);
  put();
  resized(scroll);
  return { box, put };
}
const filled = (a) => a.app.article.classList.contains('filled');

test('the last table takes what the window leaves free', async (t) => {
  const a = await open(t);
  const s = size(a, {});
  assert.equal(s.box(), 846 - 240 - 60 - 24);
  assert.equal(filled(a), true);
  a.app.scroll.scrollTop = 100; // how far the page is scrolled does not matter
  resized(a.app.article);
  assert.equal(s.box(), 522);
  a.app.scroll.scrollTop = 0;
  size(a, { high: 1000 });
  assert.equal(s.box(), 1000 - 240 - 60 - 24, 'a higher window');
  const more = size(a, { high: 1000, foot: 160 });
  assert.equal(more.box(), 1000 - 240 - 160 - 24, 'a longer foot');
  const least = size(a, { high: 240 + 60 + 24 + 320 });
  assert.equal(least.box(), 320);
  assert.equal(filled(a), true);
  const less = size(a, { high: 240 + 60 + 24 + 319 });
  assert.equal(filled(a), false, 'less than 320 px');
  assert.equal(less.box(), 643 * 0.7);
});

test('only a table that is the last block of the page fills the window', async (t) => {
  const a = await open(t);
  size(a, {});
  assert.equal(filled(a), true);
  const db = a.app.pageEl.lastChild;
  a.delta([block('last', 'a', para('below'), { position: 'D' })]);
  assert.equal(filled(a), false, 'a text below it');
  assert.equal(db.style['--free'], undefined);
  a.gone(bid('last'));
  assert.equal(filled(a), true, 'the text is gone');
  assert.ok(db.style['--free']);
  a.tab('Board').click();
  resized(a.app.article);
  assert.equal(filled(a), false, 'a board');
  assert.equal(db.style['--free'], undefined);
  const b = await open(t, { inToggle: true });
  b.fold().click();
  size(b, {});
  assert.equal(filled(b), false, 'a table inside another block');
});

test('a table draws the rows that fit once its box has another height', async (t) => {
  const rows = Array.from({ length: 60 }, (_, i) => `r_${String.fromCharCode(97 + (i % 26))}${String.fromCharCode(97 + Math.floor(i / 26))}${'q'.repeat(23)}a`);
  const a = await open(t, { rows: rows.map((id, i) => row(id, { title: `Row ${i}` }, { position: `V${String(i).padStart(3, '0')}` })) });
  const drawn = () => a.db().querySelectorAll('tr[data-row]').length;
  const wrap = a.db().querySelector('.tablewrap');
  wrap.clientHeight = 360;
  resized(a.app.article);
  const before = drawn();
  assert.ok(before < 30, String(before));
  wrap.clientHeight = 1080;
  resized(a.app.scroll);
  assert.ok(drawn() >= before + 20, `${before} and then ${drawn()}`);
});

test('fill leaves a page without blocks alone', () => {
  installDOM();
  const article = document.createElement('article');
  assert.equal(fill({ scroll: document.body, article, last: null, before: null }), null);
  assert.equal(article.classList.contains('filled'), false);
});
