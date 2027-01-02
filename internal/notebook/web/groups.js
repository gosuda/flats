// Groups of a table (rule 10): a line for each option of the grouping select
// property in option order, plus "No value", each above its rows.
'use strict';

import { propertyOf } from './dbschema.js';
import { byColumn, columnsOf } from './kanban.js';

// The list of a table holds the lines among the rows, under their own ids.
const LINE = 'group:';
export const lineOf = (group) => LINE + (group ?? '');
export const isLine = (id) => id?.startsWith(LINE);

// groupsOf puts the rows of order into the groups that show: those with a row,
// or all if the view shows empty ones. A row that counts tells false for only
// stays in sight.
export function groupsOf(schema, def, rows, order, counts) {
  const options = columnsOf(schema, def);
  const lists = byColumn(options, propertyOf(schema, def.groupBy), rows, order);
  return options.map(({ id, name, color }) => {
    const list = lists.get(id);
    return { id, name, color, line: lineOf(id), rows: list, count: list.filter(counts).length };
  }).filter((g) => g.rows.length || def.showEmpty);
}

// linesOf lists what the table draws. A folded group still shows the rows that
// a person is in.
export const linesOf = (groups, folded, inside) => groups.flatMap((g) => {
  const ids = g.rows.map((r) => r.id);
  return [g.line, ...(folded.has(g.id) ? ids.filter((id) => inside.has(id)) : ids)];
});

// follower is the row behind r in the order of all rows.
const follower = (all, r) => all[all.findIndex((x) => x.id === r.id) + 1] ?? null;

// A move is {to, before}: the group, and the row that r then stands before.
// before is null for the end of all rows. If it is undefined or r itself, r
// keeps its place.

// arrowMove is the move of r by one step up (-1) or down (1), if there is one.
// all are the rows in their manual order. With a sort only the group changes.
// drawn tells whether a row shows: in a folded group r passes no hidden one.
export function arrowMove(groups, all, r, step, sorted, drawn = () => true) {
  const at = groups.findIndex((g) => g.rows.some((x) => x.id === r.id));
  const list = groups[at]?.rows.filter(drawn) ?? [];
  const beside = list[list.findIndex((x) => x.id === r.id) + step];
  if (beside && !sorted) return { to: groups[at].id, before: step < 0 ? beside : follower(all, beside) };
  const next = groups[at + step];
  if (at < 0 || !next) return null;
  const end = next.rows.at(step < 0 ? -1 : 0);
  if (sorted || !end) return { to: next.id };
  return { to: next.id, before: step < 0 ? follower(all, end) : end };
}

// keepsPlace tells whether r stands before the row already.
export const keepsPlace = (all, r, before) => before === undefined || (follower(all, r)?.id ?? null) === (before?.id ?? null);
