'use strict';

import { execFile } from 'node:child_process';
import { promisify } from 'node:util';

import { Flats, repeat } from '../../lib/flats.mjs';

const start = promisify(execFile);

let binary;

export async function prepare(host) {
  binary = host.flats;
  await new Flats(host).create(100);
}

export async function run() {
  return {
    'platform.cli/list-100-flats': await repeat(40, async () => {
      const { stdout } = await start(binary, ['list']); // of the host in FLATS_URL
      if (new Set(stdout.match(/\bflat-\d+\b/g)).size !== 100) throw new Error(`the list is not complete:\n${stdout}`);
    }),
  };
}
