import assert from 'node:assert/strict';
import { readdir, readFile } from 'node:fs/promises';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

// The devices table, the report tables and the devices search box all show the
// same field: the name a device is known by in this console. Nothing tied them
// together, so the devices table said "Hostname", the report tables said
// "Host", and the search box said "Search hostname" — three names for one
// column, in a console whose subject is a device. And an operator who renamed a
// device to something the OS never reports has no hostname at all on screen,
// which is the point of the label.
//
// src/locales/*.jsx assign to window, so they run in a vm with a stubbed window
// rather than being parsed.
async function loadStrings() {
  const dir = path.join(root, 'src', 'locales');
  const sandbox = { window: {} };
  vm.createContext(sandbox);
  for (const name of (await readdir(dir)).filter((f) => f.endsWith('.jsx')).sort()) {
    vm.runInContext(await readFile(path.join(dir, name), 'utf8'), sandbox, { filename: name });
  }
  return sandbox.window.LOCALE_STRINGS;
}

const strings = await loadStrings();
const en = strings.en;

test('one field, one label across the tables', () => {
  const labels = {
    'devices.col.hostname': en['devices.col.hostname'],
    'rep.col.hostname': en['rep.col.hostname'],
  };
  assert.deepEqual(
    [...new Set(Object.values(labels))],
    ['Device name'],
    `the same column reads differently per screen: ${JSON.stringify(labels)}`,
  );
});

test('the devices search box searches what the column is called', () => {
  assert.match(
    en['devices.searchPlaceholder'],
    /^Search device name,/,
    'the hint must name the column it filters, not a field the column no longer shows',
  );
});

test('the inventory hostname stays a system fact', () => {
  // The inventory System block renders sys.hostname beside OS, Arch, Domain and
  // Uptime — what the endpoint reports, not the console's name for the device.
  // Renaming it would label a reported fact as an editable field.
  assert.equal(en['inv.hostname'], 'Hostname');
});

test('every locale still has the keys', () => {
  for (const [name, table] of Object.entries(strings)) {
    for (const key of ['devices.col.hostname', 'devices.searchPlaceholder', 'rep.col.hostname', 'inv.hostname']) {
      assert.ok(key in table, `${name} is missing ${key}`);
    }
  }
});
