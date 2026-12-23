import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import path from 'node:path';
import test from 'node:test';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const read = (name) => readFile(path.join(root, 'src', name), 'utf8');
const shareSource = await read('session-share.jsx');
const appSource = await read('app.jsx');
const clientSource = await read('mockapi.jsx');

// The tabs of one browser: a message reaches every other tab on that channel.
function browserTabs() {
  const open = new Map();
  return class Channel {
    constructor(name) { this.name = name; open.set(this, name); }
    postMessage(data) {
      const copy = JSON.stringify(data);
      for (const [other, name] of open) if (other !== this && name === this.name) queueMicrotask(() => other.onmessage?.({ data: JSON.parse(copy) }));
    }
  };
}
const window = {};
vm.runInNewContext(shareSource, { window, setTimeout, clearTimeout });
const { create } = window.SessionShare;
function tab(Channel, session, scope = 'https://console.example.test') {
  const signedOut = [];
  const share = create({ scope, Channel, current: () => session, onSignOut: (token) => signedOut.push(token), wait: 40, settle: 15 });
  return { share, signedOut };
}
const alice = { token: 'token-a', user: { id: 'user-a' } };
const bob = { token: 'token-b', user: { id: 'user-b' } };
const list = (value) => Array.from(value);

test('a new tab gets the session of one already signed in', async () => {
  const Channel = browserTabs();
  tab(Channel, null); tab(Channel, alice);
  assert.deepEqual(list(await tab(Channel, null).share.ask()), ['token-a']);
});

test('a new tab gets nothing when no tab is signed in, and does not wait for ever', async () => {
  const Channel = browserTabs();
  tab(Channel, null);
  // Still restoring its session: it does not know yet whose it is.
  tab(Channel, { token: 'unchecked', user: { id: '' } });
  assert.deepEqual(list(await tab(Channel, null).share.ask()), []);
});

test('tabs signed in as different people are not chosen between', async () => {
  const Channel = browserTabs();
  tab(Channel, alice); tab(Channel, bob);
  assert.deepEqual(list(await tab(Channel, null).share.ask()), []);
});

test('two sign-ins of the same person are both offered, once each', async () => {
  const Channel = browserTabs();
  tab(Channel, alice); tab(Channel, alice); tab(Channel, { token: 'token-a2', user: { id: 'user-a' } });
  assert.deepEqual(list(await tab(Channel, null).share.ask()), ['token-a', 'token-a2']);
});

test('a session is not handed to a console that talks to another server', async () => {
  const Channel = browserTabs();
  tab(Channel, alice, 'https://one.example.test');
  assert.deepEqual(list(await tab(Channel, null, 'https://two.example.test').share.ask()), []);
});

test('signing out names the session, so the other tabs can tell if it is theirs', async () => {
  const Channel = browserTabs();
  const other = tab(Channel, alice);
  tab(Channel, null).share.signedOut('token-a');
  await new Promise((resolve) => setTimeout(resolve, 5));
  assert.deepEqual(other.signedOut, ['token-a']);
});

test('a browser without the channel still signs in tab by tab', async () => {
  const { share } = tab(class { constructor() { throw new Error('unsupported'); } }, alice);
  assert.deepEqual(list(await share.ask()), []);
  assert.doesNotThrow(() => share.signedOut('token-a'));
});

async function restore({ url = '/', stored = {}, offered = [], valid = [] } = {}) {
  const source = appSource.slice(appSource.indexOf('async function restoreConsoleAuth('), appSource.indexOf('\nfunction App()'));
  const fn = vm.runInNewContext(source + '\nrestoreConsoleAuth', { URLSearchParams, SIGNED_OUT_KEY: window.SessionShare.SIGNED_OUT_KEY });
  const { href, hash, pathname, search } = new URL(url, 'https://console.example.test');
  const checked = [];
  let asked = 0;
  const browser = { location: { href, hash, pathname, search }, history: { replaceState() {} }, sessionStorage: { getItem: (key) => stored[key] ?? null, setItem() {} } };
  const transport = {
    exchangeSSO: async () => ({ token: 'from-sso' }),
    loginWithToken: async (token) => { checked.push(token); if (!valid.includes(token)) throw new Error('401'); return { token }; },
  };
  const result = await fn(transport, browser, 'auth', { ask: async () => { asked++; return offered; } });
  return { token: result?.token ?? null, checked, asked };
}

test("another tab's session opens nothing until the server accepts it", async () => {
  assert.deepEqual(await restore({ offered: ['ended', 'live'], valid: ['live'] }), { token: 'live', checked: ['ended', 'live'], asked: 1 });
  assert.deepEqual(await restore({ offered: ['ended'] }), { token: null, checked: ['ended'], asked: 1 });
});

test("a tab's own session comes first, and another is asked for only when it ended", async () => {
  const stored = { auth: JSON.stringify({ token: 'own' }) };
  assert.deepEqual(await restore({ stored, offered: ['other'], valid: ['own', 'other'] }), { token: 'own', checked: ['own'], asked: 0 });
  assert.deepEqual(await restore({ stored, offered: ['other'], valid: ['other'] }), { token: 'other', checked: ['own', 'other'], asked: 1 });
  assert.equal((await restore({ url: '/#sso_code=one-use', offered: ['other'], valid: ['other'] })).token, 'from-sso');
});

test('a tab where the person must act does not take over a session', async () => {
  for (const url of ['/#sso_error=sso_denied', '/?reset=token', '/?reset=', '/?verify-email=token']) {
    assert.deepEqual(await restore({ url, offered: ['other'], valid: ['other'] }), { token: null, checked: [], asked: 0 }, url);
  }
  const stored = { 'rmm-signed-out': '1' };
  assert.deepEqual(await restore({ stored, offered: ['other'], valid: ['other'] }), { token: null, checked: [], asked: 0 }, 'a signed-out tab stays signed out');
});

test('a tab drops only the session that was signed out', async () => {
  let stored = JSON.stringify({ ...alice, role: 'tech' });
  const events = [];
  const page = { dispatchEvent: (event) => events.push(event.type) };
  const sessionStorage = { getItem: () => stored, setItem(key, value) { stored = value; }, removeItem() { stored = null; } };
  vm.runInNewContext(clientSource, { window: page, location: { origin: 'https://console.example.test', href: 'https://console.example.test/' }, sessionStorage, URL, Event, setTimeout, t: (key) => key });
  assert.equal(page.api.dropSession('token-b'), false);
  assert.equal(page.api.dropSession(undefined), false);
  assert.equal(page.api.currentSession().token, 'token-a');
  assert.deepEqual(events, []);
  assert.equal(page.api.dropSession('token-a'), true);
  assert.equal(page.api.currentSession(), null);
  assert.equal(stored, null);
  assert.deepEqual(events, ['rmm-auth-expired']);
});

test('the guest page takes no part, and the session is never written to disk', () => {
  assert.match(appSource, /const sessionShare = GUEST_PAGE \? null : window\.SessionShare\.create\(/);
  assert.match(appSource, /if \(GUEST_PAGE\) \{\s+const GJ = window\.GuestJoinScreen;/);
  assert.doesNotMatch(shareSource, /localStorage\.|indexedDB|document\.cookie/);
});
