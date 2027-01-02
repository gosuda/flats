// The field of the quick search of a database (rule 10). The page searches
// while a person types, and the browser keeps the text.
'use strict';

import { h } from './dom.js';

// countsAs is the text to search for. Spaces at its ends do not count. A person
// writes a Korean syllable letter by letter, so while a text is composed a
// single letter at its end is on the way to a syllable and does not count yet.
export function countsAs(text, composing) {
  return (composing ? text.replace(/[ㄱ-ㆎ]$/, '') : text).trim();
}

// searchField gives {el, text, count}. changed runs after each change: value is
// what the field holds, and text what counts of it.
export function searchField(value, changed) {
  let composing = false;
  const input = h('input', { type: 'search', class: 'db-find', 'aria-label': 'Search this database', placeholder: 'Search', autocomplete: 'off', value });
  const count = h('span', { class: 'note', role: 'status' });
  const tell = () => changed(input.value, countsAs(input.value, composing));
  input.addEventListener('compositionstart', () => { composing = true; });
  input.addEventListener('compositionend', () => { composing = false; tell(); });
  input.addEventListener('input', tell);
  input.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || !input.value) return;
    e.preventDefault(); // Chrome clears a search field itself, also during a composition
    if (e.isComposing || e.keyCode === 229) return;
    input.value = '';
    tell();
  });
  return {
    el: h('div', { class: 'db-search', role: 'search' }, input, count),
    text: countsAs(value, false),
    count(text) { if (count.textContent !== text) count.textContent = text; },
  };
}
