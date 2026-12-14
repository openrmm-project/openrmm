import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

// A device's History tab (docs/29-device-history.md).
const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const read = (file) => readFile(path.join(root, file), 'utf8');

test('the device drawer has a History tab behind devices.view, after Tasks', async () => {
  const source = await read('src/screens-devices.jsx');
  const tabs = source.match(/<Tabs className="px-5" value=\{tab\} onChange=\{setTab\} tabs=\{\[(.*)\]\} \/>/);
  assert.ok(tabs, 'the device drawer tab list moved; update this test');
  const order = [...tabs[1].matchAll(/value: '([a-z]+)'/g)].map((m) => m[1]);
  assert.equal(order[order.indexOf('tasks') + 1], 'history');
  assert.match(tabs[1], /can\('devices\.view'\) && window\.DeviceHistory \? \[\{ value: 'history'/);
  assert.match(source, /tab === 'history' && can\('devices\.view'\) && window\.DeviceHistory && <window\.DeviceHistory device=\{d\}/);
});

test('the History tab is built into the console and reads the history endpoint', async () => {
  const build = await read('scripts/build.mjs');
  assert.match(build, /'src\/device-history\.jsx'/);
  const api = await read('src/mockapi.jsx');
  assert.match(api, /deviceHistory\(id, params\) \{ return GET\('\/api\/devices\/' \+ id \+ '\/history' \+ qs\(params\)\); \}/);
});

test('every audit action the server puts in a history has a request-worded label', async () => {
  const server = await read('../internal/store/store_device_history.go');
  const block = server.match(/var historyAuditActions = map\[string\]string\{([\s\S]*?)\n\}/);
  assert.ok(block, 'historyAuditActions moved; update this test');
  const actions = [...block[1].matchAll(/"([a-z_.]+)":/g)].map((m) => m[1]).sort();
  const ui = await read('src/device-history.jsx');
  const kinds = JSON.parse(ui.match(/const HISTORY_AUDIT_KINDS = (\[.*?\]);/)[1].replace(/'/g, '"')).sort();
  assert.deepEqual(kinds, actions);
  const en = await read('src/locales/en.jsx');
  for (const a of actions) assert.ok(en.includes(`'history.audit.${a}':`), `no label for ${a}`);
});

test('the server and console agree on the history categories', async () => {
  const server = await read('../internal/store/store_device_history.go');
  const consts = Object.fromEntries([...server.matchAll(/(History[A-Z][a-z]+)\s+= "([a-z]+)"/g)].map((m) => [m[1], m[2]]));
  const order = server.match(/var HistoryCategories = \[\]string\{([^}]*)\}/)[1].split(',').map((s) => consts[s.trim()]);
  const ui = await read('src/device-history.jsx');
  const cats = JSON.parse(ui.match(/const HISTORY_CATEGORIES = (\[.*?\]);/)[1].replace(/'/g, '"'));
  assert.deepEqual(cats, order);
});
