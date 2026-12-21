// The dashboard's shared logic: merging history deltas, cursors, the
// summary, formatting and the polite poller.
import assert from 'node:assert/strict';
import { LIMITS, PALETTE, bytes, column, createPoller, createStore, duration, facts, merge, name, pct, rate, state, summary, METRICS } from '../src/metrics.js';
import { answer, legacy, local, node, offline, series, T0 } from './fixtures.mjs';
import { fakeTimers } from './host.mjs';

// merge: a full answer replaces, a delta appends, a gap is refused, the ring is trimmed.
const held = { first: 0, t: [], cols: {} };
assert.equal(merge(held, series('fine', 1, 5), 360), true);
assert.deepEqual([held.first, held.t.length, held.cols.cpu.length], [1, 5, 5]);
assert.equal(merge(held, series('fine', 6, 2, { full: false, end: T0 + 20 }), 360), true);
assert.deepEqual([held.first, held.t.length, held.t.at(-1)], [1, 7, T0 + 20]);
assert.equal(merge(held, series('fine', 9, 1, { full: false }), 360), false, 'a delta that skips a point is refused');
assert.equal(held.t.length, 7);
assert.equal(merge(held, series('fine', 8, 400, { full: false }), 360), true);
assert.deepEqual([held.first, held.t.length, held.cols.temp.length], [48, 360, 360], 'only the newest 360 points are kept');
assert.equal(merge(held, series('fine', 1, 3), 360), true);
assert.deepEqual([held.first, held.t.length], [1, 3], 'a full answer (the server restarted) replaces everything');
assert.equal(LIMITS.coarse, 1440);

// A delta with nothing new is harmless, whether the server sends an empty
// list or (0.9.12 agents, for a paired server with no new point) null.
for (const t of [[], null, undefined]) {
  const kept = { first: 0, t: [], cols: {} };
  merge(kept, series('fine', 1, 4), 360);
  assert.equal(merge(kept, { res: 'fine', step: 10, first_seq: 5, full: false, t, cols: { cpu: t } }, 360), true, `empty delta with t = ${t}`);
  assert.deepEqual([kept.first, kept.t.length, kept.cols.cpu.length, kept.cols.temp.length], [1, 4, 4, 4]);
  assert.equal(merge(kept, series('fine', 5, 1, { full: false }), 360), true, 'and the next real delta still continues it');
  assert.deepEqual([kept.t.length, kept.cols.cpu.length], [5, 5]);
}
// A full answer with null lists (a server that has no history yet) empties the held series.
const emptied = { first: 0, t: [], cols: {} };
merge(emptied, series('fine', 1, 4), 360);
assert.equal(merge(emptied, { res: 'fine', step: 10, first_seq: 0, full: true, t: null, cols: { cpu: null } }, 360), true);
assert.deepEqual([emptied.t.length, emptied.cols.cpu.length], [0, 0]);
// The store survives the same answer for a paired server.
const quiet = createStore();
quiet.apply(answer([local(), node('n2', 'nas-b', { series: series('fine', 1, 3) })]));
quiet.apply(answer([local(), node('n2', 'nas-b', { series: { res: 'fine', step: 10, first_seq: 4, full: false, t: null, cols: {} } })]));
assert.equal(quiet.nodes.get('n2').fine.t.length, 3);
quiet.apply(answer([local(), node('n2', 'nas-b', { restricted: true, series: series('fine', 1, 3) })]));
const privatePeer = quiet.nodes.get('n2');
assert.equal(state(privatePeer), 'restricted');
assert.equal(privatePeer.fine.t.length, 0);
assert.equal(privatePeer.current, null);
assert.equal(privatePeer.static, null);
assert.equal(privatePeer.resources, null);
assert.equal(privatePeer.pool, null);
quiet.apply(answer([local(), node('n2', 'nas-b', { series: series('fine', 1, 3) })]));
assert.equal(state(quiet.nodes.get('n2')), 'online');
assert.equal(quiet.nodes.get('n2').fine.t.length, 3);

// The store keeps cursors per ring, and drops one when a delta does not fit.
const store = createStore();
let nodes = store.apply(answer([{ ...offline(), series: series('fine', 1, 3) }, { ...local(), series: series('fine', 1, 3) }, legacy()]));
assert.deepEqual(nodes.map(name), ['nas-a', 'nas-b', 'nas-c'], 'this server first, then by name');
assert.deepEqual(nodes.map(state), ['online', 'offline', 'update']);
assert.equal(store.cursors.fine, 'cursor-1');
assert.equal(store.cursors.coarse, '');
const colours = nodes.map(n => n.color);
assert.equal(new Set(colours).size, 3);
assert.ok(colours.every(c => PALETTE.includes(c)));
nodes = store.apply(answer([{ ...local(), series: series('fine', 4, 1, { full: false, end: T0 + 10 }) }, legacy(), offline()], 'fine', 'cursor-2'));
assert.equal(nodes[0].fine.t.length, 4);
assert.equal(nodes[1].fine.t.length, 3, 'an offline server keeps the history it had');
assert.deepEqual(nodes.map(n => n.color), colours, 'a server keeps its colour');
assert.equal(store.cursors.fine, 'cursor-2');
store.apply(answer([{ ...local(), series: series('fine', 9, 1, { full: false }) }], 'fine', 'cursor-3'));
assert.equal(store.cursors.fine, '', 'after a gap the next request asks for everything');
assert.equal(store.nodes.size, 1, 'servers that left the answer are removed');
store.apply(answer([{ ...local(), series: series('coarse', 1, 2) }], 'coarse', 'cursor-c'), 'coarse');
assert.equal(store.cursors.coarse, 'cursor-c');
assert.equal(store.list()[0].coarse.cols.cpu_max.length, 2);
// A server without an identity yet is "local"; it keeps its history once it has one.
const early = createStore();
early.apply({ ready: false, nodes: [{ ...local(), node_id: '', series: series('fine', 1, 2) }] });
assert.equal(early.ready, false);
assert.equal(early.list()[0].id, 'local');
early.apply(answer([{ ...local(), series: series('fine', 3, 1, { full: false }) }]));
assert.deepEqual([early.nodes.size, early.list()[0].fine.t.length, early.list()[0].id], [1, 3, local().node_id]);

// Summary: offline servers are left out; CPU is weighted by thread count.
const big = node('dddddddd-0000-4000-8000-000000000004', 'nas-d');
big.static.threads = 24; big.current.cpu = 80;
const s = summary(createStore().apply(answer([local(), big, offline(), legacy()])));
assert.deepEqual([s.total, s.online, s.threads], [4, 3, 8 + 24 + 4]);
assert.ok(Math.abs(s.cpu - (37.5 * 8 + 80 * 24) / 32) < 1e-9, 'weighted by threads; a server without a CPU figure is not counted');
assert.equal(s.memTotal, (16 + 16 + 8) * 2 ** 30);
assert.equal(s.memUsed, (4 + 4 + 2) * 2 ** 30);
assert.equal(s.poolTotal, (3000 + 3000 + 500) * 2 ** 30);
assert.equal(s.rx, 2_000_000);
const old = facts(createStore().apply(answer([legacy()]))[0]);
assert.deepEqual([old.threads, old.cpu, old.memPct, old.load[0], old.pools.length], [4, null, 25, 1.5, 1]);

// Chart points skip unknown values; memory percent comes from MiB and the total.
const one = createStore().apply(answer([{ ...local(), series: series('fine', 1, 3) }]))[0];
assert.equal(column(one, 'fine', 'temp').length, 0);
assert.deepEqual(column(one, 'fine', 'cpu').map(p => p.v), [20, 21, 22]);
assert.equal(column(one, 'fine', METRICS.memory.pick)[0].v, 25);
assert.equal(column(one, 'fine', METRICS.network.pick)[0].v, 1_250_000);

// Units people can read.
assert.equal(pct(37.5), '38 %'); assert.equal(pct(3.14159), '3.1 %'); assert.equal(pct(null), '—');
assert.equal(bytes(16 * 2 ** 30), '16 GiB'); assert.equal(bytes(1.5 * 2 ** 30), '1.5 GiB'); assert.equal(bytes(300 * 2 ** 20), '300 MiB'); assert.equal(bytes(2048 * 2 ** 30), '2 TiB');
assert.equal(rate(1_250_000), '1.25 MB/s'); assert.equal(rate(25_000_000), '25 MB/s'); assert.equal(rate(4200), '4 kB/s'); assert.equal(rate(12), '12 B/s');
assert.equal(duration(86400 * 3 + 7200), '3 d 2 h'); assert.equal(duration(3700), '1 h 1 min'); assert.equal(duration(42), '42 s');

// The poller: one request at a time, a pause while hidden, slower after failures.
const clock = fakeTimers();
const doc = { visibilityState: 'visible', listeners: [], addEventListener(type, fn) { this.listeners.push(fn); }, removeEventListener(type, fn) { this.listeners = this.listeners.filter(l => l !== fn); } };
let runs = 0, flying = 0, most = 0, fail = false, release;
const poller = createPoller(async () => {
  runs++; flying++; most = Math.max(most, flying);
  if (release !== undefined) await new Promise(resolve => { release = resolve; });
  flying--;
  if (fail) throw new Error('no answer');
}, { doc, ...clock });
const turn = () => new Promise(resolve => setImmediate(resolve));
poller.start(); await turn();
assert.equal(runs, 1, 'the first request goes out at once');
assert.deepEqual(clock.pending().map(t => t.ms), [5000]);
assert.equal(await clock.run(), 5000);
assert.equal(runs, 2);
// Hidden: the waiting timer is cancelled and nothing is asked.
doc.visibilityState = 'hidden'; doc.listeners.forEach(fn => fn());
assert.equal(clock.pending().length, 0);
poller.now(); await turn();
assert.equal(runs, 2, 'nothing is asked while the page is hidden');
// Shown again: one request at once, then the usual pace.
doc.visibilityState = 'visible'; doc.listeners.forEach(fn => fn()); await turn();
assert.equal(runs, 3);
assert.deepEqual(clock.pending().map(t => t.ms), [5000]);
// A slow answer: asking again meanwhile never starts a second request.
release = null;
const slowRun = clock.run(); await turn();
poller.now(); poller.now(); doc.listeners.forEach(fn => fn()); await turn();
assert.deepEqual([runs, flying, most], [4, 1, 1]);
const finish = release; release = undefined; finish(); await slowRun; await turn();
assert.equal(runs, 5, 'the request asked for meanwhile runs afterwards, once');
assert.equal(most, 1, 'never more than one request in flight');
// Three failures in a row slow the pace to 30 seconds; one success restores it.
fail = true;
assert.equal(await clock.run(), 5000); assert.equal(await clock.run(), 5000);
assert.equal(clock.pending()[0].ms, 5000);
await clock.run();
assert.equal(clock.pending()[0].ms, 30000);
assert.equal(poller.failures, 3);
fail = false;
assert.equal(await clock.run(), 30000);
assert.equal(clock.pending()[0].ms, 5000);
poller.stop();
assert.deepEqual([clock.pending().length, doc.listeners.length], [0, 0], 'stopping cancels the timer and the listener');
const before = runs;
poller.now(); await turn();
assert.equal(runs, before);
console.log('PASS history merge and cursors, colours, summary, units, and polling: single flight, hidden pause, backoff');
