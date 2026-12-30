import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import vm from 'node:vm';
import { transformSync } from 'esbuild';
import { SCREENS } from './i18n-scan.mjs';

// The Software tab reads the fleet by application: one row per application,
// the devices that have it, the versions in use. Everything it shows is a count
// somebody will act on, so these tests are about the counts staying honest —
// the right request for the row that was clicked, no rows from another client
// under the current filter, and an empty list that says why it is empty.

const src = (name) => readFile(new URL('../' + name, import.meta.url), 'utf8');
const ui = await src('src/ui.jsx');
const csvCode = ui.slice(ui.indexOf('const CSV_FORMULA_PREFIX'), ui.indexOf('// downloadText saves'));
// The shared list pager's helpers (#380); ListPager itself stays an element here.
const pagingCode = ui.slice(ui.indexOf('/* ------------------------------ list paging'), ui.indexOf('function ListPager'));
const icons = await src('src/icons.jsx');
const osCode = icons.slice(icons.indexOf('function osFamily'), icons.indexOf('function OsIcon'));
const { code } = transformSync(await src('src/screens-software.jsx'), { loader: 'jsx' });

const chrome = { name: 'Google Chrome', publisher: 'Google LLC', kind: 'application', devices: 14, os: ['darwin', 'windows'],
  versions: [{ version: '131.0.6778.86', devices: 12 }, { version: '130.0.6723.117', devices: 2 }] };
// No publisher, and one install that reported no version.
const sevenZip = { name: '7-Zip', publisher: '', kind: 'application', devices: 9, os: ['windows'],
  versions: [{ version: '24.08', devices: 8 }, { version: '', devices: 1 }] };
const zoom = { name: 'zoom.us', publisher: 'Zoom Video Communications, Inc.', kind: 'application', devices: 3, os: ['darwin'],
  versions: [{ version: '6.2.11', devices: 3 }] };
const catalog = { software: [chrome, sevenZip, zoom], counts: { application: 3, component: 41 }, coverage: { devices: 16, reporting: 14 } };
const installs = [
  { device_id: 'd1', hostname: 'FRONT-DESK', description: 'Reception', os: 'windows', status: 'online', publisher: '', version: '24.08', client: 'Acme', site: 'HQ', department: '', collected_at: '2026-12-01T10:00:00Z' },
  { device_id: 'd2', hostname: 'WAREHOUSE-2', description: '', os: 'windows', status: 'offline', publisher: '', version: '24.08', client: 'Acme', site: 'Depot', department: '', collected_at: '2026-10-01T10:00:00Z' },
  { device_id: 'd3', hostname: 'OLD-LAPTOP', description: '', os: 'windows', status: 'offline', publisher: '', version: '', client: 'Acme', site: 'HQ', department: '', collected_at: '2026-09-01T10:00:00Z' },
];
const org = {
  clients: [{ id: 'c1', name: 'Acme' }, { id: 'c2', name: 'Globex' }],
  sites: [{ id: 's1', name: 'HQ', client_id: 'c1' }, { id: 's2', name: 'Depot', client_id: 'c1' }, { id: 's3', name: 'Only', client_id: 'c2' }],
};

// mount runs the screen file in a sandbox with a fake React that keeps the
// element tree, and one hook store per component so the screen and the drawer
// can each be rendered again after a click. answer(key) is what useQuery
// returns for that query.
function mount({ can = () => true, answer, listSoftware, softwareInstalls, stored = {} } = {}) {
  const downloads = [], asked = [], requests = [], stores = new Map();
  let store, cursor;
  const components = Object.fromEntries([...code.matchAll(/React\.createElement\(\s*([A-Z]\w*)/g)].map((m) => [m[1], m[1]]));
  const defaultAnswer = (key) => {
    if (key[0] === 'software') return { data: { ...catalog, answers: key[1] }, loading: false, error: null, refetch() {} };
    if (key[0] === 'software-clients') return { data: { clients: org.clients }, loading: false };
    if (key[0] === 'software-sites') return { data: { sites: org.sites }, loading: false };
    if (key[0] === 'software-installs') return { data: { installs }, loading: false, error: null };
    return { loading: true };
  };
  const sandbox = {
    ...components,
    React: { createElement: (type, props, ...children) => ({ type, props: props || {}, children }) },
    useState(initial) {
      const s = store, i = cursor++;
      if (!(i in s)) s[i] = typeof initial === 'function' ? initial() : initial;
      return [s[i], (v) => { s[i] = typeof v === 'function' ? v(s[i]) : v; }];
    },
    useRef(initial) {
      const s = store, i = cursor++;
      if (!(i in s)) s[i] = { current: initial };
      return s[i];
    },
    useEffect() {},
    useAuth: () => ({ can }), useToast: () => ({ info() {}, success() {} }),
    useQuery(key, fn) { asked.push({ key, fn }); return (answer || defaultAnswer)(key) || defaultAnswer(key); },
    api: {
      listClients: async () => { requests.push(['listClients']); return { clients: org.clients }; },
      listSites: async () => { requests.push(['listSites']); return { sites: org.sites }; },
      listSoftware: listSoftware || ((params) => { requests.push(['listSoftware', params]); return Promise.resolve(catalog); }),
      softwareInstalls: softwareInstalls || ((params) => { requests.push(['softwareInstalls', params]); return Promise.resolve({ installs }); }),
    },
    localStorage: { getItem: (k) => (k in stored ? stored[k] : null), setItem: (k, v) => { stored[k] = String(v); } },
    t: (k) => k, tn: (k, n, vars) => k + ' ' + n + (vars ? ' ' + JSON.stringify(vars) : ''), tEnum: (prefix, value) => prefix + '.' + value,
    cx: (...v) => v.filter(Boolean).join(' '), fmtTime: (v) => v, timeAgo: (v) => v, inputCls: 'input',
    downloadText: (name, text) => downloads.push([name, text]),
  };
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(csvCode + pagingCode + osCode + code, sandbox);
  const render = (name, fn, props) => {
    if (!stores.has(name)) stores.set(name, []);
    store = stores.get(name); cursor = 0;
    return fn(props);
  };
  return {
    sandbox, downloads, requests,
    screen: () => render('screen', sandbox.SoftwareScreen, { navigate() {} }),
    // The drawer is an element in the screen's tree; rendering it is what React
    // would do next.
    detail: (tree) => {
      const el = find(tree, (n) => n.type === sandbox.SoftwareDetail)[0];
      return el && { props: el.props, tree: render('detail', el.type, el.props) };
    },
    lastAsked: (name) => asked.filter((q) => q.key[0] === name).at(-1),
  };
}

function find(node, fn, out = []) {
  if (Array.isArray(node)) { node.forEach((child) => find(child, fn, out)); return out; }
  if (!node || typeof node !== 'object') return out;
  if (fn(node)) out.push(node);
  find(node.children, fn, out);
  // Elements handed over as props: an empty state's action.
  for (const value of Object.values(node.props || {})) if (value && typeof value === 'object' && 'type' in value && 'props' in value) find(value, fn, out);
  return out;
}
const text = (node) => (Array.isArray(node) ? node.map(text).join('')
  : node == null || node === false || node === true ? '' : typeof node !== 'object' ? String(node) : text(node.children));
const bodyRows = (tree) => find(tree, (n) => n.type === 'tr' && n.props.onClick);
const select = (tree, label) => find(tree, (n) => n.type === 'Select' && n.props['aria-label'] === label)[0];
const choose = (tree, label, value) => select(tree, label).props.onChange({ target: { value } });

test('the Software tab is bundled, scanned for untranslated text and routed', async () => {
  // A screen missing from the build list is not an error anywhere: the tab opens
  // on the placeholder for screens that do not exist yet.
  const build = await src('scripts/build.mjs');
  assert.ok(build.indexOf("'src/screens-software.jsx'") > 0 && build.indexOf("'src/screens-software.jsx'") < build.indexOf("'src/app.jsx'"));
  assert.ok(SCREENS.includes('src/screens-software.jsx'));
  const app = await src('src/app.jsx');
  assert.match(app, /\{ id: 'software', label: 'nav\.software', icon: 'package', min: 'reports\.view' \}/);
  assert.match(app, /software: window\.SoftwareScreen/);
  assert.match(app, /software: 'reports\.view'/, 'the screen is refused without the permission the endpoints ask for');
  assert.match(app, /software: t\('title\.software'\)/);
  assert.match(await src('src/icons.jsx'), /^\s*package: '/m, 'the nav icon exists, or the tab shows a dot');
});

test('row filters choose rows, and an unreported version is not a second version', () => {
  const { sandbox } = mount();
  const { softwareMatches, softwareKnownVersions } = sandbox;
  const all = { needle: '', os: 'all', multiple: false };
  assert.equal(softwareKnownVersions(chrome).length, 2);
  assert.equal(softwareKnownVersions(sevenZip).length, 1, '7-Zip is on one known version');
  assert.equal(softwareKnownVersions({ name: 'x' }).length, 0, 'a row without versions does not throw');

  assert.ok(softwareMatches(chrome, { ...all, multiple: true }));
  assert.ok(!softwareMatches(sevenZip, { ...all, multiple: true }), 'one version and one blank is not drift');
  assert.ok(softwareMatches(zoom, { ...all, needle: 'zoom video' }), 'the search reads the publisher too');
  assert.ok(softwareMatches(sevenZip, { ...all, needle: '7-z' }) && !softwareMatches(sevenZip, { ...all, needle: 'google' }), 'and survives a missing publisher');
  // The agent reports GOOS: darwin is macOS, and it is not Windows.
  assert.ok(softwareMatches(chrome, { ...all, os: 'macOS' }) && softwareMatches(chrome, { ...all, os: 'Windows' }));
  assert.ok(softwareMatches(zoom, { ...all, os: 'macOS' }) && !softwareMatches(zoom, { ...all, os: 'Windows' }));
  assert.ok(!softwareMatches(chrome, { ...all, os: 'Linux' }));
});

test('sorting keeps the server order for ties and puts a missing publisher last', () => {
  const { sandbox } = mount();
  const names = (key, dir) => Array.from(sandbox.sortSoftware(catalog.software, key, dir), (app) => app.name);
  assert.deepEqual(names('devices', 'desc'), ['Google Chrome', '7-Zip', 'zoom.us']);
  assert.deepEqual(names('name', 'asc'), ['7-Zip', 'Google Chrome', 'zoom.us']);
  assert.deepEqual(names('publisher', 'asc'), ['Google Chrome', 'zoom.us', '7-Zip']);
  assert.deepEqual(names('publisher', 'desc'), ['zoom.us', 'Google Chrome', '7-Zip'], 'no publisher stays last when the order turns');
  // 7-Zip and zoom.us both have one known version: the more installed stays first.
  assert.deepEqual(names('versions', 'desc'), ['Google Chrome', '7-Zip', 'zoom.us']);
  assert.deepEqual(Array.from(catalog.software, (app) => app.name), ['Google Chrome', '7-Zip', 'zoom.us'], 'the catalog itself is not reordered');
});

test('the catalog is asked for the selected kind, client and site', () => {
  const view = mount();
  let tree = view.screen();
  assert.equal(view.lastAsked('software').key[1], 'application||', 'applications first, across everything the viewer may see');
  view.lastAsked('software').fn();
  assert.deepEqual({ ...view.requests.at(-1)[1] }, { kind: 'application' });
  assert.equal(bodyRows(tree).length, 3);
  assert.equal(find(tree, (n) => n.type === 'PageHeader')[0].props.subtitle,
    'software.appCount 3 · software.componentCount 41 · software.coverage 16 {"reporting":14}');
  assert.match(text(tree), /software\.notReporting 2/, 'two devices in scope sent no software inventory, and the page says so');

  // No site to choose before a client is, and none for a client with one site.
  assert.equal(select(tree, 'devices.col.site'), undefined);
  choose(tree, 'devices.col.client', 'c1');
  tree = view.screen();
  view.lastAsked('software').fn();
  assert.deepEqual({ ...view.requests.at(-1)[1] }, { kind: 'application', scope: 'client', id: 'c1' });
  choose(tree, 'devices.col.site', 's2');
  tree = view.screen();
  view.lastAsked('software').fn();
  assert.deepEqual({ ...view.requests.at(-1)[1] }, { kind: 'application', scope: 'site', id: 's2' });

  // Another client: the site of the previous one must not ride along.
  choose(tree, 'devices.col.client', 'c2');
  tree = view.screen();
  assert.equal(select(tree, 'devices.col.site'), undefined);
  choose(tree, 'software.col.kind', 'all');
  view.screen();
  view.lastAsked('software').fn();
  assert.deepEqual({ ...view.requests.at(-1)[1] }, { kind: 'all', scope: 'client', id: 'c2' });
});

test('without clients.view the screen offers no client filter and asks for no client list', async () => {
  const view = mount({ can: (perm) => perm !== 'clients.view' });
  const tree = view.screen();
  assert.equal(select(tree, 'devices.col.client'), undefined);
  assert.equal(bodyRows(tree).length, 3, 'the catalog itself needs reports.view only');
  // The two lists would be refused with 403; they are not requested at all.
  assert.equal((await view.lastAsked('software-clients').fn()).clients.length, 0);
  assert.equal((await view.lastAsked('software-sites').fn()).sites.length, 0);
  assert.deepEqual(view.requests, []);

  const allowed = mount();
  allowed.screen();
  await allowed.lastAsked('software-clients').fn();
  assert.deepEqual(allowed.requests, [['listClients']]);
});

test('rows answered for another scope are not shown under the current one', async () => {
  // What useQuery holds while the next request is on its way: the last answer.
  const view = mount({ answer: (key) => (key[0] === 'software' ? { data: { ...catalog, answers: 'application|client|c1' }, loading: false, error: null } : null) });
  const tree = view.screen();
  assert.equal(bodyRows(tree).length, 0);
  assert.ok(find(tree, (n) => n.type === 'Skeleton').length > 0, 'it says it is loading instead');
  assert.equal(find(tree, (n) => n.type === 'PageHeader')[0].props.subtitle, 'common.loading');

  // Two requests in flight; the first lands last. It must never answer.
  const pending = [];
  const racing = mount({ listSoftware: (params) => new Promise((resolve) => pending.push({ params, resolve })) });
  const first = racing.screen();
  const overtaken = racing.lastAsked('software').fn();
  choose(first, 'software.col.kind', 'all');
  racing.screen();
  const current = racing.lastAsked('software').fn();
  pending[1].resolve(catalog);
  assert.equal((await current).answers, 'all||');
  pending[0].resolve(catalog);
  const outcome = await Promise.race([overtaken.then(() => 'answered'), new Promise((resolve) => setTimeout(() => resolve('silent'), 25))]);
  assert.equal(outcome, 'silent');
});

test('an empty list says where the software went', () => {
  // A scope of Linux servers: every package belongs to the distribution.
  const onlyComponents = { software: [], counts: { application: 0, component: 12 }, coverage: { devices: 2, reporting: 2 } };
  const view = mount({ answer: (key) => (key[0] === 'software'
    ? { data: { ...(key[1].startsWith('application') ? onlyComponents : catalog), answers: key[1] }, loading: false, error: null } : null) });
  let tree = view.screen();
  let empty = find(tree, (n) => n.type === 'EmptyState')[0];
  assert.equal(empty.props.title, 'software.onlyComponents.title');
  empty.props.action.props.onClick();
  tree = view.screen();
  assert.equal(view.lastAsked('software').key[1], 'all||', 'the offer shows the components');
  assert.equal(bodyRows(tree).length, 3);

  // Nothing reported at all is a different message, with nothing to offer.
  const nothing = mount({ answer: (key) => (key[0] === 'software'
    ? { data: { software: [], counts: { application: 0, component: 0 }, coverage: { devices: 4, reporting: 0 }, answers: key[1] }, loading: false, error: null } : null) });
  tree = nothing.screen();
  empty = find(tree, (n) => n.type === 'EmptyState')[0];
  assert.equal(empty.props.title, 'software.empty.title');
  assert.equal(empty.props.action, undefined);
  assert.match(text(tree), /software\.notReporting 4/);

  // A search that finds no application says the components were not searched.
  const searching = mount();
  tree = searching.screen();
  find(tree, (n) => n.type === 'input')[0].props.onChange({ target: { value: 'libssl' } });
  tree = searching.screen();
  empty = find(tree, (n) => n.type === 'EmptyState')[0];
  assert.deepEqual([empty.props.title, empty.props.msg], ['software.noMatch.title', 'software.noMatch.components']);
  empty.props.action.props.onClick();
  tree = searching.screen();
  empty = find(tree, (n) => n.type === 'EmptyState')[0];
  assert.deepEqual([empty.props.msg, empty.props.action], ['software.noMatch.msg', undefined], 'with components listed there is nothing more to offer');
});

test('a failed request shows the error, not an empty catalog', () => {
  const view = mount({ answer: (key) => (key[0] === 'software' ? { data: undefined, loading: false, error: new Error('scope is outside your access scope') } : null) });
  const empty = find(view.screen(), (n) => n.type === 'EmptyState')[0];
  assert.deepEqual([empty.props.title, empty.props.msg], ['software.loadFailed', 'scope is outside your access scope']);
});

test('only an application on two known versions is marked as drifted', () => {
  const view = mount();
  const rows = bodyRows(view.screen());
  assert.match(text(rows[0]), /131\.0\.6778\.86.*software\.versionCount 2/, 'the newest installed version, then how many there are');
  assert.doesNotMatch(text(rows[1]), /software\.versionCount/, 'one version and one blank is not drift');
  assert.match(text(rows[1]), /24\.08/);
  assert.doesNotMatch(text(rows[2]), /software\.versionCount/);
});

test('opening a row asks for the devices of that exact row', () => {
  const view = mount();
  let tree = view.screen();
  choose(tree, 'devices.col.client', 'c1');
  tree = view.screen();
  assert.equal(view.detail(tree), undefined);
  bodyRows(tree)[1].props.onClick();
  tree = view.screen();
  let detail = view.detail(tree);
  assert.equal(detail.props.app.name, '7-Zip');
  view.lastAsked('software-installs').fn();
  // The publisher is empty and still sent: left out, the server would list every
  // publisher's 7-Zip and the devices would not add up to the row.
  assert.deepEqual({ ...view.requests.at(-1)[1] }, { name: '7-Zip', publisher: '', kind: 'application', scope: 'client', id: 'c1' });

  const deviceRows = (t) => find(t, (n) => n.type === 'tr' && n.props['data-agent-id']);
  assert.deepEqual(deviceRows(detail.tree).map((r) => r.props['data-agent-id']), ['d1', 'd2', 'd3']);
  // The versions of the row narrow the device list; the blank one has a name.
  const versions = find(detail.tree, (n) => n.type === 'button' && 'aria-pressed' in n.props);
  assert.deepEqual(versions.map((b) => text(b).replace(/software\.unknownVersion.*/, '?').replace(/bulk.*/, '')), ['24.08', '?']);
  versions[1].props.onClick();
  detail = view.detail(view.screen());
  assert.deepEqual(deviceRows(detail.tree).map((r) => r.props['data-agent-id']), ['d3']);
  find(detail.tree, (n) => n.type === 'button' && n.props['aria-pressed'] === true)[0].props.onClick();
  detail = view.detail(view.screen());
  assert.equal(deviceRows(detail.tree).length, 3, 'pressing the selected version again shows every device');
});

test('a device opens from the list only for those who may see devices', () => {
  const view = mount();
  let tree = view.screen();
  bodyRows(tree)[0].props.onClick();
  tree = view.screen();
  let detail = view.detail(tree);
  assert.equal(detail.props.hidden, false);
  assert.equal(find(tree, (n) => n.type === 'DeviceDetail').length, 0, 'the device panel is not mounted until a device is opened');
  find(detail.tree, (n) => n.type === 'tr' && n.props['data-agent-id'] === 'd2')[0].props.onClick();
  tree = view.screen();
  assert.equal(find(tree, (n) => n.type === 'DeviceDetail')[0].props.id, 'd2');
  // Both drawers close on Escape; the one underneath steps aside meanwhile.
  assert.equal(view.detail(tree).props.hidden, true);
  find(tree, (n) => n.type === 'DeviceDetail')[0].props.onClose();
  tree = view.screen();
  assert.equal(view.detail(tree).props.hidden, false, 'closing the device returns to the list it was opened from');

  const reportsOnly = mount({ can: (perm) => perm !== 'devices.view' });
  tree = reportsOnly.screen();
  bodyRows(tree)[0].props.onClick();
  detail = reportsOnly.detail(reportsOnly.screen());
  const rows = find(detail.tree, (n) => n.type === 'tr' && n.props['data-agent-id']);
  assert.equal(rows.length, 3, 'the devices are still listed');
  assert.ok(rows.every((r) => r.props.onClick === undefined) && find(detail.tree, (n) => n.type === 'button' && n.props.title === 'site.openDevice').length === 0);
});

// The tables have fixed columns, and the ones a narrow screen has no room for
// are hidden by class. What they said has to be somewhere else at that width:
// a column hidden without its copy under the name is a phone on which nothing
// has drifted and no device belongs to a client.
test('what a hidden column said is repeated under the name', () => {
  const view = mount();
  const tree = view.screen();
  const hides = (node, at) => new RegExp('(^| )' + at + ':hidden( |$)').test(node.props.className);
  const shows = (node, at) => new RegExp('(^| )hidden ' + at + ':table-cell( |$)').test(node.props.className);

  // Chrome has drifted: marked in the versions column, and under the name
  // wherever that column is not shown.
  const chromeRow = bodyRows(tree)[0];
  const marks = find(chromeRow, (n) => n.type === 'span' && text(n) === 'software.versionCount 2');
  assert.equal(marks.length, 2);
  assert.ok(hides(marks[0], 'lg') && !hides(marks[1], 'lg'));
  assert.ok(shows(find(chromeRow, (n) => n.type === 'td' && find(n, (m) => m === marks[1]).length > 0)[0], 'lg'));
  // The publisher has its column on a wide screen only; the line under the
  // name carries it, and the marker beside it, everywhere else.
  const underName = find(chromeRow, (n) => n.type === 'div' && hides(n, 'xl'))[0];
  assert.match(text(underName), /^Google LLC/);
  assert.ok(find(underName, (n) => n === marks[0]).length === 1);
  assert.equal(find(chromeRow, (n) => n.type === 'td' && shows(n, 'xl') && text(n) === 'Google LLC').length, 1);

  // In an opened row: the version and the client and site of each device.
  bodyRows(tree)[1].props.onClick();
  const detail = view.detail(view.screen());
  const device = find(detail.tree, (n) => n.type === 'tr' && n.props['data-agent-id'] === 'd3')[0];
  const copies = (value) => find(device, (n) => (n.type === 'td' || n.type === 'div') && text(n) === value);
  // d3 reported no version, and still says so at every width.
  for (const [value, at] of [['software.unknownVersion', 'sm'], ['Acme · HQ', 'lg']]) {
    const [folded, column] = copies(value);
    assert.ok(folded && column && copies(value).length === 2, value);
    assert.ok(hides(folded, at) && shows(column, at), value + ' is shown once at any width');
  }
});

// Names, publishers and versions are whatever an installer wrote into the
// registry of an endpoint, and a hostname is whatever the machine calls itself.
test('CSV exports guard inventory text and keep counts as numbers', () => {
  const hostile = { name: '=HYPERLINK("https://example.invalid","x")', publisher: '@SUM(A1)', kind: 'application', devices: 2, os: ['windows'],
    versions: [{ version: '+1', devices: 1 }, { version: '', devices: 1 }] };
  const view = mount({ answer: (key) => (key[0] === 'software' ? { data: { software: [hostile, sevenZip], counts: { application: 2, component: 0 }, coverage: { devices: 9, reporting: 9 }, answers: key[1] }, loading: false, error: null }
    : key[0] === 'software-installs' ? { data: { installs: [{ ...installs[0], hostname: '=1+1', description: '-2+3', version: '+1' }] }, loading: false, error: null } : null) });
  let tree = view.screen();
  find(tree, (n) => n.type === 'Button' && n.props.icon === 'download')[0].props.onClick();
  const [name, csv] = view.downloads[0];
  assert.match(name, /^software-\d{4}-\d{2}-\d{2}\.csv$/);
  const lines = csv.split('\r\n');
  assert.equal(lines[0], 'rep.col.name,software.col.publisher,software.col.kind,nav.devices,software.col.versions,software.col.newest,software.col.breakdown,rep.col.os');
  // Most installed first, as on screen. The spread of versions is one cell, and
  // its separator is a list separator in some spreadsheets, so it is quoted.
  assert.equal(lines[1], '7-Zip,,software.kindLabel.application,9,1,24.08,"24.08 (8); software.unknownVersion (1)",Windows');
  assert.equal(lines[2], '"\'=HYPERLINK(""https://example.invalid"",""x"")","\'@SUM(A1)",software.kindLabel.application,2,1,"\'+1","\'+1 (1); software.unknownVersion (1)",Windows');

  bodyRows(tree)[1].props.onClick();
  const detail = view.detail(view.screen());
  find(detail.tree, (n) => n.type === 'Button' && n.props.icon === 'download')[0].props.onClick();
  const [installsName, installsCsv] = view.downloads[1];
  assert.match(installsName, /^software-hyperlink-https-example-invalid-x-\d{4}-\d{2}-\d{2}\.csv$/);
  const rows = installsCsv.split('\r\n');
  assert.equal(rows[0], 'rep.col.name,software.col.publisher,rep.col.version,rep.col.hostname,rep.col.description,rep.col.client,rep.col.site,rep.col.department,rep.col.os,rep.col.status,software.col.collected');
  assert.equal(rows[1], '"\'=HYPERLINK(""https://example.invalid"",""x"")",,"\'+1","\'=1+1","\'-2+3",Acme,HQ,,Windows,online,2026-12-01T10:00:00Z');
});

test('the list pages with the shared pager, remembered per list and back to page 1 on a new filter', () => {
  const many = Array.from({ length: 120 }, (_, i) => ({ name: 'App ' + String(i).padStart(3, '0'), publisher: 'Vendor', kind: 'application',
    devices: 200 - i, os: ['windows'], versions: [{ version: '1.0', devices: 200 - i }] }));
  const stored = { 'rmm-software-page-size': '9999' };
  const answer = (key) => (key[0] === 'software' ? { data: { ...catalog, software: many, answers: key[1] }, loading: false, error: null, refetch() {} } : undefined);
  const { screen } = mount({ answer, stored });
  const pager = (tree) => find(tree, (n) => n.type === 'ListPager')[0];

  let tree = screen();
  assert.equal(pager(tree).props.name, 'software');
  assert.equal(pager(tree).props.pageSize, 100, 'a tampered stored size falls back to 100');
  assert.equal(bodyRows(tree).length, 100);
  assert.deepEqual([pager(tree).props.info.first, pager(tree).props.info.last, pager(tree).props.info.total], [1, 100, 120]);

  pager(tree).props.onPage(1);
  tree = screen();
  assert.equal(bodyRows(tree).length, 20, 'the second page holds the rest');
  assert.match(text(bodyRows(tree)[0]), /App 100/);

  pager(tree).props.onPageSize(50);
  tree = screen();
  assert.equal(stored['rmm-software-page-size'], '50', 'the size is kept for this list');
  assert.equal(pager(tree).props.info.current, 0, 'a new page size starts at page 1');
  assert.equal(bodyRows(tree).length, 50);
  pager(tree).props.onPage(2);
  tree = screen();
  assert.equal(bodyRows(tree).length, 20);

  // Searching from the last page must not leave an empty page on screen.
  const search = find(tree, (n) => n.type === 'input' && n.props.placeholder === 'software.searchPlaceholder')[0];
  search.props.onChange({ target: { value: 'App 00' } });
  tree = screen();
  assert.equal(pager(tree).props.info.current, 0);
  assert.equal(bodyRows(tree).length, 10);
});
