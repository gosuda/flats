// Runs one scenario of the feature scoreboard for the runner in
// internal/scoreboard, which starts this file with the path of the scenario.
// The runner writes one command on each line of the standard input and reads
// one line of JSON for each from the standard output.
'use strict';

import { createInterface } from 'node:readline';
import { pathToFileURL } from 'node:url';
import { inspect } from 'node:util';

import { Flats, until } from '../lib/flats.mjs';

const lines = createInterface({ input: process.stdin })[Symbol.asyncIterator]();
const say = (message) => process.stdout.write(`${JSON.stringify(message)}\n`);
console.log = console.error; // the standard output belongs to the runner

async function next() {
  const { value, done } = await lines.next();
  if (done) process.exit();
  return JSON.parse(value);
}

// ask makes the runner stop or start the host.
async function ask(what) {
  say({ host: what });
  await next();
}

const ready = ({ api }) => until('the host starts', () => new Flats({ api, sites: api }).api.json('GET', '/api/status'));

const scenario = await import(pathToFileURL(process.argv[2]));
let host;
for (;;) {
  const command = await next();
  try {
    if (command.prepare) {
      host = { ...command.prepare, stop: () => ask('stop'), start: () => ask('start') };
      await ready(host);
      await scenario.prepare(host);
      say({ times: {} });
    } else {
      say({ times: await scenario.run(host) });
    }
  } catch (err) {
    say({ error: inspect(err) });
  }
}
