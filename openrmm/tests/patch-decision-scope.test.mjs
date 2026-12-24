import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';
import { transformSync } from 'esbuild';

// Patches > Catalog decides for the whole fleet with one click. A Windows
// feature update is a new version of Windows, so there the console asks which
// client, site or device the decision is for and shows what it changes. The
// same dialog serves a restricted user, who may not decide for the fleet.

const source = await readFile(new URL('../src/screens-patches.jsx', import.meta.url), 'utf8');
const code = transformSync(source.slice(0, source.indexOf('function PoliciesTab(')), { loader: 'jsx' }).code;

const device = (n, extra = {}) => ({ agent_id: 'd' + n, hostname: 'PC-' + n, client_id: 'c1', client: 'Acme', site_id: 's1', site: 'Main', status: 'missing', decide_client: true, decide_site: true, ...extra });
const other = { client_id: 'c2', client: 'Globex', site_id: 's2' };
const upgrade = { id: 'p-up', title: 'Windows 11, version 25H2', identifier: 'KB5054156', os: 'windows', classification: 'upgrade', approval: 'pending', pending_count: 3 };
const fix = { id: 'p-fix', title: 'Cumulative update', identifier: 'KB5050001', os: 'windows', classification: 'security', approval: 'pending', pending_count: 3 };

// Renders the Catalog with its dialog. Each component keeps state of its own.
function harness({ patches = [upgrade, fix], decideFleet = true, devices = [], refuse } = {}) {
  const calls = [], emitted = [], toasts = [], stores = new Map();
  let current;
  const component = (type, props) => {
    const parent = current, id = type.name;
    if (!stores.has(id)) stores.set(id, []);
    current = { state: stores.get(id), cursor: 0 };
    try { return type(props); } finally { current = parent; }
  };
  const sandbox = {
    React: { createElement(type, props, ...children) { return typeof type === 'function' ? component(type, { ...props, children }) : { type, props: props || {}, children }; }, Fragment: 'Fragment' },
    useState(initial) { const c = current, i = c.cursor++; if (!(i in c.state)) c.state[i] = typeof initial === 'function' ? initial() : initial; return [c.state[i], (v) => { c.state[i] = typeof v === 'function' ? v(c.state[i]) : v; }]; },
    useAuth: () => ({ can: () => true }),
    useToast: () => ({ success: (...a) => toasts.push(a), error: (...a) => toasts.push(a), info() {} }),
    useQuery: ([key]) => ({ loading: false, data: key === 'catalog' ? { patches, decide_fleet: decideFleet } : { devices, decide_fleet: decideFleet } }),
    api: { async approvePatch(id, body) { if (refuse) throw new Error(refuse); calls.push([id, { ...body }]); return { devices: 1 }; } },
    localStorage: { getItem: () => null, setItem() {} },
    t: (key, values) => key + (values ? JSON.stringify(values) : ''), tn: (key, n) => n + ' devices', tEnum: (key, value) => key + '.' + value,
    cx: (...args) => args.filter(Boolean).join(' '), Date,
    window: { dataBus: { emit: (k) => emitted.push(k) }, osFamily: () => 'Windows' },
    ...Object.fromEntries(['Card', 'Button', 'Icon', 'Input', 'Select', 'Skeleton', 'EmptyState', 'OsIcon', 'Modal', 'Field', 'Combobox'].map((name) => [name, name])),
  };
  vm.createContext(sandbox);
  vm.runInContext(code, sandbox);
  let tree;
  const find = (node, predicate, results = []) => { if (!node || typeof node !== 'object') return results; if (predicate(node)) results.push(node); (node.children || []).flat(Infinity).forEach((child) => find(child, predicate, results)); return results; };
  const text = (node) => typeof node === 'string' || typeof node === 'number' ? String(node) : (node?.children || []).flat(Infinity).map(text).join(' ');
  const render = () => { tree = component(sandbox.CatalogTab, {}); return tree; };
  const row = (id) => find(tree, (n) => n.type === 'tr' && n.props.key === id)[0];
  const dialog = () => find(tree, (n) => n.props?.role === 'dialog')[0];
  const button = (node, label) => find(node, (n) => n.type === 'Button' && text(n).startsWith(label))[0];
  return {
    calls, emitted, toasts, render, dialog, text,
    click(id, label) { button(row(id), label).props.onClick(); return render(); },
    options: () => [...find(dialog(), (n) => n.type === 'Combobox')[0].props.options], // an array of this realm
    choose(value) { find(dialog(), (n) => n.type === 'Combobox')[0].props.onChange(value); render(); },
    summary: () => text(find(dialog(), (n) => n.props['data-decision-scope'])[0]),
    submit: () => find(dialog(), (n) => n.type === 'Button').at(-1),
    async confirm() { await find(dialog(), (n) => n.type === 'Button').at(-1).props.onClick(); render(); },
  };
}

test('approving a feature update asks whom it is for, and other patches do not', async () => {
  const ui = harness({ devices: [device(1), device(2), device(3, other)] });
  ui.render();
  ui.click('p-fix', 'action.approve');
  await null;
  assert.deepEqual(ui.calls, [['p-fix', { scope_type: '', scope_id: '', decision: 'approve' }]]);
  assert.equal(ui.dialog(), undefined);

  ui.click('p-up', 'action.approve');
  assert.equal(ui.calls.length, 1, 'opening the dialog decides nothing');
  assert.match(ui.text(ui.dialog()), /patches\.decide\.upgradeNote/);
  assert.equal(ui.submit().props.disabled, true, 'nothing is chosen beforehand');
  assert.deepEqual(ui.options().map((o) => o.value), [':', 'client:c1', 'client:c2', 'site:s1', 'site:s2', 'agent:d1', 'agent:d2', 'agent:d3']);
  assert.match(ui.options()[1].label, /^Acme · 2 devices$/);

  ui.choose('client:c1');
  assert.match(ui.summary(), /^2 devices PC-1, PC-2/);
  assert.match(ui.summary(), /patches\.decide\.later/);
  assert.equal(ui.submit().props.disabled, false);
  await ui.confirm();
  assert.deepEqual(ui.calls[1], ['p-up', { scope_type: 'client', scope_id: 'c1', decision: 'approve' }]);
  assert.deepEqual(ui.emitted.slice(-1), ['patches']);
  assert.equal(ui.dialog(), undefined);
});

test('the fleet is one of the choices, and is sent without an id', async () => {
  const ui = harness({ devices: [device(1), device(3, other)] });
  ui.render();
  ui.click('p-up', 'action.approve');
  ui.choose(':');
  await ui.confirm();
  assert.deepEqual(ui.calls, [['p-up', { scope_type: '', scope_id: '', decision: 'approve' }]]);
});

test('retrying a failed feature update keeps to the chosen scope', async () => {
  const failed = { ...upgrade, approval: 'approved', pending_count: 0, failed_count: 1, installed_count: 1 };
  const ui = harness({ patches: [failed], devices: [device(1, { status: 'failed' }), device(2, { status: 'installed' }), device(3, { ...other, status: 'installing' })] });
  ui.render();
  ui.click('p-up', 'patches.retry');
  assert.equal(ui.calls.length, 0);
  assert.deepEqual(ui.options().map((o) => o.value), [':', 'client:c1', 'client:c2', 'site:s1', 'site:s2', 'agent:d1'], 'installed and installing devices are not offered');
  ui.choose('client:c1');
  assert.match(ui.summary(), /^1 devices PC-1 /, 'an installed device does not change');
  ui.choose('agent:d1');
  assert.doesNotMatch(ui.summary(), /patches\.decide\.later/);
  await ui.confirm();
  assert.deepEqual(ui.calls, [['p-up', { scope_type: 'agent', scope_id: 'd1', decision: 'approve' }]]);
});

test('an approval that replaces a decline names the devices', () => {
  const ui = harness({ devices: [device(1), device(2, { status: 'excluded' }), device(3, { status: 'approved' })] });
  ui.render();
  ui.click('p-up', 'action.approve');
  ui.choose('client:c1');
  assert.match(ui.summary(), /^2 devices PC-1, PC-2/, 'an approved device does not change');
  assert.match(ui.summary(), /patches\.decide\.wasDeclined\{"list":"PC-2"\}/);
});

test('declining asks too, and changes the approved devices', async () => {
  const ui = harness({ devices: [device(1, { status: 'approved' }), device(2, { status: 'excluded' })] });
  ui.render();
  ui.click('p-up', 'patches.decline');
  assert.doesNotMatch(ui.text(ui.dialog()), /upgradeNote/);
  ui.choose('site:s1');
  assert.match(ui.summary(), /^1 devices PC-1/);
  await ui.confirm();
  assert.deepEqual(ui.calls, [['p-up', { scope_type: 'site', scope_id: 's1', decision: 'decline' }]]);
});

test('a decline is offered while every device is installed or installing', async () => {
  const running = { ...upgrade, approval: 'approved', pending_count: 0, installing_count: 1, installed_count: 1 };
  const ui = harness({ patches: [running], devices: [device(1, { status: 'installed' }), device(2, { status: 'installing' })] });
  ui.render();
  ui.click('p-up', 'patches.decline');
  assert.deepEqual(ui.options().map((o) => o.value), [':', 'client:c1', 'site:s1']);
  ui.choose('client:c1');
  assert.match(ui.summary(), /^0 devices patches\.decide\.nothing +patches\.decide\.later/);
  assert.match(ui.text(ui.submit()), /^patches\.decline$/);
  await ui.confirm();
  assert.deepEqual(ui.calls, [['p-up', { scope_type: 'client', scope_id: 'c1', decision: 'decline' }]]);
});

test('a restricted user is asked for every patch, within the scopes it may decide for', async () => {
  const ui = harness({ decideFleet: false, devices: [device(1, { decide_client: false })] });
  ui.render();
  ui.click('p-fix', 'action.approve');
  assert.equal(ui.calls.length, 0);
  assert.doesNotMatch(ui.text(ui.dialog()), /upgradeNote/);
  assert.deepEqual(ui.options().map((o) => o.value), ['site:s1', 'agent:d1']);
  ui.choose('site:s1');
  await ui.confirm();
  assert.deepEqual(ui.calls, [['p-fix', { scope_type: 'site', scope_id: 's1', decision: 'approve' }]]);
});

test('a refused decision stays on screen with the reason', async () => {
  const ui = harness({ devices: [device(1)], refuse: 'scope is outside your access scope' });
  ui.render();
  ui.click('p-up', 'action.approve');
  ui.choose('client:c1');
  await ui.confirm();
  assert.match(ui.text(ui.dialog()), /scope is outside your access scope/);
  assert.equal(ui.emitted.length, 0);
});

test('a long list of devices is cut with a count', () => {
  const ui = harness({ devices: Array.from({ length: 11 }, (_, i) => device(i + 1)) });
  ui.render();
  ui.click('p-up', 'action.approve');
  ui.choose('client:c1');
  assert.match(ui.summary(), /^11 devices site\.andMore\{"list":"PC-1, [^"]*PC-8","n":3\}/);
});
