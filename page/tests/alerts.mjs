// Manage → Notifications: everything is off as delivered, the form turns
// into the settings the agent takes, a bad limit is refused on the page with
// the field named, the test button works, and alert entries read as plain
// sentences on the Activity view.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { LIMITS, fromSettings, toSettings, watchState } from '../src/alerts.js';
import { describe } from '../src/activity.js';
import { click, find, findAll, load, mount, settle, text } from './host.mjs';

const off = { version: 1, peers: false, send: 'auto', pool_percent: 0, cpu_temp_c: 0, memory_percent: 0, pool_missing: false };

// The form and back.
let filled = fromSettings(off);
assert.deepEqual(filled.on, { pool_percent: false, cpu_temp_c: false, memory_percent: false });
assert.deepEqual(toSettings(filled.form, filled.on, filled.values), { peers: false, send: 'auto', pool_missing: false, pool_percent: 0, cpu_temp_c: 0, memory_percent: 0 }, 'an untouched form saves everything off');
filled = fromSettings({ ...off, peers: true, send: 'never', pool_percent: 80, pool_missing: true });
assert.deepEqual(toSettings(filled.form, filled.on, filled.values), { peers: true, send: 'never', pool_missing: true, pool_percent: 80, cpu_temp_c: 0, memory_percent: 0 });
assert.equal(fromSettings({ send: 'sometimes' }).form.send, 'auto', 'an unknown sender choice shows as automatic');
assert.equal(fromSettings(undefined).form.peers, false);
for (const limit of LIMITS) {
  for (const bad of [limit.min - 1, limit.max + 1, 'abc', '', 70.5]) {
    const f = fromSettings(off);
    f.on[limit.key] = true; f.values[limit.key] = bad;
    assert.throws(() => toSettings(f.form, f.on, f.values), new RegExp(`from ${limit.min} to ${limit.max}`), `${limit.key} ${bad}`);
  }
  const f = fromSettings(off);
  f.on[limit.key] = true; f.values[limit.key] = String(limit.max);
  assert.equal(toSettings(f.form, f.on, f.values)[limit.key], limit.max, 'the box gives text; the agent gets a number');
  f.on[limit.key] = false; f.values[limit.key] = 'abc';
  assert.equal(toSettings(f.form, f.on, f.values)[limit.key], 0, 'a limit that is off is not checked');
}

// The line that says what is being watched.
assert.equal(watchState({ settings: off }), 'Nothing is being watched.');
assert.equal(watchState({}), 'Nothing is being watched.');
assert.match(watchState({ settings: { ...off, peers: true }, watching: 2, sender: true }), /Watching 2 paired servers\. This server sends/);
assert.match(watchState({ settings: { ...off, peers: true }, watching: 1, sender: false }), /Watching 1 paired server\. Another server sends/);
assert.match(watchState({ settings: { ...off, peers: true }, watching: 0 }), /No paired server to watch yet/);
assert.match(watchState({ settings: { ...off, cpu_temp_c: 85 } }), /^Limits for this server/);

// The card.
const { component: Card } = await load('AlertsCard.vue');
let answer = { settings: off, active: [], sender: false, watching: 0 };
const asked = [], sent = [];
let refuse = '';
const query = async (...args) => { asked.push(args); if (answer instanceof Error) throw answer; return answer; };
const admin = async (action, fields) => { sent.push([action, fields]); if (refuse) throw new Error(refuse); if (action === 'alerts-save') answer = { ...answer, settings: { version: 1, ...fields.alerts } }; return {}; };
const open = async () => { const m = mount(Card, { props: { query, admin } }); await settle(); return m; };

let { app, root } = await open();
assert.deepEqual(asked, [['alerts']], 'the card reads the settings once, with a read-only command');
let page = text(root);
assert.ok(page.includes('Everything here is off until you turn it on.'));
assert.ok(page.includes('Nothing is being watched.'));
for (const words of ['Tell me when a paired server stops answering or answers again', 'Which server sends that notice', 'Automatic (one server is chosen)', 'Always this server', 'Never this server', 'The pool is at least this full', 'The CPU is at least this warm', 'Memory in use is at least', 'The selected pool is not mounted', 'Save notification settings', 'Send test notification']) {
  assert.ok(page.includes(words), words);
}
// Saving the untouched form sends everything off.
click(root, 'Save notification settings'); await settle();
assert.deepEqual(sent.pop(), ['alerts-save', { alerts: { peers: false, send: 'auto', pool_missing: false, pool_percent: 0, cpu_temp_c: 0, memory_percent: 0 } }]);
assert.ok(text(root).includes('Notification settings saved.'));
assert.equal(asked.length, 2, 'and the card reads the result back');

// Turn things on through the controls.
const inputs = findAll(root, n => typeof n.onChange === 'function' || typeof n.onInput === 'function');
const change = (i, target) => inputs[i].onChange({ target });
// Order on the page: offline box, sender select, then box and number per limit, then pool missing.
change(0, { checked: true });
change(1, { value: 'always' });
change(2, { checked: true });
inputs[3].onInput({ target: { value: '80' } });
change(8, { checked: true });
await settle();
click(root, 'Save notification settings'); await settle();
assert.deepEqual(sent.pop(), ['alerts-save', { alerts: { peers: true, send: 'always', pool_missing: true, pool_percent: 80, cpu_temp_c: 0, memory_percent: 0 } }]);

// A limit out of range never leaves the page.
inputs[3].onInput({ target: { value: '20' } }); await settle();
const before = sent.length;
click(root, 'Save notification settings'); await settle();
assert.equal(sent.length, before, 'nothing is sent');
assert.match(text(root), /The pool is at least this full: enter a whole number from 50 to 99\./);

// The agent's refusal is shown as it is.
inputs[3].onInput({ target: { value: '80' } });
refuse = 'pool_percent must be 0 or between 50 and 99';
click(root, 'Save notification settings'); await settle();
assert.ok(text(root).includes(refuse));
refuse = '';

// The test button.
click(root, 'Send test notification'); await settle();
assert.deepEqual(sent.pop(), ['alerts-test', {}]);
assert.ok(text(root).includes('Test notification sent. Look in the MOS notification list of this server.'));
refuse = 'MOS did not take the notification (connection refused)';
click(root, 'Send test notification'); await settle();
assert.ok(text(root).includes(refuse), 'a notification MOS did not take is said');
refuse = '';
app.unmount();

// What is active, who sends, and a problem with the settings file.
answer = { settings: { ...off, peers: true, pool_percent: 90 }, sender: true, watching: 2, problem: 'The notification settings file could not be read; nothing is being watched until it is saved again.',
  active: [{ key: 'offline', subject: 'nas-b', since: '2026-01-02T03:04:05Z', text: 'nas-b is not answering.' }, { key: 'pool-space', since: '2026-01-02T03:00:00Z', text: 'Pool tank is 93% full.' }] };
({ app, root } = await open());
page = text(root);
assert.ok(page.includes('nas-b is not answering.') && page.includes('Pool tank is 93% full.'));
assert.ok(page.includes('Watching 2 paired servers. This server sends the notice'));
assert.ok(page.includes('could not be read'));
const numbers = findAll(root, n => typeof n.onInput === 'function');
assert.equal(numbers[0].value, 90, 'a saved limit is in its box');
app.unmount();

// An agent that cannot answer: the card says so and offers nothing to press.
answer = new Error('agent is not running');
({ app, root } = await open());
assert.ok(text(root).includes('Notification settings could not be read: agent is not running'));
assert.ok(!text(root).includes('Send test notification'));
app.unmount();

// Alert entries on the Activity view.
const pin = 'b'.repeat(64);
const names = { [pin]: 'nas-b' };
const entry = (kind, subject, detail) => ({ kind, actor: 'server', subject, detail });
assert.deepEqual(describe(entry('alert-raised', pin, 'server offline'), names), { title: 'nas-b is not answering', note: 'alert' });
assert.deepEqual(describe(entry('alert-cleared', pin, 'server offline'), names), { title: 'nas-b is answering again', note: 'alert ended' });
assert.match(describe(entry('alert-raised', pin, 'server offline')).title, /^key bbbbbbbb…bbbb is not answering$/);
assert.deepEqual(describe(entry('alert-raised', 'pool-space', 'pool space')), { title: 'Pool space is running low', note: 'alert' });
assert.deepEqual(describe(entry('alert-cleared', 'pool-space', 'pool space')), { title: 'Pool space is back under the limit', note: 'alert ended' });
assert.equal(describe(entry('alert-raised', 'cpu-temperature', 'cpu temperature')).title, 'CPU temperature is over the limit');
assert.equal(describe(entry('alert-raised', 'memory', 'memory')).title, 'Memory use is over the limit');
assert.equal(describe(entry('alert-cleared', 'pool-missing', 'pool missing')).title, 'The selected pool is mounted again');
assert.deepEqual(describe({ kind: 'alert-raised', actor: 'administrator', subject: 'test', detail: 'test notification' }), { title: 'Test notification sent', note: '' });
// A detail this page does not know (a newer agent) still shows.
assert.equal(describe(entry('alert-raised', 'fan', 'fan speed')).title, 'Alert: fan');

// The card is on Manage of the real page.
const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;
const { component: Page } = await load('Plugin.vue');
globalThis.localStorage = { getItem: key => key === 'authToken' ? 'fixture.token.value' : null, setItem: () => {} };
globalThis.setInterval = () => 1; globalThis.clearInterval = () => {};
const realTimeout = globalThis.setTimeout;
globalThis.setTimeout = (fn, ms) => (ms >= 2000 ? 1 : realTimeout(fn, 0));
globalThis.clearTimeout = () => {};
globalThis.document = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };
const commands = [];
globalThis.fetch = async (_path, opts) => {
  const { args } = JSON.parse(opts.body);
  commands.push(args[0]);
  let result = {
    status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: 'a'.repeat(64), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
    peers: [], workloads: { status: 'ok', items: [] }, metrics: { nodes: [] },
    discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 0 }, scan: { running: false, found: 0 }, servers: [], events: [], outgoing: [], requests: [], accept_introductions: true, pairing_locked: false },
    alerts: { settings: off, active: [], sender: false, watching: 0 },
  }[args[0]];
  if (args[0] === 'control') result = args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] };
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
};
({ app, root } = mount(Page, { messages }));
await settle();
const manage = find(root, n => n.role === 'tab' && text(n).trim() === 'Manage');
if (manage['aria-selected'] !== true) { manage.onClick(); await settle(); }
assert.ok(text(root).includes('Notifications') && text(root).includes('Nothing is being watched.'), 'Manage has the Notifications section');
assert.equal(commands.filter(c => c === 'alerts').length, 1, 'read once, not on every refresh');
const overview = find(root, n => n.role === 'tab' && text(n).trim() !== 'Manage');
overview.onClick(); await settle();
assert.ok(!text(root).includes('Send test notification'), 'only Manage shows it');
app.unmount();
console.log('alerts page test passed');
