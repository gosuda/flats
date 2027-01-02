// What the tests of filters share: conditions by the keys of rows.mjs, and
// what a person sees and presses in the bar of a view and in its forms.
'use strict';

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { view, keyOf, O, P } from './rows.mjs';
import { fire } from './dom.mjs';

export const each = async (t, cases, run) => { for (const c of cases) await t.test(c[0], (t) => run(t, ...c.slice(1))); };
export const on = (k, op, value) => ({ property: P[k], op, ...(value === undefined ? {} : { value }) });
export const any = (...parts) => ({ any: parts });
export const all = (...conds) => ({ all: conds });
export const TODO = on('select', 'is', O.todo), HIGH = on('number', '>', '2'), DUE = on('date', 'after', '2026-01-02');
export const filtered = (...filter) => ({ items: [view('table', { filter })] });
export const sorted = (...sort) => ({ items: [view('table', { sort: sort.map(([k, direction]) => ({ property: P[k], direction })) })] });

// repairs are the cases of filter_repairs.json: what is left of a filter when a
// property or an option is gone.
const names = { Name: P.title, Score: P.number, Status: P.select, Tags: P.multi, A: O.todo, B: O.doing, X: O.red, Y: O.blue };
const named = (f) => {
  if (f.any || f.all) return Object.fromEntries(Object.entries(f).map(([kind, list]) => [kind, list.map(named)]));
  const optional = ['Status', 'Tags'].includes(f.property) && 'value' in f;
  return { ...f, property: names[f.property], ...(optional ? { value: Array.isArray(f.value) ? f.value.map((o) => names[o]) : names[f.value] } : {}) };
};
export const repairs = JSON.parse(readFileSync(new URL('../../testdata/filter_repairs.json', import.meta.url)))
  .map(({ name, filter, gone, want }) => ({ name, filter: filter.map(named), gone: names[gone], want: want.map(named) }));

export const writes = (a) => a.ops().filter((o) => o.op === 'set_view').map((o) => o.definition);
export const plain = (value) => (Array.isArray(value) ? value.map(plain) : value?.id ?? value);
const entryOf = (f) => (f.any ? any(...f.any.map(entryOf)) : f.all ? all(...f.all.map(entryOf)) : on(keyOf(P, f.property.id), f.op, plain(f.value)));
export const filterOf = (def) => def.filter.map(entryOf);
export const sortOf = (def) => def.sort.map((s) => `${keyOf(P, s.property.id)} ${s.direction}`);
export const unwritten = (a) => assert.deepEqual(a.ops(), []);
// share saves what the person changed for everyone.
export const share = (a) => a.button('Save for everyone', a.db()).click();
// written is the filter of the one write that the test made.
export const written = (a) => { assert.equal(a.ops().length, 1, 'one write'); return filterOf(writes(a)[0]); };
// saved is that filter after the person has saved it for everyone. The change
// before that wrote nothing.
export const saved = (a) => { unwritten(a); share(a); return written(a); };
// ownLine is what the line about the person's own filter and sort says.
export const ownLine = (a) => a.db().querySelector('.db-own').firstChild.textContent;
export const undoIn = (a, text) => document.querySelectorAll('.toast').find((x) => x.querySelector('.toast-text').textContent === text).querySelector('button').click();

export const chips = (a) => a.db().querySelector('.chips').children.filter((c) => !c.classList.contains('chip-fold')).map((c) => (c.classList.contains('pair') ? c.firstChild : c).textContent);
export const chip = (a, label) => a.db().querySelectorAll('.chip-edit').find((b) => b.textContent === label);
export const cross = (a, label) => a.button(`Remove filter ${label}`, a.db());
export const inBar = (a, label) => a.button(label, a.db().querySelector('.chips'));
export const pop = (a) => a.db().querySelector('.db-pop');
// A form with a group has the same fields for each condition. i counts the ones
// with this name.
export const field = (a, label, i = 0) => pop(a).querySelectorAll('select').filter((s) => s.getAttribute('aria-label') === label)[i];
export const choose = (a, label, value, i) => { const el = field(a, label, i); el.value = value; fire(el, 'change'); };
export const mark = (a, name, checked = true, i = 0) => {
  const box = pop(a).querySelectorAll('label').filter((l) => l.textContent === name)[i].querySelector('input');
  box.checked = checked;
  fire(box, 'change');
};
export const bound = (a, i) => pop(a).querySelectorAll('.cell-input')[i];
export const marks = (a) => pop(a).querySelectorAll('.db-value input').filter((i) => i.checked).map((i) => keyOf(O, i.value));
export const apply = (a) => fire(pop(a).querySelector('form'), 'submit');
export const press = (a, label) => a.button(label, pop(a)).click();
export const said = (a) => pop(a)?.querySelector('.db-form-said')?.textContent;
export const wrong = (a) => pop(a).querySelectorAll('.db-error').map((e) => e.textContent).filter(Boolean);
export const offers = () => document.querySelectorAll('.toast').map((x) => x.querySelector('.toast-text').textContent);
// theirs is the open view after someone else changed it.
export const theirs = (a, over, ver = '20', more = []) => a.delta([view('table', over, { ver }), ...more]);

export const heading = (a, k) => a.db().querySelector(`th[data-prop="${P[k]}"]`);
export const menu = (a, k, item) => { heading(a, k).querySelector('.th-name').click(); if (item) press(a, item); };
