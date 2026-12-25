// Server, proxies and browser helpers for the end-to-end test.
import { spawn, execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { createRequire } from 'node:module';
import fsSync from 'node:fs';
import fs from 'node:fs/promises';
import http from 'node:http';
import https from 'node:https';
import net from 'node:net';
import path from 'node:path';

// require() finds a playwright installed next to this file and, unlike
// import, also one reachable through NODE_PATH.
const { chromium } = createRequire(import.meta.url)('playwright');
export { chromium };

const exec = promisify(execFile);
export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

export function assert(cond, message) {
  if (!cond) throw new Error(message);
}

export async function until(what, fn, { timeout = 60000, every = 300 } = {}) {
  const end = Date.now() + timeout;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) throw new Error(`timed out after ${timeout / 1000} s waiting for ${what}`);
    await sleep(every);
  }
}

export async function freePort() {
  const s = net.createServer();
  await new Promise((r) => s.listen(0, '127.0.0.1', r));
  const { port } = s.address();
  await new Promise((r) => s.close(r));
  return port;
}

export async function makeCert(dir) {
  const key = path.join(dir, 'key.pem');
  const cert = path.join(dir, 'cert.pem');
  await exec('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '2', '-keyout', key, '-out', cert,
    '-subj', '/CN=localhost', '-addext', 'subjectAltName=DNS:localhost,IP:127.0.0.1']);
  return { key: await fs.readFile(key), cert: await fs.readFile(cert) };
}

const listen = (server, port = 0, host = '127.0.0.1') => new Promise((resolve, reject) => {
  server.once('error', reject);
  server.listen(port, host, () => resolve(server.address().port));
});

function closer(server) {
  const sockets = new Set();
  server.on('connection', (s) => { sockets.add(s); s.on('close', () => sockets.delete(s)); });
  return () => new Promise((r) => { server.close(r); sockets.forEach((s) => s.destroy()); });
}

// Ends TLS in front of the app. With keepHost and forwarded it behaves as the
// README's proxy examples do; without them, as a bare nginx "proxy_pass".
export async function tlsProxy({ tls, port, upstream, keepHost }) {
  const server = https.createServer(tls, (req, res) => {
    const headers = { ...req.headers };
    if (keepHost) {
      const from = req.socket.remoteAddress;
      headers['x-forwarded-for'] = headers['x-forwarded-for'] ? `${headers['x-forwarded-for']}, ${from}` : from;
      headers['x-forwarded-proto'] = 'https';
    } else {
      headers.host = `127.0.0.1:${upstream}`;
    }
    const up = http.request({ host: '127.0.0.1', port: upstream, method: req.method, path: req.url, headers }, (r) => {
      res.writeHead(r.statusCode, r.rawHeaders);
      r.on('error', () => res.destroy());
      r.pipe(res);
    });
    up.on('error', () => (res.headersSent ? res.destroy() : res.writeHead(502).end('proxy: app not reachable')));
    res.on('close', () => up.destroy());
    req.pipe(up);
  });
  const close = closer(server);
  await listen(server, port);
  return { close };
}

// A forward proxy that makes a browser arrive from its own loopback address.
// Every person in the test is then a separate client to the rate limiter and
// the audit log, as they would be in real use, and the limits stay as shipped.
export async function addressProxy(localAddress) {
  const server = http.createServer((req, res) => {
    const u = new URL(req.url);
    const up = http.request({
      host: '127.0.0.1', port: u.port || 80, localAddress, method: req.method,
      path: u.pathname + u.search, headers: { ...req.headers, host: u.host },
    }, (r) => {
      res.writeHead(r.statusCode, r.rawHeaders);
      r.on('error', () => res.destroy());
      r.pipe(res);
    });
    up.on('error', () => (res.headersSent ? res.destroy() : res.writeHead(502).end()));
    res.on('close', () => up.destroy());
    req.pipe(up);
  });
  server.on('connect', (req, socket, head) => {
    const port = Number(req.url.split(':').pop());
    const up = net.connect({ host: '127.0.0.1', port, localAddress }, () => {
      socket.write('HTTP/1.1 200 OK\r\n\r\n');
      up.write(head);
      up.pipe(socket);
      socket.pipe(up);
    });
    up.on('error', () => socket.destroy());
    socket.on('error', () => up.destroy());
    socket.on('close', () => up.destroy());
  });
  const close = closer(server);
  const port = await listen(server);
  return { url: `http://127.0.0.1:${port}`, close };
}

// Another website. It records what it is told and serves pages that post
// forms to the app without the visitor asking for it.
export async function otherSite(tls) {
  const seen = [];
  const handler = (req, res) => {
    const url = new URL(req.url, 'http://x');
    seen.push({ path: url.pathname, referer: req.headers.referer });
    res.setHeader('Content-Type', 'text/html; charset=utf-8');
    if (url.pathname !== '/attack') return res.end('<title>Other site</title><h1>Other site</h1>');
    const { action, fields } = JSON.parse(url.searchParams.get('form'));
    const esc = (s) => String(s).replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;');
    const form = `<form id="f" method="POST" action="${esc(action)}">${Object.entries(fields)
      .map(([k, v]) => `<input type="hidden" name="${esc(k)}" value="${esc(v)}">`).join('')}</form>`
      + '<script>document.getElementById("f").submit()</script>';
    // A sandboxed frame sends "Origin: null", which must not count as the app's own.
    if (url.searchParams.get('sandbox')) {
      return res.end(`<iframe sandbox="allow-scripts allow-forms allow-top-navigation" srcdoc="${esc(
        form.replace('<form', '<form target="_top"'))}"></iframe>`);
    }
    return res.end(form);
  };
  const server = tls ? https.createServer(tls, handler) : http.createServer(handler);
  const close = closer(server);
  const port = await listen(server);
  const scheme = tls ? 'https' : 'http';
  return { seen, close, sameSite: `${scheme}://localhost:${port}`, crossSite: `${scheme}://127.0.0.1:${port}` };
}

export async function startServer({ binary, dataDir, port, baseURL, logFile, env = {} }) {
  const log = fsSync.openSync(logFile, 'a');
  const child = spawn(binary, [], {
    cwd: dataDir,
    stdio: ['ignore', log, log],
    env: {
      PATH: process.env.PATH, HOME: dataDir, TMPDIR: dataDir,
      LISTEN_ADDR: `127.0.0.1:${port}`, DATA_DIR: path.join(dataDir, 'data'), BASE_URL: baseURL,
      WORKER_COUNT: '2', VENV_PATH: process.env.VENV_PATH || '/opt/venv', ...env,
    },
  });
  fsSync.closeSync(log);
  let exited = null;
  child.on('exit', (code, signal) => { exited = signal || code; });
  await until('the server to start', () => {
    if (exited !== null) throw new Error(`the server stopped at once (${exited}); see ${logFile}`);
    return new Promise((r) => {
      const s = net.connect(port, '127.0.0.1', () => { s.destroy(); r(true); });
      s.on('error', () => r(false));
    });
  }, { timeout: 20000, every: 100 });
  return {
    crashed: () => exited !== null,
    stop: async () => {
      if (exited !== null) return;
      child.kill('SIGTERM');
      const end = Date.now() + 5000;
      while (exited === null && Date.now() < end) await sleep(50);
      if (exited === null) child.kill('SIGKILL');
    },
  };
}

// Clicks something that loads a page and returns the page's response. A page
// that answers with an error fails the flow, with the server's own words.
export async function submit(page, target, { allowError = false } = {}) {
  const locator = typeof target === 'string' ? page.locator(target) : target;
  const [res] = await Promise.all([page.waitForNavigation({ timeout: 30000 }), locator.click()]);
  if (!allowError) await assertOK(page, res);
  return res;
}

export async function assertOK(page, res) {
  const text = (await page.locator('body').innerText().catch(() => '')).trim().replace(/\s+/g, ' ');
  if (res && res.status() >= 400) {
    throw new Error(`${res.request().method()} ${short(res.url())} answered ${res.status()}: ${text.slice(0, 200)}`);
  }
  // A template that fails half-way still answers 200, with this at the break.
  assert(!/Internal server error$/i.test(text), `the page ${short(page.url())} breaks off with "Internal server error"`);
}

export async function visit(page, url, { allowError = false } = {}) {
  let res;
  for (let tries = 1; ; tries++) {
    try {
      res = await page.goto(url);
      break;
    } catch (e) {
      // Campaign pages reload themselves when a file is ready, which can cut in.
      if (tries === 5 || !/interrupted by another navigation|ERR_ABORTED/.test(e.message)) throw e;
      await page.waitForLoadState().catch(() => {});
    }
  }
  if (!allowError) await assertOK(page, res);
  return res;
}

const UUID = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g;
export const short = (url) => url.replace(/^https?:\/\/[^/]+/, '').replace(UUID, '{id}');

export async function expectText(page, text, what = '') {
  try {
    await page.locator('body').filter({ hasText: text }).first().waitFor({ timeout: 8000 });
  } catch {
    const body = (await page.locator('main, body').first().innerText()).replace(/\s+/g, ' ').slice(0, 300);
    throw new Error(`${what ? `${what}: ` : ''}"${text}" is not on ${short(page.url())}; the page says: ${body}`);
  }
}
