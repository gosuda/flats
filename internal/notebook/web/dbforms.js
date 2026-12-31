// The forms of the filter and the sort of a database view, and what the
// chips say about them.
'use strict';


import { OPERATORS, needsValue } from './query-worker.js';
import { h, propertyOf, parseInput, codePoints, fieldError, MAX_TEXT } from './dbschema.js';

function valueField(schema, prop, op) {
  if (!needsValue(op)) return null;
  const options = schema.options[prop.id] || [];
  if (prop.type === 'select' && op === 'is any of') {
    return h('fieldset', { class: 'db-value', 'aria-label': 'Values' },
      options.map((o) => h('label', {}, h('input', { type: 'checkbox', value: o.id }), h('span', { class: 'opt ' + o.color }, o.name))));
  }
  if (prop.type === 'select' || prop.type === 'multi_select') {
    return h('select', { class: 'db-value', 'aria-label': 'Value' },
      h('option', { value: '' }, 'Choose an option'),
      options.map((o) => h('option', { value: o.id }, o.name)));
  }
  const hint = { number: 'Number', date: 'YYYY-MM-DD' }[prop.type] || 'Text';
  return h('input', { class: 'db-value', type: 'text', 'aria-label': 'Value', placeholder: hint, inputmode: prop.type === 'number' ? 'decimal' : null });
}

// readFilterValue validates the value field. Empty values are refused for
// every operator that needs one.
export function readFilterValue(prop, op, field) {
  if (!needsValue(op)) return { ok: true };
  if (field.tagName === 'FIELDSET') {
    const ids = [...field.querySelectorAll('input')].filter((i) => i.checked).map((i) => i.value);
    return ids.length ? { ok: true, value: ids } : { error: 'Choose at least one option.' };
  }
  const raw = field.value;
  if (raw === '' || (prop.type !== 'select' && prop.type !== 'multi_select' && raw.trim() === '')) {
    return { error: 'Enter a value, or choose “is empty”.' };
  }
  if (prop.type === 'select' || prop.type === 'multi_select') return { ok: true, value: raw };
  if (prop.type === 'title' || prop.type === 'text' || prop.type === 'url') {
    return codePoints(raw) > MAX_TEXT ? { error: `Use at most ${MAX_TEXT} characters.` } : { ok: true, value: raw };
  }
  const parsed = parseInput(prop.type, raw);
  return parsed.error ? { error: parsed.error } : { ok: true, value: parsed.value };
}

export function filterForm(schema, onSubmit) {
  const usable = schema.properties.filter((p) => OPERATORS[p.type]);
  const propSel = h('select', { 'aria-label': 'Property' }, usable.map((p) => h('option', { value: p.id }, p.name)));
  const opSel = h('select', { 'aria-label': 'Condition' });
  const slot = h('div', { class: 'db-slot' });
  const error = h('p', { class: 'db-error', role: 'alert' });
  let field = null;
  const syncValue = () => {
    slot.replaceChildren();
    error.textContent = '';
    field = valueField(schema, propertyOf(schema, propSel.value), opSel.value);
    if (field) slot.append(field);
  };
  const syncOps = () => {
    const p = propertyOf(schema, propSel.value);
    opSel.replaceChildren(...OPERATORS[p.type].map((o) => h('option', { value: o }, o)));
    opSel.value = OPERATORS[p.type][0];
    syncValue();
  };
  propSel.addEventListener('change', syncOps);
  opSel.addEventListener('change', syncValue);
  const form = h('form', { class: 'db-form', 'aria-label': 'Add filter' },
    h('p', { class: 'db-form-head' }, 'Show rows where'), propSel, opSel, slot, error,
    h('p', { class: 'note' }, 'All conditions must hold. Everyone sees this view’s filter.'),
    h('button', { type: 'submit', class: 'btn primary' }, 'Add filter'));
  form.addEventListener('submit', (e) => {
    e.preventDefault();
    const p = propertyOf(schema, propSel.value);
    const op = opSel.value;
    const got = field ? readFilterValue(p, op, field) : { ok: true };
    if (got.error) {
      error.textContent = got.error;
      if (field) fieldError(field, got.error);
      return;
    }
    const cond = { property: p.id, op };
    if (needsValue(op)) cond.value = got.value;
    onSubmit((current) => ({ ...current, filter: [...current.filter, cond] }));
  });
  if (usable.length) {
    propSel.value = usable[0].id;
    syncOps();
  }
  return form;
}

export function sortForm(schema, view, index, onSubmit) {
  const cur = view.sort[index] || { property: schema.properties.find((p) => !view.sort.some((s) => s.property === p.id))?.id, direction: 'asc' };
  const propSel = h('select', { 'aria-label': 'Sort by' }, schema.properties.map((p) => h('option', { value: p.id, selected: p.id === cur.property }, p.name)));
  const dirSel = h('select', { 'aria-label': 'Direction' },
    h('option', { value: 'asc', selected: cur.direction === 'asc' }, 'Ascending'),
    h('option', { value: 'desc', selected: cur.direction === 'desc' }, 'Descending'));
  propSel.value = cur.property;
  dirSel.value = cur.direction;
  const replace = (replacement) => onSubmit((current) => {
    const at = index < 0 ? -1 : current.sort.findIndex((s) => s.property === cur.property);
    if (index >= 0 && at < 0) return null;
    const sort = current.sort.filter((s, i) => i !== at && s.property !== replacement?.property);
    if (replacement) {
      if (at >= 0) sort.splice(Math.min(at, sort.length), 0, replacement);
      else sort.push(replacement);
    }
    return { ...current, sort };
  });
  const form = h('form', { class: 'db-form', 'aria-label': 'Sort' },
    h('p', { class: 'db-form-head' }, index >= 0 ? `Sort ${index + 1} of ${view.sort.length}` : 'Add a sort'), propSel, dirSel,
    h('p', { class: 'note' }, 'Empty values sort last. Ties keep the shared row order. Everyone sees this view’s sort.'),
    h('button', { type: 'submit', class: 'btn primary' }, index >= 0 ? 'Apply' : 'Add sort'),
    index >= 0 ? h('button', { type: 'button', class: 'btn', onclick: () => replace(null) }, 'Remove sort') : null);
  form.addEventListener('submit', (e) => {
    e.preventDefault();
    const s = { property: propSel.value, direction: dirSel.value };
    replace(s);
  });
  return form;
}

export function filterLabel(schema, f) {
  const p = propertyOf(schema, f.property);
  if (!p) return f.op;
  const name = (id) => (schema.options[p.id] || []).find((o) => o.id === id)?.name ?? 'deleted option';
  let value = '';
  if (needsValue(f.op)) value = ' ' + (Array.isArray(f.value) ? f.value.map(name).join(', ') : p.type === 'select' || p.type === 'multi_select' ? name(f.value) : f.value);
  return `${p.name} ${f.op}${value}`;
}
