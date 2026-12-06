// The Versions section: the pure functions (warnings on and off, the version
// comparison, "not reported" versus "supports nothing"), the card (rows, text
// only, one markup switched by CSS), the store, and the real Cluster view.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { NOT_REPORTED, compareVersions, parseVersion, rows, supportedLines, supports, warnings } from '../src/versions.js';
import { createStore, supportedList } from '../src/metrics.js';
import { answer, legacy, local, node, offline } from './fixtures.mjs';
import { find, findAll, load, mount, settle, text } from './host.mjs';

const n = (id, hostname, plugin, mos, list, extra = {}) => ({ id, hostname, pluginVersion: plugin, mosVersion: mos, supportedMos: list, reachable: true, local: false, ...extra });
const A = ['0.6.3-stable', '0.6.4-stable'];

// Comparison: plain X.Y.Z numerically, anything else is just "different".
assert.deepEqual(parseVersion('0.9.15'), [0, 9, 15]);
for (const bad of ['0.9', '1.2.3.4', '0.6.3-stable', 'v1.2.3', '', null, undefined, 5]) assert.equal(parseVersion(bad), null, String(bad));
assert.equal(compareVersions('0.9.14', '0.9.15'), -1);
assert.equal(compareVersions('0.10.0', '0.9.15'), 1, 'numbers, not text');
assert.equal(compareVersions('1.0.0', '1.0.0'), 0);
assert.equal(compareVersions('0.9.14', 'dev'), null);

// supports: judged from the server's own list only.
assert.equal(supports(n(1, 'a', '0.9.15', '0.6.3-stable', A)), 'yes');
assert.equal(supports(n(1, 'a', '0.9.14', '0.6.5-stable', A)), 'no');
assert.equal(supports(n(1, 'a', '0.9.14', '0.6.3-stable', null)), 'unreported', 'no list: not guessed');
assert.equal(supports(n(1, 'a', '0.9.15', '0.6.3-stable', [])), 'no', 'an empty list supports nothing');
assert.equal(supports(n(1, 'a', '0.9.15', '', A)), 'unknown');
assert.equal(supportedList(undefined), null);
assert.equal(supportedList([]).length, 0);
assert.deepEqual(supportedList(['x', 3, null]), ['x']);

// Warnings, each on and off.
const same = [n(1, 'nas-a', '0.9.15', '0.6.3-stable', A), n(2, 'nas-b', '0.9.15', '0.6.3-stable', A)];
let w = warnings(same);
assert.deepEqual([w.plugins, w.unsupported, w.mos], ['', [], ''], 'nothing to say when all agree');
w = warnings([n(1, 'nas-a', '0.9.15', '0.6.3-stable', A), n(2, 'nas-b', '0.9.14', '0.6.3-stable', null)]);
assert.equal(w.plugins, 'Servers run different versions of MOS NodeControl: nas-a 0.9.15, nas-b 0.9.14. Update the older ones; until then some features are missing on them.');
assert.deepEqual(w.unsupported, [], 'a server without a list is not accused');
assert.equal(w.mos, '');
w = warnings([n(1, 'nas-a', '0.9.15', '0.6.3-stable', A), n(2, 'nas-b', '0.9.14', '0.6.5-stable', ['0.6.3-stable'])]);
assert.deepEqual(w.unsupported, ['nas-b runs MOS 0.6.5-stable, which its MOS NodeControl 0.9.14 does not list as supported. Its agent will not start after a restart until MOS NodeControl is updated on it.']);
assert.equal(w.mos, 'Servers run different MOS versions: nas-a 0.6.3-stable, nas-b 0.6.5-stable.');
w = warnings([n(1, 'nas-a', '1.0.0', 'x', A), n(2, 'nas-b', 'dev', 'x', A)]);
assert.ok(w.plugins.includes('nas-a 1.0.0, nas-b dev'), 'versions that do not parse are just different');
// One server: no mixed warning is possible.
w = warnings([n(1, 'nas-a', '0.9.15', '0.6.3-stable', A)]);
assert.deepEqual([w.plugins, w.unsupported, w.mos], ['', [], '']);
// A server that has not reported a version does not make the others "mixed".
assert.equal(warnings([n(1, 'nas-a', '0.9.15', '0.6.3-stable', A), n(2, 'nas-b', '', '', null)]).plugins, '');

// The "supported by" sentences: one per distinct plugin version with a list.
assert.deepEqual(supportedLines([...same, n(3, 'nas-c', '0.9.14', '0.6.3-stable', null)]), ['Supported by MOS NodeControl 0.9.15: 0.6.3-stable, 0.6.4-stable.']);
assert.deepEqual(supportedLines([n(1, 'a', '0.9.15', 'x', A), n(2, 'b', '0.9.16', 'x', ['0.6.4-stable'])]),
  ['Supported by MOS NodeControl 0.9.15: 0.6.3-stable, 0.6.4-stable.', 'Supported by MOS NodeControl 0.9.16: 0.6.4-stable.']);
assert.deepEqual(supportedLines([n(1, 'a', '0.9.14', 'x', null)]), []);
assert.match(supportedLines([n(1, 'a', '0.9.15', 'x', [])])[0], /: no MOS version\.$/);

// The store: absent stays null, an empty list stays empty.
const store = createStore();
const listed = store.apply(answer([{ ...local(), supported_mos: A, plugin_version: '0.9.15' }, offline(), { ...node('dddddddd-0000-4000-8000-000000000004', 'nas-d'), supported_mos: [] }]));
const by = name => listed.find(x => x.hostname === name);
assert.deepEqual(by('nas-a').supportedMos, A);
assert.equal(by('nas-b').supportedMos, null);
assert.deepEqual(by('nas-d').supportedMos, []);

// The component. One markup serves both layouts; only CSS switches them, so
// the table cells carry their labels as data-label for the stacked layout.
const { component: Card } = await load('VersionsCard.vue');
const hostile = n(9, '<img src=x>', '0.9.15', '<script>alert(1)</script>', ['<b>x</b>'], { reachable: false });
const cardNodes = [n(1, 'nas-a', '0.9.15', '0.6.3-stable', A, { local: true }), n(2, 'nas-b', '0.9.14', '0.6.5-stable', null), hostile];
let { app, root } = mount(Card, { props: { nodes: cardNodes } });
await settle();
let page = text(root);
const cells = findAll(root, x => x.role === 'cell');
assert.equal(findAll(root, x => x.role === 'row').length, 1 + 3, 'a header row and one row per server');
assert.equal(cells.length, 12);
assert.deepEqual(cells.slice(0, 4).map(c => c['data-label']), ['Server', 'MOS version', 'MOS NodeControl version', 'Supports its MOS version']);
assert.equal(findAll(root, x => x.type === 'table').length, 1, 'one markup, not a table plus a list');
assert.ok(page.includes('nas-a this server') && page.includes('0.6.3-stable') && page.includes('Yes'));
assert.ok(page.includes(NOT_REPORTED), 'older plugin: not reported');
assert.ok(page.includes('<img src=x> not answering'), 'an unreachable server is marked, its name shown as plain text');
assert.ok(page.includes('<script>alert(1)</script>'), 'hostile text appears as text');
assert.equal(findAll(root, x => x.innerHTML !== undefined).length, 0, 'nothing is set as HTML');
assert.equal(findAll(root, x => x.role === 'status').length, 2, 'mixed plugins, and the hostile server whose own list lacks its MOS version; nas-b has no list and is not accused');
assert.ok(page.includes('<img src=x> runs MOS <script>alert(1)</script>'), 'warnings show other servers\' strings as text too');
assert.ok(page.includes('Before updating MOS on these servers, check that MOS NodeControl supports the new version.'));
assert.ok(page.includes('Supported by MOS NodeControl 0.9.15: 0.6.3-stable, 0.6.4-stable.'));
assert.ok(!page.includes('Supported by MOS NodeControl 0.9.14'), 'no line for a version that sent no list');
app.unmount();
// A warned server and one server alone.
({ app, root } = mount(Card, { props: { nodes: [n(1, 'nas-a', '0.9.14', '0.6.5-stable', A, { local: true })] } }));
await settle();
page = text(root);
assert.equal(findAll(root, x => x.role === 'status').length, 1);
assert.ok(page.includes('nas-a runs MOS 0.6.5-stable, which its MOS NodeControl 0.9.14 does not list as supported.'));
assert.ok(!page.includes('Servers run different'));
assert.ok(page.includes('No'));
app.unmount();
({ app, root } = mount(Card, { props: { nodes: [] } }));
await settle();
assert.equal(findAll(root, x => x.role === 'status').length, 0);
app.unmount();
// Layout is in the stylesheet: stacked by default, a table from 34rem.
const css = await readFile(new URL('../src/VersionsCard.vue', import.meta.url), 'utf8');
assert.match(css, /container-type: inline-size/);
assert.match(css, /@container \(min-width: 34rem\)/);
assert.ok(!/v-html/.test(css), 'no v-html');
assert.ok(rows(cardNodes).length === 3);

// The Cluster view of the real page.
const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;
const { component: Page } = await load('Plugin.vue');
const stored = new Map();
globalThis.localStorage = { getItem: key => key === 'authToken' ? 'fixture.token.value' : stored.get(key) ?? null, setItem: (key, value) => stored.set(key, value) };
globalThis.setInterval = () => 1;
globalThis.clearInterval = () => {};
const realTimeout = globalThis.setTimeout;
globalThis.setTimeout = (fn, ms) => (ms === 5000 || ms === 30000) ? 1001 : realTimeout(fn, 0);
globalThis.clearTimeout = () => {};
globalThis.document = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };
const ids = { a: local().node_id, b: offline().node_id, c: legacy().node_id };
const replies = {
  status: { status: 'ok', hostname: 'nas-a', cluster_address: 'mesh.example:9443', node_id: ids.a, resources: { logical_cpus: 8 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [], workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: 'mesh.example:9443', choices: [], discovery: { state: 'on', peers_seen: 2 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true },
};
globalThis.fetch = async (path, opts) => {
  const { args } = JSON.parse(opts.body);
  let result = replies[args[0]];
  if (args[0] === 'control') result = args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] };
  if (args[0] === 'metrics') result = answer([{ ...local(), plugin_version: '0.9.15', supported_mos: A }, { ...offline(), plugin_version: '0.9.14', mos_version: '0.6.5-stable' }, legacy()]);
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
};
const mounted = mount(Page, { messages });
try {
  await settle();
  const view = text(mounted.root);
  for (const shown of ['Versions', 'Supports its MOS version', 'Servers run different versions of MOS NodeControl: nas-a 0.9.15, nas-b 0.9.14, nas-c 0.9.10', 'Supported by MOS NodeControl 0.9.15: 0.6.3-stable, 0.6.4-stable.', 'nas-b not answering']) {
    assert.ok(view.includes(shown), 'missing on the Cluster view: ' + shown);
  }
  assert.ok(view.indexOf('nas-c Update needed') < view.indexOf('Before updating MOS'), 'the section follows the server cards');
  assert.ok(find(mounted.root, x => x.role === 'cell'), 'the table is there');
} finally { mounted.app.unmount(); }
console.log('PASS Versions: comparison, every warning on and off, absent vs empty list, one server, unreachable server, hostile text, table markup, Cluster view');
