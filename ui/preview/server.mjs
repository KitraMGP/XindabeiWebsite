import { createServer } from 'node:http';
import { readFile } from 'node:fs/promises';
import { build } from 'esbuild';
import { fileURLToPath } from 'node:url';

const files = new Map([
  ['/', 'index.html'], ['/preview.css', 'preview.css'], ['/preview.js', 'preview.js'],
  ['/controls.css', '../../internal/web/static/controls.css'],
  ['/site.css', '../../internal/web/static/site.css'],
]);
const types = {html:'text/html', css:'text/css', js:'text/javascript'};
createServer(async (req, res) => {
  const path = new URL(req.url, 'http://localhost').pathname;
  const file = files.get(path);
  if (!file && path !== '/scene.css') return res.writeHead(404).end();
  try {
    const data = file ? await readFile(new URL(file, import.meta.url)) :
      (await build({entryPoints:[fileURLToPath(new URL('../src/scene.css', import.meta.url))],
        bundle:true, write:false})).outputFiles[0].contents;
    res.writeHead(200, {'Content-Type': types[(file || path).split('.').pop()] + '; charset=utf-8',
      'Cache-Control':'no-store', 'Content-Security-Policy':"default-src 'self'; style-src 'self' 'unsafe-inline'; img-src data:; form-action 'none'; frame-ancestors 'self'"});
    res.end(data);
  } catch (err) {
    console.error(err);
    res.writeHead(500).end('Preview build failed');
  }
}).listen(8091, '127.0.0.1', () => console.log('http://127.0.0.1:8091/'));
