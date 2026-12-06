// Pool figures (D-038): the percentage leaves out the space a filesystem
// keeps back for root, as `df` and MOS count it; servers that do not send
// the reserve read as before; and a server that has only just started says
// "not read yet" instead of silently missing from the cluster total.
import assert from 'node:assert/strict';
import { POOL_HINT, facts, poolFacts, summary } from '../src/metrics.js';
import { T0 } from './fixtures.mjs';
import { find, findAll, load, mount, text } from './host.mjs';

const { component: ClusterView } = await load('ClusterView.vue');
const { component: NodeView } = await load('NodeView.vue');

const GiB = 2 ** 30;
const near = (a, b) => assert.ok(Math.abs(a - b) < 1e-9, `${a} is not ${b}`);

// --- one pool ---
// The case from the test servers: 2 % in use, 5 % reserved. It used to read 7 %.
let p = poolFacts({ name: 'tank', total_bytes: 1000 * GiB, available_bytes: 930 * GiB, reserved_bytes: 50 * GiB });
assert.deepEqual([p.used, p.usable, p.reserved], [20 * GiB, 950 * GiB, 50 * GiB]);
near(p.pct, 100 * 20 / 950);
// Empty is 0 %, full for everyone but root is 100 %.
near(poolFacts({ total_bytes: 1000, available_bytes: 950, reserved_bytes: 50 }).pct, 0);
near(poolFacts({ total_bytes: 1000, available_bytes: 0, reserved_bytes: 50 }).pct, 100);
// A server up to 0.9.15 sends no reserve: the figure it always had.
p = poolFacts({ total_bytes: 1000, available_bytes: 250 });
assert.deepEqual([p.used, p.reserved, p.pct], [750, 0, 75]);
// Senseless figures never give a negative or a figure over 100.
p = poolFacts({ total_bytes: 100, available_bytes: 60, reserved_bytes: 60 });
assert.deepEqual([p.used, p.reserved, p.pct], [0, 40, 0]);
assert.equal(poolFacts({ total_bytes: 100, available_bytes: 0, reserved_bytes: 100 }).pct, 100);
assert.equal(poolFacts({ total_bytes: 0, available_bytes: 0 }).pct, null);
assert.equal(poolFacts(undefined).pct, null);
assert.equal(poolFacts({ total_bytes: 100, available_bytes: 50, reserved_bytes: -5 }).reserved, 0);

// --- one server, several pools ---
const node = (pools, more = {}) => ({ id: 'n', reachable: true, hostname: 'nas-a', current: { cpu: 10, load: [0, 0, 0], memory_total_bytes: 8 * GiB, memory_used_bytes: 2 * GiB, pools, ...more }, static: { threads: 4 } });
let f = facts(node([{ name: 'tank', total_bytes: 1000 * GiB, available_bytes: 930 * GiB, reserved_bytes: 50 * GiB }, { name: 'fast', total_bytes: 500 * GiB, available_bytes: 400 * GiB }]));
assert.deepEqual([f.poolTotal, f.poolUsed, f.poolUsable, f.poolsPending], [1500 * GiB, 120 * GiB, 1450 * GiB, false]);
near(f.poolPct, 100 * 120 / 1450);
// Without a reserve the figures are the ones every earlier release and test had: used = size - available.
f = facts(node([{ name: 'tank', total_bytes: 1000 * GiB, available_bytes: 250 * GiB }, { name: 'media', total_bytes: 2000 * GiB, available_bytes: 1500 * GiB }]));
assert.deepEqual([f.poolUsed, f.poolTotal], [1250 * GiB, 3000 * GiB]);
near(f.poolPct, 100 * 1250 / 3000);
// An older server's single pool (the short answer) reads as before too.
f = facts({ id: 'old', reachable: true, legacy: true, resources: { logical_cpus: 4 }, pool: { name: 'tank', total_bytes: 500 * GiB, available_bytes: 400 * GiB } });
assert.deepEqual([f.poolUsed, f.poolPct, f.poolsPending], [100 * GiB, 20, false]);

// --- not read yet ---
f = facts(node([], { pools_pending: true }));
assert.deepEqual([f.poolsPending, f.poolPct, f.poolTotal], [true, null, 0]);
assert.equal(facts(node([])).poolsPending, false, 'no pools and no flag: the server has none');
assert.equal(facts(node([], { pools_pending: 'yes' })).poolsPending, false, 'only a real true counts');
const ready = node([{ name: 'tank', total_bytes: 1000 * GiB, available_bytes: 500 * GiB }]);
const starting = { ...node([], { pools_pending: true }), id: 'm', hostname: 'nas-b' };
const away = { ...node([], { pools_pending: true }), id: 'o', hostname: 'nas-c', reachable: false };
let s = summary([ready, starting, away]);
assert.deepEqual([s.poolTotal, s.poolUsed, s.poolsPending], [1000 * GiB, 500 * GiB, 1], 'an offline server is not counted as waiting');
assert.equal(summary([ready]).poolsPending, 0);

// --- the Cluster view says it ---
const cluster = nodes => mount(ClusterView, { props: { nodes, range: '1h', workloads: {}, end: T0, ready: true } });
let view = cluster([ready, starting]);
let stat = findAll(view.root, n => n.class === 'nc-stat').find(n => text(n).includes('Pool space'));
assert.match(text(stat), /500 GiB of 1,000 GiB/);
assert.match(text(stat), /without 1 server not read yet/);
let card = findAll(view.root, n => n['aria-label'] === 'Open nas-b')[0];
assert.match(text(card), /Pools\s*not read yet/);
assert.ok(find(view.root, n => n.title === POOL_HINT), 'the Pools row explains its percentage');
view.app.unmount();
view = cluster([ready, { ...starting, id: 'q' }, { ...starting, id: 'r', hostname: 'nas-d' }]);
assert.match(text(view.root), /without 2 servers not read yet/);
view.app.unmount();
view = cluster([ready]);
assert.doesNotMatch(text(view.root), /not read yet/);
view.app.unmount();

// --- the Node view ---
const nodeView = n => mount(NodeView, { props: { nodes: [n], selected: n.id, range: '1h', end: T0 } });
view = nodeView(node([{ name: 'tank', total_bytes: 1000 * GiB, available_bytes: 930 * GiB, reserved_bytes: 50 * GiB }]));
assert.match(text(view.root), /tank · 20 GiB of 1,000 GiB · 2\.1 % used · 50 GiB reserved/);
assert.ok(text(view.root).includes(POOL_HINT));
assert.doesNotMatch(text(view.root), /not read yet|No pools reported/);
view.app.unmount();
view = nodeView(node([{ name: 'fast', total_bytes: 1000 * GiB, available_bytes: 250 * GiB }]));
assert.match(text(view.root), /fast · 750 GiB of 1,000 GiB · 75 % used/);
assert.doesNotMatch(text(view.root), /reserved/);
view.app.unmount();
view = nodeView(starting);
assert.match(text(view.root), /Pools not read yet: MOS NodeControl on this server started a moment ago/);
assert.doesNotMatch(text(view.root), /No pools reported/);
view.app.unmount();
view = nodeView(node([{ name: 'tank', total_bytes: 1000 * GiB, available_bytes: 500 * GiB }], { pools_pending: true }));
assert.match(text(view.root), /Not every pool is read yet/);
view.app.unmount();
view = nodeView(node([]));
assert.match(text(view.root), /No pools reported/);
view.app.unmount();

console.log('PASS pools: percentage without the filesystem reserve, older servers unchanged, not-read-yet state on the card, the cluster total and the Node view');
