'use strict';

import { execFile } from 'node:child_process';
import { join } from 'node:path';
import { promisify } from 'node:util';

import { Client, Flats, page, timed, until } from '../../lib/flats.mjs';

const start = promisify(execFile);

let flats, address;

// The provider "proxy-public" serves on a listener of its own on loopback,
// where a reverse proxy would find it. No request leaves the machine.
export async function prepare(host) {
  address = host.public;
  await host.stop();
  const config = ['--config', join(host.data, 'config.json')];
  await start(host.flats, ['config', 'set', 'proxy.addr', new URL(address).host.replace('[::1]', '127.0.0.1'), ...config]);
  await start(host.flats, ['config', 'set', 'proxy.url_template', 'https://{host}.site.example.org', ...config]);
  await host.start();
  flats = new Flats(host);
  await until('the host starts', () => flats.api.json('GET', '/api/status'));
  await flats.create(100);
  await flats.serve('site', { 'index.html': page('Hello') });
  await flats.console.json('PUT', '/console/api/providers/proxy-public', { enabled: true });
  await flats.console.json('POST', '/console/api/flats/site/providers', { provider: 'proxy-public', permitted: true });
}

export async function run() {
  const site = new Client(address, { Host: 'site.site.example.org' });
  const times = [];
  for (let i = 0; i < 20; i++) {
    if ((await site.send('GET', '/')).status === 200) throw new Error('the Public address answers without an approval');
    const asked = await flats.api.json('POST', '/api/flats/site/visibility', { visibility: 'public' });
    times.push(await timed(async () => {
      await flats.decide(asked);
      await until('the Public address answers', async () => (await site.text('/')).includes('Hello'));
    }));
    await flats.decide(await flats.api.json('POST', '/api/flats/site/visibility', { visibility: 'private' }));
  }
  return { 'platform.visibility/approve-until-reachable': times };
}
