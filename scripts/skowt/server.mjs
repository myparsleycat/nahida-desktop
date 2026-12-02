// Local receiver for the in-page capture helper.
//
//   bun scripts/skowt/server.mjs
//
// Listens on port 8788, or on SKOWT_PORT when Windows reserves 8788 (netsh int ipv4 show excludedportrange
// protocol=tcp).
//
// GET  /ping       health check
// GET  /targets    state/remaining.json (what capture-page.js loads)
// GET  /all        state/targets.json
// POST /upload?name=<stem>.bin.gz   writes work/incoming/<stem>.bin.gz
//
// Binds 127.0.0.1 only.

import { mkdir, readdir } from 'node:fs/promises';
import path from 'node:path';

const ROOT = path.resolve(import.meta.dir);
const STATE = path.join(ROOT, 'state');
const INCOMING = path.join(ROOT, 'work', 'incoming');

await mkdir(INCOMING, { recursive: true });

const headers = {
  'access-control-allow-origin': 'https://skowt.cc',
  'access-control-allow-methods': 'GET, POST, OPTIONS',
  'access-control-allow-headers': '*',
  'access-control-allow-private-network': 'true',
  'access-control-allow-credentials': 'true',
};

const PORT = Number(process.env.SKOWT_PORT || 8788);
if (!Number.isInteger(PORT) || PORT < 1 || PORT > 65535) {
  throw new Error(`SKOWT_PORT must be a port number, got ${process.env.SKOWT_PORT}`);
}

const server = Bun.serve({
  port: PORT,
  hostname: '127.0.0.1',
  async fetch(req) {
    const url = new URL(req.url);
    if (req.method === 'OPTIONS') return new Response(null, { status: 204, headers });
    if (url.pathname === '/ping') return new Response('pong', { headers });
    if (url.pathname === '/script') {
      const script = (await Bun.file(path.join(ROOT, 'capture-page.js')).text()).replace(
        "'http://127.0.0.1:8788'",
        `'http://127.0.0.1:${PORT}'`,
      );
      return new Response(script, {
        headers: { ...headers, 'content-type': 'text/javascript; charset=utf-8' },
      });
    }
    if (url.pathname === '/targets') {
      return new Response(await Bun.file(path.join(STATE, 'remaining.json')).arrayBuffer(), { headers });
    }
    if (url.pathname === '/all') {
      return new Response(await Bun.file(path.join(STATE, 'targets.json')).arrayBuffer(), { headers });
    }
    if (url.pathname === '/received') {
      let files = [];
      try {
        files = await readdir(INCOMING);
      } catch {}
      const received = files.filter((f) => f.endsWith('.bin.gz')).map((f) => f.replace(/\.bin\.gz$/, ''));
      return new Response(JSON.stringify({ received }), {
        headers: { ...headers, 'content-type': 'application/json; charset=utf-8' },
      });
    }
    if (url.pathname === '/upload' && req.method === 'POST') {
      const name = url.searchParams.get('name') ?? '';
      if (!/^[a-z0-9-]+\.bin\.gz$/.test(name)) {
        return new Response('bad name', { status: 400, headers });
      }
      const body = new Uint8Array(await req.arrayBuffer());
      await Bun.write(path.join(INCOMING, name), body);
      return new Response(JSON.stringify({ ok: true, name, bytes: body.length }), { headers });
    }
    return new Response('not found', { status: 404, headers });
  },
});

console.log(`skowt handoff receiver: ${server.url}`);
