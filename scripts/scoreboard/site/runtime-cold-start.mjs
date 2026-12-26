'use strict';

import { Client, Flats, app, archive, sleep, timed } from '../../lib/flats.mjs';

// refill is how long the host needs until it has a pre-started worker again
// after the last one was used (docs/spec/worker-cold-start.md).
const refill = 1600;

const says = (text) => app(`export default { fetch() { return new Response("${text}"); } };\n`);

let flats, address, used;

export async function prepare(host) {
  flats = new Flats(host);
  address = host.sites;
  await flats.serve('app', says('live'));
  await flats.upload('app', archive(says('draft')));
  used = performance.now();
}

// A preview has a worker of its own, so it starts one.
async function start() {
  await sleep(used + refill - performance.now());
  let preview;
  const time = await timed(async () => {
    preview = await flats.api.json('POST', '/api/flats/app/previews', { target: 'draft' });
    const text = await new Client(address, { Host: new URL(preview.url).hostname }).text('/');
    if (text !== 'draft') throw new Error(`the preview says ${text}`);
  });
  used = performance.now();
  await flats.api.send('DELETE', `/api/previews/${preview.host}`);
  return time;
}

export async function run() {
  const times = [];
  for (let i = 0; i < 4; i++) times.push(await start());
  return { 'site.runtime-cold-start/cold-start': times };
}
