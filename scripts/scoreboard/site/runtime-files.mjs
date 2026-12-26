'use strict';

import { Flats, app, repeat } from '../../lib/flats.mjs';

const size = 10 << 10;
const source = `
const text = "0123456789".repeat(${size / 10});
export default {
  async fetch(request, env) {
    const path = new URL(request.url).pathname;
    if (path === "/healthz") return new Response("ok");
    if (path.startsWith("/write/")) {
      env.FILES.put(path.slice(7), text);
      return new Response("ok");
    }
    return new Response(env.FILES.get(path.slice(1)));
  },
};
`;

let site;

export async function prepare(host) {
  site = await new Flats(host).serve('app', app(source));
  await site.text('/write/read.txt');
}

export async function run() {
  return {
    'site.runtime-files/read-file': await repeat(200, async () => {
      if ((await site.text('/read.txt')).length !== size) throw new Error('the file is not complete');
    }),
    'site.runtime-files/write-file': await repeat(200, () => site.text('/write/written.txt')),
  };
}
