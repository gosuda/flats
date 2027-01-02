// Personal undo and redo (TECH 10, rule 25). The server owns the inverse
// stacks of this tab's session; the client sends undo and redo as their
// own actions and explains the result from the ack's undo summary.
'use strict';


export const undoOp = (redo) => ({ op: redo ? 'redo' : 'undo' });

// undoKey says what a key press asks for: 'undo', 'redo' or null.
export function undoKey(e) {
  if (!(e.metaKey || e.ctrlKey) || e.altKey) return null;
  const k = e.key.toLowerCase();
  if (k === 'z') return e.shiftKey ? 'redo' : 'undo';
  return k === 'y' && e.ctrlKey ? 'redo' : null;
}

// keepsOwnUndo reports whether the browser has an undo of its own for what
// is typed in el: a text field, or the page title. A block's text has none,
// because the editor writes it from the model, and neither has a day or a time
// picker.
export function keepsOwnUndo(el) {
  if (el.tagName === 'TEXTAREA') return true;
  if (el.tagName === 'INPUT') return !['checkbox', 'radio', 'button', 'date', 'time'].includes(el.getAttribute('type'));
  return !!(el.closest && el.closest('[contenteditable="true"]') && !el.closest('[data-field]'));
}

// undoMessage turns an UndoSummary into the notice the person sees, or
// null when everything was undone. reason is the one of its outcome.
export function undoMessage(summary, redo, reason) {
  if (!summary) return null;
  const word = redo ? 'redo' : 'undo';
  if (!summary.applied && !summary.skipped_later && !summary.skipped_gone && !summary.skipped_structure) {
    return reason === 'undo_evicted' && !redo ? 'Nothing more can be undone. The undo history keeps up to 100 edits, and fewer when there are large ones.' : `Nothing to ${word}.`;
  }
  const parts = [];
  if (summary.skipped_later) parts.push('Changes other people made later were not undone.');
  if (summary.skipped_gone) parts.push(`Some items no longer exist, so that part was not ${redo ? 'redone' : 'undone'}.`);
  if (summary.skipped_structure) parts.push(`Part of it would break the page structure, so it was not ${redo ? 'redone' : 'undone'}.`);
  return parts.length ? parts.join(' ') : null;
}
