/**
 * Serve the viewer directory over HTTP on 127.0.0.1, for `task viewer` and
 * `task smoke:viewer`. Standard library only, so the viewer leg needs Node and
 * nothing else.
 *
 * Only files under this directory are served: a path that resolves (through
 * `..` or a symlink) to anything outside it gets 403. GET and HEAD only.
 *
 * Usage: node tools/viewer/serve.mjs [port]   (default 8931)
 */
import { createServer } from 'node:http';
import { createReadStream } from 'node:fs';
import { realpath, stat } from 'node:fs/promises';
import { extname, join, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

const HOST = '127.0.0.1';
const port = Number(process.argv[2] ?? 8931);
if (!Number.isInteger(port) || port < 1 || port > 65535) {
  console.error(`serve.mjs: invalid port ${JSON.stringify(process.argv[2])}`);
  process.exit(2);
}

const ROOT = await realpath(fileURLToPath(new URL('.', import.meta.url)));

const TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json',
  '.geojson': 'application/geo+json',
  '.png': 'image/png',
};

// resolve maps a request path to a file under ROOT, or returns an HTTP status.
async function resolve(rawURL) {
  let rel;
  try {
    rel = decodeURIComponent(new URL(rawURL, 'http://localhost').pathname);
  } catch {
    return 400;
  }
  if (rel.includes('\0')) return 400;
  let file = join(ROOT, rel);
  if (file !== ROOT && !file.startsWith(ROOT + sep)) return 403;
  try {
    if ((await stat(file)).isDirectory()) file = join(file, 'index.html');
    file = await realpath(file);
    if (!file.startsWith(ROOT + sep)) return 403;
    const st = await stat(file);
    return st.isFile() ? { file, size: st.size } : 404;
  } catch {
    return 404;
  }
}

const server = createServer(async (req, res) => {
  if (req.method !== 'GET' && req.method !== 'HEAD') {
    res.writeHead(405, { Allow: 'GET, HEAD' }).end();
    return;
  }
  const found = await resolve(req.url);
  if (typeof found === 'number') {
    res.writeHead(found, { 'Content-Type': 'text/plain; charset=utf-8' }).end(`${found}\n`);
    return;
  }
  res.writeHead(200, {
    'Content-Type': TYPES[extname(found.file).toLowerCase()] ?? 'application/octet-stream',
    'Content-Length': found.size,
    // frames/ is rewritten on every run; never let the browser keep an old one.
    'Cache-Control': 'no-store',
  });
  if (req.method === 'HEAD') {
    res.end();
    return;
  }
  createReadStream(found.file).on('error', () => res.destroy()).pipe(res);
});

server.listen(port, HOST, () => console.log(`viewer -> http://${HOST}:${port}/`));
