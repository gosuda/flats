// The forms of the views of a database: the settings of a view, a new view
// and a new property, which the open view then shows.
'use strict';

import { h, ops, ref, viewToWire, nameInput, uniqueName, newUnit } from './dbschema.js';

function newTableDefinition(schema, name) {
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

export function addProperty(ctx, schema, view) {
  const name = uniqueName(schema.properties.map((p) => p.name), 'Property');
  const { op, id } = ops.createProperty(schema, { name, type: 'text' });
  const definition = viewToWire(schema, view.def);
  definition.display.visible.push({ tmp: op.ref });
  const unit = newUnit();
  ctx.onOps([{ ...op, unit_id: unit }, { op: 'set_view', view: ref(view), definition, unit_id: unit }]);
  return id;
}
