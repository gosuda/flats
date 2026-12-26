// Helpers for scripts that drive a temporary Flats host from outside: requests
// on connections that stay open, uploads, and the approvals of an operator.
// No dependencies.
'use strict';

import { Agent, request } from 'node:http';

// Client sends requests to one address.
export class Client {
  #agent = new Agent({ keepAlive: true });

  constructor(address, headers = {}) {
    const url = new URL(address);
    this.hostname = url.hostname.replace(/^\[|\]$/g, '');
    this.port = url.port;
    this.headers = headers;
  }

  // send resolves with the status and the body of the answer, once it is
  // complete.
  send(method, path, body, headers = {}) {
    return new Promise((resolve, reject) => {
      const req = request({
        agent: this.#agent, hostname: this.hostname, port: this.port, method, path,
        headers: { ...this.headers, ...headers, ...(body && { 'Content-Length': Buffer.byteLength(body) }) },
      }, (res) => {
        const parts = [];
        res.on('data', (part) => parts.push(part));
        res.on('error', reject);
        res.on('end', () => resolve({ status: res.statusCode, body: Buffer.concat(parts) }));
      });
      req.on('error', reject);
      req.end(body);
    });
  }

  // json sends a value and returns the one that comes back. It throws when the
  // host refuses the request.
  async json(method, path, value, headers = {}) {
    const res = await this.send(method, path, value && JSON.stringify(value), { 'Content-Type': 'application/json', ...headers });
    if (res.status >= 300) throw new Error(`${method} ${path}: ${res.status} ${res.body}`);
    return JSON.parse(res.body);
  }

  // text is the body of a page that has to answer with 200.
  async text(path) {
    const res = await this.send('GET', path);
    if (res.status !== 200) throw new Error(`GET ${path}: ${res.status} ${res.body.subarray(0, 200)}`);
    return res.body.toString();
  }
}

// Flats is a host as its operator and its visitors see it.
export class Flats {
  constructor({ api, sites }) {
    this.sites = sites;
    this.api = new Client(api);
    // What a browser sends from the console.
    this.console = new Client(api, { 'X-Flats-Console': '1', 'Sec-Fetch-Site': 'same-origin', Origin: api });
  }

  // site is the Private address of a flat.
  site(slug) {
    return new Client(this.sites, { Host: `${slug}.localhost` });
  }

  // decide approves what an action asks for and returns the approval.
  async decide({ approval }) {
    const done = await this.console.json('POST', `/console/api/approvals/${approval.id}/approve`, {});
    if (done.status !== 'approved') throw new Error(`the approval ended as ${JSON.stringify(done)}`);
    return done;
  }

  // deploy saves files as a Draft, makes a version of it and puts it live.
  async deploy(slug, version, files) {
    await this.upload(slug, archive(files));
    await this.decide(await this.api.json('POST', `/api/flats/${slug}/versions`, {}));
    await this.decide(await this.api.json('POST', `/api/flats/${slug}/deploy`, { version }));
  }

  async upload(slug, tar) {
    const res = await this.api.send('POST', `/api/flats/${slug}/draft`, tar, { 'Content-Type': 'application/x-tar' });
    if (res.status !== 201) throw new Error(`save a Draft of ${slug}: ${res.status} ${res.body}`);
  }

  // set changes settings of the host.
  set(settings) {
    return this.console.json('PUT', '/console/api/settings', settings);
  }

  // serve puts a small app live and returns its Private address. The host then
  // no longer limits how many requests a flat gets in a second.
  async serve(slug, files) {
    await this.set({ rate_limit_rps: '1000000' });
    await this.deploy(slug, 1, files);
    return this.site(slug);
  }

  // create puts small websites live, flat-1 and so on.
  async create(count) {
    for (let i = 1; i <= count; i++) await this.deploy(`flat-${i}`, 1, { 'index.html': page(`Flat ${i}`) });
  }
}

// page is a small page.
export function page(title) {
  return `<!doctype html><html lang="en"><meta name="viewport" content="width=device-width"><title>${title}</title><h1>${title}</h1></html>\n`;
}

// app are the files of a small app. It has to answer GET /healthz.
export function app(source) {
  return { 'server.js': source, 'flats.json': manifest };
}

// manifest says that the files are an app, not a website.
export const manifest = '{"kind": "server", "health": "/healthz"}';

// archive is a tar of files by name.
export function archive(files) {
  const blocks = [];
  for (const [name, content] of Object.entries(files)) {
    const body = Buffer.from(content);
    const head = Buffer.alloc(512);
    head.write(name);
    head.write('0000644\0', 100);
    head.write('0000000\0', 108);
    head.write('0000000\0', 116);
    head.write(`${body.length.toString(8).padStart(11, '0')}\0`, 124);
    head.write('00000000000\0', 136);
    head.write('        0', 148); // the checksum counts as spaces; a file
    head.write('ustar\0' + '00', 257);
    const sum = head.reduce((a, b) => a + b, 0);
    head.write(`${sum.toString(8).padStart(6, '0')}\0 `, 148);
    blocks.push(head, body, Buffer.alloc((512 - (body.length % 512)) % 512));
  }
  return Buffer.concat([...blocks, Buffer.alloc(1024)]);
}

// timed returns how many milliseconds an action takes.
export async function timed(action) {
  const start = performance.now();
  await action();
  return performance.now() - start;
}

// repeat times an action n times, one after the other.
export async function repeat(n, action) {
  const times = [];
  for (let i = 0; i < n; i++) times.push(await timed(() => action(i)));
  return times;
}

export const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// until repeats a check until it holds. An error of the check counts as "not
// yet", because a host that starts refuses connections.
export async function until(what, check, limit = 60_000) {
  const end = performance.now() + limit;
  for (let last; ; await sleep(2)) {
    try {
      if (await check()) return;
      last = undefined;
    } catch (err) {
      last = err;
    }
    if (performance.now() > end) throw new Error(`${what}: not within ${limit / 1000} s`, { cause: last });
  }
}
