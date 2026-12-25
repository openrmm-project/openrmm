import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';
import { transformSync } from 'esbuild';

// Patches ▸ Policies ▸ Assigned to / exceptions: a fleet can have hundreds of
// clients, sites and devices, so both pickers are searchable (Combobox), the
// assignment picker offers every scope the API accepts for a patch policy
// (every device, client, site, device), and a device assignment reads by name.
// An exception can be a client, a site, a department or a device.
const src = await readFile(new URL('../src/screens-patches.jsx', import.meta.url), 'utf8');
const rmm = await readFile(new URL('../src/screens-rmm.jsx', import.meta.url), 'utf8');
const code = rmm.slice(rmm.indexOf('function ScopeBadge('), rmm.indexOf('// TaskReview shows'))
  + src.slice(src.indexOf('function exceptionName('), src.indexOf('// PatchPolicyActivation switches'))
  + src.slice(src.indexOf('function PolicyAssignments('), src.indexOf('window.PatchesScreen = PatchesScreen;'));

function harness({ fail = [] } = {}) {
  const states = [], calls = [], emitted = []; let cursor = 0;
  const data = {
    'patch-assign': { assignments: [{ id: 'a1', scope_type: 'agent', scope_id: 'dev-1', os: '', role: '' }, { id: 'a2', scope_type: 'client', scope_id: 'c1', os: 'windows', role: 'server' }] },
    clients: { clients: [{ id: 'c1', name: 'Acme' }, { id: 'c2', name: 'Globex' }] },
    sites: { sites: [{ id: 's1', name: 'Main office', client_id: 'c1' }] },
    groups: { groups: [{ id: 'g1', name: 'Finance', site_id: 's1' }, { id: 'g2', name: 'Lab', site_id: 's1' }] },
    'patch-excl': { exclusions: [{ scope_type: 'group', scope_id: 'g1', name: 'Finance' }, { agent_id: 'dev-2', hostname: 'ALPHA-WS', scope_type: 'agent', scope_id: 'dev-2', name: 'ALPHA-WS' }] },
  };
  const sandbox = {
    React: { createElement(type, props, ...children) { return typeof type === 'function' ? type({ ...props, children }) : { type, props: props || {}, children }; } },
    useState(initial) { const i = cursor++; if (!(i in states)) states[i] = typeof initial === 'function' ? initial() : initial; return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v; }]; },
    useAuth: () => ({ can: () => true }),
    useToast: () => ({ error(...args) { calls.push({ name: 'toast.error', args }); } }),
    useQuery: (key) => ({ data: data[key[0]] }),
    useDeviceMap: () => ({ 'dev-1': { id: 'dev-1', hostname: 'SMOKE-PC', site_id: 's1', group_id: 'g1' }, 'dev-2': { id: 'dev-2', hostname: 'ALPHA-WS' }, 'dev-3': { id: 'dev-3', hostname: 'BETA-SRV' } }),
    t: (key, vars) => (vars ? key + ' ' + JSON.stringify(vars) : key), tEnum: (ns, v) => ns + '.' + v, tn: (key, n) => key + '=' + n, cx: (...v) => v.filter(Boolean).join(' '),
    window: { dataBus: { emit(name) { emitted.push(name); } } },
    api: Object.fromEntries(['listPatchAssignments', 'listClients', 'listSites', 'listGroups', 'listPatchPolicyExclusions', 'addPatchAssignment', 'addPatchPolicyExclusion', 'removePatchPolicyExclusion', 'deletePatchAssignment']
      .map((name) => [name, async (...args) => { calls.push({ name, args: JSON.parse(JSON.stringify(args)) }); if (fail.includes(name)) throw new Error('refused'); return {}; }])),
    ...Object.fromEntries(['Field', 'Icon', 'Button', 'Select', 'Combobox', 'TargetChips', 'TargetSelects'].map((name) => [name, name])),
  };
  vm.createContext(sandbox);
  vm.runInContext(transformSync(code, { loader: 'jsx' }).code, sandbox);
  let tree;
  const render = () => { cursor = 0; tree = sandbox.PolicyAssignments({ policyId: 'pp-1' }); return tree; };
  const find = (node, predicate, out = []) => { if (!node || typeof node !== 'object') return out; if (predicate(node)) out.push(node); (node.children || []).flat(Infinity).forEach((child) => find(child, predicate, out)); return out; };
  const text = (node) => (typeof node === 'string' ? node : (node?.children || []).flat(Infinity).map(text).join(''));
  render();
  return { calls, emitted, render, find: (predicate) => find(tree, predicate), text: () => text(tree) };
}

test('both patch policy pickers are searchable and offer every scope a patch policy takes', () => {
  const ui = harness();
  assert.equal(ui.find((n) => n.type === 'Select').length, 0, 'no plain select is left for scopes or devices');
  const [scopes, exceptions] = ui.find((n) => n.type === 'Combobox');
  assert.equal(scopes.props.placeholder, 'patchpol.addAssignment');
  assert.deepEqual([...scopes.props.options].map((o) => o.value), ['global:', 'client:c1', 'client:c2', 'site:s1', 'agent:dev-1', 'agent:dev-2', 'agent:dev-3']);
  assert.deepEqual([...new Set([...scopes.props.options].map((o) => o.group))], ['pol.group.global', 'patchpol.clients', 'patchpol.sites', 'pol.group.agents']);
  assert.ok(!scopes.props.options.some((o) => o.value.startsWith('group:')), 'a patch policy is not assigned to a department');
  assert.equal(exceptions.props.placeholder, 'pol.addExclusion');
  assert.deepEqual([...exceptions.props.options].map((o) => o.value), ['client:c1', 'client:c2', 'site:s1', 'group:g2', 'agent:dev-1', 'agent:dev-3'],
    'every kind can be left out, except every device and what is already left out');
  assert.deepEqual([...new Set([...exceptions.props.options].map((o) => o.group))], ['patchpol.clients', 'patchpol.sites', 'pol.group.groups', 'pol.group.agents']);
  assert.equal([...exceptions.props.options].find((o) => o.value === 'group:g2').label, 'pol.groupInSite {"name":"Lab","site":"Main office"}', 'a department is named with its site');
});

test('each exception shows its kind, its name and how many devices it leaves out', () => {
  const rows = harness().find((n) => n.type === 'span' && n.props.className?.startsWith('flex-1 min-w-0 flex flex-wrap'));
  const text = (node) => (typeof node === 'string' ? node : (node?.children || []).flat(Infinity).map(text).join('|'));
  assert.deepEqual(rows.map(text), ['pol.scope.group|pol.groupInSite {"name":"Finance","site":"Main office"}|bulk.devices=1', 'pol.scope.agent|ALPHA-WS|']);
});

test('a device assignment reads by name and the pickers send what was chosen', async () => {
  const ui = harness();
  assert.match(ui.text(), /SMOKE-PC/, 'the device assignment shows its hostname');
  assert.doesNotMatch(ui.text(), /agent: dev-1/);
  let [scopes] = ui.find((n) => n.type === 'Combobox');
  scopes.props.onChange('agent:dev-3'); ui.render();
  const add =ui.find((n) => n.type === 'Button' && n.children.flat(Infinity).includes('action.add'))[0];
  await add.props.onClick();
  assert.deepEqual(ui.calls.find((c) => c.name === 'addPatchAssignment')?.args, ['pp-1', { scope_type: 'agent', scope_id: 'dev-3', os: '', role: '' }]);
  ui.render();
  [scopes] = ui.find((n) => n.type === 'Combobox');
  scopes.props.onChange('global:'); ui.render();
  await ui.find((n) => n.type === 'Button' && n.children.flat(Infinity).includes('action.add'))[0].props.onClick();
  assert.deepEqual(ui.calls.filter((c) => c.name === 'addPatchAssignment').at(-1).args, ['pp-1', { scope_type: 'global', scope_id: '', os: '', role: '' }]);
  ui.render();
  for (const chosen of ['agent:dev-3', 'group:g2', 'site:s1', 'client:c2']) {
    ui.find((n) => n.type === 'Combobox')[1].props.onChange(chosen); ui.render();
    await ui.find((n) => n.type === 'Button' && n.children.flat(Infinity).includes('pol.exclude'))[0].props.onClick();
    ui.render();
  }
  assert.deepEqual(ui.calls.filter((c) => c.name === 'addPatchPolicyExclusion').map((c) => c.args), [
    ['pp-1', { scope_type: 'agent', scope_id: 'dev-3' }], ['pp-1', { scope_type: 'group', scope_id: 'g2' }],
    ['pp-1', { scope_type: 'site', scope_id: 's1' }], ['pp-1', { scope_type: 'client', scope_id: 'c2' }]]);
});

// The rows' own buttons: an exception is put back by its type and id, an
// assignment is removed by id, and the lists reload. A refusal is shown, and nothing
// reloads as though it had worked.
test('an exception is put back and an assignment removed, and a refusal is shown', async () => {
  const ui = harness();
  const putBack = ui.find((n) => n.type === 'button' && n.props['aria-label'] === 'pol.includeBack');
  assert.equal(putBack.length, 2, 'one button per exception');
  await putBack[0].props.onClick();
  await putBack[1].props.onClick();
  assert.deepEqual(ui.calls.filter((c) => c.name === 'removePatchPolicyExclusion').map((c) => [c.args[0], c.args[1].scope_type, c.args[1].scope_id]),
    [['pp-1', 'group', 'g1'], ['pp-1', 'agent', 'dev-2']]);
  const removers = ui.find((n) => n.type === 'button' && !n.props['aria-label']);
  assert.equal(removers.length, 2, 'one button per assignment');
  await removers[1].props.onClick();
  assert.deepEqual(ui.calls.find((c) => c.name === 'deletePatchAssignment')?.args, ['a2']);
  assert.deepEqual(ui.emitted, ['patch-assign', 'patch-assign', 'patch-assign']);

  const refused = harness({ fail: ['removePatchPolicyExclusion', 'deletePatchAssignment'] });
  await refused.find((n) => n.type === 'button' && n.props['aria-label'] === 'pol.includeBack')[0].props.onClick();
  await refused.find((n) => n.type === 'button' && !n.props['aria-label'])[0].props.onClick();
  assert.deepEqual(refused.calls.filter((c) => c.name === 'toast.error').map((c) => c.args), [['common.failed', 'refused'], ['common.failed', 'refused']]);
  assert.deepEqual(refused.emitted, []);
});
