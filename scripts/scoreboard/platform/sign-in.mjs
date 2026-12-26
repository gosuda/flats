'use strict';

import { readFile } from 'node:fs/promises';
import { join } from 'node:path';

import { Client, Flats, repeat } from '../../lib/flats.mjs';

let client;

export async function prepare(host) {
  const flats = new Flats(host);
  await flats.create(100);
  const [credential] = (await readFile(join(host.data, 'cli.credential'), 'utf8')).split('\n');
  const { value: token } = await flats.api.json('POST', '/api/tokens', { name: 'scoreboard', scope: 'read' }, { Authorization: `Bearer ${credential}` });
  client = new Client(host.api, { Authorization: `Bearer ${token}` });
  const wrong = await flats.api.send('GET', '/api/status', undefined, { Authorization: `Bearer ${token}x` });
  if (wrong.status !== 401) throw new Error(`a wrong token got ${wrong.status}, so nothing checks tokens`);
}

export async function run() {
  return { 'platform.sign-in/request-with-token': await repeat(200, () => client.json('GET', '/api/status')) };
}
