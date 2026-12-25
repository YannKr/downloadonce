// Real-browser test of the whole app on a fresh install.
//
//   node e2e/run.mjs                 build the server and test it
//   E2E_BINARY=/path node e2e/run.mjs    test an existing build
//   E2E_ONLY=http node e2e/run.mjs       one of: http, https, bare-proxy
//
// Each mode gets its own server, database and browser. Exit code 1 means at
// least one flow failed; e2e/artifacts then holds logs and screenshots.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { makeFixtures } from './fixtures.mjs';
import {
  addressProxy, chromium, freePort, makeCert, otherSite, short, startServer, tlsProxy,
} from './lib.mjs';
import { allFlows, bareProxyFlows } from './flows.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const artifacts = process.env.E2E_ARTIFACTS || path.join(here, 'artifacts');

const MODES = {
  http: { flows: allFlows },
  https: { flows: allFlows, tls: true, keepHost: true },
  // A proxy that passes neither the Host header nor any forwarding header.
  'bare-proxy': { flows: bareProxyFlows, tls: true, keepHost: false },
};

class Run {
  constructor(mode, dir, files, cert) {
    Object.assign(this, { mode, dir, files, cert, results: [], failed: new Set(), closers: [], issues: [], nextIP: 1 });
    this.https = Boolean(MODES[mode].tls);
  }

  async start(binary) {
    const { tls, keepHost } = MODES[this.mode];
    const appPort = await freePort();
    const publicPort = tls ? await freePort() : appPort;
    this.base = `${tls ? 'https' : 'http'}://localhost:${publicPort}`;
    this.logFile = path.join(artifacts, `${this.mode}-server.log`);
    const dataDir = path.join(this.dir, 'server');
    await fs.mkdir(dataDir, { recursive: true });
    this.server = await startServer({
      binary, dataDir, port: appPort, baseURL: this.base, logFile: this.logFile,
      env: { ALLOW_REGISTRATION: 'true', ...(keepHost ? { TRUSTED_PROXIES: '127.0.0.1' } : {}) },
    });
    this.closers.push(() => this.server.stop());
    if (tls) {
      const proxy = await tlsProxy({ tls: this.cert, port: publicPort, upstream: appPort, keepHost });
      this.closers.push(proxy.close);
    }
    this.other = await otherSite(tls ? this.cert : null);
    this.closers.push(this.other.close);
    this.browser = await chromium.launch({ headless: true });
    this.closers.push(() => this.browser.close());
    this.admin = await this.person({ direct: true });
  }

  // A clean browser profile: no cookies, no history. Unless direct, it also
  // has its own network address. Errors it meets are kept for the last flow.
  async person({ direct = false, strict = true } = {}) {
    const options = { ignoreHTTPSErrors: true, viewport: { width: 1280, height: 900 } };
    let ip = '127.0.0.1';
    if (!direct) {
      ip = `127.0.1.${this.nextIP++}`;
      const proxy = await addressProxy(ip);
      this.closers.push(proxy.close);
      options.proxy = { server: proxy.url };
    }
    const context = await this.browser.newContext(options);
    const page = await context.newPage();
    page.ip = ip;
    this.watch(page, strict);
    return page;
  }

  watch(page, strict) {
    const seen = () => { this.lastPage = page; };
    page.on('framenavigated', seen);
    page.dialogs = [];
    page.on('dialog', (d) => { page.dialogs.push(d.message()); d.accept().catch(() => {}); });
    page.strict = strict;
    const note = (text) => {
      if (page.strict) this.issues.push(`${short(page.url())}: ${text}`);
    };
    page.on('pageerror', (e) => note(`script error: ${e.message}`));
    page.on('console', (m) => {
      if (m.type() === 'error') note(`console error: ${m.text()} ${short(m.location().url || '')}`.trim());
    });
  }

  // Runs one flow and prints its line. needs names flows that must have
  // passed: without them this one cannot be judged, and counts as failed.
  async flow(name, fn, needs = []) {
    const started = Date.now();
    const missing = [].concat(needs).find((n) => this.failed.has(n));
    let error = missing ? new Error(`not run: needs "${missing}"`) : null;
    this.lastPage = null;
    if (!error) {
      try {
        await fn();
        if (this.server.crashed()) throw new Error('the server stopped');
      } catch (e) {
        error = e;
        await this.screenshot(name);
      }
    }
    if (error) this.failed.add(name);
    const secs = ((Date.now() - started) / 1000).toFixed(1);
    const reason = error ? ` - ${String(error.message).split('\n')[0].slice(0, 500)}` : '';
    this.results.push(!error);
    console.log(`${error ? 'FAIL' : 'PASS'} [${this.mode}] ${name}${reason} (${secs}s)`);
    if (error && !missing && process.env.E2E_DEBUG) console.log(error.stack);
    return !error;
  }

  async screenshot(name) {
    if (!this.lastPage || this.lastPage.isClosed()) return;
    const file = `${this.mode}-${name.replace(/[^a-z0-9]+/gi, '-').toLowerCase()}.png`;
    await this.lastPage.screenshot({ path: path.join(artifacts, file), fullPage: true, timeout: 5000 }).catch(() => {});
  }

  async stop() {
    for (const close of this.closers.reverse()) await close().catch(() => {});
  }
}

async function main() {
  const started = Date.now();
  await fs.rm(artifacts, { recursive: true, force: true });
  await fs.mkdir(artifacts, { recursive: true });
  const tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'downloadonce-e2e-'));
  try {
    let binary = process.env.E2E_BINARY && path.resolve(process.env.E2E_BINARY);
    if (!binary) {
      binary = path.join(tmp, 'server');
      execFileSync('go', ['build', '-o', binary, './cmd/server'], { cwd: path.dirname(here), stdio: 'inherit' });
    }
    const [files, cert] = await Promise.all([makeFixtures(path.join(tmp, 'files')), makeCert(tmp)]);

    const modes = process.env.E2E_ONLY ? process.env.E2E_ONLY.split(',') : Object.keys(MODES);
    const unknown = modes.find((m) => !MODES[m]);
    if (unknown) throw new Error(`E2E_ONLY: no such mode "${unknown}"; use ${Object.keys(MODES).join(', ')}`);
    const results = (await Promise.all(modes.map(async (mode) => {
      const run = new Run(mode, path.join(tmp, mode), files, cert);
      try {
        await run.start(binary);
        await MODES[mode].flows(run);
      } catch (e) {
        console.log(`FAIL [${mode}] test run broke off - ${e.stack}`);
        run.results.push(false);
      } finally {
        await run.stop();
      }
      return run.results;
    }))).flat();

    const failed = results.filter((ok) => !ok).length;
    const secs = Math.round((Date.now() - started) / 1000);
    console.log(`\n${results.length - failed} passed, ${failed} failed in ${secs} s`);
    if (failed) {
      console.log(`Server logs and screenshots: ${artifacts}`);
      process.exitCode = 1;
    } else {
      await fs.rm(artifacts, { recursive: true, force: true });
    }
  } finally {
    await fs.rm(tmp, { recursive: true, force: true }).catch(() => {});
  }
}

main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
