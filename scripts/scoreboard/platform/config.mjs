'use strict';

import { Flats, sleep, timed, until } from '../../lib/flats.mjs';

let flats;
let limit = 20 << 20;

export async function prepare(host) {
  flats = new Flats(host);
  await flats.create(100);
}

async function apply() {
  limit++;
  await flats.set({ upload_max_bytes: String(limit) });
  await until('the limit is in force', async () => (await flats.api.json('GET', '/api/status')).upload_max_bytes === limit);
}

// An operator saves one setting at a time, so each save starts after a rest.
// Without it the delay of a trial slowed a save by less than it lasted.
export async function run() {
  const times = [];
  for (let i = 0; i < 60; i++) {
    await sleep(20);
    times.push(await timed(apply));
  }
  return { 'platform.config/apply-setting': times };
}
