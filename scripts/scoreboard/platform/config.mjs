'use strict';

import { Flats, repeat, until } from '../../lib/flats.mjs';

let flats;
let limit = 20 << 20;

export async function prepare(host) {
  flats = new Flats(host);
  await flats.create(100);
}

export async function run() {
  return {
    'platform.config/apply-setting': await repeat(100, async () => {
      limit++;
      await flats.set({ upload_max_bytes: String(limit) });
      await until('the limit is in force', async () => (await flats.api.json('GET', '/api/status')).upload_max_bytes === limit);
    }),
  };
}
