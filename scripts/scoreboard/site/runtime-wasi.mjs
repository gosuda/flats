'use strict';

import { Flats, manifest, repeat } from '../../lib/flats.mjs';

const answer = JSON.stringify({ status: 200, headers: {}, body: 'ok' });

// program is a WASI command that writes the answer to its standard output. It
// is put together here, so that the repository needs no compiler and no binary
// file for it. No length in it reaches 128, so each takes one byte.
function program() {
  const text = (s) => [s.length, ...Buffer.from(s)];
  const section = (id, ...content) => [id, content.length, ...content];
  const word = (n) => [n, 0, 0, 0];
  const i32 = 0x7f;
  return Buffer.from([
    ...Buffer.from('\0asm'), ...word(1),
    ...section(1, 2, 0x60, 4, i32, i32, i32, i32, 1, i32, 0x60, 0, 0), // two types
    ...section(2, 1, ...text('wasi_snapshot_preview1'), ...text('fd_write'), 0, 0),
    ...section(3, 1, 1), // one function of the second type
    ...section(5, 1, 0, 1), // one page of memory
    ...section(7, 2, ...text('memory'), 2, 0, ...text('_start'), 0, 1),
    // fd_write(1, the list at 0, 1 entry, the count at 1024)
    ...section(10, 1, 14, 0, 0x41, 1, 0x41, 0, 0x41, 1, 0x41, 0x80, 8, 0x10, 0, 0x1a, 0x0b),
    // the list: where the answer is and how long; then the answer
    ...section(11, 1, 0, 0x41, 0, 0x0b, 8 + answer.length, ...word(8), ...word(answer.length), ...Buffer.from(answer)),
  ]);
}

let site;

export async function prepare(host) {
  site = await new Flats(host).serve('app', { 'main.wasm': program(), 'flats.json': manifest });
}

export async function run() {
  return {
    'site.runtime-wasi/small-request': await repeat(200, async () => {
      const text = await site.text('/');
      if (text !== 'ok') throw new Error(`the program says ${text}`);
    }),
  };
}
