// Which view of each database on the open page is open. The address names them
// (rule 13), so an id can be known before its view is there.
'use strict';

export class OpenViews {
  constructor() { this.clear(); }

  // clear forgets the page that was left.
  clear() {
    this.open = new Map(); // database id -> view id
    this.choices = new Map(); // database id -> the ids of its views
    this.decided = new Set(); // databases whose view the address named or the person chose
    this.late = []; // named views that are not there yet
    this.sources = new Map(); // a new view that the host has not confirmed -> the one it was made from
  }

  // name takes the views of an address. The others stay as they are.
  name(ids) {
    this.decided.clear();
    this.late = ids;
  }

  // choose opens a view. from is the open view that a new one was made from.
  choose(database, id, from = null) {
    this.open.set(database, id);
    this.decided.add(database);
    if (from) this.sources.set(id, from);
  }

  of(database) { return this.open.get(database) ?? null; }

  // settle opens the named views that are there now. If the open view of a
  // database is gone, the first one opens, or for a new view that the host
  // refused the one that it was made from. databases are those of the page in
  // its order, and complete tells that no other view will come.
  settle(view, databases, complete) {
    this.choices = new Map(databases.map((d) => [d.ref.id, (d.view_order || []).filter((id) => view.get(id))]));
    this.late = this.late.filter((id) => {
      const database = [...this.choices.keys()].find((d) => this.choices.get(d).includes(id));
      if (database && !this.decided.has(database)) this.choose(database, id);
      return !database && !complete;
    });
    for (const [database, ids] of this.choices) {
      const from = this.sources.get(this.of(database));
      if (ids.length && !ids.includes(this.of(database))) this.open.set(database, ids.includes(from) ? from : ids[0]);
    }
    for (const id of this.sources.keys()) if (view.get(id)?.ref.inc !== '0') this.sources.delete(id);
  }

  // names lists the views for the address: the open one of each database that
  // has a choice, and then those that are not there yet.
  names() {
    const open = [...this.choices].filter(([, ids]) => ids.length > 1).map(([database]) => this.of(database));
    return [...open, ...this.late];
  }
}
