'use strict';

import { randomBytes } from 'node:crypto';

import { Flats, archive, page, repeat, until } from '../../lib/flats.mjs';

const uploads = 3;

// Random bytes, because nothing on the way can make them smaller.
const blob = randomBytes(10 * (1 << 20) - 4096);

let flats;
let count = 0;

export async function prepare(host) {
  flats = new Flats(host);
  await flats.set({ rate_limit_rps: '1000000' });
}

// A run has a flat of its own, because a flat keeps a limited number of
// versions.
export async function run() {
  const slug = `site-${++count}`;
  const site = flats.site(slug);
  const shows = (version) => until(`version ${version} is live`, async () => (await site.text('/')).includes(`Version ${version}<`));
  const archives = Array.from({ length: uploads }, (_, i) => archive({ 'index.html': page(`Version ${i + 1}`), 'blob.bin': blob }));

  const upload = await repeat(uploads, async (i) => {
    const version = i + 1;
    await flats.upload(slug, archives[i]);
    await flats.decide(await flats.api.json('POST', `/api/flats/${slug}/versions`, {}));
    await flats.decide(await flats.api.json('POST', `/api/flats/${slug}/deploy`, { version }));
    await shows(version);
  });
  const rollback = await repeat(4, async (i) => {
    const version = i % 2 === 0 ? uploads - 1 : uploads;
    await flats.decide(await flats.api.json('POST', `/api/flats/${slug}/rollback`, { version }));
    await shows(version);
  });
  await flats.decide(await flats.api.json('DELETE', `/api/flats/${slug}`));
  return { 'site.static/upload-to-live': upload, 'site.static/rollback': rollback };
}
