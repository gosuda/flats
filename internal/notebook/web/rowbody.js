// The body of a database row: the blocks that stand below the properties in the
// row panel (rules 9 and 12). A PageView of its own draws them, and the app
// edits them as it edits the blocks of a page.
//
// An empty body offers writers to start one: app.write() makes the first block,
// and app.take(button) asks for a page whose blocks move here.
'use strict';


import { h } from './dom.js';
import { PageView } from './blocks.js';

export class RowBody {
  // ctx is what the PageView asks.
  constructor(ctx, app) {
    this.ctx = ctx;
    this.blocks = new PageView(ctx);
    this.root = h('div', { class: 'blocks', tabindex: '-1', 'aria-label': 'Content of the row' });
    this.note = h('p', { class: 'note loading' }, 'Loading…');
    this.takeBtn = h('button', { type: 'button', class: 'btn', 'aria-haspopup': 'menu', onclick: () => app.take(this.takeBtn) }, 'Move a page here…');
    this.start = h('div', { class: 'rowbody-start' }, h('button', { type: 'button', class: 'btn', onclick: () => app.write() }, 'Write something'), this.takeBtn);
    this.el = h('div', { class: 'rowbody' }, this.note, this.root, this.start);
    this.clear();
  }

  // show draws the blocks of a row. loading tells that the row has some and
  // that they are not here yet.
  show(view, row, { loading, readOnly }) {
    this.blocks.render(view, row, this.root);
    const empty = !this.root.firstChild;
    this.note.hidden = !(empty && loading);
    this.start.hidden = !empty || loading || readOnly;
    this.root.hidden = empty;
    this.el.hidden = empty && !loading && readOnly;
  }

  // gone clears the blocks of a row that is not there any more. A text that an
  // input method composes stays until it is complete.
  gone() { if (!this.ctx.composing()) this.clear(); }

  clear() {
    this.blocks.clear();
    this.el.hidden = true;
  }
}
