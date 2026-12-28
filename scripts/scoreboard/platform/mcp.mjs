'use strict';

import { Flats, repeat } from '../../lib/flats.mjs';

const call = { jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'get_flat', arguments: { slug: 'flat-50' } } };

let flats;

export async function prepare(host) {
  flats = new Flats(host);
  await flats.create(100);
}

export async function run() {
  return {
    'platform.mcp/get-flat': await repeat(200, async () => {
      const res = await flats.api.send('POST', '/mcp', JSON.stringify(call), {
        'Content-Type': 'application/json', Accept: 'application/json, text/event-stream',
      });
      if (res.status !== 200 || !res.body.includes('flat-50') || res.body.includes('"isError":true')) {
        throw new Error(`get_flat: ${res.status} ${res.body}`);
      }
    }),
  };
}
