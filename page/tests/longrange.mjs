// The 7-day and 90-day chart ranges: which ranges are offered, how the page
// polls for them, how charts draw them, and the wording about history.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { answer, legacy, local, offline, series, T0 } from './fixtures.mjs';
import { click, find, findAll, load, mount, settle, text } from './host.mjs';
import { LIMITS, RANGES, createStore, dateTime, merge, offeredRanges, shownRange } from '../src/metrics.js';

const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;

// Servers as the store holds them: `history` says which long rings each offers.
const withHistory = (row, history) => history ? { ...row, history } : row;
const nodesOf = (rows, res = 'fine') => createStore().apply(answer(rows, res), res);
const both = ['5m', '1h'];

// Ranges and limits.
assert.deepEqual([LIMITS['5m'], LIMITS['1h']], [2016, 2160]);
assert.deepEqual([RANGES['7d'].res, RANGES['7d'].seconds, RANGES['7d'].label], ['5m', 604800, '7 days']);
assert.deepEqual([RANGES['90d'].res, RANGES['90d'].seconds, RANGES['90d'].label], ['1h', 7776000, '90 days']);

// The offered-range helper: none, one node, mixed, absent field.
assert.deepEqual(offeredRanges([]), ['1h', '24h'], 'no server: the two short ranges');
assert.deepEqual(offeredRanges(nodesOf([local(), offline()])), ['1h', '24h'], 'old servers (no history field) offer only the short ranges');
assert.deepEqual(offeredRanges(nodesOf([withHistory(local(), both)])), ['1h', '24h', '7d', '90d'], 'one new server offers all four');
assert.deepEqual(offeredRanges(nodesOf([local(), withHistory(offline(), ['5m'])])), ['1h', '24h', '7d'], 'one server with only the 5-minute ring: 7 days but not 90');
assert.deepEqual(nodesOf([local()])[0].history, [], 'an absent field is an empty list');
assert.deepEqual(nodesOf([withHistory(local(), both)])[0].history, both);
assert.equal(shownRange('7d', nodesOf([local()])), '24h', 'a remembered range nobody offers falls back to 24 hours');
assert.equal(shownRange('7d', nodesOf([withHistory(local(), both)])), '7d');
assert.equal(shownRange('1h', nodesOf([local()])), '1h');

// The store keeps long answers in their own ring and cursor.
const long = (res, first, count, opts = {}) => {
  const step = res === '5m' ? 300 : 3600;
  const s = series('coarse', first, count, { step, ...opts });
  return { ...s, res, step };
};
const store = createStore();
store.apply(answer([withHistory({ ...local(), series: long('5m', 1, 3) }, both)], '5m', 'c5'), '5m');
assert.equal(store.cursors['5m'], 'c5');
assert.equal(store.list()[0]['5m'].t.length, 3);
assert.equal(store.list()[0]['1h'].t.length, 0);
store.reset();
assert.deepEqual(store.cursors, { fine: '', coarse: '', '5m': '', '1h': '' });

// merge keeps up to 2016 / 2160 points.
for (const [res, limit] of [['5m', 2016], ['1h', 2160]]) {
  const held = { first: 0, t: [], cols: {} };
  assert.equal(merge(held, long(res, 1, limit + 40), LIMITS[res]), true);
  assert.deepEqual([held.t.length, held.first], [limit, 41], res + ' keeps the newest ' + limit);
  assert.equal(merge(held, long(res, limit + 41, 5, { full: false }), LIMITS[res]), true);
  assert.deepEqual([held.t.length, held.first], [limit, 46]);
}

// Gap and peak choices per range.
assert.deepEqual(Object.values(RANGES).map(r => r.gap), [35, 150, 750, 9000]);
assert.deepEqual(Object.values(RANGES).map(r => r.peak), ['', 'CPU peak in each minute', 'CPU peak in each 5 minutes', 'CPU peak in each hour']);
assert.equal(RANGES['7d'].empty, 'The 7-day history fills in one point every 5 minutes.');
assert.equal(RANGES['90d'].empty, 'The 90-day history fills in one point an hour.');

// The chart: axis labels carry dates for long windows, the clock for short ones.
const { component: Chart } = await load('LineChart.vue');
const chartOf = (seconds, points, gap = 35) => {
  const { app, root } = mount(Chart, { props: { series: [{ name: 'CPU', color: '#000', points }], seconds, end: T0, gap, format: v => v + '%' } });
  return { app, root };
};
const axis = root => findAll(find(root, n => n.class === 'x-axis'), n => n.type === 'span').map(n => text(n).trim());
const day = seconds => new Date(seconds * 1000).toLocaleDateString([], { month: 'short', day: 'numeric' });
for (const [seconds, label] of [[604800, '7-day'], [7776000, '90-day']]) {
  const { app, root } = chartOf(seconds, [{ t: T0, v: 5 }]);
  const ticks = axis(root);
  assert.equal(ticks.length, 5);
  assert.ok(ticks[0].includes(day(T0 - seconds)) && ticks[4].includes(day(T0)), `${label} axis shows dates: ${ticks}`);
  if (seconds === 604800) assert.notEqual(ticks[0], ticks[4], 'the 7-day ends differ');
  else assert.ok(!/:\d\d/.test(ticks.join(' ')), '90-day labels have no clock time');
  // The tooltip shows date and time.
  const plot = find(root, n => n.role === 'img');
  plot.onMousemove({ currentTarget: { getBoundingClientRect: () => ({ left: 0, width: 100 }) }, clientX: 100 });
  await settle();
  const tip = text(find(root, n => n.class === 'tip' || (typeof n.class === 'string' && n.class.startsWith('tip'))));
  assert.ok(tip.includes(new Date(T0 * 1000).toLocaleString()), `${label} tooltip has date and time: ${tip}`);
  app.unmount();
}
for (const seconds of [3600, 86400]) {
  const { app, root } = chartOf(seconds, [{ t: T0, v: 5 }]);
  const time = s => new Date(s * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  assert.deepEqual(axis(root), [0, 0.25, 0.5, 0.75, 1].map(p => time(T0 - seconds + p * seconds)), 'short windows keep clock labels');
  app.unmount();
}
// A hole is drawn as a break only when it is longer than the gap.
const pathsOf = root => findAll(root, n => n.type === 'path' && n.d).map(n => n.d);
const holey = [{ t: T0 - 1200, v: 1 }, { t: T0 - 600, v: 2 }, { t: T0, v: 3 }];
for (const [gap, parts] of [[150, 3], [750, 1]]) {
  const { app, root } = chartOf(86400, holey, gap);
  assert.equal(pathsOf(root)[0].split('M').length - 1, parts, `gap ${gap}`);
  app.unmount();
}

// The views.
const view = async (file, props) => {
  const { component } = await load(file);
  return mount(component, { props: { end: T0, ...props }, messages });
};
const group = (root, label) => find(root, n => n['aria-label'] === label);
const buttons = root => findAll(group(root, 'Time range'), n => n.type === 'button').map(n => text(n).trim());
const longSeries = (res, count = 30) => ({ ...long(res, 1, count, { end: T0 }), cols: { ...long(res, 1, count).cols, cpu_max: long(res, 1, count).cols.cpu } });

for (const file of ['ClusterView.vue', 'NodeView.vue']) {
  let v = await view(file, { nodes: nodesOf([local(), offline()]), range: '1h' });
  assert.deepEqual(buttons(v.root), ['1 hour', '24 hours'], file + ': only old servers, two buttons');
  v.app.unmount();
  v = await view(file, { nodes: nodesOf([local(), withHistory(offline(), both)]), range: '1h' });
  assert.deepEqual(buttons(v.root), ['1 hour', '24 hours', '7 days', '90 days'], file + ': one new server, four buttons');
  v.app.unmount();
  v = await view(file, { nodes: nodesOf([local()]), range: '7d' });
  assert.equal(text(find(v.root, n => n['aria-pressed'] === true && text(n).trim() === '24 hours') || { text: '', children: [] }).trim(), '24 hours', file + ': the view shows 24 hours when 7 days is not offered');
  v.app.unmount();
}

// Cluster: the note names servers without the shown long range; the chart joins 10-minute points on 7 days.
{
  const nodes = nodesOf([{ ...withHistory(local(), both), series: longSeries('5m') }, { ...offline(), series: longSeries('5m') }, legacy()], '5m');
  let v = await view('ClusterView.vue', { nodes, range: '7d' });
  assert.ok(text(v.root).includes('No 7-day history from: nas-b, nas-c (update MOS NodeControl on that server).'), text(v.root));
  v.app.unmount();
  v = await view('ClusterView.vue', { nodes, range: '90d' });
  assert.ok(text(v.root).includes('No 90-day history from: nas-b, nas-c (update'));
  v.app.unmount();
  v = await view('ClusterView.vue', { nodes, range: '24h' });
  assert.ok(!text(v.root).includes('history from:'), 'no note on the short ranges');
  v.app.unmount();
  const all = nodesOf([withHistory(local(), both), withHistory({ ...offline(), reachable: true }, both)]);
  v = await view('ClusterView.vue', { nodes: all, range: '7d' });
  assert.ok(!text(v.root).includes('history from:'), 'nothing when every server offers it');
  assert.ok(text(v.root).includes('The 7-day history fills in one point every 5 minutes.'), 'empty chart text');
  v.app.unmount();
  // Points 600 s apart stay one line on 7 days (gap 750).
  const spaced = nodesOf([{ ...withHistory(local(), both), series: { ...long('5m', 1, 6, { end: T0 }), t: [0, 1, 2, 3, 4, 5].map(i => T0 - 3000 + i * 600) } }], '5m');
  v = await view('ClusterView.vue', { nodes: spaced, range: '7d' });
  assert.equal(pathsOf(v.root)[0].split('M').length - 1, 1, 'gap 750 joins points 10 minutes apart');
  v.app.unmount();
  v = await view('ClusterView.vue', { nodes: nodesOf([withHistory(local(), both)]), range: '90d' });
  assert.ok(text(v.root).includes('The 90-day history fills in one point an hour.'));
  v.app.unmount();
}

// Node view: the peak line is named for the range and absent for 1 hour.
{
  const nodes = nodesOf([withHistory(local(), both)]);
  const expected = { '1h': null, '24h': 'CPU peak in each minute', '7d': 'CPU peak in each 5 minutes', '90d': 'CPU peak in each hour' };
  for (const [range, label] of Object.entries(expected)) {
    const v = await view('NodeView.vue', { nodes, range, selected: nodes[0].id });
    assert.equal(text(v.root).includes('CPU peak'), !!label, range);
    if (label) assert.ok(text(v.root).includes(label), range + ' label');
    v.app.unmount();
  }
  const v = await view('NodeView.vue', { nodes: nodesOf([local(), withHistory(offline(), both)]), range: '7d', selected: local().node_id });
  assert.ok(text(v.root).includes('No 7-day history from this server'), 'the server itself is told when it does not offer the range');
  v.app.unmount();
}

// History wording: neutral for servers that keep it on the pool; the old
// memory-only claim remains only for servers that really are memory-only.
{
  const a = withHistory(local(), both), since = dateTime(a.history_since);
  let v = await view('NodeView.vue', { nodes: nodesOf([a]), selected: a.node_id });
  assert.ok(text(v.root).includes(`History on this server starts ${since}.`), text(v.root));
  assert.ok(!text(v.root).includes('kept in memory') && !text(v.root).includes('last started'));
  v.app.unmount();
  v = await view('ClusterView.vue', { nodes: nodesOf([a]) });
  assert.ok(text(v.root).includes(`nas-a since ${since}`));
  assert.ok(!text(v.root).includes('kept in memory') && !text(v.root).includes('starts when MOS NodeControl starts'));
  v.app.unmount();
  v = await view('ClusterView.vue', { nodes: nodesOf([local()]) });
  assert.ok(text(v.root).includes('History is kept in memory'), 'a 0.9.14 server really is memory-only');
  v.app.unmount();
}

// Polling, on the real page.
const token = 'fixture.token.value';
const stored = new Map();
globalThis.localStorage = { getItem: key => key === 'authToken' ? token : stored.get(key) ?? null, setItem: (key, value) => stored.set(key, value) };
globalThis.confirm = () => true;
globalThis.setInterval = () => 1;
globalThis.clearInterval = () => {};
const realTimeout = globalThis.setTimeout;
let waiting = [];
globalThis.setTimeout = (fn, ms) => { if (ms === 5000 || ms === 30000) { waiting.push({ fn, ms }); return waiting.length + 1000; } return realTimeout(fn, 0); };
globalThis.clearTimeout = id => { if (id > 1000) waiting[id - 1001] = null; };
const fire = async () => { const next = waiting.find(Boolean); assert.ok(next, 'no poll is scheduled'); waiting[waiting.indexOf(next)] = null; await next.fn(); await settle(); };
globalThis.document = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };
let now = 1_900_000_000_000;
Date.now = () => now;

const a = local(), b = offline();
const replies = {
  status: { status: 'ok', hostname: 'nas-a', node_id: a.node_id, resources: { logical_cpus: 8 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [], workloads: { status: 'ok', items: [] },
  discovered: { cluster_address: 'mesh.example:9443', choices: [], discovery: { state: 'on', peers_seen: 1 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true },
};
const asked = [];
let offers = both;
globalThis.fetch = async (path, opts) => {
  const { args } = JSON.parse(opts.body);
  let result = replies[args[0]];
  if (args[0] === 'control') result = args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] };
  if (args[0] === 'metrics') {
    asked.push(args);
    const res = args[args.indexOf('--res') + 1];
    const mk = row => ({ ...row, series: res === 'fine' || res === 'coarse' ? series(res, 1, 5) : long(res, 1, 5) });
    result = answer([mk(withHistory(a, offers)), mk(b)], res, `${res}-cursor`);
  }
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
};
const { component: Page } = await load('Plugin.vue');
const resOf = slice => slice.map(args => args[args.indexOf('--res') + 1]);
const run = async (remembered, body) => {
  stored.clear(); waiting = []; asked.length = 0;
  if (remembered) stored.set('nodecontrol.range', remembered);
  const m = mount(Page, { messages });
  try { await settle(); await body(m.root); } finally { m.app.unmount(); }
};

await run('', async root => {
  assert.deepEqual(buttons(root), ['1 hour', '24 hours', '7 days', '90 days'], 'four buttons once a server offers the long ranges');
  assert.deepEqual(resOf(asked), ['fine'], 'on 1 hour only the fine ring is asked');
  await fire(); await fire();
  assert.deepEqual(resOf(asked), ['fine', 'fine', 'fine']);

  // Choosing 7 days asks the 5-minute ring at once, then at most once a minute.
  let before = asked.length;
  await click(root, '7 days'); await settle();
  assert.deepEqual(asked[before], ['metrics', 'cluster', '--res', '5m']);
  assert.deepEqual(resOf(asked.slice(before)), ['5m', 'fine']);
  assert.equal(stored.get('nodecontrol.range'), '7d');
  assert.ok(text(root).includes('No 7-day history from: nas-b'));
  before = asked.length;
  now += 5000; await fire(); now += 5000; await fire();
  assert.deepEqual(resOf(asked.slice(before)), ['fine', 'fine'], 'not again within the minute');
  now += 60000; await fire();
  assert.deepEqual(resOf(asked.slice(before + 2)), ['5m', 'fine'], 'again after a minute');
  assert.ok(asked.slice(-2)[0].includes('--since'), 'as a delta');

  // Another range never asks the 5-minute ring.
  await click(root, '1 hour'); await settle();
  before = asked.length;
  now += 120000; await fire(); now += 120000; await fire();
  assert.deepEqual(resOf(asked.slice(before)), ['fine', 'fine'], '1 hour: fine only, as before');
  await click(root, '24 hours'); await settle();
  assert.deepEqual(resOf(asked.slice(before + 2)), ['coarse', 'fine'], '24 hours: coarse at once, as before');
  before = asked.length;
  await fire();
  assert.deepEqual(resOf(asked.slice(before)), ['fine'], '24 hours: not again within the minute');
  now += 61000; await fire();
  assert.deepEqual(resOf(asked.slice(before + 1)), ['coarse', 'fine'], '24 hours: again after a minute');
  assert.ok(!resOf(asked).slice(-6).some(r => r === '5m' || r === '1h'), 'no long ring while 24 hours is shown');

  // 90 days asks the hourly ring, not the 5-minute one.
  before = asked.length;
  await click(root, '90 days'); await settle();
  assert.deepEqual(resOf(asked.slice(before)), ['1h', 'fine']);
  await fire();
  assert.deepEqual(resOf(asked.slice(before + 2)), ['fine']);
});

// A remembered 7 days that is offered shows 7 days from the start.
await run('7d', async root => {
  assert.ok(resOf(asked).includes('5m'), 'the 5-minute ring is asked');
  assert.equal(resOf(asked).filter(r => r === '5m').length, 1);
  assert.ok(find(root, n => n['aria-pressed'] === true && text(n).trim() === '7 days'));
});

// A remembered 7 days that nobody offers (all servers downgraded): 24 hours is
// shown, nothing long is asked, and the remembered choice is left alone.
offers = undefined;
await run('7d', async root => {
  assert.deepEqual(buttons(root), ['1 hour', '24 hours']);
  assert.ok(find(root, n => n['aria-pressed'] === true && text(n).trim() === '24 hours'), 'falls back to 24 hours');
  assert.ok(!resOf(asked).some(r => r === '5m' || r === '1h'));
  assert.ok(resOf(asked).includes('coarse'));
  await fire();
  assert.equal(stored.get('nodecontrol.range'), '7d', 'the remembered range is not overwritten');
  await click(root, '1 hour'); await settle();
  assert.equal(stored.get('nodecontrol.range'), '1h', 'only a choice changes it');
});

console.log('longrange: ok');
