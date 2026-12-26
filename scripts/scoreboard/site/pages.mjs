'use strict';

import { Flats, repeat } from '../../lib/flats.mjs';

const text = '<p>The quick brown fox jumps over the lazy dog.</p>\n';
const page = `<!doctype html><html lang="en"><meta name="viewport" content="width=device-width"><title>Page</title>\n${text.repeat(Math.ceil((1 << 20) / text.length))}</html>\n`;

let site;

export async function prepare(host) {
  site = await new Flats(host).serve('page', { 'index.html': page });
}

export async function run() {
  return {
    'site.pages/read-page': await repeat(100, async () => {
      if ((await site.text('/')).length !== page.length) throw new Error('the page is not complete');
    }),
  };
}
