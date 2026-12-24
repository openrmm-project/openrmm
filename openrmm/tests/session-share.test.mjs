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
const { create, SIGNED_OUT_KEY, TAB_USER_KEY } = window.SessionShare;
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

test('a tab that had someone signed in is offered only that person', async () => {
  const Channel = browserTabs();
  tab(Channel, bob);
  assert.deepEqual(list(await tab(Channel, null).share.ask('user-a')), []);
  assert.deepEqual(list(await tab(Channel, null).share.ask('user-b')), ['token-b']);
});

test('a slower tab still says it is someone else', async () => {
  const Channel = browserTabs();
  tab(Channel, alice);
  const slow = new Channel('rmm-session:https://console.example.test');
  slow.onmessage = ({ data }) => { if (data.type === 'ask') setTimeout(() => slow.postMessage({ type: 'answer', id: data.id, token: 'token-b', userId: 'user-b' }), 8); };
  assert.deepEqual(list(await tab(Channel, null).share.ask()), []);
  assert.match(shareSource, /settle = 300 \}/);
});

test('a session signed out while a tab is asking is not taken over', async () => {
  const Channel = browserTabs();
  const owner = tab(Channel, alice);
  const asked = tab(Channel, null).share.ask();
  await new Promise((resolve) => setTimeout(resolve, 5));
  owner.share.signedOut('token-a');
  assert.deepEqual(list(await asked), []);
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

async function restore({ url = '/', stored = {}, offered = [], valid = [], ended = [], accountLink = false, storage = true, keep = false } = {}) {
  const source = appSource.slice(appSource.indexOf('async function restoreConsoleAuth('), appSource.indexOf('\nfunction App()'));
  const notes = new Map(Object.entries(stored));
  const tabNote = { get: (key) => notes.get(key) ?? null, set: (key, value) => { if (storage) notes.set(key, value); } };
  const fn = vm.runInNewContext(source + '\nrestoreConsoleAuth', { URLSearchParams, tabNote, SIGNED_OUT_KEY, TAB_USER_KEY });
  const { href, hash, pathname, search } = new URL(url, 'https://console.example.test');
  const checked = [];
  const asked = [];
  let exchanging = null; // whether a reload during the exchange would stay out
  const browser = { location: { href, hash, pathname, search }, history: { replaceState() {} }, get sessionStorage() { if (!storage) throw new Error('blocked'); return { getItem: tabNote.get, setItem: tabNote.set }; } };
  const transport = {
    exchangeSSO: async (code) => { exchanging = notes.has(SIGNED_OUT_KEY); if (code !== 'one-use') throw new Error('401'); return { token: 'from-sso' }; },
    loginWithToken: async (token) => { checked.push(token); if (!valid.includes(token)) { notes.delete('auth'); throw new Error('401'); } return { token }; },
  };
  const result = await fn(transport, browser, 'auth', { ask: async (only) => { asked.push(only); return offered; }, hasEnded: (token) => ended.includes(token) }, accountLink);
  return { token: result?.token ?? null, checked, asked, staysOut: notes.has(SIGNED_OUT_KEY), ...(keep && { notes: Object.fromEntries(notes), exchanging }) };
}

test("another tab's session opens nothing until the server accepts it", async () => {
  assert.deepEqual(await restore({ offered: ['ended', 'live'], valid: ['live'] }), { token: 'live', checked: ['ended', 'live'], asked: [null], staysOut: false });
  assert.deepEqual(await restore({ offered: ['ended'] }), { token: null, checked: ['ended'], asked: [null], staysOut: false });
});

test("a tab's own session comes first, and only the same person is asked for when it ended", async () => {
  const stored = { auth: JSON.stringify({ token: 'own' }), [TAB_USER_KEY]: 'user-a' };
  assert.deepEqual(await restore({ stored, offered: ['other'], valid: ['own', 'other'] }), { token: 'own', checked: ['own'], asked: [], staysOut: false });
  assert.deepEqual(await restore({ stored, offered: ['other'], valid: ['other'] }), { token: 'other', checked: ['own', 'other'], asked: ['user-a'], staysOut: false });
  // Refused by the server while the tab was open: its session is gone, who it was is not.
  assert.deepEqual((await restore({ stored: { [TAB_USER_KEY]: 'user-a' } })).asked, ['user-a']);
  // Signed in before the console kept that note: on this load and the next ones.
  const first = await restore({ stored: { auth: JSON.stringify({ token: 'own', user: { id: 'user-a' } }) }, keep: true });
  assert.deepEqual(first.asked, ['user-a']);
  assert.equal(first.notes.auth, undefined);
  assert.deepEqual((await restore({ stored: first.notes })).asked, ['user-a']);
});

test('a session signed out while the one before it was checked is skipped', async () => {
  assert.deepEqual(await restore({ offered: ['ended', 'signed-out'], valid: ['signed-out'], ended: ['signed-out'] }), { token: null, checked: ['ended'], asked: [null], staysOut: false });
  const Channel = browserTabs();
  const owner = tab(Channel, alice);
  const { share } = tab(Channel, null);
  assert.equal(share.hasEnded('token-a'), false);
  owner.share.signedOut('token-a');
  await new Promise((resolve) => setTimeout(resolve, 5));
  assert.equal(share.hasEnded('token-a'), true);
});

test('blocked browser storage neither stops a sign-in nor lets another account in', async () => {
  const offer = { storage: false, offered: ['other'], valid: ['other'] };
  assert.equal((await restore({ url: '/#sso_code=one-use', ...offer })).token, 'from-sso');
  for (const url of ['/#sso_error=sso_denied', '/#sso_code=ended']) assert.equal((await restore({ url, ...offer })).token, null, url);
  assert.equal((await restore({ accountLink: true, ...offer })).token, null);
});

test('a tab where someone is signing in does not take over a session, not even later', async () => {
  const offer = { offered: ['other'], valid: ['other'] };
  for (const url of ['/#sso_error=sso_denied', '/#sso_code=ended', '/#sso_token=attacker']) {
    assert.deepEqual(await restore({ url, ...offer }), { token: null, checked: [], asked: [], staysOut: true }, url);
  }
  assert.deepEqual(await restore({ accountLink: true, ...offer }), { token: null, checked: [], asked: [], staysOut: true });
  assert.deepEqual(await restore({ stored: { [SIGNED_OUT_KEY]: '1' }, ...offer }), { token: null, checked: [], asked: [], staysOut: true });
  // What the tab itself holds still opens it.
  const stored = { auth: JSON.stringify({ token: 'own' }) };
  assert.equal((await restore({ url: '/#sso_code=ended', stored, valid: ['own'] })).token, 'own');
  const signedIn = await restore({ url: '/#sso_code=one-use', ...offer, keep: true });
  assert.equal(signedIn.token, 'from-sso');
  assert.equal(signedIn.exchanging, true, 'a reload before the provider sign-in ends does not take over a session either');
  assert.equal(JSON.parse(signedIn.notes.auth).token, 'from-sso');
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

test('a session signed out while the server is checking it does not come back', async () => {
  let stored = null;
  let answer;
  const page = { dispatchEvent() {} };
  const sessionStorage = { getItem: () => stored, setItem(key, value) { stored = value; }, removeItem() { stored = null; } };
  const fetch = () => new Promise((resolve) => { answer = () => resolve(new Response(JSON.stringify(alice.user), { status: 200 })); });
  vm.runInNewContext(clientSource, { window: page, location: { origin: 'https://console.example.test', href: 'https://console.example.test/' }, sessionStorage, fetch, Response, URL, Event, setTimeout, t: (key) => key });
  const kept = page.api.loginWithToken('token-a');
  answer();
  assert.equal((await kept).token, 'token-a');
  const dropped = page.api.loginWithToken('token-a');
  page.api.dropSession('token-a');
  answer();
  await assert.rejects(dropped);
  assert.equal(page.api.currentSession(), null);
  assert.equal(stored, null);
});

test('a session that is refused late does not end the one signed in meanwhile', async () => {
  let stored = null;
  let answer;
  const sessionStorage = { getItem: () => stored, setItem(key, value) { stored = value; }, removeItem() { stored = null; } };
  const page = { dispatchEvent() {} };
  const fetch = (url) => (url.endsWith('/api/me') ? new Promise((resolve) => { answer = resolve; }) : Promise.resolve(new Response(JSON.stringify({ token: 'token-b', user: bob.user }))));
  vm.runInNewContext(clientSource, { window: page, location: { origin: 'https://console.example.test', href: 'https://console.example.test/' }, sessionStorage, fetch, Response, URL, Event, setTimeout, t: (key) => key });
  for (const [status, body] of [[401, {}], [200, alice.user]]) {
    const restoring = page.api.loginWithToken('token-a');
    await page.api.login('bob', 'example-password');
    answer(new Response(JSON.stringify(body), { status }));
    await assert.rejects(restoring);
    assert.equal(page.api.currentSession()?.token, 'token-b');
  }
});

test('an answer to an earlier session neither ends nor uses the present one', async () => {
  let stored = JSON.stringify(alice);
  const sent = [];
  const answers = [];
  let expired = 0;
  const page = { dispatchEvent() { expired++; } };
  const sessionStorage = { getItem: () => stored, setItem(key, value) { stored = value; }, removeItem() { stored = null; } };
  const fetch = (url, options) => new Promise((resolve) => { sent.push(options.headers.Authorization); answers.push((status, body = {}) => resolve(new Response(JSON.stringify(body), { status, headers: { 'Retry-After': '0.001' } }))); });
  vm.runInNewContext(clientSource, { window: page, location: { origin: 'https://console.example.test', href: 'https://console.example.test/' }, sessionStorage, fetch, Response, URL, URLSearchParams, Event, setTimeout, t: (key) => key });
  const limited = assert.rejects(page.api.listDevices());
  const late = assert.rejects(page.api.listDevices());
  page.api.dropSession('token-a');
  const login = page.api.login('bob', 'example-password');
  answers[2](200, { token: 'token-b', user: bob.user, role: 'admin' });
  await login;
  expired = 0;
  answers[0](429);
  answers[1](401);
  await limited;
  await late;
  assert.equal(page.api.currentSession().token, 'token-b');
  assert.equal(expired, 0);
  assert.deepEqual(sent, ['Bearer token-a', 'Bearer token-a', undefined], 'nothing is sent again as Bob');
  const refused = assert.rejects(page.api.listDevices());
  answers[3](401);
  await refused;
  assert.equal(page.api.currentSession(), null);
  assert.equal(expired, 1, 'the present session does end when it is refused');
});

test('signing out forgets the session before the server answers, and still ends it there', async () => {
  let stored = JSON.stringify(alice);
  const requests = [];
  const answers = [429, 200];
  const waits = [];
  const page = { dispatchEvent() {} };
  const sessionStorage = { getItem: () => stored, setItem(key, value) { stored = value; }, removeItem() { stored = null; } };
  const fetch = async (url, options) => { requests.push({ url, ...options }); return new Response(JSON.stringify({ token: 'token-a', user: alice.user }), { status: answers.shift(), headers: { 'Retry-After': '2' } }); };
  vm.runInNewContext(clientSource, { window: page, location: { origin: 'https://console.example.test', href: 'https://console.example.test/' }, sessionStorage, fetch, Response, URL, Event, setTimeout: (fn, ms) => { waits.push(ms); setTimeout(fn, 1); }, t: (key) => key });
  const done = page.api.logout();
  assert.equal(page.api.currentSession(), null);
  assert.equal(stored, null);
  await done;
  assert.equal(requests.length, 2, 'the API limiter does not leave the session open on the server');
  for (const request of requests) {
    assert.equal(request.url, 'https://console.example.test/api/auth/logout');
    assert.equal(request.headers.Authorization, 'Bearer token-a');
    assert.equal(request.keepalive, true);
  }
  assert.deepEqual(waits, [2000], 'waits as long as the server asked');

  // It gives up in the end, without waiting for nothing.
  answers.push(200);
  await page.api.login('alice', 'example-password');
  requests.length = waits.length = 0;
  answers.push(429, 500, 503, 429, 500);
  await page.api.logout();
  assert.deepEqual([requests.length, waits.length], [5, 4], 'a server in trouble is asked again too');
});

test('blocked browser storage does not break the notes a tab keeps', () => {
  const page = {};
  vm.runInNewContext(shareSource + '\nObject.defineProperty(globalThis, "sessionStorage", { get() { throw new Error("blocked"); } });', { window: page, setTimeout, clearTimeout });
  const { tabNote } = page.SessionShare;
  assert.equal(tabNote.get('any'), null);
  assert.doesNotThrow(() => { tabNote.set('any', '1'); tabNote.drop('any'); });
  assert.match(appSource, /restoreConsoleAuth\([^)]*\)\.then\(restored, \(\) => restored\(null\)\)/, 'a failed restore ends at the sign-in page');
});

test('the guest page takes no part, and the session is never written to disk', () => {
  assert.match(appSource, /const sessionShare = GUEST_PAGE \? null : window\.SessionShare\.create\(/);
  assert.match(appSource, /if \(GUEST_PAGE\) \{\s+const GJ = window\.GuestJoinScreen;/);
  assert.doesNotMatch(shareSource, /localStorage\.|indexedDB|document\.cookie/);
});
