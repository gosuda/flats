// The row panel shows one database row as a list of its properties, with an
// editor for each, beside the page or over it on narrow screens (rule 12).
//
// The app decides which row is open and gives the panel what to show:
//   update({id, state, row, schema, readOnly, visible, presence, prev, next, view, loading})
// state is 'row', 'loading', 'deleted' or 'none'; visible is the set of
// property ids to list, or null for all. view and loading are for the text of
// the row, which app.body shows below the properties (rowbody.js). The app
// calls leave before it opens another row. The panel calls the app for
// everything else: app.close(), app.step(id), app.copyLink(), app.remove(),
// app.submit(ops), app.offer(property, text), app.announce(text), and
// app.resized() when it changed its width.
//
// A text that a person typed is never dropped without a word: leaving the row
// saves what fits its type and offers the rest back (rule 32).
'use strict';


import { h, ops, cellDisplay, titleProperty, optionPicker, openPopover, closePopover, popoverAnchor, optionsOf, valueEntry, TYPED } from './dbschema.js';
import { isEmpty } from './query-worker.js';
import { reconcile } from './virtual.js';
import { icon, plural } from './dom.js';

const GONE = {
  deleted: 'This row was deleted.',
  none: 'This page has no such row. It may have been deleted, or moved to another page with its database.',
};

// WIDE is where the browser keeps whether the panel takes the place of the page.
const WIDE = 'flats-notebook-row-wide';

export class RowPanel {
  constructor(el, app) {
    this.el = el;
    this.app = app;
    this.model = null;
    this.fields = new Map(); // property id -> field
    this.folded = null;      // ids of the properties that were empty when the row opened
    this.unfolded = false;
    const button = (name, label, onclick) => h('button', { type: 'button', class: 'btn icon', 'aria-label': label, title: label, onclick }, icon(name));
    this.prevBtn = button('up', 'Previous row', () => this.#step(this.model.prev));
    this.nextBtn = button('down', 'Next row', () => this.#step(this.model.next));
    this.wideBtn = button('wide', 'Full width', () => {
      this.#widen(!this.wide);
      try { localStorage.setItem(WIDE, String(this.wide)); } catch { /* It lasts as long as this page. */ }
      app.resized();
    });
    this.linkBtn = button('link', 'Copy link', () => app.copyLink());
    this.deleteBtn = button('trash', 'Delete row', () => app.remove());
    this.notices = h('div', { class: 'rowpanel-notices' });
    this.note = h('p', { class: 'note' });
    this.main = h('div', { class: 'rowpanel-fields' });
    this.foldText = h('span');
    this.foldBtn = h('button', { type: 'button', class: 'rowpanel-fold', onclick: () => { this.unfolded = !this.unfolded; this.#arrange(); } }, icon('chev'), this.foldText);
    this.rest = h('div', { class: 'rowpanel-fields' });
    this.body = h('div', { class: 'rowpanel-inner' }, this.note, this.main, this.foldBtn, this.rest, app.body.el);
    el.append(
      h('div', { class: 'rowpanel-head' }, this.prevBtn, this.nextBtn, h('span', { class: 'rowpanel-gap' }), this.wideBtn, this.linkBtn, this.deleteBtn, button('close', 'Close', () => app.close())),
      this.notices,
      h('div', { class: 'rowpanel-body' }, this.body));
    el.addEventListener('keydown', (e) => this.#key(e));
    let wide = null;
    try { wide = localStorage.getItem(WIDE); } catch { /* A browser can refuse its storage. */ }
    this.#widen(wide === 'true');
  }

  // #widen gives the panel the place of the page, or sets it beside the page.
  #widen(wide) {
    this.wide = wide;
    this.el.classList.toggle('wide', wide);
    this.wideBtn.setAttribute('aria-pressed', String(wide));
  }

  // typed tells whether a field holds text that is not saved.
  get typed() { return [...this.fields.values()].some((f) => f.entry?.typed); }

  focus() { this.el.focus(); }

  update(m) {
    const inside = this.el.contains(document.activeElement);
    if (this.model?.id !== m.id) { this.#clear(); this.folded = null; this.unfolded = false; }
    this.model = m;
    if (m.state === 'row') this.#fields();
    else if (m.state !== 'loading' || !this.typed) {
      for (const f of this.fields.values()) this.#offer(f);
      this.#clear();
    }
    const text = m.state === 'loading' ? 'Loading…' : GONE[m.state] || '';
    if (this.note.textContent !== text) {
      this.note.textContent = text;
      if (GONE[m.state]) this.app.announce(text);
    }
    this.note.hidden = !text;
    if (m.state === 'row') this.app.body.show(m.view, m.id, m); else this.app.body.gone();
    this.#head();
    // A browser takes the focus from an element that got hidden only later.
    if (inside && (!this.el.contains(document.activeElement) || document.activeElement.closest('[hidden]'))) this.focus();
  }

  // leave saves what was typed and fits, and offers the rest back. It never
  // waits for the person, and a second call finds nothing to do.
  leave() {
    for (const f of this.fields.values()) if (!this.#save(f)) this.#offer(f);
  }

  // close empties the panel. The app has called leave.
  close() {
    this.#clear();
    this.app.body.clear();
    this.model = null;
  }

  #clear() {
    closePopover(this.body);
    this.fields.clear();
    this.main.replaceChildren();
    this.rest.replaceChildren();
    this.foldBtn.hidden = true;
  }

  #head() {
    const m = this.model;
    this.el.setAttribute('aria-label', m.row ? `Row: ${m.row.cells[titleProperty(m.schema).id] || 'Untitled'}` : 'Row');
    this.el.setAttribute('data-row', m.id);
    // An unavailable button stays focusable, so the focus is not lost at an end.
    for (const [btn, id] of [[this.prevBtn, m.prev], [this.nextBtn, m.next]]) {
      if (id) btn.removeAttribute('aria-disabled'); else btn.setAttribute('aria-disabled', 'true');
    }
    this.deleteBtn.hidden = m.readOnly || !m.row;
    this.linkBtn.hidden = !m.row;
  }

  #step(id) { if (id) this.app.step(id); }

  #key(e) {
    if (e.key !== 'Escape' || e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
    e.preventDefault();
    if (!e.repeat) this.#back(); // one key press is one step
  }

  // #back takes one step out: of a picker that the focus has left, else of
  // what was typed in the field entry, else of the panel.
  #back(entry = null, value = null) {
    if (popoverAnchor(this.body)) closePopover(this.body);
    else if (entry?.typed) entry.show(value);
    else this.app.close();
  }

  // ---- fields ----

  #fields() {
    const { schema, row, visible, readOnly } = this.model;
    const title = titleProperty(schema);
    const props = [title, ...schema.properties.filter((p) => p !== title && (!visible || visible.has(p.id)))];
    const empty = (p) => p !== title && isEmpty(p.type, row.cells[p.id]);
    this.folded ??= new Set(props.filter(empty).map((p) => p.id));
    const old = this.fields;
    this.fields = new Map(props.map((p) => {
      const f = old.get(p.id);
      // Another type or incarnation is another property, with a new editor.
      const kind = [p.type, readOnly].join();
      if (f && f.kind === kind && sameInc(f.prop.inc, p.inc)) { f.prop = p; return [p.id, f]; }
      return [p.id, this.#field(p, kind)];
    }));
    for (const f of old.values()) {
      if (this.fields.get(f.prop.id) === f) continue;
      this.#offer(f);
      if (f.control && popoverAnchor(this.body) === f.control) closePopover(this.body);
    }
    for (const f of this.fields.values()) this.#show(f);
    this.#arrange();
  }

  // #arrange puts the fields that were empty when the row opened under the
  // fold line. While the fold is closed, one that gets a value moves above it
  // and stays there, so it does not leave a person who then edits it.
  #arrange() {
    const { row } = this.model;
    const all = [...this.fields.values()];
    if (!this.unfolded) for (const f of all) if (row && !isEmpty(f.prop.type, row.cells[f.prop.id])) this.folded.delete(f.prop.id);
    const under = all.filter((f) => this.folded?.has(f.prop.id));
    reconcile(this.main, all.filter((f) => !under.includes(f)).map((f) => f.el));
    reconcile(this.rest, under.map((f) => f.el));
    this.rest.hidden = !this.unfolded;
    this.foldBtn.hidden = !under.length;
    this.foldBtn.setAttribute('aria-expanded', String(this.unfolded));
    this.foldText.textContent = plural(under.length, 'empty property', 'empty properties');
  }

  // #field builds the editor of p. value is the newest value of the store,
  // which a field with typed text does not show, and set shows a value.
  #field(p, kind) {
    const f = { prop: p, kind, row: this.model.row.inc, value: null, sig: null, entry: null, set: null };
    const value = h('div', { class: 'rowpanel-value' });
    const display = (el) => (v) => el.replaceChildren(cellDisplay(this.model.schema, f.prop, v) ?? h('span', { class: 'empty' }, 'Empty'));
    if (this.model.readOnly) f.set = display(value);
    else if (TYPED.has(p.type)) {
      const save = () => this.#save(f);
      const entry = valueEntry(p, null, { save, leave: save, cancel: () => this.#back(entry, f.value), now: () => f.value });
      const link = h('span', { class: 'rowpanel-link' });
      value.append(...entry.nodes, link);
      f.entry = entry;
      f.set = (v) => {
        this.#refresh(f);
        link.replaceChildren(...(p.type === 'url' && v != null ? openLink(v) : []));
      };
    } else if (p.type === 'checkbox') {
      f.control = h('input', { type: 'checkbox', onchange: () => this.#write(f, f.control.checked) });
      f.set = (v) => { f.control.checked = v === true; };
      value.append(f.control);
    } else {
      f.control = h('button', { type: 'button', class: 'rowpanel-pick', 'aria-haspopup': 'dialog', onclick: () => this.#pick(f) });
      f.set = display(f.control);
      value.append(f.control);
    }
    f.name = h('span', { class: 'rowpanel-name' });
    f.who = h('span', { class: 'presence' });
    f.el = h('div', { class: 'rowpanel-field' + (p.type === 'title' ? ' title' : ''), 'data-prop': p.id, role: 'group' }, h('div', { class: 'rowpanel-label' }, f.name, f.who), value);
    return f;
  }

  #show(f) {
    const { schema, row, presence } = this.model;
    // What was typed or picked for a row that left stays out of the one that
    // came back (rule 33).
    if (!sameInc(f.row, row.inc)) this.#offer(f);
    f.row = row.inc;
    f.name.textContent = f.prop.name;
    f.el.setAttribute('aria-label', f.prop.name);
    const who = presence.filter((e) => e.edit.property?.id === f.prop.id).map((e) => e.label);
    f.who.textContent = who.length ? `${who.join(', ')} editing` : '';
    f.who.hidden = !who.length;
    f.value = row.cells[f.prop.id] ?? null;
    // The name of a picker replaces its content for a screen reader, so it
    // holds the chosen options too.
    const chosen = PICKED.has(f.prop.type) ? optionsOf(schema, f.prop).filter((o) => [f.value].flat().includes(o.id)).map((o) => o.name).join(', ') || 'Empty' : '';
    (f.entry?.input ?? f.control)?.setAttribute('aria-label', f.prop.name + (chosen && `: ${chosen}`));
    // An unchanged value keeps its nodes, and with them the focus on a link.
    const sig = JSON.stringify([f.value, f.prop.format, schema.options[f.prop.id]]);
    if (f.sig !== sig) { f.sig = sig; f.set(f.value); }
  }

  // #refresh shows the newest value unless something is typed or picked over it.
  #refresh(f) { if (!f.entry.begun) f.entry.show(f.value); }

  // #save writes what was typed in f. It returns false when that is not
  // possible now, and the text stays in the field.
  #save(f) {
    if (!f.entry) return true;
    if (!f.entry.typed) { f.entry.show(f.value); return true; }
    if (this.model.state !== 'row' || this.model.readOnly) return false;
    const got = f.entry.take();
    if (got.error) return false;
    if (got.same) f.entry.show(f.value); else this.#write(f, got.value);
    return true;
  }

  #write(f, value) {
    const { schema, row } = this.model;
    if (row) this.app.submit([ops.setCell(schema, row, f.prop, value)]);
    else f.sig = null; // the control shows the value again when the row is back
  }

  #pick(f) {
    const { schema, row } = this.model;
    if (row) openPopover(this.body, f.control, f.prop.name, optionPicker({ onOps: (list) => this.app.submit(list) }, schema, f.prop, row, f.value, () => closePopover(this.body, true)));
  }

  // #offer hands typed text back that cannot be saved, and takes it out of
  // the field, so it is offered once. A picked part is no text, and only goes.
  #offer(f) {
    if (!f.entry?.begun) return;
    const { typed, input: { value: text } } = f.entry;
    f.entry.show(f.value);
    if (typed) this.app.offer(f.prop, text);
  }
}

const PICKED = new Set(['select', 'multi_select']);

// An item that this tab made has no incarnation until the host confirms it.
const sameInc = (a, b) => a === b || a === '0';

// openLink is the link of a URL field, or nothing for an address that is not
// safe to open.
function openLink(value) {
  const a = cellDisplay({ options: {} }, { type: 'url' }, value);
  if (a.tagName !== 'A') return [];
  a.setAttribute('aria-label', `Open ${value}`);
  a.replaceChildren('Open');
  return [a];
}
