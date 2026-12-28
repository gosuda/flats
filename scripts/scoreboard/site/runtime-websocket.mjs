'use strict';

import { randomBytes } from 'node:crypto';
import { request } from 'node:http';

import { Flats, app, repeat } from '../../lib/flats.mjs';

const source = `
export default {
  fetch() { return new Response("ok"); },
  websocket: { message(ws, data) { ws.send(data); } },
};
`;
const text = 1, ping = 9, pong = 10; // kinds of frame
const message = Buffer.alloc(100, 'x');

let socket;
let arrived = () => {};

export async function prepare(host) {
  const site = await new Flats(host).serve('app', app(source));
  socket = await connect(site);
  let bytes = Buffer.alloc(0);
  socket.on('data', (part) => {
    bytes = Buffer.concat([bytes, part]);
    // Every frame here is short, so its length is one byte.
    for (let end; bytes.length >= 2 && bytes.length >= (end = 2 + bytes[1]); bytes = bytes.subarray(end)) {
      const kind = bytes[0] & 15, content = bytes.subarray(2, end);
      if (kind === ping) send(pong, content);
      else arrived(kind === text && content.equals(message) ? undefined : new Error(`a frame of kind ${kind} came back`));
    }
  });
  socket.on('close', () => arrived(new Error('the connection was closed')));
}

// connect opens a WebSocket. The one of Node cannot send the Host header that
// names the flat.
function connect(site) {
  return new Promise((resolve, reject) => {
    const req = request({
      hostname: site.hostname, port: site.port,
      headers: {
        ...site.headers, Connection: 'Upgrade', Upgrade: 'websocket',
        'Sec-WebSocket-Version': '13', 'Sec-WebSocket-Key': randomBytes(16).toString('base64'),
      },
    });
    req.on('upgrade', (_, connection) => resolve(connection.setNoDelay()));
    req.on('response', (res) => reject(new Error(`no WebSocket but status ${res.statusCode}`)));
    req.on('error', reject);
    req.end();
  });
}

// send writes one frame, masked as every frame of a client has to be.
function send(kind, content) {
  const mask = randomBytes(4);
  socket.write(Buffer.concat([Buffer.from([0x80 | kind, 0x80 | content.length]), mask, content.map((b, i) => b ^ mask[i % 4])]));
}

export async function run() {
  return {
    'site.runtime-websocket/echo-message': await repeat(200, () => new Promise((resolve, reject) => {
      arrived = (err) => (err ? reject(err) : resolve());
      send(text, message);
    })),
  };
}
