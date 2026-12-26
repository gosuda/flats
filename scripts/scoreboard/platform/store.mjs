'use strict';

import { Flats, timed, until } from '../../lib/flats.mjs';

let host;

export async function prepare(given) {
  host = given;
  await new Flats(host).create(100);
}

export async function run() {
  const times = [];
  for (let i = 0; i < 5; i++) {
    await host.stop();
    times.push(await timed(async () => {
      await host.start();
      // A new client each time: the connections of the last one are gone.
      const flats = new Flats(host);
      await until('the host starts', () => flats.api.json('GET', '/api/status'));
      await until('the last flat answers', () => flats.site('flat-100').text('/'));
    }));
  }
  return { 'platform.store/start-host': times };
}
