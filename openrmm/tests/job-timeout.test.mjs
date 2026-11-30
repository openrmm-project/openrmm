import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';
import { transformSync } from 'esbuild';

const rmm = await readFile(new URL('../src/screens-rmm.jsx', import.meta.url), 'utf8');
const rmm2 = await readFile(new URL('../src/screens-rmm2.jsx', import.meta.url), 'utf8');
const devices = await readFile(new URL('../src/screens-devices.jsx', import.meta.url), 'utf8');
const jobsSrc = await readFile(new URL('../src/screens-jobs.jsx', import.meta.url), 'utf8');
const mockapi = await readFile(new URL('../src/mockapi.jsx', import.meta.url), 'utf8');

const slice = (src, from, to) => {
  const start = src.indexOf(from);
  const end = src.indexOf(to, start + from.length);
  assert.ok(start >= 0 && end > start, `${from} .. ${to} not found`);
  return src.slice(start, end);
};

const walk = (pred, node, out = []) => {
  if (!node || typeof node !== 'object') return out;
  if (pred(node)) out.push(node);
  (node.children || []).flat(Infinity).forEach((c) => walk(pred, c, out));
  return out;
};
const text = (node) => (typeof node === 'string' || typeof node === 'number' ? String(node) : (node?.children || []).flat(Infinity).map(text).join(''));

test('TaskEditor defaults timeout_sec to 600, loads existing timeout, and saves updated value', async () => {
  const src = slice(rmm, 'function TaskEditor(', '\nwindow.AlertsScreen = AlertsScreen;');
  const runEditor = (task) => {
    const states = [], calls = []; let cursor = 0, tree;
    const sandbox = {
      React: { createElement(type, props, ...children) { return typeof type === 'function' ? type({ ...props, children }) : { type, props: props || {}, children }; }, Fragment: 'Fragment' },
      useState(initial) { const i = cursor++; if (!(i in states)) states[i] = typeof initial === 'function' ? initial() : initial; return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v; }]; },
      useAuth: () => ({ can: () => true }),
      useToast: () => ({ success() {}, info() {}, error(...a) { calls.push(['error', a]); } }),
      t: (k) => k, cx: (...v) => v.filter(Boolean).join(' '),
      fmtInterval: (s) => `${s}s`,
      scheduleZone: (z) => z || 'UTC',
      browserTimezone: () => 'UTC',
      attachmentTargets: () => [],
      syncAttachments: async () => {},
      minuteToHHMM: () => '03:00',
      WEEKDAY_BITS: [0, 1, 2, 3, 4, 5, 6],
      weekdayShort: (i) => String(i),
      api: {
        async createTask(b) { calls.push(['createTask', JSON.parse(JSON.stringify(b))]); },
        async updateTask(id, b) { calls.push(['updateTask', id, JSON.parse(JSON.stringify(b))]); },
      },
      ...Object.fromEntries(['Modal', 'Field', 'Input', 'Button', 'Icon', 'Combobox', 'Toggle', 'TimezoneSelect', 'AttachmentsField', 'PolicyAttachmentActions', 'ConfirmDialog'].map((n) => [n, n])),
    };
    vm.createContext(sandbox);
    vm.runInContext(transformSync(src, { loader: 'jsx' }).code, sandbox);
    const render = () => { cursor = 0; tree = sandbox.TaskEditor({ task, onClose() {}, devMap: {}, policies: [], scripts: [] }); return tree; };
    render();
    return {
      calls,
      render,
      timeoutInput: () => walk((n) => n.type === 'Input' && n.props['aria-label'] === 'jobs.timeoutLabel', tree)[0],
      save: () => walk((n) => n.type === 'Button' && n.props.variant === 'primary', tree)[0].props.onClick(),
    };
  };

  const fresh = runEditor(null);
  assert.equal(fresh.timeoutInput().props.value, 600);
  fresh.timeoutInput().props.onChange({ target: { value: '7200' } });
  fresh.render();
  await fresh.save();
  assert.equal(fresh.calls[0][0], 'createTask');
  assert.equal(fresh.calls[0][1].timeout_sec, 7200);

  const existing = runEditor({ id: 't1', name: 'Backup', schedule_kind: 'interval', interval_sec: 3600, timeout_sec: 14400, enabled: true, timezone: 'UTC' });
  assert.equal(existing.timeoutInput().props.value, 14400);
  existing.timeoutInput().props.onChange({ target: { value: '3600' } });
  existing.render();
  await existing.save();
  assert.equal(existing.calls[0][0], 'updateTask');
  assert.equal(existing.calls[0][2].timeout_sec, 3600);
});

test('TaskReview renders timeout row for review modals and policy activation', () => {
  const src = slice(rmm, 'function TaskReview(', '\n// CheckReview shows');
  const sandbox = {
    React: { createElement(type, props, ...children) { return typeof type === 'function' ? type({ ...props, children }) : { type, props: props || {}, children }; } },
    t: (k) => k,
    taskSchedule: () => 'Daily at 03:00 UTC',
    fmtInterval: (s) => (s === 7200 ? '2h' : `${s}s`),
    ReviewRow: 'ReviewRow',
    CodeBlock: 'CodeBlock',
  };
  vm.createContext(sandbox);
  vm.runInContext(transformSync(src, { loader: 'jsx' }).code, sandbox);
  const tree = sandbox.TaskReview({ task: { name: 'Backup', shell: 'bash', script: 'restic backup /', timeout_sec: 7200 }, target: 'prod-1' });
  const timeoutRow = walk((n) => n.type === 'ReviewRow' && n.props.label === 'review.timeout', tree)[0];
  assert.ok(timeoutRow, 'TaskReview must show review.timeout row');
  assert.equal(text(timeoutRow), '2h');
});

test('RunScriptForm sends custom timeout_sec on ad-hoc and library jobs and resets on Clear', async () => {
  const src = slice(devices, '// libraryScriptOptions lists saved scripts', 'function DevicePatches(');
  const scripts = [{ id: 's-vars', name: 'Backup', shell: 'bash', body: 'restic backup', params: [], variables: ['BACKUP_KEY'] }];
  const states = [], calls = []; let cursor = 0, tree;
  const sandbox = {
    React: { createElement(type, props, ...children) { return typeof type === 'function' ? type({ ...props, children }) : { type, props: props || {}, children }; } },
    useState(initial) { const i = cursor++; if (!(i in states)) states[i] = typeof initial === 'function' ? initial() : initial; return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v; }]; },
    useAuth: () => ({ can: () => true }),
    useToast: () => ({ success() {}, info() {}, error() {} }),
    useQuery: (key) => ({ data: key[0] === 'scripts-pick' ? { scripts } : key[0] === 'script-variables' ? { variables: [] } : { jobs: { allow_unapproved: false } } }),
    t: (k) => k, cx: (...v) => v.filter(Boolean).join(' '),
    fmtInterval: (s) => `${s}s`,
    api: {
      async createJob(b) { calls.push(['createJob', JSON.parse(JSON.stringify(b))]); },
      async runLibraryScript(...a) { calls.push(['runLibraryScript', JSON.parse(JSON.stringify(a))]); },
    },
    ...Object.fromEntries(['Field', 'Select', 'Input', 'Button', 'CodeEditor', 'Icon', 'EmptyState', 'Combobox'].map((n) => [n, n])),
  };
  vm.createContext(sandbox);
  vm.runInContext(transformSync(src, { loader: 'jsx' }).code, sandbox);
  const render = () => { cursor = 0; tree = sandbox.RunScriptForm({ device: { id: 'dev-1', hostname: 'SRV-1', os: 'linux' }, onCreated() {} }); };
  render();

  // Ad-hoc with custom timeout.
  walk((n) => n.type === 'CodeEditor', tree)[0].props.onChange('tar -czf /backup.tgz /data');
  walk((n) => n.type === 'Input' && n.props['aria-label'] === 'jobs.timeoutLabel', tree)[0].props.onChange({ target: { value: '3600' } });
  render();
  await walk((n) => n.type === 'Button' && n.props.variant === 'primary', tree)[0].props.onClick();
  assert.equal(calls[0][0], 'createJob');
  assert.equal(calls[0][1].timeout_sec, 3600);

  // Clear resets timeout back to 600.
  walk((n) => n.type === 'Button' && text(n) === 'run.clear', tree)[0].props.onClick();
  render();
  assert.equal(walk((n) => n.type === 'Input' && n.props['aria-label'] === 'jobs.timeoutLabel', tree)[0].props.value, 600);

  // Library run with custom timeout.
  walk((n) => n.type === 'Combobox' && n.props.placeholder === 'run.startFrom', tree)[0].props.onChange('s-vars');
  walk((n) => n.type === 'Input' && n.props['aria-label'] === 'jobs.timeoutLabel', tree)[0].props.onChange({ target: { value: '7200' } });
  render();
  await walk((n) => n.type === 'Button' && n.props.variant === 'primary', tree)[0].props.onClick();
  assert.deepEqual(calls[1], ['runLibraryScript', ['dev-1', 's-vars', {}, { direct: false, timeout_sec: 7200 }]]);
});

test('BulkDeployModal sends custom timeout_sec for both text and library deployments', async () => {
  const src = slice(devices, 'function BulkDeployModal(', '/* ----------------------------- Device detail')
    + slice(devices, '// libraryScriptOptions lists saved scripts', 'function RunScriptForm(');
  const scripts = [{ id: 's-1', name: 'Backup', category: 'Ops', shell: 'bash', body: 'backup.sh', variables: [], params: [] }];
  const fleet = [{ id: 'dev-1', hostname: 'SRV-1', status: 'online', os: 'linux', site_id: 'site-1' }];
  const states = [], calls = []; let cursor = 0, tree;
  const sandbox = {
    React: { createElement(type, props, ...children) { return typeof type === 'function' ? type({ ...props, children }) : { type, props: props || {}, children }; }, Fragment: 'Fragment' },
    useState(initial) { const i = cursor++; if (!(i in states)) states[i] = typeof initial === 'function' ? initial() : initial; return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v; }]; },
    useEffect() {},
    useAuth: () => ({ can: () => true }),
    useToast: () => ({ success() {}, error() {} }),
    useQuery: (key) => ({ data: key[0] === 'scripts-pick' ? { scripts } : { groups: [] } }),
    t: (k) => k, tn: (k, n) => `${k}:${n}`, cx: (...v) => v.filter(Boolean).join(' '),
    api: { async createBulkJob(body) { calls.push(JSON.parse(JSON.stringify(body))); return { count: 1, companies: 1 }; } },
    ...Object.fromEntries(['Modal', 'Field', 'Select', 'Input', 'Button', 'Icon', 'OsIcon', 'CodeEditor', 'CodeBlock', 'Combobox'].map((n) => [n, n])),
  };
  vm.createContext(sandbox);
  vm.runInContext(transformSync(src, { loader: 'jsx' }).code, sandbox);
  const render = () => { cursor = 0; tree = sandbox.BulkDeployModal({ open: true, onClose() {}, devices: fleet, sites: [{ id: 'site-1', client_id: 'c-1', name: 'HQ' }], clients: [{ id: 'c-1', name: 'Acme' }] }); };
  render();

  walk((n) => n.type === 'input' && n.props.type === 'checkbox', tree)[0].props.onChange();
  walk((n) => n.type === 'CodeEditor', tree)[0].props.onChange('echo long');
  walk((n) => n.type === 'Input' && n.props['aria-label'] === 'jobs.timeoutLabel', tree)[0].props.onChange({ target: { value: '5400' } });
  render();
  await walk((n) => n.type === 'Button' && n.props.variant === 'primary', tree)[0].props.onClick();
  assert.equal(calls[0].timeout_sec, 5400);

  // Switch to library mode and submit with same custom timeout.
  walk((n) => n.type === 'button' && n.props['aria-pressed'] !== undefined && text(n) === 'deploy.source.library', tree)[0].props.onClick();
  render();
  walk((n) => n.type === 'Combobox' && n.props.placeholder === 'deploy.pickScript', tree)[0].props.onChange('s-1');
  render();
  await walk((n) => n.type === 'Button' && n.props.variant === 'primary', tree)[0].props.onClick();
  assert.equal(calls[1].script_id, 's-1');
  assert.equal(calls[1].timeout_sec, 5400);
});

test('RunOnDevice forwards custom timeout_sec for both library-by-id and ad-hoc script runs', async () => {
  const src = slice(rmm2, 'function RunOnDevice(', '\n// The values a script accepts');
  const runCase = async (script) => {
    const states = [], calls = []; let cursor = 0, tree;
    const sandbox = {
      React: { createElement(type, props, ...children) { return typeof type === 'function' ? type({ ...props, children }) : { type, props: props || {}, children }; } },
      useState(initial) { const i = cursor++; if (!(i in states)) states[i] = typeof initial === 'function' ? initial() : initial; return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v; }]; },
      useToast: () => ({ success() {}, error() {} }),
      t: (k) => k, statusLabel: (s) => s,
      api: {
        async runLibraryScript(...a) { calls.push(['runLibraryScript', JSON.parse(JSON.stringify(a))]); },
        async runScript(...a) { calls.push(['runScript', JSON.parse(JSON.stringify(a))]); },
      },
      ...Object.fromEntries(['Modal', 'Field', 'Select', 'Input', 'Button'].map((n) => [n, n])),
    };
    vm.createContext(sandbox);
    vm.runInContext(transformSync(src, { loader: 'jsx' }).code, sandbox);
    const render = () => { cursor = 0; tree = sandbox.RunOnDevice({ script, devMap: { a1: { id: 'a1', hostname: 'SRV-1', status: 'online' } }, onClose() {}, onDone() {} }); };
    render();
    walk((n) => n.type === 'Select', tree)[0].props.onChange({ target: { value: 'a1' } });
    walk((n) => n.type === 'Input' && n.props['aria-label'] === 'jobs.timeoutLabel', tree)[0].props.onChange({ target: { value: '3600' } });
    render();
    await walk((n) => n.type === 'Button' && n.props.variant === 'primary', tree)[0].props.onClick();
    return calls;
  };

  const withVars = await runCase({ id: 's1', name: 'Backup', shell: 'bash', body: 'backup.sh', params: [], variables: ['KEY'] });
  assert.deepEqual(withVars, [['runLibraryScript', ['a1', 's1', {}, { timeout_sec: 3600 }]]]);

  const plain = await runCase({ id: 's2', name: 'Plain', shell: 'bash', body: 'echo hi', params: [], variables: [] });
  assert.equal(plain[0][0], 'runScript');
  assert.equal(plain[0][1][1].timeout_sec, 3600);
});

test('JobCard and BatchCard display timeout metadata when awaiting approval or customized', () => {
  const src = slice(jobsSrc, 'function JobCard(', '\n/* ================================= AUDIT');
  const sandbox = {
    React: { createElement(type, props, ...children) { return typeof type === 'function' ? type({ ...props, children }) : { type, props: props || {}, children }; }, Fragment: 'Fragment' },
    useState: (v) => [typeof v === 'function' ? v() : v, () => {}],
    useRef: (v) => ({ current: v }),
    useEffect() {},
    useAuth: () => ({ can: () => true }),
    useToast: () => ({ success() {}, info() {}, error() {} }),
    t: (k, vars) => (vars ? `${k}:${JSON.stringify(vars)}` : k),
    tn: (k, n) => `${k}:${n}`,
    cx: (...v) => v.filter(Boolean).join(' '),
    timeAgo: () => '1m ago',
    jobCreator: (j) => j.created_by,
    jobApprover: (j) => j.approved_by,
    fmtInterval: (s) => `${s}s`,
    DESTRUCTIVE: /$^/,
    api: {},
    ...Object.fromEntries(['Card', 'Icon', 'OsIcon', 'StatusPill', 'CodeBlock', 'JobParams', 'JobVariables', 'OutputBlock', 'Button', 'Spinner', 'ConfirmDialog'].map((n) => [n, n])),
  };
  vm.createContext(sandbox);
  vm.runInContext(transformSync(src, { loader: 'jsx' }).code, sandbox);

  const awaitingCard = sandbox.JobCard({
    job: { id: 'j1', agent_id: 'a1', type: 'run_script', shell: 'bash', script: 'echo 1', description: 'Backup', created_by: 'ai:u1', status: 'awaiting_approval', timeout_sec: 7200 },
    device: { hostname: 'SRV-1', os: 'linux' },
    defaultOpen: false,
  });
  assert.match(text(awaitingCard), /jobs\.timeoutValue:\{"duration":"7200s"\}/);

  const completedDefault = sandbox.JobCard({
    job: { id: 'j2', agent_id: 'a1', type: 'run_script', shell: 'bash', script: 'echo 1', description: 'Quick', created_by: 'admin', status: 'completed', timeout_sec: 600 },
    device: { hostname: 'SRV-1', os: 'linux' },
    defaultOpen: false,
  });
  assert.doesNotMatch(text(completedDefault), /jobs\.timeoutValue/);

  const batchCard = sandbox.BatchCard({
    jobs: [{ id: 'j3', batch_id: 'b1', agent_id: 'a1', shell: 'bash', script: 'echo 1', description: 'Bulk', created_by: 'admin', status: 'awaiting_approval', timeout_sec: 3600 }],
    devMap: { a1: { hostname: 'SRV-1', os: 'linux' } },
    defaultOpen: false,
  });
  assert.match(text(batchCard), /jobs\.timeoutValue:\{"duration":"3600s"\}/);
});

test('mockapi client forwards timeout_sec on runLibraryScript and runScript', () => {
  assert.match(mockapi, /runLibraryScript\(agentId, scriptId, params, \{ direct, timeout_sec \} = \{\}\)/);
  assert.match(mockapi, /timeout_sec != null \? \{ timeout_sec \} : \{\}/);
  assert.match(mockapi, /body\.timeout_sec != null \? \{ timeout_sec: body\.timeout_sec \} : \{\}/);
});
