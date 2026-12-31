// The filter and the sort of a view that only this person sees (rule 10). They
// are two parts. A part that the person changed is personal until it is reset,
// saved for everyone, or the same as the shared one. It stays in the storage of
// this tab, and the host never gets it.
//
// A part is {now, from, types}: its content, the shared content that it took the
// place of, and the type that each property in it had. While the database loads
// a type can be unknown, and is then left out.
'use strict';

import { OPERATORS, conditionsOf, operandOf } from './query-worker.js';
import { optionsOf, propertyOf, rebuild } from './dbschema.js';
import { sameFilter } from './dbforms.js';

const KEY = 'flats-notebook-own-views-1'; // the number of the form of the entry
const PARTS = ['filter', 'sort'];

const same = (part, a, b) => a.length === b.length && a.every((x, i) => (part === 'filter' ? sameFilter(x, b[i]) : x.property === b[i].property && x.direction === b[i].direction));

// mend leaves out of a part what the schema does not have any more (rule 10a).
// A condition with a value goes if its property has another type now. While the
// database loads, what is not there yet is not gone.
function mend(schema, part, { now, types }, loading) {
  const there = (p) => (id) => optionsOf(schema, p).some((o) => o.id === id);
  const stays = (f) => {
    const p = propertyOf(schema, f.property);
    if (!p) return loading ? f : null;
    if (part === 'sort') return f;
    const operand = operandOf(f.op);
    if (p.type !== (types[p.id] ?? p.type)) return operand === 'none' && OPERATORS[p.type].includes(f.op) ? f : null;
    if (loading || operand === 'none' || !['select', 'multi_select'].includes(p.type)) return f;
    if (operand === 'one') return there(p)(f.value) ? f : null;
    const value = f.value.filter(there(p));
    return value.length === f.value.length ? f : value.length ? { ...f, value } : null; // an empty list stays
  };
  return part === 'sort' ? now.filter(stays) : rebuild(now, stays);
}

export class OwnViews {
  // storage gives the storage, which a browser can refuse.
  constructor(storage) {
    this.storage = storage;
    this.views = new Map(); // view id -> {filter, sort}, the parts that are personal
    // The personal changes since the last edit, as [view id, parts before, parts
    // after], and those that were taken back.
    this.done = [];
    this.undone = [];
    this.saving = new Map(); // view id -> the parts that are on their way to the host, for each save
    this.version = 0; // tells who draws the views that something changed
    try { this.views = read(storage().getItem(KEY)); } catch { /* nothing that can be read */ }
  }

  #set(id, parts) {
    if (Object.keys(parts).length) this.views.set(id, parts); else this.views.delete(id);
    this.version++;
    try { this.storage().setItem(KEY, JSON.stringify([...this.views])); } catch { /* it lasts until a reload */ }
  }

  // change gives a view a filter or a sort of its own, or both. def is the
  // shared definition that the page shows.
  change(schema, { id, def }, content) {
    const before = this.views.get(id) ?? {};
    const after = { ...before };
    for (const [part, now] of Object.entries(content)) {
      const types = Object.fromEntries(conditionsOf(now).map(({ property }) => [property, propertyOf(schema, property)?.type ?? before[part]?.types[property]]));
      after[part] = { now, from: before[part]?.from ?? def[part], types };
    }
    this.#step(id, before, after);
  }

  reset(id) { this.#step(id, this.views.get(id) ?? {}, {}); }

  #step(id, before, after) {
    this.done.push([id, before, after]);
    this.undone = [];
    this.#set(id, after);
  }

  // edited forgets the steps, because an edit of the notebook is newer.
  edited() { this.done = []; this.undone = []; }

  can(redo) { return (redo ? this.undone : this.done).length > 0; }

  // back takes the newest change back, or brings one back with redo. It returns
  // the id of its view, or null if there is none. A view that does not exist any
  // more is passed over.
  back(redo, exists) {
    const [from, to] = redo ? [this.undone, this.done] : [this.done, this.undone];
    while (from.length) {
      const step = from.pop();
      if (!exists(step[0])) continue;
      to.push(step);
      this.#set(step[0], step[redo ? 2 : 1]);
      return step[0];
    }
    return null;
  }

  // settle ends the parts that are the same as the shared ones. The caller asks
  // only while no write of this person to the view is on its way.
  settle(id, def) {
    const parts = Object.entries(this.views.get(id) ?? {});
    const left = parts.filter(([part, { now }]) => !same(part, now, def[part]));
    if (left.length < parts.length) this.#set(id, Object.fromEntries(left));
  }

  // save is asked when the parts of a view go to the host. It returns what to
  // call with the definition that the host stored, or with null if it did not.
  save(id) {
    const sent = this.views.get(id) ?? {};
    if (!this.saving.has(id)) this.saving.set(id, new Set());
    this.saving.get(id).add(sent);
    return (def) => {
      this.saving.get(id).delete(sent);
      const parts = this.views.get(id) ?? {};
      const steps = [...this.done, ...this.undone].filter(([view]) => view === id).flatMap(([, before, after]) => [before, after]);
      if (def) for (const x of [parts, ...steps]) for (const part of Object.keys(x)) x[part].from = def[part];
      this.#set(id, Object.fromEntries(Object.entries(parts).filter(([part, x]) => !def || x !== sent[part])));
    };
  }

  // look gives a view as the person sees it, with its personal parts. filter and
  // sort tell which these are, own which of them differ from the shared ones,
  // changed which took the place of something that is not shared any more, and
  // lost which miss something that was deleted or has another type. shared is
  // the definition that the host has. That of view has also a save on its way.
  look(schema, view, { loading = false, shared = view.def } = {}) {
    const out = { ...view, def: { ...view.def }, filter: false, sort: false, own: [], changed: [], lost: [] };
    const parts = this.views.get(view.id) ?? {};
    const saves = [...this.saving.get(view.id) ?? []];
    const everyone = saves.length ? view.def : shared;
    for (const part of PARTS) {
      const mine = parts[part];
      if (!mine || saves.some((sent) => sent[part] === mine)) continue; // the page shows the save
      const now = out.def[part] = mend(schema, part, mine, loading);
      out[part] = true;
      if (!same(part, now, everyone[part])) out.own.push(part);
      if (!saves.length && !same(part, mine.from, shared[part])) out.changed.push(part);
      if (!same(part, mine.now, now)) out.lost.push(part);
    }
    return out;
  }
}

// read takes the views with parts of the form above.
function read(text) {
  const list = (x) => Array.isArray(x) && conditionsOf(x).every((f) => typeof f.property === 'string');
  const fits = ([part, x]) => PARTS.includes(part) && list(x.now) && list(x.from) && x.types && (part === 'sort' || conditionsOf(x.now).every((f) => f.op));
  return new Map(JSON.parse(text).filter(([id, parts]) => id && Object.entries(parts).every(fits)));
}
