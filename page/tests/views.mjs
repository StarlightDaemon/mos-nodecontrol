// The three views on the real page, mounted with the MOS host double:
// Cluster (summary, chart, node cards), Node (the per-server cards) and
// Manage (everything the page had before), plus how the page polls.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { answer, legacy, local, offline, series, T0 } from './fixtures.mjs';
import { click, clicks, find, findAll, load, mount, settle, text } from './host.mjs';

const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;
const { component: Page } = await load('Plugin.vue');

const token = 'fixture.token.value';
const stored = new Map();
globalThis.localStorage = { getItem: key => key === 'authToken' ? token : stored.get(key) ?? null, setItem: (key, value) => stored.set(key, value) };
globalThis.confirm = () => true;
// Timers: the 10-second status refresh is captured; the metrics poller's
// 5- and 30-second timers run only when the test fires them.
let refresh;
globalThis.setInterval = callback => { refresh = callback; return 1; };
globalThis.clearInterval = () => {};
const realTimeout = globalThis.setTimeout;
let waiting = [];
globalThis.setTimeout = (fn, ms) => { if (ms === 5000 || ms === 30000) { waiting.push({ fn, ms }); return waiting.length + 1000; } return realTimeout(fn, 0); };
globalThis.clearTimeout = id => { if (id > 1000) waiting[id - 1001] = null; };
const pending = () => waiting.filter(Boolean);
const fire = async () => { const next = pending()[0]; assert.ok(next, 'no poll is scheduled'); waiting[waiting.indexOf(next)] = null; await next.fn(); await settle(); return next.ms; };
const doc = { visibilityState: 'visible', listeners: [], addEventListener(type, fn) { if (type === 'visibilitychange') this.listeners.push(fn); }, removeEventListener(type, fn) { this.listeners = this.listeners.filter(l => l !== fn); } };
globalThis.document = doc;
const show = async visible => { doc.visibilityState = visible ? 'visible' : 'hidden'; doc.listeners.forEach(fn => fn()); await settle(); };

const ids = { a: local().node_id, b: offline().node_id, c: legacy().node_id };
const replies = {
  status: { status: 'ok', hostname: 'nas-a', cluster_address: 'mesh.example:9443', node_id: ids.a, resources: { logical_cpus: 8 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [
    { peer: { node_id: ids.b, fingerprint: 'b'.repeat(64) }, reachable: false, node: { hostname: 'nas-b', resources: {}, workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'web', state: 'stopped' }, { kind: 'docker', name: 'cache', state: 'running' }] } } },
    { peer: { node_id: ids.c, fingerprint: 'c'.repeat(64) }, reachable: true, node: { hostname: 'nas-c', status: 'ok', resources: {}, workloads: { status: 'ok', items: [] } } },
  ],
  workloads: { status: 'ok', items: [{ kind: 'docker', name: 'frontend', state: 'running', compose: 'project' }] },
  discovered: { cluster_address: 'mesh.example:9443', choices: [], discovery: { state: 'on', peers_seen: 2 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true },
};
const asked = [];          // every `metrics` query, as its argument list
let cluster;               // builds the next metrics answer from the request
let failing = '';
let hold = null;           // a promise the metrics answer waits for
let flying = 0, most = 0;
globalThis.fetch = async (path, opts) => {
  assert.equal(path, '/api/v1/mos/plugins/query');
  assert.equal(JSON.parse(opts.headers.Authorization ? '1' : '0'), 1);
  const { command, args } = JSON.parse(opts.body);
  assert.equal(command, 'nodecontrol-ctl');
  let result = replies[args[0]];
  if (args[0] === 'control') result = args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] };
  if (args[0] === 'metrics') {
    asked.push(args);
    flying++; most = Math.max(most, flying);
    if (hold) await hold;
    flying--;
    if (failing) return { ok: true, json: async () => ({ success: false, output: failing }) };
    const res = args[args.indexOf('--res') + 1];
    result = cluster(res, args.includes('--since') ? args[args.indexOf('--since') + 1] : '');
  }
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
};
// The first answer is complete; later ones are deltas with one new point.
let polls = 0;
cluster = (res, since) => {
  polls++;
  const full = !since;
  const history = () => full ? series(res, 1, res === 'coarse' ? 30 : 60) : series(res, 60 + polls, 1, { full: false, end: T0 + 10 * polls });
  return answer([{ ...local(), series: history() }, { ...offline(), series: full ? series(res, 1, 20, { end: T0 - 1200 }) : series(res, 21, 0, { full: false }) }, legacy()], res, `${res}-cursor-${polls}`);
};

const tab = (root, label) => find(root, node => node.role === 'tab' && text(node).trim() === label);
const selected = root => text(find(root, node => node.role === 'tab' && node['aria-selected'] === true));
const labelled = (root, label) => find(root, node => node['aria-label'] === label);
const paths = root => findAll(root, node => node.type === 'path' && node.d);

const { app, root } = mount(Page, { messages });
try {
  await settle();
  const page = () => text(root);

  // Opens on the Cluster view once this server has its identity.
  assert.equal(selected(root).trim(), 'Cluster');
  assert.deepEqual(asked[0], ['metrics', 'cluster', '--res', 'fine'], 'the first request asks for everything');
  for (const shown of ['Servers online 2 of 3', 'CPU threads 12', 'Memory 6 GiB of 24 GiB', 'Pool space', 'Network in / out 1 MB/s / 250 kB/s',
    'nas-a this server Online', 'nas-b Offline · last seen 20 min ago', 'nas-c Update needed', 'Update MOS NodeControl on this server for full metrics.',
    'Load 1 · 5 · 15 min 0.52 · 0.40 · 0.30', 'CPU temperature 45 °C', 'Uptime 3 d 2 h', 'MOS · plugin 0.6.3-stable · 0.9.12', 'History is kept in memory', 'CPU history · all servers']) {
    assert.ok(page().includes(shown), 'missing on the Cluster view: ' + shown);
  }
  assert.ok(page().includes('Cluster CPU 38 %'), 'cluster CPU counts servers that report it');
  assert.match(page(), /nas-a this server Online.*Workloads 1 /, 'this server lists its one workload');
  assert.match(page(), /nas-b Offline.*Workloads 2 /);
  assert.ok(!page().includes('Servers on this network') && !page().includes('Moves on'), 'Manage content stays in Manage');
  assert.ok(!page().includes('Cluster resources'), 'the old resource tree is gone');
  assert.ok(!page().includes('Only this server so far'));
  // One line per server with history in the combined chart, plus a sparkline per card.
  assert.equal(paths(root).length, 2 + 2, 'two servers have history: two chart lines and two sparklines');
  const colours = paths(root).map(p => p.stroke);
  assert.notEqual(colours[0], colours[1], 'each server has its own colour');
  assert.ok(colours.slice(2).includes(colours[0]), 'the card uses the same colour as the chart');
  // Hovering shows each server by name with its value at that time.
  const plot = find(root, node => node.onMousemove && node.role === 'img');
  plot.onMousemove({ currentTarget: { getBoundingClientRect: () => ({ left: 0, width: 600 }) }, clientX: 598 });
  await settle();
  assert.match(page(), /nas-a · 7\d %/, 'the tooltip names the server and gives the value');
  plot.onMouseleave(); await settle();
  // The metric switch redraws the chart.
  await click(root, 'Memory'); await settle();
  assert.ok(page().includes('Memory history · all servers'));
  await click(root, 'Network'); await settle();
  assert.ok(page().includes('Network history · all servers'));
  await click(root, 'CPU'); await settle();

  // Polling: every 5 seconds, a delta each time, never the Manage queries.
  assert.deepEqual(pending().map(t => t.ms), [5000]);
  assert.equal(await fire(), 5000);
  assert.deepEqual(asked.at(-1), ['metrics', 'cluster', '--res', 'fine', '--since', 'fine-cursor-1'], 'later requests send the cursor back');
  assert.equal(pending().length, 1);

  // 24 hours asks for the coarse ring at once, then keeps the live figures current.
  const before = asked.length;
  await click(root, '24 hours'); await settle();
  assert.deepEqual(asked.slice(before).map(a => a[3]), ['coarse', 'fine'], 'choosing 24 hours requests the coarse history');
  assert.deepEqual(asked[before], ['metrics', 'cluster', '--res', 'coarse']);
  assert.equal(stored.get('nodecontrol.range'), '24h');
  await fire();
  assert.equal(asked.at(-1)[3], 'fine', 'the minute ring is not asked again within the minute');
  assert.equal(asked.filter(a => a[3] === 'coarse').length, 1);
  await click(root, '1 hour'); await settle();

  // A hidden page asks nothing; shown again, it catches up at once with a delta.
  await show(false);
  assert.equal(pending().length, 0, 'the waiting poll is cancelled when the page is hidden');
  const quiet = asked.length;
  await refresh(); await settle();
  assert.equal(asked.length, quiet);
  await show(true);
  assert.equal(asked.length, quiet + 1, 'one request when the page is shown again');
  assert.ok(asked.at(-1).includes('--since'), 'and it is a delta');
  assert.equal(pending().length, 1);

  // Never two requests at once, however the page is poked.
  let release;
  hold = new Promise(resolve => { release = resolve; });
  const slow = fire();
  await settle();
  await show(false); await show(true); await click(root, '24 hours'); await click(root, '1 hour');
  assert.deepEqual([flying, most], [1, 1], 'one request in flight');
  hold = null; release(); await slow; await settle();
  assert.equal(most, 1);

  // Clicking a card opens the Node view for that server.
  await labelled(root, 'Open nas-b').onClick(); await settle();
  assert.equal(selected(root).trim(), 'Server');
  assert.deepEqual([stored.get('nodecontrol.view'), stored.get('nodecontrol.node')], ['node', ids.b]);
  for (const shown of ['nas-b is not answering. Showing what it last reported', 'System', 'Kernel 6.12.0-example', 'Architecture amd64', 'Processor', 'Model Example CPU 9000',
    'Cores / threads 4 / 8', 'Taken by the host (steal) 7.5 %', 'Temperature 45 °C', 'Load history', 'Memory', 'Used 4 GiB of 16 GiB · 25 %', 'Cache and buffers 2 GiB', 'Swap none', 'Network',
    'Primary interface in / out 1 MB/s / 250 kB/s', 'All physical ports in / out 1.1 MB/s / 260 kB/s', 'Disks', 'sda Hard disk 4 TB Example HDD', 'nvme0n1 NVMe 500 GB Example NVMe',
    'Pools', 'tank · 750 GiB of 1,000 GiB', 'media · 500 GiB of 1.95 TiB', 'Workloads', 'LXC container web stopped', 'Docker container cache running', 'Server ID bbbbbbbb', 'History is kept in memory: since']) {
    assert.ok(page().includes(shown), 'missing on the Node view: ' + shown);
  }
  assert.equal(findAll(root, node => node.class === 'nc-core').length, 8, 'one bar per thread');
  assert.ok(find(root, node => typeof node.class === 'string' && node.class.includes('stale')), 'an offline server is shown greyed');
  assert.equal(clicks(root, 'Start').length + clicks(root, 'Stop').length, 0, 'workloads are read-only here');
  // The picker switches server; an old version says what it can and cannot show.
  await find(root, node => node.onClick && text(node).trim().startsWith('nas-c')).onClick(); await settle();
  for (const shown of ['Update MOS NodeControl on this server for full metrics. It runs 0.9.10', 'Used 2 GiB of 8 GiB · 25 %', 'tank · 100 GiB of 500 GiB', 'Not reported by this version.', 'No workloads reported.']) {
    assert.ok(page().includes(shown), 'missing for the old server: ' + shown);
  }
  await find(root, node => node.onClick && text(node).trim().startsWith('nas-a')).onClick(); await settle();
  assert.ok(page().includes('Docker container frontend running') && page().includes('Last seen now'));
  // The 24-hour range adds the peak line and asks for the coarse ring when it is due.
  const lines = paths(root).length;
  await click(root, '24 hours'); await settle();
  assert.ok(page().includes('CPU peak in each minute'));
  assert.ok(paths(root).length >= lines);
  await click(root, '1 hour'); await settle();

  // Three failures in a row: the page says so and slows to 30 seconds.
  failing = 'agent answered 503';
  await fire(); await fire();
  assert.equal(pending()[0].ms, 5000);
  await fire();
  assert.equal(pending()[0].ms, 30000, 'back off after three failures');
  assert.ok(page().includes('Metrics are not updating: agent answered 503'));
  assert.ok(page().includes('Model Example CPU 9000'), 'the last data stays on screen');
  failing = '';
  assert.equal(await fire(), 30000);
  assert.equal(pending()[0].ms, 5000);
  assert.ok(!page().includes('Metrics are not updating'));

  // Manage holds everything the page had before, and stops the metrics polling.
  const metricsBefore = asked.length;
  await tab(root, 'Manage').onClick(); await settle();
  assert.equal(selected(root).trim(), 'Manage');
  for (const shown of ['Servers on this network', 'This server’s cluster address · mesh.example:9443', 'Linked servers', 'Moves on', 'Download cluster report (JSON)', 'Lock pairing']) {
    assert.ok(page().includes(shown), 'missing in Manage: ' + shown);
  }
  assert.ok(!page().includes('Servers online'));
  assert.equal(pending().length, 0, 'no metrics polling in Manage');
  await refresh(); await settle();
  assert.equal(asked.length, metricsBefore);
  // Back to Cluster: polling resumes with a delta.
  await tab(root, 'Cluster').onClick(); await settle();
  assert.equal(asked.length, metricsBefore + 1);
  assert.ok(asked.at(-1).includes('--since'));
  assert.ok(page().includes('Servers online 2 of 3'));
} finally { app.unmount(); }
assert.equal(pending().length, 0, 'leaving the page stops the polling');
assert.equal(doc.listeners.length, 0, 'and removes its listeners');

// Before any pairing: this server alone, with a pointer to Manage.
stored.clear(); waiting = []; asked.length = 0;
replies.peers = [];
cluster = res => answer([{ ...local(), series: series(res, 1, 6) }], res);
let second = mount(Page, { messages });
try {
  await settle();
  assert.ok(text(second.root).includes('Servers online 1 of 1'));
  assert.ok(text(second.root).includes('Only this server so far. To add your other MOS servers, choose Pair servers .'));
  await find(second.root, node => node.onClick && node.class === 'nc-link').onClick(); await settle();
  assert.ok(text(second.root).includes('Servers on this network'));
} finally { second.app.unmount(); }

// Setup unfinished: the page opens on Manage, where setup happens, whatever was saved.
stored.clear(); stored.set('nodecontrol.view', 'cluster'); waiting = []; asked.length = 0;
replies.status = { status: 'starting', needs_pool_setup: true, resources: { logical_cpus: 8 }, pool: { state: 'unconfigured' } };
second = mount(Page, { messages });
try {
  await settle();
  assert.ok(text(second.root).includes('Choose storage'), 'setup is offered');
  assert.equal(asked.length, 0, 'no dashboard polling while setup is unfinished');
  // The views stay reachable: this server's own figures work before setup.
  cluster = res => ({ ...answer([{ ...local(), node_id: '', series: series(res, 1, 6) }], res), ready: false });
  await find(second.root, node => node.role === 'tab' && text(node).trim() === 'Cluster').onClick(); await settle();
  assert.ok(text(second.root).includes('Servers online 1 of 1'));
  assert.ok(!text(second.root).includes('Only this server so far'), 'no pairing hint before setup is done');
} finally { second.app.unmount(); }

// A stopped agent shows its status, as before.
stored.clear(); waiting = [];
replies.status = { status: 'stopped' };
second = mount(Page, { messages });
try {
  await settle();
  assert.ok(text(second.root).includes('Agent not running'));
} finally { second.app.unmount(); }

// Stopped because MOS is newer than this plugin supports: the page says so,
// names the supported versions and that nothing is lost.
stored.clear(); waiting = [];
replies.status = { status: 'stopped', plugin_version: '0.9.14', mos_version: '0.7.0-stable', mos_compatible: false, mos_supported: ['0.6.3-stable', '0.6.4-stable'] };
second = mount(Page, { messages });
try {
  await settle();
  const shown = text(second.root).replace(/\s+/g, ' ');
  for (const part of ["This MOS version (0.7.0-stable) isn't supported by MOS NodeControl 0.9.14 yet.", 'Supported: 0.6.3-stable, 0.6.4-stable.',
    'Your server identity and links are kept; update the plugin when a release adds 0.7.0-stable.', 'Agent not running']) {
    assert.ok(shown.includes(part), 'unsupported MOS: ' + part + ' in: ' + shown.slice(0, 400));
  }
} finally { second.app.unmount(); }
// Stopped on a supported MOS: no such message.
stored.clear(); waiting = [];
replies.status = { status: 'stopped', plugin_version: '0.9.14', mos_version: '0.6.4-stable', mos_compatible: true, mos_supported: ['0.6.3-stable', '0.6.4-stable'] };
second = mount(Page, { messages });
try {
  await settle();
  assert.ok(!text(second.root).includes("isn't supported"));
} finally { second.app.unmount(); }
console.log('PASS Cluster, Node and Manage views, card to Node view, offline and update-needed states, 1 h / 24 h, polling pause, backoff and single flight');
