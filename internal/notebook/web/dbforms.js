// The forms of the filter and the sort of a database view, and what the
// chips say about them. What a person changes here only they see (rule 10). A
// form stays open while others change the view, so it reads the view and the
// schema again on each press. It gets
//   ctx.now()    {schema, def, offered}: the schema, the open view as the person
//                sees it, and the properties to choose from
//   ctx.close()  closes the form and gives the focus back
//   ctx.change(content, sets, role, text)  changes the filter or the sort.
//                sets are the conditions or the sort key that the person sets,
//                and none for a removal. With a role it closes the form and
//                gives the focus to the chip with that role (table.js), and
//                text goes to the notice with Undo.
//   ctx.shares   whether this person can save the change for everyone
'use strict';


import {
  OPERATORS, PERIODS, MAX_PERIOD_DAYS, operandOf, partsOf, conditionsOf, compareDecimal, notAfter,
} from './query-worker.js';
import { h, propertyOf, optionsOf, parseInput, valueEntry, optionFinder, optionChip } from './dbschema.js';
import { plural } from './dom.js';

const GONE = 'Someone changed or removed this filter. Nothing was saved.';
const CHANGED = 'This property or option was changed. Nothing was saved.';
const HINTS = { number: 'Number', date: 'YYYY-MM-DD' };
const BOUNDS = {
  number: { names: ['From', 'To'], ordered: (a, b) => compareDecimal(a, b) <= 0, turned: 'This number is below the first one.' },
  date: { names: ['First day', 'Last day'], ordered: notAfter, turned: 'This day is before the first one.' },
};
// The operators for one option and the ones for several of the same meaning.
const SEVERAL = { is: 'is any of', 'is not': 'is none of', contains: 'contains any of', 'does not contain': 'contains none of' };
const ONE = { ...Object.fromEntries(Object.entries(SEVERAL).map(([one, several]) => [several, one])), 'contains all of': 'contains' };

const hasOptions = (p) => p.type === 'select' || p.type === 'multi_select';
const listOf = (value) => (Array.isArray(value) ? value : value == null ? [] : [value]);

// ---- Filters ----

// An entry of the filter of a view is a condition or a group (query-worker.js).

// sameFilter compares two entries by content. The order of the options of a
// condition has no meaning.
export function sameFilter(a, b) {
  const content = (f) => partsOf(f)?.map(content) ?? [f.property, f.op, operandOf(f.op) === 'options' ? [...f.value].sort() : f.value ?? null];
  return JSON.stringify(content(a)) === JSON.stringify(content(b));
}

// placeOf finds an entry that stood at place at, or -1. The place decides
// between entries with the same content.
export function placeOf(filter, entry, at) {
  return filter[at] && sameFilter(filter[at], entry) ? at : filter.findIndex((f) => sameFilter(f, entry));
}

function periodLabel(period) {
  if (period.past_days) return `in the past ${plural(period.past_days, 'day')}`;
  if (period.next_days) return `in the next ${plural(period.next_days, 'day')}`;
  return period;
}

export function filterLabel(schema, f) {
  if (f.any) return f.any.map((part) => filterLabel(schema, part)).join(' or ');
  if (f.all) return `(${f.all.map((part) => filterLabel(schema, part)).join(' and ')})`;
  const p = propertyOf(schema, f.property);
  if (!p) return f.op;
  const name = (id) => optionsOf(schema, p).find((o) => o.id === id)?.name ?? 'deleted option';
  switch (operandOf(f.op)) {
    case 'none': return `${p.name} ${f.op}`;
    case 'pair': return `${p.name} ${f.op} ${f.value.join(' and ')}`;
    case 'period': return `${p.name} is ${periodLabel(f.value)}`;
  }
  return `${p.name} ${f.op} ${hasOptions(p) ? listOf(f.value).map(name).join(', ') : f.value}`;
}

// unsavedText tells what the host left out of a filter and a sort when it saved
// them for everyone, or gives null. stored is what it saved.
export function unsavedText(sent, stored) {
  const lost = [];
  const say = (what, why, left) => lost.push(`${left.length ? `A part of the ${what}` : `The ${what}`} was not saved, because its ${why}.`);
  if (sent.filter.some((f) => placeOf(stored.filter, f, 0) < 0)) say('filter', 'property or option was deleted or changed', stored.filter);
  if (sent.sort.length > stored.sort.length) say('sort', 'property was deleted', stored.sort);
  return lost.join(' ') || null;
}

// removeFilter takes out the entry of place at. It returns false when the view
// has no such entry any more.
export function removeFilter(ctx, entry, at) {
  const { schema, def } = ctx.now();
  const i = placeOf(def.filter, entry, at);
  if (i < 0) return false;
  ctx.change({ filter: def.filter.filter((_, j) => j !== i) }, [], { kind: 'filter', at: i }, `Filter “${filterLabel(schema, entry)}” removed.`);
  return true;
}

export function removeSort(ctx, key) {
  const { schema, def } = ctx.now();
  ctx.change({ sort: def.sort.filter((s) => s.property !== key) }, [], { kind: 'sort', at: def.sort.findIndex((s) => s.property === key) }, `Sort by ${propertyOf(schema, key).name} removed.`);
}

export function clearFilters(ctx) {
  ctx.change({ filter: [] }, [], { kind: 'filter' }, 'All filters removed.');
}

// ---- The fields of a condition ----

// optionsField shows the options with their colors. chosen holds the ids and
// changes with the marks. onChange runs after each change.
function optionsField(options, chosen, onChange) {
  const rows = new Map(options.map((o) => [o.id, h('label', {}, h('input', {
    type: 'checkbox', value: o.id, checked: chosen.has(o.id),
    onchange: (e) => {
      if (e.target.checked) chosen.add(o.id); else chosen.delete(o.id);
      onChange();
    },
  }), optionChip(o))]));
  return h('fieldset', { class: 'db-value', 'aria-label': 'Value' }, optionFinder(options, rows, (id) => chosen.has(id)), [...rows.values()]);
}

// periodField chooses the days around today.
function periodField() {
  const which = h('select', { 'aria-label': 'Period' }, [
    ...PERIODS.map((name) => [name, name]), ['past_days', 'the past … days'], ['next_days', 'the next … days'],
  ].map(([value, name]) => h('option', { value }, name)));
  const input = h('input', { type: 'text', inputmode: 'numeric', class: 'db-days', 'aria-label': 'Number of days' });
  const days = h('label', {}, input, 'days, today included');
  const sync = () => { days.hidden = PERIODS.includes(which.value); };
  which.addEventListener('change', sync);
  const show = (period) => {
    which.value = typeof period === 'string' ? period : Object.keys(period)[0];
    input.value = String(period[which.value] ?? 7);
    sync();
  };
  show('today');
  return {
    nodes: [which, days],
    input,
    show,
    read() {
      if (days.hidden) return { value: which.value };
      const n = /^\d{1,9}$/.test(input.value.trim()) ? Number(input.value) : 0;
      return n >= 1 && n <= MAX_PERIOD_DAYS ? { value: { [which.value]: n } } : { error: `Enter a number of days from 1 to ${MAX_PERIOD_DAYS}.`, at: input };
    },
  };
}

// conditionFields are the fields of one condition: of cond, or of a new one on
// property. offered are the properties to choose from. on is {save, cancel,
// remove}: what the keys in a value do, and the button that takes the fields away.
function conditionFields({ schema, offered }, { cond = null, property = null }, on) {
  const cross = h('button', { type: 'button', class: 'btn db-move', onclick: () => on.remove(fields) }, '×');
  const propSel = h('select', { 'aria-label': 'Property' }, offered.map((p) => h('option', { value: p.id }, p.name)));
  const opSel = h('select', { 'aria-label': 'Condition' });
  const slot = h('div', { class: 'db-slot' });
  const error = h('p', { class: 'db-error', role: 'alert' });
  const prop = () => propertyOf(schema, propSel.value);
  // What the value fields hold. Next fields for the same kind of value start
  // with it, also after an operator without a value.
  let kind = null;
  let chosen = new Set();
  let entries = []; // a field, or two for the bounds of a range
  let first = []; // the texts that stand for the values of cond
  let period = null;

  const kindOf = (p) => (hasOptions(p) ? p.id : HINTS[p.type] ? p.type : 'text');
  const syncValue = () => {
    const p = prop();
    const operand = operandOf(opSel.value);
    error.textContent = '';
    if (operand === 'none') { slot.replaceChildren(); return; }
    if (kind !== kindOf(p)) { kind = kindOf(p); chosen = new Set(); entries = []; first = []; }
    if (hasOptions(p)) {
      if (operand === 'one' && chosen.size > 1) chosen = new Set();
      slot.replaceChildren(optionsField(optionsOf(schema, p), chosen, () => { if (chosen.size > 1) opSel.value = SEVERAL[opSel.value] ?? opSel.value; }));
      return;
    }
    const box = (name, nodes, ...shown) => h('div', { class: 'db-value', role: 'group', 'aria-label': name }, shown, nodes);
    if (operand === 'period') {
      period ??= periodField();
      slot.replaceChildren(box('Value', period.nodes));
      return;
    }
    const names = operand === 'pair' ? BOUNDS[kind].names : ['Value'];
    slot.replaceChildren(...names.map((name, i) => {
      if (!entries[i]) {
        entries[i] = valueEntry({ type: kind, name: 'Value' }, null, on);
        entries[i].input.setAttribute('placeholder', HINTS[kind] || 'Text');
      }
      return box(name, entries[i].nodes, names.length > 1 && h('span', { class: 'db-bound', 'aria-hidden': 'true' }, name));
    }));
  };
  const syncOps = () => {
    const p = prop();
    opSel.replaceChildren(...OPERATORS[p.type].map((o) => h('option', { value: o }, o)));
    opSel.value = p.type === 'select' ? 'is any of' : OPERATORS[p.type][0];
    cross.setAttribute('aria-label', `Remove the condition on ${p.name}`);
    syncValue();
  };

  // readEntry is the value of a field as {value}, or {error, at}.
  const readEntry = (entry, i) => {
    const text = entry.input.value;
    if (text === first[i]) return { value: operandOf(cond.op) === 'pair' ? cond.value[i] : cond.value }; // a field can show a stored text in another form
    const got = text.trim() === '' ? { error: 'Enter a value, or choose “is empty”.' } : parseInput(kind, text);
    return got.error ? { error: got.error, at: entry } : got;
  };
  const readValue = () => {
    const p = prop();
    const operand = operandOf(opSel.value);
    if (operand === 'none') return {};
    if (hasOptions(p)) {
      const ids = optionsOf(schema, p).map((o) => o.id).filter((id) => chosen.has(id));
      if (!ids.length) return { error: operand === 'options' ? 'Choose at least one option.' : 'Choose an option.' };
      return { value: operand === 'options' ? ids : ids[0] };
    }
    if (operand === 'period') return period.read();
    if (operand !== 'pair') return readEntry(entries[0], 0);
    const bounds = entries.map(readEntry);
    const wrong = bounds.find((b) => b.error);
    if (wrong) return wrong;
    const [a, b] = bounds.map(({ value }) => value);
    return BOUNDS[kind].ordered(a, b) ? { value: [a, b] } : { error: BOUNDS[kind].turned, at: entries[1] };
  };

  propSel.addEventListener('change', syncOps);
  opSel.addEventListener('change', syncValue);
  propSel.value = cond?.property ?? property ?? offered[0].id;
  syncOps();
  if (cond) {
    opSel.value = cond.op;
    const operand = operandOf(cond.op);
    if (hasOptions(prop())) chosen = new Set(listOf(cond.value));
    syncValue();
    if (operand === 'period') period.show(cond.value);
    else if (operand !== 'none' && entries.length) {
      (operand === 'pair' ? cond.value : [cond.value]).forEach((value, i) => { entries[i].show(value); first[i] = entries[i].input.value; });
    }
  }
  const fields = {
    el: h('div', { class: 'db-cond', role: 'group', 'aria-label': 'Condition' }, h('div', { class: 'db-line' }, propSel, cross), opSel, slot, error),
    property: propSel,
    set removable(on) { cross.hidden = !on; },
    // read is the condition in the fields as {cond}, or {error}, which it shows.
    read() {
      error.textContent = '';
      for (const entry of entries) entry.fault('');
      const got = readValue();
      if (!got.error) return { cond: { property: propSel.value, op: opSel.value, ...got } };
      if (got.at?.fault) got.at.fault(got.error); else error.textContent = got.error;
      return got;
    },
    // focus goes to what is wrong.
    focus({ at }) { (at?.input ?? at ?? slot.querySelector('textarea, input'))?.focus(); },
    // fits tells whether the schema of now still has what the condition names.
    fits(now, { property: id, value }) {
      const p = propertyOf(now, id);
      return p?.type === prop().type && (!hasOptions(p) || listOf(value).every((one) => optionsOf(now, p).some((o) => o.id === one)));
    },
  };
  return fields;
}

// ---- The filter form ----

const whoSees = (ctx) => (ctx.shares ? 'Only you see it until you save it for everyone.' : 'Only you see it.');

// simpler gives a list of one option the operator for one, which selects the
// same rows. `is` also fills a new row.
const simpler = (cond) => (ONE[cond.op] && cond.value.length === 1 ? { ...cond, op: ONE[cond.op], value: cond.value[0] } : cond);

// entriesOf gives what the parts of a form stand for in the list of a view: a
// group, or the conditions of the only part, which must all hold as the list.
const entriesOf = (parts) => (parts.length > 1 ? [{ any: parts.map((all) => (all.length > 1 ? { all } : all[0])) }] : parts[0]);

// filterForm adds a filter, for a property that can be named, or edits the
// entry that stands at place at. A row must match one of its parts, and all
// conditions of this part. A form with one condition shows only that.
export function filterForm(ctx, { entry = null, at = -1, property = null } = {}) {
  const start = ctx.now();
  const on = { save: submit, cancel: ctx.close, remove };
  const fieldsOf = (cond) => conditionFields(start, { cond }, on);
  let parts = entry ? (entry.any ?? [entry]).map((part) => (part.all ?? [part]).map(fieldsOf)) : [[conditionFields(start, { property }, on)]];

  // say shows why nothing was written. The form is of no use after that.
  const say = (text) => {
    const close = h('button', { type: 'button', class: 'btn', onclick: ctx.close }, 'Close');
    form.replaceChildren(h('p', { class: 'db-form-said', role: 'alert' }, text), close);
    close.focus();
  };

  function submit() {
    const now = ctx.now();
    const i = entry ? placeOf(now.def.filter, entry, at) : now.def.filter.length;
    if (i < 0) { say(GONE); return; }
    const read = parts.map((part) => part.map((fields) => ({ fields, ...fields.read() })));
    const wrong = read.flat().find((one) => one.error);
    if (wrong) { wrong.fields.focus(wrong); return; }
    if (!read.flat().every(({ fields, cond }) => fields.fits(now.schema, cond))) { say(CHANGED); return; }
    const typed = entriesOf(read.map((part) => part.map(({ cond }) => cond)));
    const next = entriesOf(read.map((part) => part.map(({ cond }) => simpler(cond))));
    if (entry && [typed, next].some((list) => list.length === 1 && sameFilter(list[0], entry))) { ctx.close(); return; }
    const others = now.def.filter.filter((_, j) => j !== i);
    ctx.change({ filter: [...others.slice(0, i), ...next, ...others.slice(i)] }, next, { kind: 'filter', entry: next[0], at: i });
  }

  // A part is added at the end, and a condition at the end of its part.
  function add(part) {
    const fields = fieldsOf(null);
    if (part) part.push(fields); else parts.push([fields]);
    draw();
    fields.property.focus();
  }
  function remove(fields) {
    const all = parts.flat();
    const next = all[all.indexOf(fields) + 1] ?? all.at(-2);
    parts = parts.map((part) => part.filter((one) => one !== fields)).filter((part) => part.length);
    draw();
    next.property.focus();
  }
  const join = (word) => h('p', { class: 'db-join' }, word);
  const partOf = (part, i) => h('div', { class: 'db-part', role: 'group', 'aria-label': `Part ${i + 1} of ${parts.length}` },
    part.map((fields, j) => [j ? join('and') : null, fields.el]),
    h('button', { type: 'button', class: 'btn', onclick: () => add(part) }, 'And…'));
  const body = h('div', { class: 'db-parts' });
  const note = h('p', { class: 'note' });
  function draw() {
    const all = parts.flat();
    for (const fields of all) fields.removable = all.length > 1;
    body.replaceChildren(...(all.length > 1 ? parts.flatMap((part, i) => [i ? join('or') : [], partOf(part, i)]).flat() : [all[0].el]));
    note.textContent = `${parts.length > 1 ? 'One part must hold, and all other filters.' : 'All conditions must hold.'} ${whoSees(ctx)}`;
  }
  draw();

  const form = h('form', { class: 'db-form', 'aria-label': entry ? 'Edit filter' : 'Add filter', onsubmit: (e) => { e.preventDefault(); submit(); } },
    h('p', { class: 'db-form-head' }, 'Show rows where'), body,
    h('button', { type: 'button', class: 'btn', onclick: () => add(null) }, 'Or…'), note,
    h('div', { class: 'db-form-row' },
      h('button', { type: 'submit', class: 'btn primary' }, entry ? 'Apply' : 'Add filter'),
      entry ? h('button', { type: 'button', class: 'btn', onclick: () => { if (!removeFilter(ctx, entry, at)) say(GONE); } }, 'Remove filter') : null));
  return form;
}

// ---- The sort form ----

// sortForm adds a sort key, or edits the one of the property key.
export function sortForm(ctx, key = null) {
  const { schema, def, offered } = ctx.now();
  const place = () => ctx.now().def.sort.findIndex((s) => s.property === key);
  const cur = def.sort[place()] || { property: offered.find((p) => !def.sort.some((s) => s.property === p.id))?.id, direction: 'asc' };
  const propSel = h('select', { 'aria-label': 'Sort by' }, offered.map((p) => h('option', { value: p.id, selected: p.id === cur.property }, p.name)));
  const dirSel = h('select', { 'aria-label': 'Direction' },
    h('option', { value: 'asc', selected: cur.direction === 'asc' }, 'Ascending'),
    h('option', { value: 'desc', selected: cur.direction === 'desc' }, 'Descending'));
  propSel.value = cur.property;
  dirSel.value = cur.direction;
  // A key that someone removed meanwhile stays removed, and the form closes.
  const gone = () => key && place() < 0;
  const replace = (replacement) => {
    if (gone()) { ctx.close(); return; }
    const at = place();
    const sort = ctx.now().def.sort.filter((s, i) => i !== at && s.property !== replacement.property);
    sort.splice(at < 0 ? sort.length : at, 0, replacement);
    ctx.change({ sort }, [replacement], { kind: 'sort', property: replacement.property });
  };

  const head = h('p', { class: 'db-form-head' });
  const up = h('button', { type: 'button', class: 'btn', onclick: () => move(-1) }, 'Move up');
  const down = h('button', { type: 'button', class: 'btn', onclick: () => move(1) }, 'Move down');
  const order = () => {
    const { sort } = ctx.now().def;
    const at = place();
    head.textContent = key ? `Sort ${at + 1} of ${sort.length}` : 'Add a sort';
    // A button that is of no use at an end first gives the focus to what stays in use.
    const off = [at === 0 && up, at === sort.length - 1 && down];
    const next = [up, down, propSel].find((el) => !off.includes(el));
    next.disabled = false;
    if (off.includes(document.activeElement)) next.focus();
    for (const button of [up, down]) button.disabled = off.includes(button);
  };
  const move = (step) => {
    const now = ctx.now().def;
    const at = place();
    if (at < 0) { ctx.close(); return; }
    const to = at + step;
    if (now.sort[to]) {
      const sort = [...now.sort];
      [sort[at], sort[to]] = [sort[to], sort[at]];
      ctx.change({ sort }, [now.sort[at]]);
    }
    order();
  };
  order();
  return h('form', { class: 'db-form', 'aria-label': 'Sort', onsubmit: (e) => { e.preventDefault(); replace({ property: propSel.value, direction: dirSel.value }); } },
    head, propSel, dirSel,
    key && def.sort.length > 1 ? h('div', { class: 'db-form-row' }, up, down) : null,
    h('p', { class: 'note' }, `Empty values sort last. Ties keep the shared row order. ${whoSees(ctx)}`),
    h('div', { class: 'db-form-row' },
      h('button', { type: 'submit', class: 'btn primary' }, key ? 'Apply' : 'Add sort'),
      key ? h('button', { type: 'button', class: 'btn', onclick: () => (gone() ? ctx.close() : removeSort(ctx, key)) }, 'Remove sort') : null));
}
