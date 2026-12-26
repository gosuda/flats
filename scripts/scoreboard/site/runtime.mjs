'use strict';

import { Flats, app, repeat } from '../../lib/flats.mjs';

let site;

export async function prepare(host) {
  site = await new Flats(host).serve('app', app('export default { fetch() { return new Response("ok"); } };\n'));
}

export async function run() {
  return { 'site.runtime/small-request': await repeat(200, () => site.text('/')) };
}
