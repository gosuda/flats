// Database schema and view controls, typed value parsing and the browser
// operations they emit. Every operation names existing items with {id, inc}
// and every create proposes a fresh id (TECH 4.1, Appendix A).
'use strict';


import { needsValue, parseDecimal, isEmpty, fold } from './query-worker.js';
import { SAFE_URL } from './richtext.js';
import { undoKey } from './undo.js';
import { toast } from './dom.js';

export const TYPES = ['text', 'number', 'select', 'multi_select', 'date', 'checkbox', 'url'];
export const TYPE_NAMES = {
  title: 'Title', text: 'Text', number: 'Number', select: 'Select', multi_select: 'Multi-select',
  date: 'Date', checkbox: 'Checkbox', url: 'URL',
};
// TYPED are the types whose value a person types.
export const TYPED = new Set(['title', 'text', 'number', 'date', 'url']);
export const COLORS = ['gray', 'brown', 'orange', 'yellow', 'green', 'blue', 'purple', 'pink', 'red'];
export const FORMATS = { plain: 'Plain', comma: 'Comma-grouped', percent: 'Percent' };
export const MIN_WIDTH = 80;
export const MAX_WIDTH = 1200;
export const MAX_TEXT = 8000;
export const MAX_NAME = 200;
export const MAX_URL_BYTES = 2048;

// ---- DOM ----

// h builds an element. Text always goes through text nodes, never HTML.
export function h(tag, attrs = {}, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on') && typeof v === 'function') el.addEventListener(k.slice(2), v);
    else if (k === 'value') el.value = v;
    else if (k === 'checked' || k === 'disabled' || k === 'selected') { el[k] = true; el.setAttribute(k, ''); }
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat(Infinity)) {
    if (kid == null || kid === false) continue;
    el.append(kid);
  }
  return el;
}

// ---- Identity ----

const BASE32 = 'abcdefghijklmnopqrstuvwxyz234567';

// newId returns a canonical 128-bit id: 26 base32 characters whose last
// character carries two zero padding bits.
export function newId(prefix) {
  const bytes = new Uint8Array(16);
  globalThis.crypto.getRandomValues(bytes);
  let bits = 0;
  let value = 0;
  let out = '';
  for (const b of bytes) {
    value = (value << 8) | b;
    bits += 8;
    while (bits >= 5) {
      out += BASE32[(value >>> (bits - 5)) & 31];
      bits -= 5;
    }
    value &= (1 << bits) - 1;
  }
  out += BASE32[(value << (5 - bits)) & 31];
  return prefix + out;
}

export function newUnit() {
  return 'u' + newId('').slice(0, 20);
}

export const ref = (x) => ({ id: x.id, inc: String(x.inc ?? '0') });

// ---- Values ----

export const codePoints = (s) => [...s].length;

function validDate(s) {
  const m = /^(\d{4})-(\d{2})-(\d{2})(?:T(\d{2}):(\d{2}):(\d{2}))?$/.exec(s);
  if (!m) return false;
  const [y, mo, d] = [+m[1], +m[2], +m[3]];
  if (y < 1 || mo < 1 || mo > 12 || d < 1) return false;
  const leap = (y % 4 === 0 && y % 100 !== 0) || y % 400 === 0;
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][mo - 1];
  if (d > days) return false;
  return m[4] === undefined || (+m[4] < 24 && +m[5] < 60 && +m[6] < 60);
}

function validURL(s) {
  if (/[\s\\]/u.test(s) || /\p{Cc}/u.test(s)) return false;
  if (new TextEncoder().encode(s).length > MAX_URL_BYTES) return false;
  try {
    const u = new URL(s);
    return (u.protocol === 'http:' || u.protocol === 'https:') && u.hostname !== '';
  } catch {
    return false;
  }
}

// parseInput turns what a person typed into a typed cell value. It returns
// {value} or {error} with a sentence to show next to the field.
export function parseInput(type, text) {
  const s = String(text ?? '');
  switch (type) {
    case 'title': case 'text':
      return codePoints(s) > MAX_TEXT ? { error: `Use at most ${MAX_TEXT} characters.` } : { value: s };
    case 'number': {
      if (s.trim() === '') return { value: null };
      const d = parseDecimal(s.trim());
      return d === null ? { error: 'Enter a number such as 12, -3.5 or 1e3.' } : { value: d };
    }
    case 'date':
      if (s.trim() === '') return { value: null };
      return validDate(s.trim()) ? { value: s.trim() } : { error: 'Enter a date as YYYY-MM-DD, optionally with THH:MM:SS.' };
    case 'url':
      if (s.trim() === '') return { value: null };
      return validURL(s.trim()) ? { value: s.trim() } : { error: 'Enter an http or https address.' };
    case 'checkbox':
      return { value: s === 'true' };
  }
  return { error: 'This value cannot be typed.' };
}

export function formatNumber(v, format) {
  if (v == null) return '';
  const neg = v.startsWith('-');
  let [int, frac = ''] = (neg ? v.slice(1) : v).split('.');
  let suffix = '';
  if (format === 'percent') {
    frac = frac.padEnd(2, '0');
    int = (int + frac.slice(0, 2)).replace(/^0+(?=\d)/, '');
    frac = frac.slice(2).replace(/0+$/, '');
    suffix = '%';
  }
  if (format === 'comma') int = int.replace(/\B(?=(\d{3})+(?!\d))/g, ',');
  return (neg ? '-' : '') + int + (frac ? '.' + frac : '') + suffix;
}

export function optionsOf(schema, prop) {
  return schema.options[prop.id] || [];
}

export function optionChip(o) {
  return h('span', { class: 'opt ' + (o?.color || 'gray') }, o ? o.name : 'Deleted option');
}

// cellDisplay returns the nodes showing a value, or null when it is empty.
// Option colors always come with the option name (rule 18).
export function cellDisplay(schema, prop, value) {
  if (prop.type !== 'checkbox' && isEmpty(prop.type, value)) return null;
  const opts = optionsOf(schema, prop);
  switch (prop.type) {
    case 'select': return optionChip(opts.find((o) => o.id === value));
    case 'multi_select': {
      const set = new Set(value);
      return h('span', { class: 'opts' }, opts.filter((o) => set.has(o.id)).map(optionChip));
    }
    case 'number': return formatNumber(value, prop.format);
    case 'checkbox': return value === true ? 'Checked' : 'Not checked';
    case 'url': return SAFE_URL.test(value) ? h('a', { href: value, target: '_blank', rel: 'noopener noreferrer' }, value) : String(value);
    default: return String(value);
  }
}

// valueEntry is the field of a value that a person types: a title, a text, a
// number, a date or a URL. A table cell, the row panel and the filter form use
// it. save and cancel answer Enter and Escape, leave runs when the person goes on
// elsewhere, and now gives the stored value of now, if that can change.
export function valueEntry(prop, value, on) {
  return (prop.type === 'date' ? dateEntry : textEntry)(prop, value, on);
}

// A field can show a value other than the stored one, so typed compares with
// what the field showed, not with the value.
function textEntry(prop, value, { save, cancel, leave, now }) {
  // A one-line input would drop the line breaks of a title or a text.
  const lines = prop.type === 'title' || prop.type === 'text';
  const input = lines
    ? h('textarea', { class: 'cell-input', rows: '1', 'aria-label': prop.name })
    : h('input', { type: 'text', class: 'cell-input', 'aria-label': prop.name, inputmode: prop.type === 'number' ? 'decimal' : null });
  const box = lines ? h('div', { class: 'cell-grow' }, input) : input;
  const error = h('span', { class: 'db-error', role: 'alert' });
  let stored = null;
  let shown = '';
  // The style sheet draws a hidden copy of the text behind a textarea in the
  // same grid cell, so the textarea is as tall as its text.
  const grow = () => { if (lines) box.setAttribute('data-text', input.value); };
  const fault = (text) => {
    if (text) input.setAttribute('aria-invalid', 'true'); else input.removeAttribute('aria-invalid');
    error.textContent = text;
  };
  const show = (next) => {
    stored = next ?? null;
    const text = stored == null ? '' : String(stored);
    if (input.value !== text) input.value = text; // the same text keeps its caret
    shown = input.value;
    grow();
    fault('');
  };
  input.addEventListener('input', grow);
  if (leave) input.addEventListener('blur', () => leave());
  let shift = false;
  input.addEventListener('keydown', (e) => {
    e.stopPropagation();
    shift = e.shiftKey;
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter' && !(lines && e.shiftKey)) { e.preventDefault(); save(); }
    else if (e.key === 'Escape') { e.preventDefault(); if (!e.repeat) cancel(); }
  });
  // The Enter that ends a composition belongs to the input method. Some
  // browsers send a second Enter after it and others only its line break.
  input.addEventListener('beforeinput', (e) => {
    if (shift || (e.inputType !== 'insertLineBreak' && e.inputType !== 'insertParagraph')) return;
    e.preventDefault();
    save();
  });
  show(value);
  return {
    nodes: [box, error],
    input,
    show,
    fault,
    // put changes the typed text for the person, and back drops it.
    put(text) { input.value = text; fault(''); },
    back() { show(now ? now() : stored); },
    get stored() { return stored; },
    get typed() { return input.value !== shown; },
    // take reads what was typed as {error}, {same: true} or {value}. A text
    // that it accepts counts as shown and stored, so a second call writes
    // nothing and the value before it can be typed again.
    take() {
      if (input.value === shown) return { same: true };
      const got = parseInput(prop.type, input.value);
      fault(got.error || '');
      if (got.error) return got;
      shown = input.value;
      const before = stored;
      stored = got.value;
      return stored === before ? { same: true } : got;
    },
  };
}

// parts splits a date into its day and its time. A text that is no date has
// neither.
function parts(text) {
  const s = text.trim();
  return validDate(s) ? [s.slice(0, 10), s.slice(11)] : ['', ''];
}

// dateEntry is a text field with pickers for the day and the time. The text is
// the value, and a picker only changes its own part of the text. The group is
// one field: going from one part to another does not leave it.
function dateEntry(prop, value, { save, cancel, leave, now }) {
  const text = textEntry(prop, value, { save, cancel, now });
  const { input } = text;
  const day = h('input', { type: 'date', 'aria-label': 'Day', max: '9999-12-31' });
  const timed = h('input', { type: 'checkbox' });
  const time = h('input', { type: 'time', 'aria-label': 'Time of day' });
  // A press on a part that takes no focus, such as the word Time, gives it to
  // the nearest element around that does. That has to be the box.
  const box = h('div', { class: 'date-entry', tabindex: '-1' }, text.nodes, h('div', { class: 'date-parts' }, day, h('label', {}, timed, 'Time'), time));
  // A browser reports 0002, 0020 and 0202 while a person types the year 2026.
  const picked = () => (day.value.length === 10 && day.value >= '1000' ? day.value : '');
  const clock = () => time.value + (time.value.length === 5 ? ':00' : '');
  const put = (d, t) => text.put(d + (t && 'T' + t));
  const look = () => {
    const [d, t] = parts(input.value);
    if (d) timed.checked = t !== '';
    time.hidden = !timed.checked;
    time.setAttribute('step', t && !t.endsWith(':00') ? '1' : '60');
    day.value = d;
    time.value = t;
  };
  input.addEventListener('input', look);
  day.addEventListener('input', () => { if (picked()) put(picked(), clock()); });
  time.addEventListener('input', () => {
    const [d] = parts(input.value);
    if (d && time.value) put(d, clock());
  });
  timed.addEventListener('change', () => {
    time.hidden = !timed.checked;
    if (timed.checked) return;
    time.value = '';
    const [d] = parts(input.value);
    if (d) put(d, '');
  });
  // ahead tells whether a picker holds what the text does not have, such as a
  // time without a day, or a part of a year. The Time box holds nothing: it
  // stays ticked when the date goes.
  const ahead = () => {
    const [d, t] = parts(input.value);
    return day.value !== d || clock() !== t || day.validity.badInput || time.validity.badInput;
  };
  // The text field answers its own keys and stops them. The undo key on another
  // part first takes back what was typed or picked and not saved.
  box.addEventListener('keydown', (e) => {
    const act = e.key === 'Enter' ? save
      : e.key === 'Escape' ? () => { if (!e.repeat) cancel(); }
        : undoKey(e) === 'undo' && (text.typed || ahead()) ? () => { text.back(); timed.checked = false; look(); } : null;
    if (!act) return;
    e.preventDefault();
    act();
  });
  if (leave) {
    const left = () => { document.removeEventListener('pointerdown', outside, true); if (box.isConnected) leave(); };
    // The frame of its popover belongs to the field too.
    const outside = (e) => { if (!(box.closest('.db-pop') ?? box).contains(e.target)) left(); };
    box.addEventListener('focusin', () => document.addEventListener('pointerdown', outside, true));
    // Safari, and Firefox on macOS, give no focus to a checkbox or a button on a
    // click, so a focus that goes nowhere is no sign of leaving.
    box.addEventListener('focusout', (e) => { if (e.relatedTarget && !box.contains(e.relatedTarget)) left(); });
  }
  look();
  return {
    nodes: [box],
    input,
    show(next) { text.show(next); look(); },
    fault: text.fault,
    get stored() { return text.stored; },
    get typed() { return text.typed; },
    take: text.take,
  };
}

// optionFinder is a field that narrows a long list of options, or null for a
// short one. rows maps the id of an option to its row. A chosen option stays.
export function optionFinder(opts, rows, chosen) {
  if (opts.length < 10) return null;
  return h('input', {
    type: 'text', class: 'opt-find', 'aria-label': 'Find an option', placeholder: 'Find an option',
    oninput: (e) => {
      const want = fold(e.target.value.trim());
      for (const o of opts) rows.get(o.id).hidden = !chosen(o.id) && !fold(o.name).includes(want);
    },
    onkeydown: (e) => { if (e.key === 'Enter') e.preventDefault(); },
  });
}

// optionPicker edits a select or multi-select cell. A new option and the
// cell that uses it are one unit.
export function optionPicker(ctx, schema, prop, row, value, done) {
  const opts = optionsOf(schema, prop);
  const multi = prop.type === 'multi_select';
  const chosen = new Set(multi ? value || [] : value == null ? [] : [value]);
  const set = (next) => ctx.onOps([ops.setCell(schema, row, prop, next)]);
  const rows = new Map(opts.map((o) => [o.id, multi
    ? h('label', { class: 'mi' }, h('input', {
      type: 'checkbox', checked: chosen.has(o.id),
      onchange: (e) => {
        if (e.target.checked) chosen.add(o.id); else chosen.delete(o.id);
        set(opts.filter((x) => chosen.has(x.id)).map((x) => x.id));
      },
    }), optionChip(o))
    : h('button', { type: 'button', class: 'mi', role: 'menuitemradio', 'aria-checked': String(chosen.has(o.id)), onclick: () => { set(o.id); done?.(); } }, optionChip(o))]));
  const list = h('div', { class: 'db-menu', role: multi ? 'group' : 'menu', 'aria-label': prop.name }, [...rows.values()],
    multi ? null : h('button', { type: 'button', class: 'mi', role: 'menuitemradio', 'aria-checked': String(value == null), onclick: () => { set(null); done?.(); } }, 'No value'));
  const input = h('input', { type: 'text', 'aria-label': `New ${prop.name} option`, placeholder: 'New option' });
  const error = h('p', { class: 'db-error', role: 'alert' });
  input.addEventListener('keydown', (e) => {
    if (e.key !== 'Enter') return;
    e.preventDefault();
    const name = input.value;
    if (name.trim() === '' || [...name].length > MAX_NAME) { error.textContent = `Use 1 to ${MAX_NAME} characters.`; return; }
    if (opts.some((o) => o.name === name)) { error.textContent = 'Another option already has this name.'; return; }
    const { op } = ops.createOption(prop, name, COLORS[opts.length % COLORS.length]);
    const unit = newUnit();
    // The new option is named by its temporary name within the same action.
    const fresh = { tmp: op.ref };
    const cellValue = multi ? [...[...chosen].map((x) => optionRef(schema, x)).filter(Boolean), fresh] : fresh;
    ctx.onOps([{ ...op, unit_id: unit }, { op: 'set_cell', row: ref(row), cell: { property: ref(prop), value: cellValue }, unit_id: unit }]);
    done?.();
  });
  return h('div', {}, optionFinder(opts, rows, (id) => chosen.has(id)), list, h('div', { class: 'db-field' }, input, error));
}

// ---- Wire conversion ----

export function optionRef(schema, id) {
  for (const list of Object.values(schema.options)) {
    const o = list.find((x) => x.id === id);
    if (o) return ref(o);
  }
  return null;
}

export function propertyOf(schema, id) {
  return schema.properties.find((p) => p.id === id) || null;
}

export function titleProperty(schema) {
  return schema.properties.find((p) => p.type === 'title') || schema.properties[0];
}

export function cellToWire(schema, prop, value) {
  if (prop.type === 'select') return value == null ? null : optionRef(schema, value);
  if (prop.type === 'multi_select') return (value || []).map((id) => optionRef(schema, id)).filter(Boolean);
  return value;
}

function filterValueToWire(schema, prop, f) {
  if (!needsValue(f.op)) return undefined;
  if (prop.type === 'select' && f.op === 'is any of') return f.value.map((id) => optionRef(schema, id)).filter(Boolean);
  if (prop.type === 'select' || prop.type === 'multi_select') return optionRef(schema, f.value);
  return f.value;
}

export function defaultWidth(prop) {
  return prop.type === 'title' ? 240 : 180;
}

export function clampWidth(px) {
  return Math.max(MIN_WIDTH, Math.min(MAX_WIDTH, Math.round(px)));
}

// viewToWire encodes a view for set_view or create_view. Parts naming gone
// properties or options are dropped here; the server repairs the rest.
export function viewToWire(schema, view) {
  const prop = (id) => propertyOf(schema, id);
  const visible = view.visible.map(prop).filter(Boolean);
  const display = view.layout === 'kanban' && prop(view.groupBy)
    ? { layout: 'kanban', group_by: ref(prop(view.groupBy)), visible: visible.map(ref), show_empty: !!view.showEmpty }
    : {
      layout: 'table',
      visible: visible.map(ref),
      widths: visible.filter((p) => view.widths?.[p.id] != null)
        .map((p) => ({ property: ref(p), px: clampWidth(view.widths[p.id]) })),
    };
  if (display.layout === 'table' && !visible.some((p) => p.type === 'title')) display.visible.unshift(ref(titleProperty(schema)));
  return {
    name: view.name,
    display,
    sort: view.sort.filter((s) => prop(s.property)).map((s) => ({ property: ref(prop(s.property)), direction: s.direction })),
    filter: view.filter.filter((f) => prop(f.property)).map((f) => {
      const p = prop(f.property);
      const out = { property: ref(p), op: f.op };
      const value = filterValueToWire(schema, p, f);
      if (value !== undefined) out.value = value;
      return out;
    }),
  };
}

// ---- Operations ----

export const ops = {
  setCell: (schema, row, prop, value) => ({ op: 'set_cell', row: ref(row), cell: { property: ref(prop), value: cellToWire(schema, prop, value) } }),
  createRow(schema, view, cells = {}, before = null) {
    const id = newId('r_');
    return {
      op: {
        op: 'create_row', ref: id, proposed_id: id, database: ref(schema.database),
        cells: Object.entries(cells).map(([p, v]) => ({ property: ref(propertyOf(schema, p)), value: cellToWire(schema, propertyOf(schema, p), v) })),
        before: before ? ref(before) : null, view: ref(view),
      },
      id,
    };
  },
  moveRows: (rows, before) => ({ op: 'move_rows', rows: rows.map(ref), before: before ? ref(before) : null }),
  deleteRows: (rows) => ({ op: 'delete_rows', rows: rows.map(ref) }),
  createProperty(schema, definition) {
    const id = newId('pr_');
    return { op: { op: 'create_property', ref: id, proposed_id: id, database: ref(schema.database), definition }, id };
  },
  setProperty: (prop, definition, preview) => ({ op: 'set_property', property: ref(prop), definition, ...(preview ? { confirmed_preview: preview } : {}) }),
  deleteProperty: (prop) => ({ op: 'delete_property', property: ref(prop) }),
  createOption(prop, name, color) {
    const id = newId('o_');
    return { op: { op: 'create_option', ref: id, proposed_id: id, property: ref(prop), name, color }, id };
  },
  setOption: (o, name, color) => ({ op: 'set_option', option: ref(o), name, color }),
  deleteOption: (o) => ({ op: 'delete_option', option: ref(o) }),
  createView(schema, definition) {
    const id = newId('v_');
    return { op: { op: 'create_view', ref: id, proposed_id: id, database: ref(schema.database), definition }, id };
  },
  setView: (schema, view, def) => ({ op: 'set_view', view: ref(view), definition: viewToWire(schema, def) }),
  deleteView: (view) => ({ op: 'delete_view', view: ref(view) }),
};

export function definitionOf(prop, changes = {}) {
  const def = { name: changes.name ?? prop.name, type: changes.type ?? prop.type };
  if (def.type === 'number') def.format = changes.format ?? (prop.type === 'number' ? prop.format : 'plain') ?? 'plain';
  return def;
}

// filterDefaults gives a new row the values that make it match the view's
// `is` and `is checked` conditions (rule 11). The server applies the same
// defaults from create_row's view; the client uses them to know whether the
// new row will need retaining.
export function filterDefaults(schema, view) {
  const cells = {};
  for (const f of view.filter) {
    const p = propertyOf(schema, f.property);
    if (!p || p.type === 'title') continue;
    if (f.op === 'is checked') cells[p.id] = true;
    if (f.op === 'is' && p.type !== 'multi_select') cells[p.id] = f.value;
  }
  return cells;
}

// ---- Popovers ----

// openPopover shows content below anchor inside host; Escape and a press
// outside close it, Escape returning focus to the anchor. back gives the focus
// to what stands for an anchor that can be drawn again meanwhile, and closed
// runs when the popover goes away, for whatever reason.
export function openPopover(host, anchor, label, content, { back, closed } = {}) {
  closePopover(host);
  const pop = h('div', { class: 'db-pop', role: 'dialog', 'aria-label': label }, content);
  const close = () => closePopover(host, true);
  pop.addEventListener('keydown', (e) => { if (e.key === 'Escape') { e.preventDefault(); close(); } });
  host.append(pop);
  placePopover(pop, host, anchor);
  const outside = (e) => { if (!pop.contains(e.target) && !anchor.contains?.(e.target)) closePopover(host); };
  document.addEventListener('pointerdown', outside, true);
  host._dbPop = { pop, anchor, outside, back, closed };
  const first = pop.querySelector('input, select, button');
  if (first) first.focus();
  return pop;
}

export function closePopover(host, refocus = false) {
  const cur = host._dbPop;
  if (!cur) return;
  cur.pop.remove();
  document.removeEventListener('pointerdown', cur.outside, true);
  host._dbPop = null;
  cur.closed?.();
  if (!refocus) return;
  if (cur.back) cur.back(); else if (cur.anchor?.isConnected) cur.anchor.focus();
}

// popoverAnchor is the element whose popover is open in host, if any.
export const popoverAnchor = (host) => host._dbPop?.anchor ?? null;

// placePopover puts pop under its anchor, kept inside host's width.
function placePopover(pop, host, anchor) {
  if (!anchor.getBoundingClientRect || !host.getBoundingClientRect) return;
  const a = anchor.getBoundingClientRect();
  const r = host.getBoundingClientRect();
  pop.style.left = `${Math.max(0, Math.min(a.left - r.left, r.width - (pop.offsetWidth || 0)))}px`;
  pop.style.top = `${a.bottom - r.top + 4}px`;
}

export function fieldError(field, message) {
  field.setAttribute('aria-invalid', 'true');
  const box = field.parentNode?.querySelector('.db-error');
  if (box) box.textContent = message;
  field.focus();
}

// ---- Property controls ----

// Conversion asks the server what a type change would empty, shows that,
// and asks again on confirmation. If the answer changed, the person must
// confirm the new numbers; nothing is written in between (TECH 6). A newer
// question of the menu takes the place of a change that is not written yet.
export async function changeType(ctx, schema, prop, definition, ui) {
  let shown = await ctx.preview(ref(prop), definition);
  for (;;) {
    ui.show(conversionText(prop, definition, shown));
    if (!(await ui.confirm())) return false;
    const now = await ctx.preview(ref(prop), definition);
    if (now.preview === shown.preview && ui.newest()) {
      ctx.onOps([ops.setProperty(prop, definition, shown.preview)]);
      return true;
    }
    shown = now;
    ui.changed();
  }
}

export function conversionText(prop, def, p) {
  const parts = [`Change ${prop.name} from ${TYPE_NAMES[prop.type]} to ${TYPE_NAMES[def.type]}.`];
  parts.push(p.emptied ? `${p.emptied} ${p.emptied === 1 ? 'value' : 'values'} will be emptied.` : 'No values will be emptied.');
  if (p.options_created) parts.push(`${p.options_created} ${p.options_created === 1 ? 'option' : 'options'} will be created.`);
  if (prop.type === 'select' || prop.type === 'multi_select') {
    if (def.type !== 'select' && def.type !== 'multi_select') parts.push('Its options will be deleted.');
  }
  parts.push('The previous values stay in the revision closed just before the change.');
  return parts.join(' ');
}

export async function defaultPreview(property, definition) {
  const res = await fetch('/_notebook/api/conversion-preview', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Flats-Notebook': '1' },
    body: JSON.stringify({ property, definition }),
  });
  if (!res.ok) throw new Error(`preview failed: ${res.status}`);
  return res.json();
}

function uniqueName(names, base) {
  if (!names.includes(base)) return base;
  for (let i = 2; ; i++) if (!names.includes(`${base} ${i}`)) return `${base} ${i}`;
}

export function addProperty(ctx, schema, view) {
  const name = uniqueName(schema.properties.map((p) => p.name), 'Property');
  const { op, id } = ops.createProperty(schema, { name, type: 'text' });
  const definition = viewToWire(schema, view.def);
  definition.display.visible.push({ tmp: op.ref });
  const unit = newUnit();
  ctx.onOps([{ ...op, unit_id: unit }, { op: 'set_view', view: ref(view), definition, unit_id: unit }]);
  return id;
}

// lossText asks about a deletion and names what it takes away.
export function lossText(name, { rows, loading }) {
  const lost = rows ? `${rows} ${rows === 1 ? 'row loses' : 'rows lose'} a value.` : 'No rows lose a value.';
  return `Delete “${name}”? ${lost}${loading ? ' Rows are still loading, so there may be more.' : ''}`;
}

// confirmLoss resolves to whether the person agreed to a number of rows that
// still holds. A changed number is shown and asked again, as for a type.
export async function confirmLoss(name, count, ui) {
  let shown = count();
  for (;;) {
    ui.show(lossText(name, shown));
    if (!(await ui.confirm())) return false;
    const now = count();
    if (now.rows === shown.rows) return true;
    shown = now;
    ui.changed?.();
  }
}

// questions is the place in a menu for one open question. A new question
// answers the one before it with no, also when that one still waits for its
// text. Cancel gives the focus back to the control that asked, so Escape
// still closes the menu. dropped is the notice for a person who said yes when
// the change is not made and the menu does not show the question any more.
function questions(status) {
  const box = h('div', { class: 'db-confirm' });
  let answer = null;
  let latest = null;
  const settle = (yes) => { const done = answer; answer = null; box.replaceChildren(); done?.(yes); };
  const ask = (yes, from, dropped) => {
    status.textContent = '';
    settle(false);
    const mine = latest = {};
    let agreed = false;
    return {
      show(text) {
        if (latest !== mine) return;
        box.append(h('p', { role: 'alert' }, text),
          h('button', { type: 'button', class: 'btn primary', onclick: () => { agreed = true; settle(true); } }, yes),
          h('button', { type: 'button', class: 'btn', onclick: () => { settle(false); from.focus(); } }, 'Cancel'));
        box.querySelector('button').focus();
      },
      newest: () => latest === mine,
      confirm: () => (latest === mine ? new Promise((resolve) => { answer = resolve; }) : Promise.resolve(false)),
      // The status line belongs to the newest question too, and only an open
      // menu shows it.
      say(text) {
        if (latest === mine && box.isConnected) status.textContent = text;
        else if (agreed) toast(dropped);
      },
      changed() { this.say('The values changed while you were deciding. Check the new numbers.'); },
    };
  };
  return { box, ask };
}

function nameInput(label, value, commit) {
  const input = h('input', { type: 'text', 'aria-label': label, value });
  const error = h('p', { class: 'db-error', role: 'alert' });
  const save = () => {
    const v = input.value;
    if (v === value) return;
    if (v.trim() === '') { fieldError(input, 'A name cannot be empty.'); error.textContent = 'A name cannot be empty.'; return; }
    if (codePoints(v) > MAX_NAME) { error.textContent = `Use at most ${MAX_NAME} characters.`; fieldError(input, error.textContent); return; }
    const refused = commit(v);
    if (refused) { error.textContent = refused; fieldError(input, refused); return; }
    value = v;
    input.removeAttribute('aria-invalid');
    error.textContent = '';
  };
  input.addEventListener('change', save);
  input.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); save(); } });
  return h('div', { class: 'db-field' }, input, error);
}

function optionsEditor(ctx, schema, prop, remove) {
  const list = schema.options[prop.id] || [];
  const names = list.map((o) => o.name);
  return h('div', { class: 'db-options', role: 'group', 'aria-label': `${prop.name} options` },
    list.map((o) => h('div', { class: 'db-option' },
      h('span', { class: 'opt ' + o.color }, o.name),
      nameInput(`Rename option ${o.name}`, o.name, (v) => (names.includes(v) ? 'Another option already has this name.' : (ctx.onOps([ops.setOption(o, v, o.color)]), null))),
      h('select', { 'aria-label': `Color of ${o.name}`, onchange: (e) => ctx.onOps([ops.setOption(o, o.name, e.target.value)]) },
        COLORS.map((c) => h('option', { value: c, selected: c === o.color }, c))),
      h('button', { type: 'button', class: 'btn', 'aria-label': `Delete option ${o.name}`, onclick: (e) => remove(o, e.currentTarget) }, 'Delete'))),
    h('button', {
      type: 'button', class: 'btn',
      onclick: () => {
        const name = uniqueName(names, 'Option');
        ctx.onOps([ops.createOption(prop, name, COLORS[list.length % COLORS.length]).op]);
      },
    }, 'Add option'));
}

// propertyMenu holds what a view does with the property, as ui.items of
// [label, action], and rename, type and format, options and deletion.
export function propertyMenu(ctx, schema, prop, ui) {
  const isTitle = prop.type === 'title';
  const names = schema.properties.filter((p) => p !== prop).map((p) => p.name);
  const status = h('p', { class: 'db-status', role: 'status' });
  const question = questions(status);
  // The type can have changed since the menu opened, so only the value counts.
  const holds = (value) => value != null && value !== '' && value !== false && !(Array.isArray(value) && !value.length);
  // An answer can come after the menu closed, and then another one may be open.
  const close = () => { if (menu.isConnected) ui?.close?.(); };
  const remove = async (e) => {
    if (!(await confirmLoss(prop.name, () => ctx.losing((cells) => holds(cells[prop.id])), question.ask('Delete', e.currentTarget)))) return;
    ctx.onOps([ops.deleteProperty(prop)], `Property “${prop.name}” deleted.`);
    close();
  };
  const removeOption = async (o, from) => {
    const chosen = (value) => (Array.isArray(value) ? value.includes(o.id) : value === o.id);
    if (!(await confirmLoss(o.name, () => ctx.losing((cells) => chosen(cells[prop.id])), question.ask('Delete', from)))) return;
    ctx.onOps([ops.deleteOption(o)], `Option “${o.name}” deleted.`);
    close();
  };
  const typeSel = isTitle ? null : h('select', { 'aria-label': 'Type' }, TYPES.map((t) => h('option', { value: t, selected: t === prop.type }, TYPE_NAMES[t])));
  if (typeSel) typeSel.value = prop.type;
  if (typeSel) {
    // A type that was picked later owns the field, so an earlier one that
    // ends without a change leaves it alone.
    let picks = 0;
    typeSel.addEventListener('change', () => {
      const pick = ++picks;
      const def = definitionOf(prop, { type: typeSel.value });
      const asked = question.ask('Change type', typeSel, `The type of “${prop.name}” was not changed.`);
      changeType(ctx, schema, prop, def, asked).then((done) => {
        if (done) close();
        else if (pick === picks) typeSel.value = prop.type;
      }).catch(() => {
        if (pick === picks) typeSel.value = prop.type;
        asked.say('The change could not be previewed. Try again.');
      });
    });
  }
  const formatSel = prop.type === 'number'
    ? h('select', { 'aria-label': 'Number format', onchange: (e) => ctx.onOps([ops.setProperty(prop, definitionOf(prop, { format: e.target.value }))]) },
      Object.entries(FORMATS).map(([k, v]) => h('option', { value: k, selected: k === (prop.format || 'plain') }, v)))
    : null;
  const menu = h('div', { class: 'db-menu' },
    h('p', { class: 'db-form-head' }, prop.name),
    ui?.items ? [
      h('div', { class: 'db-actions' }, ui.items.map(([label, action]) => h('button', { type: 'button', class: 'mi', onclick: action }, label))),
      h('p', { class: 'note' }, 'Everyone sees this view’s sort and filter.'),
    ] : null,
    nameInput('Property name', prop.name, (v) => (names.includes(v) ? 'Another property already has this name.' : (ctx.onOps([ops.setProperty(prop, definitionOf(prop, { name: v }))]), null))),
    isTitle ? h('p', { class: 'note' }, 'The title property is always first. Its type cannot change and it cannot be deleted.') : typeSel,
    question.box, formatSel,
    prop.type === 'select' || prop.type === 'multi_select' ? optionsEditor(ctx, schema, prop, removeOption) : null,
    isTitle ? null : h('button', { type: 'button', class: 'btn danger', onclick: remove }, 'Delete property'),
    status);
  return menu;
}

// ---- View controls ----

export function newTableDefinition(schema, name) {
  return { name, layout: 'table', visible: schema.properties.map((p) => p.id), widths: {}, groupBy: null, showEmpty: false, sort: [], filter: [] };
}

export function viewMenu(ctx, schema, views, view, ui) {
  const def = view.def;
  const write = ui.write;
  const selects = schema.properties.filter((p) => p.type === 'select');
  const names = views.filter((v) => v !== view).map((v) => v.def.name);
  const visibleBox = h('fieldset', { class: 'db-visible' }, h('legend', {}, 'Shown properties'),
    schema.properties.map((p) => {
      const locked = p.type === 'title' && def.layout === 'table';
      return h('label', {}, h('input', {
        type: 'checkbox', checked: def.visible.includes(p.id), disabled: locked,
        onchange: (e) => write((current) => ({ ...current, visible: e.target.checked ? [...new Set([...current.visible, p.id])] : current.visible.filter((id) => id !== p.id) })),
      }), p.name, locked ? ' (always shown)' : '');
    }));
  const kanban = def.layout === 'kanban'
    ? [h('label', {}, 'Group by ', h('select', { 'aria-label': 'Group by', onchange: (e) => write((current) => ({ ...current, groupBy: e.target.value })) },
      selects.map((p) => h('option', { value: p.id, selected: p.id === def.groupBy }, p.name)))),
    h('label', {}, h('input', { type: 'checkbox', checked: def.showEmpty, onchange: (e) => write((current) => ({ ...current, showEmpty: e.target.checked })) }), 'Show empty columns')]
    : [];
  return h('div', { class: 'db-menu' },
    h('p', { class: 'db-form-head' }, 'View'),
    nameInput('View name', def.name, (v) => (names.includes(v) ? 'Another view already has this name.' : (write((current) => ({ ...current, name: v })), null))),
    kanban, visibleBox,
    h('button', {
      type: 'button', class: 'btn danger', disabled: views.length <= 1,
      title: views.length <= 1 ? 'A database keeps at least one view.' : null,
      onclick: () => { if (views.length > 1) { ctx.onOps([ops.deleteView(view)], `View “${def.name}” deleted.`); ui?.close?.(); } },
    }, 'Delete view'),
    views.length <= 1 ? h('p', { class: 'note' }, 'A database keeps at least one view.') : null);
}

export function addViewMenu(ctx, schema, views, onCreated) {
  const names = views.map((v) => v.def.name);
  const group = schema.properties.find((p) => p.type === 'select');
  const create = (def) => {
    const { op, id } = ops.createView(schema, viewToWire(schema, def));
    ctx.onOps([op]);
    onCreated?.(id);
  };
  return h('div', { class: 'db-menu', role: 'menu' },
    h('p', { class: 'db-form-head' }, 'New view'),
    h('button', { type: 'button', role: 'menuitem', class: 'mi', onclick: () => create(newTableDefinition(schema, uniqueName(names, 'Table'))) }, 'Table'),
    group
      ? h('button', {
        type: 'button', role: 'menuitem', class: 'mi',
        onclick: () => create({ ...newTableDefinition(schema, uniqueName(names, `By ${group.name}`)), layout: 'kanban', groupBy: group.id, visible: schema.properties.filter((p) => p.type !== 'title').map((p) => p.id), showEmpty: true }),
      }, 'Kanban')
      : h('p', { class: 'note' }, 'A kanban needs a select property.'));
}
