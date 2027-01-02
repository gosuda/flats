// The last table of a page can take the rest of the window (rule 12). The foot
// of a long one stands at the bottom, and only the table scrolls.
'use strict';


const LEAST = 320; // with less room than this the page scrolls, as with any other table
const BELOW = 24; // what a filled page has below the table (app.css)

// room is how high the box wrap can be so that the page need not scroll. It
// does not depend on how high the box is now.
function room(scroll, article, wrap) {
  const box = wrap.getBoundingClientRect();
  const above = box.top - scroll.getBoundingClientRect().top + scroll.scrollTop;
  const foot = article.getBoundingClientRect().bottom - parseFloat(getComputedStyle(article).paddingBottom) - box.bottom;
  return Math.floor(scroll.clientHeight - above - foot - BELOW);
}

// fill gives the box of a table the room that it has if its database is last,
// the last block of the page. before is what the call before this one returned:
// the block that it filled, or null.
export function fill({ scroll, article, last, before }) {
  const wrap = last?.dataset.k === 'database' ? last.querySelector('.tablewrap') : null;
  const free = wrap ? room(scroll, article, wrap) : 0;
  const filled = free >= LEAST ? last : null;
  if (before && before !== filled) before.style.removeProperty('--free');
  filled?.style.setProperty('--free', `${free}px`);
  article.classList.toggle('filled', !!filled);
  return filled;
}
