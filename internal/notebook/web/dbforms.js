// The forms of the filter and the sort of a database view, and what the
// chips say about them. A form stays open while others change the view, so it
// reads the view and the schema again on each press. It gets
//   ctx.now()    {schema, def}: the schema and the open view of this moment
//   ctx.close()  closes the form and gives the focus back
//   ctx.write(def)  writes the view and leaves the form open
//   ctx.save(def, role, undoable)  closes the form, writes the view and then
//                gives the focus to the chip with that role (table.js).
//                undoable is the text of the notice with Undo, or a function
//                (adjusted, def) that gives it once the host has answered.
'use strict';


import { OPERATORS, needsValue } from './query-worker.js';
import { h, propertyOf, optionsOf, parseInput, valueEntry, optionFinder, optionChip } from './dbschema.js';

const GONE = 'Someone changed or removed this filter. Nothing was saved.';
const CHANGED = 'This property or option was changed. Nothing was saved.';
const UNSAVED = 'The filter was not saved, because its property or option was deleted.';
const HINTS = { number: 'Number', date: 'YYYY-MM-DD' };

const hasOptions = (p) => p.type === 'select' || p.type === 'multi_select';
const listOf = (value) => (Array.isArray(value) ? value : value == null ? [] : [value]);

// ---- Conditions ----

// sameCondition compares two conditions by content. The order of the options
// of `is any of` has no meaning.
export function sameCondition(a, b) {
  const content = (c) => JSON.stringify([c.property, c.op, Array.isArray(c.value) ? [...c.value].sort() : c.value ?? null]);
  return content(a) === content(b);
}

// placeOf finds a condition that stood at place at, or -1. The place decides
// between conditions with the same content.
export function placeOf(filter, cond, at) {
  return filter[at] && sameCondition(filter[at], cond) ? at : filter.findIndex((f) => sameCondition(f, cond));
}

export function filterLabel(schema, f) {
  const p = propertyOf(schema, f.property);
  if (!p) return f.op;
  const name = (id) => optionsOf(schema, p).find((o) => o.id === id)?.name ?? 'deleted option';
  const value = needsValue(f.op) ? ' ' + (hasOptions(p) ? listOf(f.value).map(name).join(', ') : f.value) : '';
  return `${p.name} ${f.op}${value}`;
}

// removeFilter takes out the condition cond of place at. It returns false when
// the view has no such condition any more.
export function removeFilter(ctx, cond, at) {
  const { schema, def } = ctx.now();
  const i = placeOf(def.filter, cond, at);
  if (i < 0) return false;
  ctx.save({ ...def, filter: def.filter.filter((_, j) => j !== i) }, { kind: 'filter', at: i }, `Filter “${filterLabel(schema, cond)}” removed.`);
  return true;
}

export function clearFilters(ctx) {
  ctx.save({ ...ctx.now().def, filter: [] }, { kind: 'filter' }, 'All filters removed.');
}

// ---- The filter form ----

// optionsField shows the options with their colors. chosen holds the ids and
// changes with the marks. onChange runs after each change.
function optionsField(options, chosen, several, onChange) {
  const rows = new Map(options.map((o) => [o.id, h('label', {}, h('input', {
    type: several ? 'checkbox' : 'radio', name: several ? null : 'filter-option', value: o.id, checked: chosen.has(o.id),
    onchange: (e) => {
      if (!several) chosen.clear();
      if (e.target.checked) chosen.add(o.id); else chosen.delete(o.id);
      onChange();
    },
  }), optionChip(o))]));
  return h('fieldset', { class: 'db-value', 'aria-label': 'Value' }, optionFinder(options, rows, (id) => chosen.has(id)), [...rows.values()]);
}

// filterForm adds a condition, for a property that can be named, or edits the
// condition cond that stands at place at.
export function filterForm(ctx, { cond = null, at = -1, property = null } = {}) {
  const { schema } = ctx.now();
  const propSel = h('select', { 'aria-label': 'Property' }, schema.properties.map((p) => h('option', { value: p.id }, p.name)));
  const opSel = h('select', { 'aria-label': 'Condition' });
  const slot = h('div', { class: 'db-slot' });
  const error = h('p', { class: 'db-error', role: 'alert' });
  const prop = () => propertyOf(schema, propSel.value);
  // What the value field holds. A next field for the same kind of value starts
  // with it, also after an operator without a value.
  let kind = null;
  let chosen = new Set();
  let entry = null;
  let first = null; // the text that stands for the value of cond

  const kindOf = (p) => (hasOptions(p) ? p.id : HINTS[p.type] ? p.type : 'text');
  const syncValue = () => {
    const p = prop();
    const op = opSel.value;
    error.textContent = '';
    if (!needsValue(op)) { slot.replaceChildren(); return; }
    const same = kind === kindOf(p);
    kind = kindOf(p);
    if (hasOptions(p)) {
      const several = p.type === 'select' && (op === 'is' || op === 'is any of');
      if (!same || (op !== 'is any of' && chosen.size > 1)) chosen = new Set();
      entry = null;
      slot.replaceChildren(optionsField(optionsOf(schema, p), chosen, several, () => { if (op === 'is' && chosen.size > 1) opSel.value = 'is any of'; }));
      return;
    }
    if (!same || !entry) {
      entry = valueEntry({ type: kind, name: 'Value' }, null, { save: submit, cancel: ctx.close });
      entry.input.setAttribute('placeholder', HINTS[kind] || 'Text');
      first = null;
    }
    slot.replaceChildren(h('div', { class: 'db-value', role: 'group', 'aria-label': 'Value' }, entry.nodes));
  };
  const syncOps = () => {
    const p = prop();
    opSel.replaceChildren(...OPERATORS[p.type].map((o) => h('option', { value: o }, o)));
    opSel.value = p.type === 'select' ? 'is any of' : OPERATORS[p.type][0];
    syncValue();
  };

  // read is the condition in the form as {cond}, or {error}.
  const read = () => {
    const p = prop();
    const op = opSel.value;
    const got = (value) => ({ cond: { property: p.id, op, ...(value === undefined ? {} : { value }) } });
    if (!needsValue(op)) return got();
    if (hasOptions(p)) {
      const ids = optionsOf(schema, p).map((o) => o.id).filter((id) => chosen.has(id));
      if (!ids.length) return { error: op === 'is any of' ? 'Choose at least one option.' : 'Choose an option.' };
      return got(op === 'is any of' ? ids : ids[0]);
    }
    const text = entry.input.value;
    if (text === first) return got(cond.value); // a field can show a stored text in another form
    if (text.trim() === '') return { error: 'Enter a value, or choose “is empty”.' };
    const parsed = parseInput(kind, text);
    return parsed.error ? parsed : got(parsed.value);
  };

  // say shows why nothing was written. The form is of no use after that.
  const say = (text) => {
    const close = h('button', { type: 'button', class: 'btn', onclick: ctx.close }, 'Close');
    form.replaceChildren(h('p', { class: 'db-form-said', role: 'alert' }, text), close);
    close.focus();
  };

  function submit() {
    const now = ctx.now();
    const i = cond ? placeOf(now.def.filter, cond, at) : now.def.filter.length;
    if (i < 0) { say(GONE); return; }
    const got = read();
    if (got.error) {
      if (entry) entry.fault(got.error); else error.textContent = got.error;
      slot.querySelector('textarea, input')?.focus();
      return;
    }
    const p = propertyOf(now.schema, got.cond.property);
    const ids = hasOptions(prop()) ? listOf(got.cond.value) : [];
    if (p?.type !== prop().type || !ids.every((id) => optionsOf(now.schema, p).some((o) => o.id === id))) { say(CHANGED); return; }
    // One option selects the same rows as `is`, which also fills a new row.
    const next = got.cond.op === 'is any of' && ids.length === 1 ? { ...got.cond, op: 'is', value: ids[0] } : got.cond;
    if (cond && [got.cond, next].some((c) => sameCondition(c, cond))) { ctx.close(); return; }
    const filter = [...now.def.filter];
    filter[i] = next;
    ctx.save({ ...now.def, filter }, { kind: 'filter', cond: next, at: i }, (adjusted, saved) => (adjusted && saved && placeOf(saved.filter, next, i) < 0 ? UNSAVED : null));
  }

  const form = h('form', { class: 'db-form', 'aria-label': cond ? 'Edit filter' : 'Add filter', onsubmit: (e) => { e.preventDefault(); submit(); } },
    h('p', { class: 'db-form-head' }, 'Show rows where'), propSel, opSel, slot, error,
    h('p', { class: 'note' }, 'All conditions must hold. Everyone sees this view’s filter.'),
    h('div', { class: 'db-form-row' },
      h('button', { type: 'submit', class: 'btn primary' }, cond ? 'Apply' : 'Add filter'),
      cond ? h('button', { type: 'button', class: 'btn', onclick: () => { if (!removeFilter(ctx, cond, at)) say(GONE); } }, 'Remove filter') : null));
  propSel.addEventListener('change', syncOps);
  opSel.addEventListener('change', syncValue);
  propSel.value = cond?.property ?? property ?? schema.properties[0].id;
  syncOps();
  if (cond) {
    opSel.value = cond.op;
    if (hasOptions(prop())) chosen = new Set(listOf(cond.value));
    syncValue();
    if (needsValue(cond.op) && entry) {
      entry.show(cond.value);
      first = entry.input.value;
    }
  }
  return form;
}

// ---- The sort form ----

// sortForm adds a sort key, or edits the one of the property key.
export function sortForm(ctx, key = null) {
  const { schema, def } = ctx.now();
  const place = () => ctx.now().def.sort.findIndex((s) => s.property === key);
  const cur = def.sort[place()] || { property: schema.properties.find((p) => !def.sort.some((s) => s.property === p.id))?.id, direction: 'asc' };
  const propSel = h('select', { 'aria-label': 'Sort by' }, schema.properties.map((p) => h('option', { value: p.id, selected: p.id === cur.property }, p.name)));
  const dirSel = h('select', { 'aria-label': 'Direction' },
    h('option', { value: 'asc', selected: cur.direction === 'asc' }, 'Ascending'),
    h('option', { value: 'desc', selected: cur.direction === 'desc' }, 'Descending'));
  propSel.value = cur.property;
  dirSel.value = cur.direction;
  // A key that someone removed meanwhile stays removed, and the form closes.
  const replace = (replacement) => {
    const now = ctx.now().def;
    const at = place();
    if (key && at < 0) { ctx.close(); return; }
    const sort = now.sort.filter((s, i) => i !== at && s.property !== replacement?.property);
    if (replacement) sort.splice(at < 0 ? sort.length : at, 0, replacement);
    ctx.save({ ...now, sort }, { kind: 'sort', property: replacement?.property });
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
      ctx.write({ ...now, sort });
    }
    order();
  };
  order();
  return h('form', { class: 'db-form', 'aria-label': 'Sort', onsubmit: (e) => { e.preventDefault(); replace({ property: propSel.value, direction: dirSel.value }); } },
    head, propSel, dirSel,
    key && def.sort.length > 1 ? h('div', { class: 'db-form-row' }, up, down) : null,
    h('p', { class: 'note' }, 'Empty values sort last. Ties keep the shared row order. Everyone sees this view’s sort.'),
    h('div', { class: 'db-form-row' },
      h('button', { type: 'submit', class: 'btn primary' }, key ? 'Apply' : 'Add sort'),
      key ? h('button', { type: 'button', class: 'btn', onclick: () => replace(null) }, 'Remove sort') : null));
}
