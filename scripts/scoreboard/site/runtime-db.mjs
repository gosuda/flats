'use strict';

import { Flats, app, repeat } from '../../lib/flats.mjs';

const rows = 1000;
const source = `
export default {
  async fetch(request, env) {
    const path = new URL(request.url).pathname;
    if (path === "/healthz") return new Response("ok");
    if (path === "/fill") {
      env.DB.exec("CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT)");
      for (let id = 1; id <= ${rows}; id++) env.DB.exec("INSERT INTO notes VALUES (?, ?)", [id, "note " + id]);
      return new Response("ok");
    }
    if (path === "/add") {
      env.DB.exec("INSERT INTO notes (text) VALUES (?)", ["another note"]);
      return new Response("ok");
    }
    return Response.json(env.DB.query("SELECT text FROM notes WHERE id = ?", [Number(path.slice(1))]));
  },
};
`;

let site;

export async function prepare(host) {
  site = await new Flats(host).serve('app', app(source));
  await site.text('/fill');
}

export async function run() {
  return {
    'site.runtime-db/read-row': await repeat(200, async (i) => {
      const id = 1 + ((i * 37) % rows);
      const [row] = JSON.parse(await site.text(`/${id}`));
      if (row.text !== `note ${id}`) throw new Error(`row ${id} says ${row.text}`);
    }),
    'site.runtime-db/write-row': await repeat(200, () => site.text('/add')),
  };
}
