import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';
import { transformSync } from 'esbuild';

// Patches > Catalog says what the approval badge leaves out: how many devices
// are undecided or declined, whom a decision is for, and, on request, which
// clients and devices are on each side.

const source = await readFile(new URL('../src/screens-patches.jsx', import.meta.url), 'utf8');
const code = transformSync(source.slice(0, source.indexOf('function PoliciesTab(')), { loader: 'jsx' }).code;

const device = (n, status, extra = {}) => ({ agent_id: 'd' + n, hostname: 'PC-' + n, client_id: 'c1', client: 'Acme', site_id: 's1', site: 'Main', status, ...extra });
const globex = { client_id: 'c2', client: 'Globex', site_id: 's2', site: 'Lisbon' };
const one = (name) => ({ count: 1, name });

function harness({ patches = [], devices = [], decisions = [], can = () => true, query } = {}) {
  const stores = new Map(), asked = [];
  let current;
  const component = (type, props) => {
    const parent = current, id = type.name + (props.patch?.id || props.p?.id || '');
    if (!stores.has(id)) stores.set(id, []);
    current = { state: stores.get(id), cursor: 0 };
    try { return type(props); } finally { current = parent; }
  };
  const sandbox = {
    React: { createElement(type, props, ...children) { return typeof type === 'function' ? component(type, { ...props, children }) : { type, props: props || {}, children }; }, Fragment: 'Fragment' },
    useState(initial) { const c = current, i = c.cursor++; if (!(i in c.state)) c.state[i] = typeof initial === 'function' ? initial() : initial; return [c.state[i], (v) => { c.state[i] = typeof v === 'function' ? v(c.state[i]) : v; }]; },
    useAuth: () => ({ can }), useToast: () => ({}),
    useQuery: ([key, id]) => { if (key === 'catalog') return { data: { patches } }; asked.push(id); return query || { data: { devices, decisions } }; },
    useMemo: (fn) => fn(), useEffect() {}, useRef: (value) => ({ current: value }),
    localStorage: { getItem: () => null, setItem() {} },
    t: (key, values) => key + (values ? JSON.stringify(values) : ''), tn: (key, n) => key + '=' + n, tEnum: (key, value) => key + '.' + value,
    cx: (...args) => args.filter(Boolean).join(' '), Date, api: {},
    window: { osFamily: () => 'Windows' },
    ...Object.fromEntries(['Card', 'Button', 'Icon', 'Input', 'Select', 'Skeleton', 'EmptyState', 'OsIcon', 'Modal'].map((name) => [name, name])),
  };
  vm.createContext(sandbox);
  vm.runInContext(code, sandbox);
  let tree;
  const find = (node, predicate, results = []) => { if (!node || typeof node !== 'object') return results; if (predicate(node)) results.push(node); (node.children || []).flat(Infinity).forEach((child) => find(child, predicate, results)); return results; };
  const text = (node) => (typeof node === 'string' || typeof node === 'number' ? String(node) : (node?.children || []).flat(Infinity).map(text).join(' ')).replace(/\s+/g, ' ').trim();
  const render = () => { tree = component(sandbox.CatalogTab, {}); };
  const details = (id) => find(tree, (n) => n.type === 'tr' && n.props.id === 'patch-approval-' + id)[0];
  const toggles = (id) => find(tree, (n) => n.type === 'button' && n.props['aria-controls'] === 'patch-approval-' + id);
  const side = (id, name) => find(details(id), (n) => n.props['data-approval-side'] === name)[0];
  render();
  return {
    asked, text, details, toggles, summary: (p) => sandbox.approvalSummary(p),
    open(id) { toggles(id)[0].props.onClick(); render(); },
    side: (id, name) => text(side(id, name)),
    group(id, name, label) { find(side(id, name), (n) => n.type === 'button' && text(n).startsWith(label))[0].props.onClick(); render(); },
    more(node, n = 0) { find(node, (b) => b.type === 'Button' && text(b).startsWith('inv.showMore'))[n].props.onClick(); render(); },
    search(value) { find(tree, (n) => n.type === 'Input' && n.props['aria-label'] === 'nav.devices')[0].props.onChange({ target: { value } }); render(); },
  };
}

test('the summary says what the badge does not', () => {
  const { summary } = harness();
  const none = { count: 0 };
  const row = (approval, extra = {}) => ({ approval, fleet_decision: '', approved_for: none, declined_for: none, without_decision_count: 0, ...extra });
  assert.equal(summary(row('pending', { pending_count: 4 })), 'patches.approval.undecided=4');
  assert.equal(summary(row('partial', { pending_count: 96, declined_count: 8, approved_count: 3 })), 'patches.approval.undecided=96 · patches.approval.declined=8');
  assert.equal(summary(row('partial', { declined_count: 1, installed_count: 3 })), 'patches.approval.declined=1');

  assert.equal(summary(row('approved', { fleet_decision: 'approve' })), 'patches.decide.fleet');
  assert.equal(summary(row('approved', { fleet_decision: 'approve', declined_for: one('PC-9') })), 'patches.approval.fleetExcept');
  assert.equal(summary(row('approved', { approved_for: one('Acme') })), 'patches.approval.only{"name":"Acme"}');
  assert.equal(summary(row('approved', { approved_for: { count: 3 } })), 'patches.approval.places=3');
  assert.equal(summary(row('approved', { approved_for: one('Acme'), fleet_decision: 'decline' })), 'patches.approval.only{"name":"Acme"}');
  assert.equal(summary(row('declined', { declined_for: one('Finance') })), 'patches.approval.only{"name":"Finance"}');
  assert.equal(summary(row('declined', { fleet_decision: 'decline' })), 'patches.decide.fleet');

  // Devices a policy approved are outside the decision, so it is not "only".
  assert.equal(summary(row('approved', { approved_for: one('Acme'), without_decision_count: 2 })), 'patches.approval.details');
  assert.equal(summary(row('approved', { without_decision_count: 5 })), 'patches.approval.automatic');
  // Installed everywhere before it was declined.
  assert.equal(summary(row('approved', { fleet_decision: 'decline' })), 'patches.approval.details');
  // A server from before these fields.
  assert.equal(summary({ approval: 'approved', approved_count: 2 }), 'patches.approval.details');
});

test('a row opens the clients on each side, and asks for the devices only then', () => {
  const ui = harness({
    patches: [{ id: 'p1', title: 'Update', approval: 'partial', pending_count: 2, declined_count: 1, installed_count: 1, failed_count: 1 }, { id: 'p2', title: 'Other', approval: 'pending', pending_count: 1 }],
    devices: [device(1, 'installed'), device(2, 'missing'), device(3, 'missing', globex), device(4, 'excluded', { group: 'Finance' }), device(5, 'failed'), device(6, 'missing', { client_id: '', client: '', site: '' })],
    decisions: [{ scope_type: '', scope_id: '', name: '', where: '', decision: 'decline' }, { scope_type: 'site', scope_id: 's1', name: 'Main', where: 'Acme', decision: 'approve' }],
  });
  assert.deepEqual(ui.asked, []);
  assert.equal(ui.details('p1'), undefined);
  assert.equal(ui.toggles('p1')[0].props['aria-expanded'], false);
  assert.match(ui.toggles('p1')[0].props['aria-label'], /undecided=2.*declined=1.*detailsFor\{"name":"Update"\}/);
  ui.open('p1');
  assert.deepEqual([...new Set(ui.asked)], ['p1']);
  assert.ok(ui.toggles('p1').every((b) => b.props['aria-expanded'] === true));
  // Few devices: every client is open, and one on two sides shows its share.
  assert.equal(ui.side('p1', 'undecided'), 'patches.approval.side.undecided bulk.devices=3 Acme 1 / 4 PC-2 Main fleetTree.noClient 1 PC-6 Globex 1 PC-3 Lisbon');
  assert.equal(ui.side('p1', 'declined'), 'patches.approval.side.declined bulk.devices=1 Acme 1 / 4 PC-4 Main · Finance');
  assert.equal(ui.side('p1', 'approved'), 'patches.approval.side.approved bulk.devices=2 Acme 2 / 4 PC-1 Main patch.status.installed PC-5 Main patch.status.failed');
  const all = ui.text(ui.details('p1'));
  assert.match(all, /patches\.approval\.decisions patch\.approval\.declined patches\.decide\.fleet patch\.approval\.approved Main sup\.scope\.site · Acme patches\.approval\.later/);
  assert.match(all, /patches\.col\.devices : patch\.status\.missing 2 · patch\.status\.failed 1/);
  ui.group('p1', 'declined', 'Acme');
  assert.equal(ui.side('p1', 'declined'), 'patches.approval.side.declined bulk.devices=1 Acme 1 / 4');
  ui.open('p1');
  assert.equal(ui.details('p1'), undefined);
});

test('a large fleet starts with the clients closed, and can be searched', () => {
  const devices = Array.from({ length: 150 }, (_, i) => device(i, 'missing')).concat(device(900, 'missing', globex));
  const ui = harness({ patches: [{ id: 'p1', title: 'Update', approval: 'pending', pending_count: 151 }], devices });
  ui.open('p1');
  assert.equal(ui.side('p1', 'undecided'), 'patches.approval.side.undecided bulk.devices=151 Acme 150 Globex 1');
  assert.match(ui.text(ui.details('p1')), /patches\.approval\.none/);
  ui.group('p1', 'undecided', 'Acme');
  assert.equal(ui.side('p1', 'undecided').match(/PC-/g).length, 100);
  ui.more(ui.details('p1'));
  assert.equal(ui.side('p1', 'undecided').match(/PC-/g).length, 150);
  ui.search('lisbon');
  assert.equal(ui.side('p1', 'undecided'), 'patches.approval.side.undecided bulk.devices=1 Globex 1 PC-900 Lisbon');
});

test('many recorded decisions show a few first, and an automatic approval says so', () => {
  const decisions = Array.from({ length: 9 }, (_, i) => ({ scope_type: 'agent', scope_id: 'd' + i, name: 'PC-' + i, where: 'Acme · Main', decision: 'decline' }));
  const ui = harness({ patches: [{ id: 'p1', title: 'Update', approval: 'declined', declined_count: 9 }], devices: [], decisions });
  ui.open('p1');
  assert.equal(ui.text(ui.details('p1')).match(/sup\.scope\.agent/g).length, 6);
  ui.more(ui.details('p1'));
  assert.equal(ui.text(ui.details('p1')).match(/sup\.scope\.agent/g).length, 9);

  const auto = harness({ patches: [{ id: 'p1', title: 'Update', approval: 'approved', approved_count: 1 }], devices: [device(1, 'approved')] });
  auto.open('p1');
  assert.match(auto.text(auto.details('p1')), /patches\.approval\.automaticInfo/);
});

test('someone who can only view patches opens the details, and an error is shown', () => {
  const options = { patches: [{ id: 'p1', title: 'Update', approval: 'approved', approved_count: 1 }], can: (p) => p === 'patches.view' };
  const ui = harness({ ...options, devices: [device(1, 'approved')] });
  ui.open('p1');
  assert.match(ui.side('p1', 'approved'), /PC-1/);
  const failing = harness({ ...options, query: { error: new Error('no answer') } });
  failing.open('p1');
  assert.match(failing.text(failing.details('p1')), /no answer/);
});
