// Storage health (D-063): the card on the Cluster view, its wording, the two
// storage notices under Notifications, and their lines on the Activity view.
import assert from 'node:assert/strict';
import { ago, attention, diskHealth, forecast, parity, servers } from '../src/storage.js';
import { fromSettings, toSettings, watchState } from '../src/alerts.js';
import { describe, settingsWords } from '../src/activity.js';
import { click, findAll, load, mount, settle, text } from './host.mjs';

const now = 1_800_000_000;
const day = 86400;
assert.equal(ago(now - 600, now), 'less than an hour ago');
assert.equal(ago(now - 5 * 3600, now), '5 hours ago');
assert.equal(ago(now - 3 * day, now), '3 days ago');
assert.equal(diskHealth({ reallocated: 8, pending: 1, uncorrectable: 0 }), 'Needs attention: 8 reallocated sectors, 1 pending sector');
assert.equal(diskHealth({ reallocated: 0, pending: 0, uncorrectable: 0 }), 'No sector problems reported');
assert.equal(diskHealth({}), 'No sector counts from MOS');
assert.equal(parity(null), 'No SnapRAID parity');
assert.equal(parity({ running: true, sync: { time: now - 2 * day, outcome: 'error' }, good_sync: now - 9 * day, check: { errors: 2, unrecoverable: 1 } }, now),
  'SnapRAID is running now; Last sync 2 days ago, failed; last successful sync 9 days ago; No scrub seen yet; last check found 3 errors');
assert.equal(parity({ sync: { time: now - 3600 * 3, outcome: 'ok' }, scrub: { time: now - 8 * day, outcome: 'ok' }, check: { errors: 0, unrecoverable: 0, status: 'No error detected.' } }, now),
  'Last sync 3 hours ago; Last scrub 8 days ago; last check: No error detected.');
assert.equal(forecast({ state: 'rising', days: 12 }), 'Full in about 12 days at the rate of the last two weeks');
assert.equal(forecast({ state: 'rising', days: 0 }), 'Full within a day at the rate of the last two weeks');
assert.equal(forecast({ state: 'steady' }), 'Not expected to fill within a year');
assert.equal(forecast({ state: 'learning' }), 'Forecast after a week of readings');
assert.equal(forecast({ state: 'unknown' }), 'No forecast: plugin storage is not on a pool');

const answer = { observed_at: now, nodes: [
  { node_id: 'a', hostname: 'nas-a', local: true, reachable: true, supported: true, observed_at: now, smart: 'smartd', history: 'pool',
    disks: [{ name: 'sda', model: 'Disk One', temp_c: 34, reallocated: 8, pending: 0, uncorrectable: 0, attention: true, updated: now - 3600 * 2 },
      { name: '', model: 'Disk Two', pending: 0, reallocated: 0, uncorrectable: 0, attention: false }],
    pools: [{ name: 'tank', parity: { running: false, sync: { time: now - day * 3, outcome: 'ok' } }, forecast: { state: 'rising', days: 9, points: 50 } }] },
  { node_id: 'b', hostname: 'nas-b', reachable: false, supported: false, disks: [], pools: [] },
  { node_id: 'c', hostname: 'nas-c', reachable: true, supported: false, disks: [], pools: [] },
  { node_id: 'd', hostname: 'nas-d', reachable: true, supported: true, observed_at: 0, smart: 'none', disks: [], pools: [] },
  { node_id: 'e', hostname: 'nas-e', reachable: true, supported: true, observed_at: now, smart: 'none', disks: [], pools: [{ name: 'data', forecast: { state: 'learning' } }] },
] };
const blocks = servers(answer, now);
assert.equal(blocks[0].disks[0].health, 'Needs attention: 8 reallocated sectors');
assert.equal(blocks[0].disks[0].updated, 'MOS read it 2 hours ago');
assert.equal(blocks[0].disks[1].name, 'unknown disk');
assert.equal(blocks[0].pools[0].soon, true);
assert.equal(blocks[1].note, 'Not answering.');
assert.match(blocks[2].note, /^Update MOS NodeControl on this server/);
assert.match(blocks[3].note, /^Not read yet/);
assert.match(blocks[4].note, /disk monitor \(smartd\) has no readings/);
assert.equal(attention(blocks), '1 disk needs attention; 1 pool may be full within 14 days');
console.log('PASS storage wording');

// The card asks once on opening and shows every server.
const { component: Card } = await load('StorageCard.vue');
const asked = [];
let reply = answer;
const query = async (...args) => { asked.push(args.join(' ')); if (reply instanceof Error) throw reply; return reply; };
let { app, root } = mount(Card, { props: { query } });
try {
  await settle();
  assert.deepEqual(asked, ['storage cluster']);
  const page = text(root);
  for (const want of ['Storage health', 'nas-a', 'this server', 'sda', 'Disk One', '34 °C', 'Needs attention: 8 reallocated sectors', 'tank', 'Full in about 9 days', '1 disk needs attention', 'Not answering.']) {
    assert.ok(page.includes(want), want);
  }
  assert.ok(!/WD-|serial/i.test(page), 'no serial number is shown');
} finally { app.unmount(); }
reply = new Error('agent is not running');
({ app, root } = mount(Card, { props: { query } }));
try {
  await settle();
  assert.ok(text(root).includes('Storage health could not be read: agent is not running'));
} finally { app.unmount(); }
console.log('PASS storage card');

// The Cluster view shows the card only when it is given a way to ask.
const { component: Cluster } = await load('ClusterView.vue');
({ app, root } = mount(Cluster, { props: { nodes: [] } }));
try { await settle(); assert.ok(!text(root).includes('Storage health')); } finally { app.unmount(); }
asked.length = 0; reply = answer;
({ app, root } = mount(Cluster, { props: { nodes: [], query } }));
try { await settle(); assert.ok(text(root).includes('Storage health')); assert.deepEqual(asked, ['storage cluster']); } finally { app.unmount(); }
console.log('PASS storage card on the Cluster view');

// The two notices: left out while off, checked on the page, named in the record.
const off = { version: 1, peers: false, send: 'auto', pool_percent: 0, cpu_temp_c: 0, memory_percent: 0, pool_missing: false };
let filled = fromSettings(off);
let out = toSettings(filled.form, filled.on, filled.values);
assert.ok(!('parity_days' in out) && !('forecast' in out), 'left out while off');
filled = fromSettings({ ...off, parity_days: 10, forecast: true });
assert.equal(filled.form.parity, true);
out = toSettings(filled.form, filled.on, filled.values);
assert.equal(out.parity_days, 10); assert.equal(out.forecast, true);
for (const bad of [0, 91, 'abc', 2.5]) {
  const f = fromSettings(off); f.form.parity = true; f.form.parity_days = bad;
  assert.throws(() => toSettings(f.form, f.on, f.values), /whole number of days from 1 to 90/);
}
assert.match(watchState({ settings: { ...off, forecast: true } }), /Parity and pool growth are read from MOS every 30 minutes\./);
assert.equal(settingsWords('servers off, sender auto, parity 14, forecast on'), 'linked servers off, sender auto, parity sync limit 14 days, pool forecast on');
const entry = (kind, subject, detail) => ({ kind, actor: 'server', subject, detail });
assert.deepEqual(describe(entry('alert-raised', 'parity-tank', 'parity')), { title: 'Pool tank has had no successful parity sync for too long', note: 'alert' });
assert.deepEqual(describe(entry('alert-cleared', 'forecast-tank', 'pool forecast')), { title: 'Pool tank is no longer expected to fill within 14 days', note: 'alert ended' });
console.log('PASS storage notices: settings and wording');

// On the card: the storage fields sit before the start-up grace box.
const { component: Alerts } = await load('AlertsCard.vue');
let settings = off;
const sent = [];
const ask = async () => ({ settings, active: [], sender: false, watching: 0 });
const admin = async (action, fields) => { sent.push(fields); settings = { version: 1, ...fields.alerts }; return {}; };
({ app, root } = mount(Alerts, { props: { query: ask, admin } }));
try {
  await settle();
  assert.ok(text(root).includes('A pool with parity has had no successful sync for'));
  const inputs = findAll(root, n => typeof n.onChange === 'function' || typeof n.onInput === 'function');
  // offline, sender, 3 × (box, number), pool missing, tasks = 10; then parity box, days, forecast; grace last.
  const [parityBox, days, forecastBox] = inputs.slice(10, 13);
  parityBox.onChange({ target: { checked: true } });
  days.onInput({ target: { value: '21' } });
  forecastBox.onChange({ target: { checked: true } });
  await settle();
  click(root, 'Save notification settings'); await settle();
  const saved = sent.pop().alerts;
  assert.equal(saved.parity_days, 21); assert.equal(saved.forecast, true); assert.ok(!('grace' in saved));
} finally { app.unmount(); }
console.log('PASS storage notices on the card');
