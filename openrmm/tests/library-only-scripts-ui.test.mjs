import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';
import { transformSync } from 'esbuild';

// Tasks and script checks run a script from the library and nothing else
// (#349). A review shows that script's code in full, because it is what a
// person approves, and says so when the code cannot be read or the script
// still waits for its own review.
const rmm = await readFile(new URL('../src/screens-rmm.jsx', import.meta.url), 'utf8');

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
const createElement = (type, props, ...children) => (typeof type === 'function' ? type({ ...props, children }) : { type, props: props || {}, children });

function reviewKit() {
  const src = slice(rmm, '// ReviewedScript is the code', '\n// CheckReview shows')
    + slice(rmm, '// CheckReview shows', '\nfunction TasksScreen(');
  const sandbox = {
    React: { createElement, Fragment: 'Fragment' },
    t: (k, vars) => (vars ? `${k}:${JSON.stringify(vars)}` : k),
    cx: (...v) => v.filter(Boolean).join(' '),
    taskSchedule: () => 'Daily',
    fmtDuration: (n) => String(n),
    fmtInterval: (n) => String(n),
    checkType: (type) => ({ label: type, server: false }),
    ...Object.fromEntries(['ReviewRow', 'CodeBlock', 'ExecutionModeBadge', 'ExecutionModeNotice', 'TargetChips'].map((n) => [n, n])),
  };
  vm.createContext(sandbox);
  vm.runInContext(transformSync(src, { loader: 'jsx' }).code, sandbox);
  return sandbox;
}

const script = { id: 's1', name: 'Disk report', shell: 'bash', body: 'df -h', pending: false };

test('a script check review shows the library script, not a config blob with its id', () => {
  const kit = reviewKit();
  const tree = kit.CheckReview({
    check: { type: 'script', name: 'Disk', execution_mode: 'sandboxed', interval_sec: 300, timeout_policy: 'count', config: { script_id: 's1', network: 'none' } },
    target: 'prod-1', script,
  });
  const blocks = walk((n) => n.type === 'CodeBlock', tree);
  assert.deepEqual(blocks.map((b) => b.props.code), ['df -h', JSON.stringify({ network: 'none' }, null, 2)]);
  assert.match(text(tree), /review\.libraryScript:\{"name":"Disk report"\}/);
  assert.doesNotMatch(JSON.stringify(blocks[1].props.code), /script_id/, 'the script id is not repeated in the config');
});

test('a review says when the code cannot be read or the script still waits for its review', () => {
  const kit = reviewKit();
  const check = { type: 'script', name: 'Disk', execution_mode: 'sandboxed', interval_sec: 300, timeout_policy: 'count', config: { script_id: 's1' } };
  const unreadable = kit.CheckReview({ check, target: 'prod-1' });
  assert.equal(walk((n) => n.type === 'CodeBlock', unreadable).length, 0, 'no code without the permission to read it');
  assert.match(text(unreadable), /review\.scriptUnreadable/);

  const waiting = kit.CheckReview({ check, target: 'prod-1', script: { ...script, pending: true } });
  assert.match(text(waiting), /review\.scriptAwaiting/);
  assert.match(text(waiting), /review\.scriptApproveFirst/);
  assert.equal(walk((n) => n.type === 'CodeBlock', waiting)[0].props.code, 'df -h', 'the code is still shown for the review');
});

test('a task review shows the library script code in full', () => {
  const kit = reviewKit();
  const tree = kit.TaskReview({ task: { name: 'Disk', script_id: 's1', schedule_kind: 'interval', timeout_sec: 600, execution_mode: 'sandboxed' }, target: 'prod-1', script });
  assert.equal(walk((n) => n.type === 'CodeBlock', tree)[0].props.code, 'df -h');
  assert.match(text(tree), /review\.libraryScript:\{"name":"Disk report"\}/);
});

const rmm2 = await readFile(new URL('../src/screens-rmm2.jsx', import.meta.url), 'utf8');

function visibilityPanel(script, { canManage = true } = {}) {
  const src = slice(rmm2, 'function ScriptVisibilityPanel(', '/* ================================ POLICIES');
  const states = []; const calls = []; let cursor = 0; let tree;
  const sandbox = {
    React: { createElement },
    useState(initial) { const i = cursor++; if (!(i in states)) states[i] = typeof initial === 'function' ? initial() : initial; return [states[i], (v) => { states[i] = typeof v === 'function' ? v(states[i]) : v; }]; },
    useAuth: () => ({ can: (p) => p === 'scripts.manage' && canManage }),
    useToast: () => ({ success(...a) { calls.push(['success', ...a]); }, error(...a) { calls.push(['error', ...a]); } }),
    api: { async setScriptVisibility(id, hidden) { calls.push(['setScriptVisibility', id, hidden]); return { ...script, hidden_from_scoped: hidden }; } },
    t: (k) => k, cx: (...v) => v.filter(Boolean).join(' '),
    ...Object.fromEntries(['Icon', 'Button', 'ConfirmDialog'].map((n) => [n, n])),
  };
  vm.createContext(sandbox);
  vm.runInContext(transformSync(src, { loader: 'jsx' }).code, sandbox);
  const render = () => { cursor = 0; tree = sandbox.ScriptVisibilityPanel({ script }); return tree; };
  render();
  return { calls, render, tree: () => tree };
}

test('a converted script says it is hidden, and showing it to everyone asks first', async () => {
  const panel = visibilityPanel({ id: 's1', hidden_from_scoped: true });
  assert.match(text(panel.tree()), /script\.hiddenHelp/);
  const dialog = () => walk((n) => n.type === 'ConfirmDialog', panel.tree())[0];
  assert.equal(dialog().props.open, false);
  walk((n) => n.type === 'Button', panel.tree())[0].props.onClick();
  panel.render();
  assert.equal(dialog().props.open, true, 'it asks before the code reaches everyone');
  assert.deepEqual(panel.calls, [], 'nothing is changed by the first click');
  await dialog().props.onConfirm();
  assert.deepEqual(panel.calls.slice(0, 1), [['setScriptVisibility', 's1', false]]);
});

test('hiding a script needs no confirmation, and a reader without scripts.manage sees only that it is hidden', async () => {
  const visible = visibilityPanel({ id: 's2', hidden_from_scoped: false });
  assert.match(text(visible.tree()), /script\.visibleHelp/);
  await walk((n) => n.type === 'Button', visible.tree())[0].props.onClick();
  assert.deepEqual(visible.calls.slice(0, 1), [['setScriptVisibility', 's2', true]]);

  const reader = visibilityPanel({ id: 's3', hidden_from_scoped: true }, { canManage: false });
  assert.equal(walk((n) => n.type === 'Button', reader.tree()).length, 0, 'no control without the permission');
  assert.match(text(reader.tree()), /script\.hiddenHelp/);
  assert.equal(visibilityPanel({ id: 's4', hidden_from_scoped: false }, { canManage: false }).tree(), null, 'nothing to say about a visible script');
});
