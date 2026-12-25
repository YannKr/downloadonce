// The flows. Each one asserts what a person would see, and prints one line.
import { createHash } from 'node:crypto';
import fs from 'node:fs/promises';
import http from 'node:http';
import https from 'node:https';
import path from 'node:path';
import {
  checkImage, checkPDF, checkVideo, flatDeviation, renderPDF, unzip,
} from './fixtures.mjs';
import { assert, expectText, short, sleep, submit, until, visit } from './lib.mjs';

const ADMIN = { name: 'Ada Admin', email: 'ada@example.com', password: 'correct horse battery' };
const MEMBER = { name: "Mia O'Member", email: 'mia@example.com', password: 'another long password' };

const OBRIEN = { name: "O'Brien 100%, Ltd", email: 'obrien@example.com', org: 'Smith & Sons <Film>' };
const LILEI = { name: '李雷', email: 'lilei@example.com', org: '北京电影' };
const ZOE = { name: 'Zoë Müller-Łukasz', email: 'zoe@example.com', org: '' };
const PEOPLE = [OBRIEN, LILEI, ZOE];

const SETUP = 'first-run setup creates the admin account';
const UPLOAD = 'upload picture, film and PDF on the upload page';
const PEOPLE_FLOW = 'add recipients with awkward names';

const sha = async (file) => createHash('sha256').update(await fs.readFile(file)).digest('hex');
const row = (page, text) => page.locator('table > tbody > tr').filter({ hasText: text });

async function setup(t) {
  return t.flow(SETUP, async () => {
    const page = t.admin;
    await visit(page, `${t.base}/`);
    assert(page.url().endsWith('/setup'), `a fresh install opens ${short(page.url())}, not /setup`);
    await page.fill('#name', ADMIN.name);
    await page.fill('#email', ADMIN.email);
    await page.fill('#password', ADMIN.password);
    await page.fill('#password_confirm', ADMIN.password);
    await submit(page, 'main button[type=submit]');
    if (page.url().includes('/login')) await login(page, ADMIN);
    assert(page.url().endsWith('/dashboard'), `after setup and login the browser is on ${short(page.url())}`);
    await expectText(page, 'Dashboard');
  });
}

async function login(page, who) {
  await page.fill('#email', who.email);
  await page.fill('#password', who.password);
  await submit(page, 'main button[type=submit]');
}

async function uploadOnPage(t, page, file) {
  await visit(page, `${t.base}/assets/upload`);
  await page.setInputFiles('#file-input', file);
  await page.click('#start-upload-btn');
  const error = page.locator('#upload-error');
  await Promise.race([
    page.waitForURL(`${t.base}/assets`, { timeout: 60000 }),
    error.waitFor({ state: 'visible', timeout: 60000 }).then(async () => {
      throw new Error(`upload page says: ${await error.innerText()}`);
    }),
  ]);
}

async function addRecipient(t, page, who) {
  await visit(page, `${t.base}/recipients`);
  await page.fill('#name', who.name);
  await page.fill('#email', who.email);
  await page.fill('#org', who.org || '');
  await submit(page, page.getByRole('button', { name: 'Add', exact: true }));
}

// Fills in the New Campaign form and returns the campaign page's address.
async function createCampaign(t, page, { name, files, people = PEOPLE, max = 5, group, fill }) {
  await visit(page, `${t.base}/campaigns/new`);
  await page.fill('#name', name);
  for (const f of files) {
    await page.locator('#asset-list label').filter({ hasText: f }).first().locator('input').check();
  }
  for (const p of people) {
    await page.locator('label').filter({ hasText: p.email }).locator('input[name=recipient_ids]').check();
  }
  if (group) await page.locator('label').filter({ hasText: group }).locator('input[name=group_ids]').check();
  await page.fill('#max_downloads', String(max));
  if (fill) {
    await page.locator('details summary').first().click();
    await fill(page);
  }
  await submit(page, page.getByRole('button', { name: 'Create Campaign' }));
  await expectText(page, name);
  assert(/\/campaigns\/[0-9a-f-]{36}$/.test(page.url()), `creating a campaign ends on ${short(page.url())}`);
  return page.url();
}

async function publish(page, url) {
  await visit(page, url);
  await submit(page, page.getByRole('button', { name: 'Publish' }));
}

const headerState = async (page) => (await page.locator('.page-header .badge').first().innerText()).trim();

async function waitReady(t, url, timeout = 120000) {
  const page = await t.admin.context().newPage();
  t.watch(page, true);
  try {
    await until('the campaign to be ready', async () => {
      await visit(page, url);
      const state = await headerState(page);
      if (state === 'FAILED' || state === 'PARTIAL') {
        const why = await page.locator('details pre').first().textContent().catch(() => '');
        throw new Error(`campaign is ${state}: ${why.replace(/\s+/g, ' ').slice(0, 250)}`);
      }
      const retrying = page.locator('details pre');
      if (await retrying.count()) {
        throw new Error(`a job failed: ${(await retrying.first().textContent()).replace(/\s+/g, ' ').slice(0, 250)}`);
      }
      return state === 'READY';
    }, { timeout, every: 700 });
    return await readLinks(page);
  } finally {
    await page.close();
  }
}

async function readLinks(page) {
  const links = {};
  for (const r of await page.locator('tr[data-token-id]').all()) {
    const input = r.locator('.url-input');
    if (await input.count()) links[(await r.locator('td').nth(1).innerText()).trim()] = await input.inputValue();
  }
  return links;
}

async function campaign(t, options) {
  const url = await createCampaign(t, t.admin, options);
  await publish(t.admin, url);
  return { url, links: await waitReady(t, url) };
}

// Clicks a download link as a recipient would and returns the saved file.
async function download(t, page, target, label) {
  const locator = typeof target === 'string' ? page.locator(target) : target;
  const refused = page.waitForResponse((r) => r.url().includes('/d/') && r.status() >= 400, { timeout: 30000 })
    .then(async (r) => { throw new Error(`download answered ${r.status()}: ${(await r.text()).trim().slice(0, 200)}`); });
  refused.catch(() => {});
  const wait = page.waitForEvent('download', { timeout: 30000 });
  wait.catch(() => {});
  await locator.click();
  const dl = await Promise.race([wait, refused]);
  const dir = path.join(t.dir, 'got', label);
  await fs.mkdir(dir, { recursive: true });
  const file = path.join(dir, dl.suggestedFilename());
  await dl.saveAs(file);
  return file;
}

const DOWNLOAD_BUTTON = 'a.btn-lg:has-text("Download File")';

async function openLink(t, link, who) {
  const page = await t.person();
  await visit(page, link);
  await expectText(page, `Prepared for: ${who.name}`, 'download page');
  return page;
}

async function detect(t, page, file) {
  await visit(page, `${t.base}/detect`);
  await page.setInputFiles('#file', file);
  await submit(page, page.getByRole('button', { name: 'Analyze File' }));
  if (!/\/detect\/[0-9a-f-]{36}$/.test(page.url())) {
    throw new Error(`the leak check did not start: ${(await page.locator('main').innerText()).replace(/\s+/g, ' ').slice(0, 200)}`);
  }
  const id = page.url();
  // The page reloads itself, so read it only between reloads.
  return until('the leak check to finish', async () => {
    const text = await page.locator('main').innerText().catch(() => '');
    assert(page.url() === id, `the result page moved to ${short(page.url())}`);
    return text && !text.includes('Analyzing file') && text.replace(/\s+/g, ' ');
  }, { timeout: 60000 });
}

function assertNames(text, who) {
  assert(text.includes(who.email) && text.includes(who.name),
    `the leak check should name ${who.name} <${who.email}>, it says: ${text.slice(0, 300)}`);
  for (const p of PEOPLE) assert(p === who || !text.includes(p.email), `the leak check also names ${p.email}`);
}

function assertNoMatch(text) {
  assert(!/recipient identified|recipient name/i.test(text) && !PEOPLE.some((p) => text.includes(p.email)),
    `the leak check claims a match: ${text.slice(0, 300)}`);
}

// A plain HTTP request from a recipient's address with the browser's cookies.
// It can stop half-way, which a browser download cannot be told to do.
async function rawGet(t, page, url, { headers = {}, stopAfter = Infinity } = {}) {
  const u = new URL(url);
  const cookie = (await page.context().cookies(url)).map((c) => `${c.name}=${c.value}`).join('; ');
  const agent = await page.evaluate(() => navigator.userAgent);
  return new Promise((resolve, reject) => {
    const req = (t.https ? https : http).request({
      host: '127.0.0.1', port: u.port, path: u.pathname, localAddress: page.ip, rejectUnauthorized: false,
      headers: { Host: u.host, 'User-Agent': agent, ...(cookie ? { Cookie: cookie } : {}), ...headers },
    }, (res) => {
      const chunks = [];
      let size = 0;
      const done = () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks) });
      res.on('data', (c) => {
        chunks.push(c);
        size += c.length;
        if (size >= stopAfter) { req.destroy(); done(); }
      });
      res.on('end', done);
      res.on('error', () => {});
    });
    req.on('error', (e) => reject(e));
    req.end();
  });
}

async function crossSiteFlow(t) {
  await t.flow('forms posted from another website are refused', async () => {
    const page = await t.admin.context().newPage();
    t.watch(page, false);
    try {
      // A well-formed token, but one the attacker got for a session of their own.
      const attacker = await t.person();
      await visit(attacker, `${t.base}/login`);
      const token = await attacker.evaluate(() => document.querySelector('input[name="gorilla.csrf.Token"]')?.value || '');
      const cases = [];
      for (const [kind, site] of [['another port', t.other.sameSite], ['another host', t.other.crossSite]]) {
        cases.push([kind, site, ''], [`${kind}, sandboxed`, site, '&sandbox=1']);
      }
      for (const [i, [kind, site, extra]] of cases.entries()) {
        const form = {
          action: `${t.base}/recipients`,
          fields: { name: `Planted ${i}`, email: `planted${i}@example.com`, 'gorilla.csrf.Token': token },
        };
        const posted = page.waitForResponse((r) => r.request().method() === 'POST' && r.url().startsWith(t.base));
        await page.goto(`${site}/attack?form=${encodeURIComponent(JSON.stringify(form))}${extra}`,
          { waitUntil: 'commit' }).catch(() => {});
        const res = await posted;
        await page.waitForLoadState().catch(() => {});
        const toLogin = res.status() === 303 && res.headers().location === '/login';
        assert(res.status() === 403 || toLogin, `a form from ${kind} was answered ${res.status()}, not refused`);
      }
      await visit(t.admin, `${t.base}/recipients`);
      assert(await row(t.admin, 'planted').count() === 0, 'a form on another website added a recipient');
    } finally {
      await page.close();
    }
  }, SETUP);

  await t.flow('a form without a valid token is refused', async () => {
    const page = await t.admin.context().newPage();
    t.watch(page, false);
    try {
      for (const token of [null, 'bm90IGEgdG9rZW4=']) {
        await visit(page, `${t.base}/recipients`);
        await page.evaluate((value) => {
          for (const el of document.querySelectorAll('input[name="gorilla.csrf.Token"]')) {
            if (value === null) el.remove(); else el.value = value;
          }
        }, token);
        await page.fill('#name', 'Tokenless');
        await page.fill('#email', 'tokenless@example.com');
        const res = await submit(page, page.getByRole('button', { name: 'Add', exact: true }), { allowError: true });
        assert(res.status() === 403, `a post with ${token ? 'a wrong' : 'no'} token was answered ${res.status()}`);
      }
      await visit(page, `${t.base}/recipients`);
      assert(await row(page, 'tokenless@').count() === 0, 'a post without a token added a recipient');
      const status = await page.evaluate(() => fetch('/upload/chunks/init', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ filename: 'x.jpg', size: 10, mime_type: 'image/jpeg', chunk_size: 10 }),
      }).then((r) => r.status));
      assert(status === 403, `an upload without a token was answered ${status}`);
    } finally {
      await page.close();
    }
  }, SETUP);
}

export async function allFlows(t) {
  // A broken sign-up blocks everything else, so there is nothing more to learn.
  if (!await setup(t)) return;
  await accountFlows(t);
  await crossSiteFlow(t);
  await assetFlows(t);
  await recipientFlows(t);
  await brandingFlow(t);
  await campaignFlows(t);
  await accessFlows(t);
  await manageFlows(t);
  await detectFlows(t);
  await settingsFlows(t);
  await adminFlows(t);
  await crawlFlows(t);
}

// The same app behind a proxy that hides the public host name from it.
export async function bareProxyFlows(t) {
  if (!await setup(t)) return;
  await crossSiteFlow(t);
  await t.flow(UPLOAD, () => uploadOnPage(t, t.admin, t.files.jpg), SETUP);
  await t.flow(PEOPLE_FLOW, () => addRecipient(t, t.admin, OBRIEN), SETUP);
  await t.flow('password link opens and downloads', async () => {
    const { links } = await campaign(t, {
      name: 'Behind a proxy', files: ['photo.jpg'], people: [OBRIEN],
      fill: (page) => page.fill('#download_password', 'sesame'),
    });
    const page = await t.person();
    await visit(page, links[OBRIEN.email]);
    await page.fill('#password', 'sesame');
    await submit(page, page.getByRole('button', { name: 'Unlock' }));
    await checkImage(await download(t, page, DOWNLOAD_BUTTON, 'proxy'), 'JPEG', 1200, 900);
  }, [UPLOAD, PEOPLE_FLOW]);
  await t.flow('log out', async () => {
    await visit(t.admin, `${t.base}/dashboard`);
    // Everyone shares the proxy's address here, so the login page may be rate-limited.
    const res = await submit(t.admin, 'nav form button', { allowError: true });
    assert([200, 429].includes(res.status()), `logging out is answered ${res.status()}`);
    assert(t.admin.url().endsWith('/login'), `logging out ends on ${short(t.admin.url())}`);
  }, SETUP);
}

async function accountFlows(t) {
  await t.flow('wrong password, log in, log out', async () => {
    const page = await t.person();
    await visit(page, `${t.base}/login`);
    await login(page, { ...ADMIN, password: 'not the password' });
    await expectText(page, 'Invalid email or password');
    assert(page.url().endsWith('/login'), 'a wrong password leaves the login page');
    await login(page, ADMIN);
    assert(page.url().endsWith('/dashboard'), `logging in ends on ${short(page.url())}`);
    const cookie = (await page.context().cookies(t.base)).find((c) => c.httpOnly && /session/.test(c.name));
    assert(cookie, 'there is no HttpOnly session cookie');
    assert(cookie.sameSite === 'Lax' || cookie.sameSite === 'Strict', `session cookie SameSite is ${cookie.sameSite}`);
    assert(cookie.secure === t.https, `session cookie Secure is ${cookie.secure} on ${t.mode}`);
    await submit(page, 'nav form button');
    assert(page.url().endsWith('/login'), `logging out ends on ${short(page.url())}`);
    await visit(page, `${t.base}/dashboard`);
    assert(page.url().endsWith('/login'), 'the dashboard still opens after logging out');
  }, SETUP);

  await t.flow('setup cannot be run a second time', async () => {
    const page = await t.person();
    await visit(page, `${t.base}/setup`);
    assert(!page.url().endsWith('/setup'), 'the setup page is still open to anyone');
  }, SETUP);

  await t.flow('register a new account', async () => {
    const page = await t.person();
    await visit(page, `${t.base}/login`);
    await submit(page, page.getByRole('link', { name: 'Register' }));
    await page.fill('#name', MEMBER.name);
    await page.fill('#email', MEMBER.email);
    await page.fill('#password', MEMBER.password);
    await page.fill('#password_confirm', MEMBER.password);
    await submit(page, 'main button[type=submit]');
    if (page.url().includes('/login')) await login(page, MEMBER);
    assert(page.url().endsWith('/dashboard'), `after registering the browser is on ${short(page.url())}`);
    await expectText(page, `Logout (${MEMBER.name})`);
    t.member = page;
    assert(await page.locator('nav a[href="/admin/users"]').count() === 0, 'a new member sees the admin menu');
    page.strict = false;
    const res = await visit(page, `${t.base}/admin/users`, { allowError: true });
    assert(res.status() === 403, `a member opening the admin page is answered ${res.status()}`);
    page.strict = true;
  }, SETUP);

  await t.flow('forgot-password page answers', async () => {
    const page = await t.person();
    await visit(page, `${t.base}/forgot-password`);
    await page.fill('#email', ADMIN.email);
    await submit(page, 'main button[type=submit]');
    await expectText(page, /not configured|has been sent/i);
    await visit(page, `${t.base}/reset-password?token=made-up`);
    await expectText(page, /invalid or has expired/i);
  }, SETUP);

  await t.flow('password guessing is slowed down', async () => {
    const page = await t.person({ strict: false });
    await visit(page, `${t.base}/login`);
    const statuses = [];
    for (let i = 0; i < 8 && !statuses.includes(429); i++) {
      await page.fill('#email', ADMIN.email);
      await page.fill('#password', `guess number ${i}`);
      statuses.push((await submit(page, 'main button[type=submit]', { allowError: true })).status());
    }
    assert(statuses.includes(429), `eight quick guesses were answered ${statuses.join(', ')}`);
  }, SETUP);
}

async function assetFlows(t) {
  const page = t.admin;
  const facts = {
    jpg: ['photo.jpg', 'image', '1200x900'],
    png: ['picture.png', 'image', '1000x760'],
    webp: ['web.webp', 'image', '1100x800'],
    mp4: ['film.mp4', 'video', '640x360'],
    pdf: ['paper.pdf', 'document', '2 pages'],
    flat: ['flat.png', 'image', '800x600'],
  };
  await t.flow(UPLOAD, async () => {
    for (const [key, [name, ...rest]] of Object.entries(facts)) {
      await uploadOnPage(t, page, t.files[key]);
      const text = (await row(page, name).first().innerText()).replace(/\s+/g, ' ');
      for (const fact of rest) assert(text.includes(fact), `${name} should be listed as ${fact}: ${text}`);
    }
  }, SETUP);

  await t.flow('a large file sent in chunks arrives whole', async () => {
    await uploadOnPage(t, page, t.files.large);
    const file = await download(t, page, row(page, 'large.png').getByRole('link', { name: 'Download' }), 'original');
    assert(await sha(file) === await sha(t.files.large), 'the stored file differs from the one uploaded');
  }, SETUP);

  // The page itself uploads in chunks; the plain form post is what it falls back on.
  await t.flow('upload with a plain form post', async () => {
    const send = async (files) => {
      await visit(page, `${t.base}/assets/upload`);
      await page.evaluate(() => {
        const token = document.querySelector('input[name="gorilla.csrf.Token"]');
        const form = Object.assign(document.createElement('form'),
          { id: 'plain', method: 'POST', action: '/assets/upload', enctype: 'multipart/form-data' });
        form.append(token.cloneNode(), Object.assign(document.createElement('input'),
          { type: 'file', name: 'files', multiple: true }), document.createElement('button'));
        document.querySelector('main').append(form);
      });
      await page.setInputFiles('#plain input[type=file]', files);
      await submit(page, '#plain button');
    };
    // Given by content: a browser under a non-UTF-8 locale cannot open such a path.
    const special = { name: "O'Brien 100%, 李雷.jpg", mimeType: 'image/jpeg', buffer: await fs.readFile(t.files.jpg) };
    await send([special, { name: 'paper.pdf', mimeType: 'application/pdf', buffer: await fs.readFile(t.files.pdf) }]);
    assert(page.url().endsWith('/assets'), `the form post ends on ${short(page.url())}`);
    assert(await row(page, "O'Brien 100%, 李雷.jpg").count() === 1, 'the file with the awkward name is not listed by its name');
    assert(await row(page, 'paper.pdf').count() === 2, 'the second file of the post is missing');
    await send([t.files.text]);
    await expectText(page, /unsupported file type/i);
  }, UPLOAD);

  await t.flow('rename and delete a file', async () => {
    await visit(page, `${t.base}/assets`);
    const special = row(page, "O'Brien 100%, 李雷.jpg");
    await special.locator('.asset-name').click();
    await special.locator('.asset-rename-input').fill("It's 50% 雷.jpg");
    await submit(page, special.getByRole('button', { name: 'Save' }));
    assert(await row(page, "It's 50% 雷.jpg").count() === 1, 'the new name is not shown');
    await submit(page, row(page, "It's 50% 雷.jpg").getByRole('button', { name: 'Delete' }));
    assert(await row(page, "It's 50% 雷.jpg").count() === 0, 'the deleted file is still listed');
    await submit(page, row(page, 'paper.pdf').first().getByRole('button', { name: 'Delete' }));
    assert(await row(page, 'paper.pdf').count() === 1, 'deleting one of two files left the wrong number');
  }, 'upload with a plain form post');

  await t.flow('import from an internal address is refused', async () => {
    await visit(page, `${t.base}/assets/upload`);
    await page.click('#tab-url-btn');
    await page.fill('#url-input', `${t.other.crossSite}/picture.jpg`);
    const before = t.other.seen.length;
    await submit(page, '#url-submit-btn');
    await expectText(page, /rejected/i);
    assert(t.other.seen.length === before, 'the server contacted an address inside its own network');
  }, SETUP);
}

async function recipientFlows(t) {
  const page = t.admin;
  await t.flow(PEOPLE_FLOW, async () => {
    for (const who of PEOPLE) {
      await addRecipient(t, page, who);
      const cells = await row(page, who.email).locator('td').allInnerTexts();
      assert(cells[0] === who.name && cells[2] === who.org, `${who.name} is listed as ${cells.slice(0, 3).join(' | ')}`);
    }
    await addRecipient(t, page, OBRIEN);
    await expectText(page, /already exists/i);
  }, SETUP);

  await t.flow('import recipients from pasted lines, delete one', async () => {
    await visit(page, `${t.base}/recipients`);
    await page.fill('#bulk', "Bulk O'Neil 5%, bulk1@example.com, Acme, Inc\n韩梅梅, bulk2@example.com\n");
    await submit(page, page.getByRole('button', { name: 'Import' }));
    const cells = await row(page, 'bulk1@example.com').locator('td').allInnerTexts();
    assert(cells[0] === "Bulk O'Neil 5%" && cells[2] === 'Acme, Inc', `imported as ${cells.slice(0, 3).join(' | ')}`);
    assert((await row(page, 'bulk2@example.com').innerText()).includes('韩梅梅'), 'the Chinese name was not imported');
    await visit(page, `${t.base}/recipients`);
    await submit(page, row(page, 'bulk2@example.com').getByRole('button', { name: 'Delete' }));
    assert(await row(page, 'bulk2@example.com').count() === 0, 'the deleted recipient is still listed');
  }, SETUP);

  await t.flow('a pasted name in quotes does not become a broken address', async () => {
    await visit(page, `${t.base}/recipients`);
    await page.fill('#bulk', '"Quoted, Quentin", quentin@example.com, Acme\n');
    await submit(page, page.getByRole('button', { name: 'Import' }));
    await visit(page, `${t.base}/recipients`);
    for (const cells of await page.locator('table > tbody > tr').all()) {
      const email = await cells.locator('td').nth(1).innerText();
      assert(/^[^\s"]+@[^\s"]+$/.test(email), `a recipient was saved with the address ${email}`);
    }
  }, SETUP);

  const group = "Fans' 100%, 李";
  await t.flow('recipient groups: create, fill, import, remove, delete', async () => {
    await visit(page, `${t.base}/recipients/groups`);
    await page.fill('#name', group);
    await page.fill('#description', "Everyone's friends");
    await submit(page, page.getByRole('button', { name: 'Create Group' }));
    assert(await page.locator('h1').innerText() === group, `the group is called ${await page.locator('h1').innerText()}`);
    for (const who of [OBRIEN, LILEI]) {
      await page.locator('label').filter({ hasText: who.email }).locator('input').check();
    }
    await submit(page, page.getByRole('button', { name: 'Add Selected' }));
    await expectText(page, 'Members (2)');
    const csv = 'Name,Email,Organization\n"Comma, Carla",carla@example.com,"Acme, Inc"\n小明,ming@example.com,\n';
    await page.setInputFiles('#file', { name: 'list.csv', mimeType: 'text/csv', buffer: Buffer.from(csv) });
    await submit(page, page.getByRole('button', { name: 'Import' }));
    await expectText(page, 'Members (4)');
    assert((await row(page, 'carla@example.com').innerText()).includes('Comma, Carla'), 'a quoted CSV name was split');
    page.dialogs.length = 0;
    await submit(page, row(page, OBRIEN.email).getByRole('button', { name: 'Remove' }));
    assert(page.dialogs[0]?.includes(OBRIEN.name), `the question before removing reads: ${page.dialogs[0]}`);
    await expectText(page, 'Members (3)');
    await page.fill('#description', 'Changed');
    await submit(page, page.getByRole('button', { name: 'Save' }));
    assert(await page.locator('#description').inputValue() === 'Changed', 'the description was not saved');
    await visit(page, `${t.base}/recipients/groups`);
    await page.fill('#name', 'Short-lived');
    await submit(page, page.getByRole('button', { name: 'Create Group' }));
    await visit(page, `${t.base}/recipients/groups`);
    await submit(page, row(page, 'Short-lived').getByRole('button', { name: 'Delete' }));
    assert(await row(page, 'Short-lived').count() === 0, 'the deleted group is still listed');
    assert((await row(page, group).innerText()).includes('3'), 'the member count is wrong');
  }, PEOPLE_FLOW);

  await t.flow('messages keep non-Latin names', async () => {
    await visit(page, `${t.base}/recipients/groups`);
    await page.fill('#name', '电影 "评审"');
    await submit(page, page.getByRole('button', { name: 'Create Group' }));
    const message = await page.locator('.alert-success').innerText();
    assert(message.includes('电影 "评审"'), `the message reads: ${message}`);
  }, SETUP);
}

async function brandingFlow(t) {
  const page = t.admin;
  await t.flow('branding and logo are saved', async () => {
    await visit(page, `${t.base}/settings`);
    await page.fill('#brand_name', "Ada's 100% Films 电影");
    await page.fill('#brand_color', '#224466');
    await page.fill('#brand_footer', 'Handle with care');
    await submit(page, page.getByRole('button', { name: 'Save Branding' }));
    assert(await page.locator('#brand_name').inputValue() === "Ada's 100% Films 电影", 'the name was not saved');
    await page.setInputFiles('input[name=logo]', t.files.logo);
    await submit(page, page.getByRole('button', { name: 'Upload Logo' }));
    await expectText(page, 'Logo uploaded');
    assert(await page.getByRole('button', { name: 'Remove Logo' }).count() === 1, 'there is no button to remove the logo');
  }, SETUP);
}

const TYPES = [
  ['JPEG', 'photo.jpg', PEOPLE, (f) => checkImage(f, 'JPEG', 1200, 900)],
  ['PNG', 'picture.png', [OBRIEN, LILEI], (f) => checkImage(f, 'PNG', 1000, 760)],
  ['WebP', 'web.webp', [OBRIEN, LILEI], (f) => checkImage(f, 'WEBP', 1100, 800)],
  ['film', 'film.mp4', [OBRIEN, LILEI], checkVideo],
  ['PDF', 'paper.pdf', [OBRIEN, LILEI, ZOE], (f) => checkPDF(f, 2)],
];

async function campaignFlows(t) {
  const page = t.admin;
  t.campaigns = {};
  t.got = {};

  for (const [type, file, people] of TYPES) {
    await t.flow(`${type}: campaign is published and gets ready`, async () => {
      t.campaigns[type] = await campaign(t, { name: `${type} 100% "for" O'Hara`, files: [file], people });
      const { links } = t.campaigns[type];
      for (const p of people) {
        assert(links[p.email]?.startsWith(`${t.base}/d/`), `no link for ${p.name}: ${links[p.email]}`);
      }
    }, [UPLOAD, PEOPLE_FLOW]);
  }

  for (const [type, , people, check] of TYPES) {
    await t.flow(`${type}: recipients open their links and get a working file`, async () => {
      const got = {};
      await Promise.all(people.map(async (who, i) => {
        const p = await openLink(t, t.campaigns[type].links[who.email], who);
        got[who.email] = await download(t, p, DOWNLOAD_BUTTON, `${type}-${i}`);
        await p.context().close();
      }));
      t.got[type] = got;
      const sums = new Set();
      for (const f of Object.values(got)) {
        await check(f);
        sums.add(await sha(f));
      }
      assert(sums.size === people.length, 'two recipients got the same file, so a leak cannot be traced');
      if (type === 'PDF') {
        const [marked, plain] = await Promise.all([renderPDF(got[OBRIEN.email]), renderPDF(t.files.pdf)]);
        assert(!marked.equals(plain), 'the delivered PDF looks the same as the original: no visible mark');
      }
    }, `${type}: campaign is published and gets ready`);
  }

  const multi = 'several files: campaign with a group is published and gets ready';
  await t.flow(multi, async () => {
    t.campaigns.multi = await campaign(t, {
      name: 'Bundle / 三', files: ['photo.jpg', 'film.mp4', 'paper.pdf'], people: [OBRIEN], group: "Fans' 100%",
    });
    const emails = Object.keys(t.campaigns.multi.links);
    assert(emails.length === 4, `one recipient and a group of three gave ${emails.length} links`);
  }, [UPLOAD, 'recipient groups: create, fill, import, remove, delete']);

  await t.flow('several files: single file and ZIP', async () => {
    const p = await openLink(t, t.campaigns.multi.links[LILEI.email], LILEI);
    const rows = await p.locator('table > tbody > tr').allInnerTexts();
    assert(rows.length === 3, `the page lists ${rows.length} files`);
    await checkVideo(await download(t, p, row(p, 'film.mp4').getByRole('link'), 'multi-one'));
    const zip = await download(t, p, p.getByRole('link', { name: /ZIP/ }), 'multi-zip');
    const dir = path.join(t.dir, 'got', 'unzipped');
    const names = await unzip(zip, dir);
    assert(names.length === 3, `the ZIP holds ${names.join(', ')}`);
    await checkVideo(path.join(dir, names.find((n) => n.includes('film'))));
    await checkPDF(path.join(dir, names.find((n) => n.includes('paper'))), 2);
    await checkImage(path.join(dir, names.find((n) => n.includes('photo'))), 'JPEG', 1200, 900);
    t.zipNames = names;
  }, multi);

  await t.flow('several files: names in the ZIP are the original names', async () => {
    assert(t.zipNames.join(' ') === 'film.mp4 paper.pdf photo.jpg', `the ZIP holds ${t.zipNames.join(', ')}`);
  }, 'several files: single file and ZIP');

  await t.flow('a link opened too early shows progress, then the download', async () => {
    const url = await createCampaign(t, page, { name: 'Early bird', files: ['film.mp4'], people: [ZOE] });
    const id = await page.locator('tr[data-token-id]').getAttribute('data-token-id');
    await publish(page, url);
    const p = await t.person();
    await visit(p, `${t.base}/d/${id}`);
    await expectText(p, /preparing/i);
    // No reload here: the page has to notice by itself.
    await p.locator(DOWNLOAD_BUTTON).waitFor({ timeout: 30000 })
      .catch(() => { throw new Error('the page did not move on by itself when the film was ready'); });
    await page.locator('.url-input').waitFor({ timeout: 10000 })
      .catch(() => { throw new Error('the campaign page did not show the link by itself'); });
  }, [UPLOAD, PEOPLE_FLOW]);

  await t.flow('switching the visible mark off is honoured', async () => {
    const { links } = await campaign(t, {
      name: 'Hidden mark only', files: ['flat.png'], people: [OBRIEN],
      fill: (p) => p.locator('input[name=visible_wm]').uncheck(),
    });
    const visible = await campaign(t, {
      name: 'Visible mark only', files: ['flat.png'], people: [OBRIEN],
      fill: (p) => p.locator('input[name=invisible_wm]').uncheck(),
    });
    const [a, b] = await Promise.all([links, visible.links].map(async (l, i) => {
      const p = await openLink(t, l[OBRIEN.email], OBRIEN);
      return flatDeviation(await download(t, p, DOWNLOAD_BUTTON, `flat-${i}`));
    }));
    assert(b >= 15, `the visible mark cannot be seen: brightness changes by ${b} at most`);
    assert(a < 15, `text is still drawn on the picture: brightness changes by ${a} with the mark off, ${b} with it on`);
  }, [UPLOAD, PEOPLE_FLOW]);

  await t.flow('download page shows branding and logo', async () => {
    const p = await openLink(t, t.campaigns.JPEG.links[ZOE.email], ZOE);
    await expectText(p, "Ada's 100% Films 电影");
    await expectText(p, 'Handle with care');
    const width = await p.locator('.brand-header img').evaluate((img) => img.complete && img.naturalWidth);
    assert(width === 200, 'the logo is not shown');
  }, ['branding and logo are saved', 'JPEG: campaign is published and gets ready']);

  await t.flow('private links are not told to other websites', async () => {
    const link = t.campaigns.JPEG.links[ZOE.email];
    const p = await openLink(t, link, ZOE);
    await p.evaluate((site) => {
      const a = Object.assign(document.createElement('a'), { id: 'out', href: `${site}/landing`, textContent: 'Out' });
      const img = Object.assign(document.createElement('img'), { src: `${site}/pixel` });
      document.body.append(a, img);
    }, t.other.crossSite);
    await until('the picture request', () => t.other.seen.some((s) => s.path === '/pixel'), { timeout: 5000 });
    await submit(p, '#out');
    const told = t.other.seen.filter((s) => ['/pixel', '/landing'].includes(s.path));
    assert(told.some((s) => s.path === '/landing'), 'the other website was not reached');
    for (const s of told) {
      assert(!s.referer || new URL(s.referer).pathname === '/', `the other website was told ${s.referer}`);
    }
  }, 'JPEG: campaign is published and gets ready');
}

async function accessFlows(t) {
  await t.flow('password-protected link', async () => {
    const { links } = await campaign(t, {
      name: 'Behind a password', files: ['photo.jpg'], people: [OBRIEN],
      fill: (page) => page.fill('#download_password', "Ses@me 100% '电影'"),
    });
    const page = await t.person({ strict: false });
    const link = links[OBRIEN.email];
    await visit(page, link);
    await expectText(page, /password protected/i);
    const direct = await page.context().request.get(`${link}/file`);
    assert(direct.status() === 403, `the file without the password is answered ${direct.status()}`);
    await page.fill('#password', 'wrong');
    await submit(page, page.getByRole('button', { name: 'Unlock' }));
    await expectText(page, /incorrect password/i);
    await page.fill('#password', "Ses@me 100% '电影'");
    await submit(page, page.getByRole('button', { name: 'Unlock' }));
    await expectText(page, `Prepared for: ${OBRIEN.name}`);
    await checkImage(await download(t, page, DOWNLOAD_BUTTON, 'password'), 'JPEG', 1200, 900);
  }, [UPLOAD, PEOPLE_FLOW]);

  await t.flow('single-use link works once', async () => {
    const { links } = await campaign(t, { name: 'Once only', files: ['photo.jpg'], people: [LILEI], max: 1 });
    const page = await openLink(t, links[LILEI.email], LILEI);
    await checkImage(await download(t, page, DOWNLOAD_BUTTON, 'once'), 'JPEG', 1200, 900);
    const second = await t.person({ strict: false });
    await visit(second, links[LILEI.email]);
    await expectText(second, /no longer available/i);
    const again = await second.context().request.get(`${links[LILEI.email]}/file`);
    assert(again.status() >= 400, `a second person asking for the file is answered ${again.status()}`);
  }, [UPLOAD, PEOPLE_FLOW]);

  await t.flow('a broken-off single-use download can be resumed', async () => {
    const { links } = await campaign(t, { name: 'Shaky line', files: ['large.png'], people: [ZOE], max: 1 });
    const link = links[ZOE.email];
    const page = await openLink(t, link, ZOE);
    const first = await rawGet(t, page, `${link}/file`, { stopAfter: 300000 });
    assert(first.status === 200, `the download is answered ${first.status}`);
    const total = Number(first.headers['content-length']);
    assert(first.body.length < total / 2, 'the test did not break off the download');
    await sleep(300);
    const from = first.body.length;
    const tag = first.headers.etag || first.headers['last-modified'];
    const rest = await rawGet(t, page, `${link}/file`, { headers: { Range: `bytes=${from}-`, ...(tag ? { 'If-Range': tag } : {}) } });
    assert(rest.status === 206, `resuming is answered ${rest.status}: ${rest.body.toString('utf8', 0, 100).trim()}`);
    const file = path.join(t.dir, 'got', 'resumed.png');
    await fs.writeFile(file, Buffer.concat([first.body, rest.body]));
    await checkImage(file, 'PNG', 2400, 1700);
  }, ['a large file sent in chunks arrives whole', PEOPLE_FLOW]);

  await t.flow('link limited to some addresses', async () => {
    const allowed = await t.person();
    const { links } = await campaign(t, {
      name: 'Office only', files: ['photo.jpg'], people: [OBRIEN],
      fill: (page) => page.fill('#ip_allowlist', allowed.ip),
    });
    const stranger = await t.person();
    await visit(stranger, links[OBRIEN.email]);
    await expectText(stranger, /restricted to authorized networks/i);
    await visit(allowed, links[OBRIEN.email]);
    await expectText(allowed, `Prepared for: ${OBRIEN.name}`);
  }, [UPLOAD, PEOPLE_FLOW]);

  await t.flow('the email-code option is either enforced or not offered', async () => {
    const page = t.admin;
    await visit(page, `${t.base}/campaigns/new`);
    const box = page.locator('input[name=require_email_verify]');
    if (await box.count() === 0 || await box.isDisabled()) return;
    const { links } = await campaign(t, {
      name: 'With a code', files: ['photo.jpg'], people: [OBRIEN], fill: (p) => p.check('input[name=require_email_verify]'),
    });
    const visitor = await t.person();
    await visit(visitor, links[OBRIEN.email]);
    assert(await visitor.locator(DOWNLOAD_BUTTON).count() === 0, 'the campaign asks for an email code, but the file is offered without one');
  }, [UPLOAD, PEOPLE_FLOW]);
}

async function manageFlows(t) {
  const page = t.admin;
  const ready = 'JPEG: campaign is published and gets ready';

  await t.flow('downloads are counted with time and address', async () => {
    await visit(page, t.campaigns.JPEG.url);
    const heads = await page.locator('table:has(tr[data-token-id]) > thead th').allInnerTexts();
    const column = heads.findIndex((h) => h.toLowerCase() === 'downloads');
    const text = await row(page, OBRIEN.email).first().locator('td').nth(column).innerText();
    assert(text.trim() === '1', `one download is counted as ${text}`);
    await page.getByText('Download history').first().click();
    const history = await page.locator('.subtable').first().innerText();
    assert(/127\.0\.1\.\d+/.test(history), `the history does not show the recipient's own address: ${history.replace(/\s+/g, ' ')}`);
  }, 'JPEG: recipients open their links and get a working file');

  await t.flow('copy and export links', async () => {
    await page.context().grantPermissions(['clipboard-read', 'clipboard-write'], { origin: t.base });
    await visit(page, t.campaigns.JPEG.url);
    await page.getByRole('button', { name: 'Copy to clipboard' }).click();
    await page.getByRole('button', { name: 'Copied!' }).waitFor({ timeout: 5000 });
    const link = t.campaigns.JPEG.links[LILEI.email];
    const clip = await page.evaluate(() => navigator.clipboard.readText());
    assert(clip.includes(link) && clip.includes(LILEI.name), 'the copied list lacks a link or a name');
    await row(page, LILEI.email).first().locator('.btn-copy').click();
    await until('the link on the clipboard', async () => await page.evaluate(() => navigator.clipboard.readText()) === link, { timeout: 5000 });
    const csv = await fs.readFile(await download(t, page, page.getByRole('link', { name: 'Download CSV' }), 'links'), 'utf8');
    assert(csv.includes(`"${OBRIEN.name}",${OBRIEN.email}`) && csv.includes(link), 'the CSV lacks a name or a link');
  }, ready);

  await t.flow('add a recipient to a published campaign', async () => {
    await visit(page, t.campaigns.PNG.url);
    await page.locator('label').filter({ hasText: ZOE.email }).locator('input').check();
    await submit(page, page.getByRole('button', { name: 'Add Selected' }));
    const links = await waitReady(t, t.campaigns.PNG.url);
    await openLink(t, links[ZOE.email], ZOE);
  }, 'PNG: campaign is published and gets ready');

  await t.flow('a revoked link stops working', async () => {
    await visit(page, t.campaigns.WebP.url);
    await submit(page, row(page, LILEI.email).first().getByRole('button', { name: 'Revoke' }));
    await expectText(page, 'Token revoked');
    const p = await t.person({ strict: false });
    const link = t.campaigns.WebP.links[LILEI.email];
    await visit(p, link);
    await expectText(p, /no longer available/i);
    const res = await p.context().request.get(`${link}/file`);
    assert(res.status() >= 400, `the revoked file is answered ${res.status()}`);
  }, 'WebP: recipients open their links and get a working file');

  await t.flow('clone a campaign', async () => {
    await visit(page, t.campaigns.multi.url);
    await submit(page, page.getByRole('button', { name: 'Clone' }));
    assert(page.url() !== t.campaigns.multi.url, 'cloning stays on the old campaign');
    assert(await headerState(page) === 'DRAFT', `the copy is ${await headerState(page)}`);
    await expectText(page, '(copy)');
    await expectText(page, '3 files');
    assert(await page.locator('tr[data-token-id]').count() === 4, 'the copy lost recipients');
    t.clone = page.url();
  }, 'several files: campaign with a group is published and gets ready');

  await t.flow('archive a campaign and open it again', async () => {
    await visit(page, t.clone);
    const name = await page.locator('h1').innerText();
    await submit(page, page.getByRole('button', { name: 'Archive' }));
    assert(await row(page, name).count() === 0, 'the archived campaign is still in the list');
    await submit(page, page.getByRole('link', { name: 'Archived' }));
    await submit(page, page.getByRole('link', { name }));
    assert(await headerState(page) === 'ARCHIVED', `the archived campaign is shown as ${await headerState(page)}`);
  }, 'clone a campaign');

  await t.flow('a damaged film is refused, or fails with a retry button', async () => {
    page.strict = false;
    try {
      await uploadOnPage(t, page, t.files.broken);
    } catch (e) {
      if (!/upload page says/.test(e.message)) throw e;
      return; // Told at once: better still.
    } finally {
      page.strict = true;
    }
    const url = await createCampaign(t, page, { name: 'Damaged', files: ['broken.mp4'], people: [OBRIEN] });
    await publish(page, url);
    const retry = page.getByRole('button', { name: 'Retry' });
    await until('the job to fail', async () => {
      await visit(page, url);
      return await headerState(page) === 'FAILED' && await retry.count();
    });
    await submit(page, retry);
    await expectText(page, /retry queued/i);
    // Leave no half-run job behind for the flows after this one.
    await until('the retry to end', async () => {
      await visit(page, url);
      return await headerState(page) === 'FAILED';
    });
  }, [UPLOAD, PEOPLE_FLOW]);

  await t.flow('a member cannot open another account\'s campaign', async () => {
    t.member.strict = false;
    const res = await visit(t.member, t.campaigns.JPEG.url, { allowError: true });
    assert(res.status() === 404, `a member opening it is answered ${res.status()}`);
    t.member.strict = true;
    await visit(t.member, `${t.base}/recipients`);
    assert(!(await t.member.locator('main').innerText()).includes(OBRIEN.email), 'a member sees the admin\'s recipients');
  }, [ready, 'register a new account']);
}

async function detectFlows(t) {
  const page = t.admin;
  const cases = [['JPEG', OBRIEN], ['JPEG', LILEI], ['PNG', LILEI], ['WebP', OBRIEN], ['PDF', ZOE], ['PDF', LILEI]];
  for (const [type, who] of cases) {
    await t.flow(`leak check names ${who.name} from the ${type}`, async () => {
      assertNames(await detect(t, page, t.got[type][who.email]), who);
    }, `${type}: recipients open their links and get a working file`);
  }
  await t.flow('leak check does not claim a match for a film', async () => {
    assertNoMatch(await detect(t, page, t.got.film[OBRIEN.email]));
  }, 'film: recipients open their links and get a working file');
  await t.flow('leak check does not claim a match for untouched originals', async () => {
    assertNoMatch(await detect(t, page, t.files.jpg));
    assertNoMatch(await detect(t, page, t.files.pdf));
  }, SETUP);
  await t.flow('leak check refuses other file types', async () => {
    await visit(page, `${t.base}/detect`);
    await page.setInputFiles('#file', t.files.text);
    await submit(page, page.getByRole('button', { name: 'Analyze File' }));
    await expectText(page, /unsupported file type/i);
  }, SETUP);
}

async function settingsFlows(t) {
  const page = t.admin;
  const brand = 'branding and logo are saved';
  const keyFlow = 'API key: create, use, delete';
  await t.flow(keyFlow, async () => {
    await visit(page, `${t.base}/settings`);
    await page.fill('input[name=name]', "CI's 100% key 键");
    await submit(page, page.getByRole('button', { name: 'Create API Key' }));
    t.brandAfterKey = await page.locator('#brand_name').inputValue();
    const key = (await page.locator('.alert-success code').innerText()).trim();
    assert(/^do_[0-9a-f]{64}$/.test(key), `the new key looks like ${key.slice(0, 6)}...`);

    // A program, not a browser: no cookies, no form token.
    const program = await t.person();
    const api = async (method, url, options = {}, auth = key) => {
      const res = await program.context().request.fetch(`${t.base}/api/v1${url}`,
        { method, headers: { Authorization: `Bearer ${auth}` }, ...options });
      return { status: res.status(), json: await res.json().catch(() => null) };
    };
    assert((await api('GET', '/assets', {}, `do_${'0'.repeat(64)}`)).status === 401, 'a made-up key is accepted');
    const list = await api('GET', '/assets');
    assert(list.status === 200, `listing files is answered ${list.status}`);
    const up = await api('POST', '/assets', {
      multipart: { file: { name: 'api.jpg', mimeType: 'image/jpeg', buffer: await fs.readFile(t.files.jpg) } },
    });
    assert(up.status === 201, `uploading is answered ${up.status}: ${JSON.stringify(up.json)}`);
    const who = await api('POST', '/recipients', { data: { name: "Api O'王", email: 'api@example.com' } });
    assert(who.status === 201, `adding a recipient is answered ${who.status}: ${JSON.stringify(who.json)}`);
    const made = await api('POST', '/campaigns', {
      data: { name: 'By program', asset_id: up.json.id, recipient_ids: [who.json.id], visible_wm: true, invisible_wm: true, auto_publish: true },
    });
    assert(made.status === 201, `creating a campaign is answered ${made.status}: ${JSON.stringify(made.json)}`);
    const id = made.json.id || made.json.campaign?.id;
    await until('the campaign made by the program', async () => (await api('GET', `/campaigns/${id}`)).json?.state === 'READY', { timeout: 30000, every: 1000 });
    const tokens = await api('GET', `/campaigns/${id}/tokens`);
    const link = (tokens.json.data || tokens.json)[0].download_url;
    await openLink(t, link, { name: "Api O'王" });

    await visit(page, `${t.base}/settings`);
    assert(!(await page.locator('main').innerText()).includes(key), 'the key is shown a second time');
    await submit(page, row(page, "CI's 100% key 键").getByRole('button', { name: 'Delete' }));
    assert((await api('GET', '/assets')).status === 401, 'a deleted key still works');
  }, SETUP);

  await t.flow('creating an API key keeps the branding form filled in', async () => {
    assert(t.brandAfterKey === "Ada's 100% Films 电影",
      `the page after creating a key shows the name "${t.brandAfterKey}"; saving it would wipe the branding`);
  }, [brand, keyFlow]);

  await t.flow('webhooks: refuse internal, add, history, delete', async () => {
    const add = async (url) => {
      await visit(page, `${t.base}/settings`);
      await page.fill('input[name=url]', url);
      await submit(page, page.getByRole('button', { name: 'Add Webhook' }));
    };
    await add(`${t.other.crossSite}/hook`);
    await expectText(page, /rejected/i);
    // 192.0.2.0/24 is set aside for examples: public in form, never answers.
    await add("https://192.0.2.10/hook?who=O'Brien");
    const hook = row(page, '192.0.2.10');
    assert(await hook.count() === 1, 'the webhook is not listed');
    await submit(page, hook.getByRole('link', { name: 'History' }));
    await expectText(page, 'Delivery History');
    await visit(page, `${t.base}/settings`);
    await submit(page, hook.getByRole('button', { name: 'Delete' }));
    assert(await hook.count() === 0, 'the deleted webhook is still listed');
  }, SETUP);

  await t.flow('remove the logo', async () => {
    await visit(page, `${t.base}/settings`);
    await submit(page, page.getByRole('button', { name: 'Remove Logo' }));
    assert(await page.getByRole('button', { name: 'Remove Logo' }).count() === 0, 'the logo is still there');
  }, brand);
}

async function adminFlows(t) {
  const page = t.admin;
  await t.flow('admin: create, promote, disable and delete a user', async () => {
    const user = { name: 'Temp 100% 王', email: 'temp@example.com', password: 'temporary password' };
    await visit(page, `${t.base}/admin/users`);
    await page.fill('input[name=name]', user.name);
    await page.fill('input[name=email]', user.email);
    await page.fill('input[name=password]', user.password);
    await submit(page, page.getByRole('button', { name: 'Create' }));
    const line = row(page, user.email);
    assert((await line.innerText()).includes(user.name), 'the new user is not listed');
    const p = await t.person();
    await visit(p, `${t.base}/login`);
    await login(p, user);
    assert(p.url().endsWith('/dashboard'), 'the new user cannot log in');
    await submit(page, line.getByRole('button', { name: 'Promote' }));
    assert(await line.getByRole('button', { name: 'Demote' }).count() === 1, 'the user was not promoted');
    await submit(page, line.getByRole('button', { name: 'Disable' }));
    assert(/disabled/i.test(await line.innerText()), 'the user was not disabled');
    await visit(p, `${t.base}/dashboard`);
    assert(p.url().endsWith('/login'), 'a disabled user is still logged in');
    await login(p, user);
    await expectText(p, /disabled/i);
    await submit(page, line.getByRole('button', { name: 'Delete' }));
    assert(await line.count() === 0, 'the deleted user is still listed');
  }, SETUP);

  await t.flow('admin: audit log, storage and all campaigns', async () => {
    await visit(page, `${t.base}/admin/audit`);
    await Promise.all([page.waitForURL(/action=campaign_published/), page.selectOption('select[name=action]', 'campaign_published')]);
    await expectText(page, 'campaign_published');
    await visit(page, `${t.base}/admin/audit?action=login`);
    assert(/127\.0\.1\.\d+/.test(await page.locator('main').innerText()), 'the audit log does not show a visitor\'s own address');
    await visit(page, `${t.base}/admin/storage`);
    const size = (await row(page, 'Total app data').innerText()).replace(/\s+/g, ' ');
    assert(/[1-9][\d.]* (KB|MB|GB)/.test(size), `the storage page says ${size}`);
    await visit(page, `${t.base}/admin/campaigns`);
    assert(await page.locator('table > tbody > tr').count() > 5, 'the list of all campaigns is too short');
  }, 'JPEG: campaign is published and gets ready');

  await t.flow('analytics and CSV export', async () => {
    await visit(page, `${t.base}/analytics`);
    const total = Number(/Total Downloads: (\d+)/.exec(await page.locator('main').innerText())?.[1]);
    assert(total >= 10, `analytics counts ${total} downloads`);
    const csv = await fs.readFile(await download(t, page, page.getByRole('link', { name: 'Export CSV' }), 'analytics'), 'utf8');
    const lines = csv.trim().split('\n');
    assert(lines.length === total + 1, `the page counts ${total} downloads, the CSV has ${lines.length - 1}`);
    assert(csv.includes(`"${OBRIEN.name}"`) && csv.includes(LILEI.name), 'the CSV lacks a recipient');
  }, 'JPEG: recipients open their links and get a working file');
}

async function crawlFlows(t) {
  await t.flow('every page opens', async () => {
    const page = t.admin;
    const start = ['/dashboard', '/assets', '/assets/upload', '/campaigns', '/campaigns?archived=1', '/campaigns/new',
      '/recipients', '/recipients/groups', '/detect', '/analytics', '/settings', '/admin/users', '/admin/campaigns',
      '/admin/audit', '/admin/storage'];
    const queue = [...start];
    const seen = new Set(queue);
    const perKind = {};
    const bad = [];
    while (queue.length) {
      const url = queue.shift();
      const res = await visit(page, t.base + url, { allowError: true });
      if (res.status() >= 400) { bad.push(`${short(t.base + url)} (${res.status()})`); continue; }
      if (!(res.headers()['content-type'] || '').startsWith('text/html')) continue;
      for (const href of await page.locator('a[href]').evaluateAll((as) => as.map((a) => a.href))) {
        const u = new URL(href);
        if (u.origin !== t.base) continue;
        const next = u.pathname + u.search;
        const kind = short(t.base + u.pathname);
        // Files are covered by their own flows; three of each kind of page will do.
        if (seen.has(next) || /\/(download|export-links|export)$/.test(u.pathname)) continue;
        if ((perKind[kind] = (perKind[kind] || 0) + 1) > 6) continue;
        seen.add(next);
        queue.push(next);
      }
    }
    assert(!bad.length, `these pages do not open: ${[...new Set(bad)].join(', ')}`);
    for (const url of ['/admin/storage.json', '/api/v1/openapi.yaml']) {
      const res = await page.context().request.get(t.base + url);
      assert(res.status() === 200, `${url} is answered ${res.status()}`);
    }
  }, SETUP);

  await t.flow('a member sees every page of their own', async () => {
    for (const url of ['/dashboard', '/assets', '/assets/upload', '/campaigns', '/campaigns/new', '/recipients',
      '/recipients/groups', '/detect', '/analytics', '/settings']) {
      await visit(t.member, t.base + url);
      assert(new URL(t.member.url()).pathname === url, `${url} sends a member to ${short(t.member.url())}`);
    }
  }, 'register a new account');

  await t.flow('no browser errors on any page', async () => {
    const counts = new Map();
    for (const i of t.issues) counts.set(i, (counts.get(i) || 0) + 1);
    const list = [...counts].map(([text, n]) => (n > 1 ? `${text} (${n} times)` : text));
    assert(!list.length, `${list.length} kinds: ${list.join('; ')}`);
  }, SETUP);
}
