// The views of a database: the tabs and their menu, the settings of a view, a
// new view, and the order of its columns and shown properties. A form stays
// open while others change the view, so everything here reads the view and the
// schema again on each press. It gets
//   ctx.now()       {schema, views, view}: what is there at this moment
//   ctx.write(def)  writes the open view and leaves the form open
//   ctx.close()     closes the form and gives the focus back
//   ctx.own         a word that only this table has, for what is dragged in it
//   ctx.places      Map of view id -> Map of property id -> {order, width}: where
//                   this tab hid a property, and how wide it was
// and from the app what table.js documents.
'use strict';

import { h, ops, ref, propertyOf, titleProperty, viewToWire, nameInput, uniqueName, newUnit, nameFault, lineList, moved, TYPES, TYPE_NAMES, MAX_NAME } from './dbschema.js';

const MAX_VIEWS = 10;
const MAX_PROPERTIES = 32;

// ---- Order ----

// dropped gives list with id in the place before or after another one, or null
// if one of the two is not in the list any more.
export function dropped(list, id, target, side) {
  if (!list.includes(id)) return null;
  const out = list.filter((x) => x !== id);
  if (!out.includes(target)) return null; // also if that is the moved one
  out.splice(out.indexOf(target) + (side === 'after' ? 1 : 0), 0, id);
  return out;
}

// shownIds lists the shown properties in their order. A table always shows the
// title.
export function shownIds(schema, def) {
  const out = def.visible.filter((id) => propertyOf(schema, id));
  const title = titleProperty(schema)?.id;
  return def.layout === 'kanban' || !title || out.includes(title) ? out : [title, ...out];
}

// putBack shows id behind the nearest one that stands before it in order, else
// first.
const putBack = (shown, id, order) => {
  const before = order.slice(0, order.indexOf(id)).reverse().find((x) => shown.includes(x));
  return shown.toSpliced(shown.indexOf(before) + 1, 0, id);
};

const allIds = (schema) => schema.properties.map((p) => p.id);

export function hideProperties(ctx, ids) {
  const { schema, view: { id, def } } = ctx.now();
  const shown = shownIds(schema, def);
  if (!ctx.places.has(id)) ctx.places.set(id, new Map());
  for (const p of ids) if (shown.includes(p)) ctx.places.get(id).set(p, { order: shown, width: def.widths[p] });
  ctx.write({ ...def, visible: shown.filter((p) => !ids.includes(p)) });
}

// widthsWith gives the widths of a view when it shows ids again.
function widthsWith(ctx, { id: view, def }, ids) {
  const places = ctx.places.get(view);
  const back = ids.filter((id) => places?.get(id)?.width != null).map((id) => [id, places.get(id).width]);
  return { ...def.widths, ...Object.fromEntries(back) };
}

function showProperty(ctx, id) {
  const { schema, view } = ctx.now();
  const { order = allIds(schema) } = ctx.places.get(view.id)?.get(id) ?? {};
  ctx.write({ ...view.def, visible: putBack(shownIds(schema, view.def), id, order), widths: widthsWith(ctx, view, [id]) });
}

function showAll(ctx) {
  const { schema, view } = ctx.now();
  const order = allIds(schema);
  const shown = shownIds(schema, view.def);
  const visible = order.reduce((out, id) => (out.includes(id) ? out : putBack(out, id, order)), shown);
  ctx.write({ ...view.def, visible, widths: widthsWith(ctx, view, order.filter((id) => !shown.includes(id))) });
}

// forgetPlaces drops the places of properties that are shown again.
export function forgetPlaces(places, views) {
  for (const { id, def } of views) for (const p of def.visible) places.get(id)?.delete(p);
}

// ---- The tabs ----

// copyName is the name of a view with the next free number. A number at its
// end counts up only if a view with the name before the number exists.
export function copyName(name, names) {
  const [, before, number] = /^(.+) (\d{1,9})$/su.exec(name) ?? [];
  const counts = names.includes(before);
  for (let n = counts ? Number(number) + 1 : 2; ; n++) {
    const tail = ` ${n}`;
    const out = [...(counts ? before : name)].slice(0, MAX_NAME - tail.length).join('') + tail;
    if (!names.includes(out)) return out;
  }
}

// tabBar draws the tabs of the views. ui.select(id, how) opens a view,
// ui.menu(tab) opens the menu of the open one at its tab, and ui.order(ids, id)
// writes an order after the view id has moved.
export function tabBar(ctx, ui) {
  const { views, view } = ctx.now();
  const bar = h('div', { class: 'views', role: 'tablist', 'aria-label': 'Views' }, views.map((v) => {
    const open = v === view;
    return h('button', {
      type: 'button', class: 'vtab', role: 'tab', 'data-view': v.id, 'aria-selected': String(open), tabindex: open ? '0' : '-1',
      'aria-haspopup': open ? 'menu' : null, draggable: ui.readOnly || views.length < 2 ? null : 'true',
      onclick: (e) => (open ? ui.menu(e.currentTarget) : ui.select(v.id)),
      oncontextmenu: (e) => { const tab = e.currentTarget; e.preventDefault(); ui.select(v.id); ui.menu(tab); },
      onkeydown: (e) => {
        if (e.altKey || e.ctrlKey || e.metaKey) return;
        if (e.key === 'ArrowDown') { e.preventDefault(); ui.menu(e.currentTarget); }
        const to = views[views.indexOf(v) + { ArrowRight: 1, ArrowLeft: -1 }[e.key]];
        if (to) { e.preventDefault(); ui.select(to.id, { replace: true }); }
      },
    }, v.def.name);
  }));
  sortable(bar, '.vtab', 'view', ctx.own, (id, target, side) => ui.order(dropped(ctx.now().views.map((v) => v.id), id, target, side), id));
  return bar;
}

// sortable lets a person drag the elements of a list that match selector. Each
// has its id in the data attribute key. own is in the type of what is dragged,
// so a list takes nothing from another table, page or window. drop(id, target,
// side) gets the place.
export function sortable(host, selector, key, own, drop) {
  const type = `text/x-notebook-${key}-${own}`;
  const mark = (el, side) => {
    for (const x of host.querySelectorAll('[data-drop]')) if (x !== el) x.removeAttribute('data-drop');
    if (el) el.dataset.drop = side;
  };
  const sideOf = (e, el) => {
    const r = el.getBoundingClientRect();
    return e.clientX < r.left + r.width / 2 ? 'before' : 'after';
  };
  host.addEventListener('dragstart', (e) => {
    const el = e.target.closest?.(selector);
    if (!el || e.defaultPrevented) return;
    e.dataTransfer?.setData(type, el.dataset[key]);
    if (e.dataTransfer) e.dataTransfer.effectAllowed = 'move';
  });
  host.addEventListener('dragover', (e) => {
    const el = e.target.closest?.(selector);
    if (!el || ![...(e.dataTransfer?.types ?? [])].includes(type)) return;
    e.preventDefault();
    mark(el, sideOf(e, el));
  });
  host.addEventListener('dragleave', (e) => { if (!host.contains(e.relatedTarget)) mark(null); });
  host.addEventListener('dragend', () => mark(null));
  host.addEventListener('drop', (e) => {
    const el = e.target.closest?.(selector);
    const id = e.dataTransfer?.getData(type);
    if (!el || !id) return;
    e.preventDefault();
    e.stopPropagation();
    drop(id, el.dataset[key], sideOf(e, el));
  });
}

// menu is a list of actions as [label, action], with the arrow keys.
export function menu(label, items) {
  const list = h('div', { class: 'db-menu db-actions', role: 'menu', 'aria-label': label },
    items.map(([text, act, danger]) => h('button', { type: 'button', role: 'menuitem', class: danger ? 'mi danger' : 'mi', onclick: act }, text)));
  list.addEventListener('keydown', (e) => {
    const all = [...list.children];
    const at = all.indexOf(document.activeElement);
    const to = { ArrowDown: at + 1, ArrowUp: at - 1, Home: 0, End: -1 }[e.key];
    if (to === undefined) return;
    e.preventDefault();
    all.at(to % all.length).focus();
  });
  return list;
}

// ---- The settings of a view ----

// viewMenu gives the form and what brings it in line with the view of now.
export function viewMenu(ctx, ui) {
  const { def } = ctx.now().view;
  const change = (part) => ctx.write({ ...ctx.now().view.def, ...part });
  const names = () => ctx.now().views.map((v) => v.def.name);
  const name = nameInput('View name', def.name, (v) => (names().includes(v) ? 'Another view already has this name.' : (change({ name: v }), null)));
  const list = h('div', { class: 'db-lines' });
  const show = lineList(list, (id) => {
    const text = h('span', {});
    const box = h('input', { type: 'checkbox', onchange: () => (box.checked ? showProperty(ctx, id) : hideProperties(ctx, [id])) });
    return {
      el: h('div', { class: 'db-line' }, h('label', {}, box, text)),
      show({ prop, shown, locked }) {
        text.textContent = prop.name + (locked ? ' (always shown)' : '');
        box.checked = shown;
        box.disabled = locked;
      },
    };
  }, (id, step) => {
    const { schema: s, view: v } = ctx.now();
    const next = moved(shownIds(s, v.def), id, step);
    if (!next) return;
    change({ visible: next });
    ctx.announce(`${propertyOf(s, id).name} is now property ${next.indexOf(id) + 1} of ${next.length}.`);
  });
  const group = h('select', { 'aria-label': 'Group by', onchange: () => change({ groupBy: group.value }) });
  const empty = h('input', { type: 'checkbox', onchange: () => change({ showEmpty: empty.checked }) });
  const by = h('label', {}, 'Group by ', group);
  const wrap = h('input', { type: 'checkbox', onchange: () => change({ wrap: wrap.checked }) });
  const wrapText = h('label', {}, wrap, 'Wrap text');
  const showEmpty = h('label', {}, empty, def.layout === 'kanban' ? 'Show empty columns' : 'Show empty groups');
  const needs = h('p', { class: 'note' }, 'Grouping needs a select property.');
  const remove = h('button', { type: 'button', class: 'btn danger', onclick: ui.remove }, 'Delete view');
  const only = h('p', { class: 'note' }, 'A database keeps at least one view.');
  let listed = '';
  const update = () => {
    const { schema: s, views, view: v } = ctx.now();
    const shown = shownIds(s, v.def);
    const hidden = allIds(s).filter((id) => !shown.includes(id));
    name.show(v.def.name);
    show([...shown, ...hidden].map((id) => {
      const prop = propertyOf(s, id);
      return { id, name: prop.name, prop, shown: shown.includes(id), locked: prop.type === 'title' && v.def.layout === 'table' };
    }), shown.length);
    const selects = s.properties.filter((p) => p.type === 'select').map((p) => [p.id, p.name]);
    const choices = v.def.layout === 'kanban' ? selects : [['', 'None'], ...selects];
    if (listed !== JSON.stringify(choices)) group.replaceChildren(...choices.map(([id, text]) => h('option', { value: id }, text)));
    listed = JSON.stringify(choices);
    group.value = v.def.groupBy ?? '';
    empty.checked = v.def.showEmpty;
    wrap.checked = v.def.wrap;
    wrapText.hidden = v.def.layout === 'kanban';
    by.hidden = !selects.length;
    showEmpty.hidden = !v.def.groupBy;
    needs.hidden = selects.length > 0;
    remove.disabled = views.length <= 1;
    only.hidden = views.length > 1;
  };
  update();
  const el = h('div', { class: 'db-menu' },
    h('p', { class: 'db-form-head' }, 'View'),
    name.el, wrapText, by, showEmpty, needs,
    h('fieldset', { class: 'db-visible' }, h('legend', {}, 'Shown properties'), list,
      h('div', { class: 'db-form-row' },
        h('button', { type: 'button', class: 'btn', onclick: () => showAll(ctx) }, 'Show all'),
        // A table keeps its title (viewToWire).
        h('button', { type: 'button', class: 'btn', onclick: () => hideProperties(ctx, allIds(ctx.now().schema)) }, 'Hide all'))),
    remove, only);
  return { el, update };
}

// ---- A new view and a new property ----

// canAdd tells why not when a database already has max of what.
function canAdd(ctx, list, max, what) {
  if (list.length < max) return true;
  ctx.tell(`A database can have at most ${max} ${what}.`);
  return false;
}
export const canAddView = (ctx) => canAdd(ctx, ctx.now().views, MAX_VIEWS, 'views');
export const canAddProperty = (ctx) => canAdd(ctx, ctx.now().schema.properties, MAX_PROPERTIES, 'properties');

// createView makes a view from a definition and opens it. The open view is the
// one that it was made from.
function createView(ctx, def) {
  if (!canAddView(ctx)) return;
  const { schema, view } = ctx.now();
  const { op, id } = ops.createView(schema, viewToWire(schema, def));
  ctx.onOps([op]);
  ctx.openView(id, { from: view.id });
}

export function duplicateView(ctx) {
  const { views, view } = ctx.now();
  createView(ctx, { ...view.def, name: copyName(view.def.name, views.map((v) => v.def.name)) });
}

function newTableDefinition(schema, name) {
  return { name, layout: 'table', visible: allIds(schema), widths: {}, groupBy: null, showEmpty: false, wrap: false, sort: [], filter: [] };
}

export function addViewMenu(ctx) {
  const create = (kanban) => {
    const { schema, views } = ctx.now();
    const names = views.map((v) => v.def.name);
    const group = kanban && schema.properties.find((p) => p.type === 'select');
    const def = newTableDefinition(schema, uniqueName(names, group ? `By ${group.name}` : 'Table'));
    ctx.close();
    createView(ctx, group ? { ...def, layout: 'kanban', groupBy: group.id, visible: def.visible.filter((id) => propertyOf(schema, id).type !== 'title'), showEmpty: true } : def);
  };
  const board = ctx.now().schema.properties.some((p) => p.type === 'select');
  return h('div', {},
    h('p', { class: 'db-form-head' }, 'New view'),
    menu('New view', [['Table', () => create(false)], ...(board ? [['Kanban', () => create(true)]] : [])]),
    board ? null : h('p', { class: 'note' }, 'A kanban needs a select property.'));
}

// propertyForm asks for the name and the type of a new property. done gets its
// id.
export function propertyForm(ctx, done) {
  const names = () => ctx.now().schema.properties.map((p) => p.name);
  const name = h('input', { type: 'text', 'aria-label': 'Property name', value: uniqueName(names(), 'Property') });
  const type = h('select', { 'aria-label': 'Type' }, TYPES.map((t) => h('option', { value: t }, TYPE_NAMES[t])));
  const error = h('p', { class: 'db-error', role: 'alert' });
  type.value = 'text';
  return h('form', {
    class: 'db-form',
    'aria-label': 'New property',
    onsubmit: (e) => {
      e.preventDefault();
      const fault = nameFault(name.value) ?? (names().includes(name.value) ? 'Another property already has this name.' : null);
      if (fault) { error.textContent = fault; name.setAttribute('aria-invalid', 'true'); name.focus(); return; }
      if (!canAddProperty(ctx)) return;
      const { schema, view } = ctx.now();
      const def = { name: name.value, type: type.value, ...(type.value === 'number' ? { format: 'plain' } : {}) };
      const { op, id } = ops.createProperty(schema, def);
      const definition = viewToWire(schema, view.def);
      definition.display.visible.push({ tmp: op.ref });
      const unit = newUnit();
      done(id, [{ ...op, unit_id: unit }, { op: 'set_view', view: ref(view), definition, unit_id: unit }]);
    },
  }, h('p', { class: 'db-form-head' }, 'New property'), h('div', { class: 'db-field' }, name, error), type,
  h('div', { class: 'db-form-row' }, h('button', { type: 'submit', class: 'btn primary' }, 'Add')));
}
