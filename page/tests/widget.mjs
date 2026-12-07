// The card MOS shows on its own Dashboard (src/Widget.vue, exposed as
// ./Widget): rows per server, the not-set-up and error states, and polling
// that stops when MOS removes the card.
import assert from 'node:assert/strict';
import { answer, legacy, local, node, offline } from './fixtures.mjs';
import { find, findAll, load, mount, settle, text } from './host.mjs';

const { component: Widget } = await load('Widget.vue');
globalThis.localStorage = { getItem: key => key === 'authToken' ? 'fixture.token.value' : null };
const realTimeout = globalThis.setTimeout;
let waiting = [];
globalThis.setTimeout = (fn, ms) => { if (ms >= 5000) { waiting.push({ fn, ms }); return waiting.length; } return realTimeout(fn, 0); };
globalThis.clearTimeout = id => { if (waiting[id - 1]) waiting[id - 1] = null; };
const pending = () => waiting.filter(Boolean);
const fire = async () => { const next = pending()[0]; waiting[waiting.indexOf(next)] = null; await next.fn(); await settle(); return next.ms; };
const doc = { visibilityState: 'visible', listeners: [], addEventListener(type, fn) { this.listeners.push(fn); }, removeEventListener(type, fn) { this.listeners = this.listeners.filter(l => l !== fn); } };
globalThis.document = doc;

const asked = [];
let reply = () => answer([offline(), local(), legacy()]);
globalThis.fetch = async (path, opts) => {
  assert.equal(path, '/api/v1/mos/plugins/query');
  const { command, args } = JSON.parse(opts.body);
  assert.equal(command, 'nodecontrol-ctl');
  asked.push(args);
  const result = reply();
  if (result instanceof Error) throw result;
  if (typeof result === 'string') return { ok: true, json: async () => ({ success: false, output: result }) };
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
};

let { app, root } = mount(Widget);
await settle();
assert.deepEqual(asked, [['metrics', 'cluster', '--current']], 'one small request: the latest sample only, no history');
assert.ok(text(root).includes('2 of 3 servers online'));
const rows = findAll(root, n => typeof n.class === 'string' && n.class.split(' ').includes('nc-line'));
assert.deepEqual(rows.map(row => text(row).trim().split(' ')[0]), ['nas-a', 'nas-b', 'nas-c'], 'this server first');
assert.ok(rows[1].class.includes('stale'), 'an offline server is dimmed');
const dots = findAll(root, n => typeof n.class === 'string' && n.class.split(' ').includes('nc-dot'));
assert.deepEqual(dots.map(d => d.class.split(' ').at(-1)), ['online', 'offline', 'update']);
assert.equal(dots[1].title, 'Offline');
const meters = findAll(rows[0], n => n.type === 'i').map(n => n.style.width);
assert.deepEqual(meters, ['37.5%', '25%'], 'CPU and memory bars');
assert.deepEqual(findAll(rows[2], n => n.type === 'i').map(n => n.style.width), ['0%', '25%'], 'an old server has no CPU figure');
// A plain link: no dependency on the host's router.
const link = find(root, n => n.type === 'a');
assert.equal(link.href, '/plugins/nodecontrol');
assert.equal(text(link).trim(), 'Open MOS NodeControl');
assert.ok(!text(root).includes('more'));

// Every 15 seconds while visible; paused while the Dashboard is hidden.
assert.deepEqual(pending().map(t => t.ms), [15000]);
assert.equal(await fire(), 15000);
assert.equal(asked.length, 2);
doc.visibilityState = 'hidden'; doc.listeners.forEach(fn => fn());
assert.equal(pending().length, 0);
doc.visibilityState = 'visible'; doc.listeners.forEach(fn => fn()); await settle();
assert.equal(asked.length, 3);

// More than eight servers: eight rows, then a count.
reply = () => answer([local(), ...Array.from({ length: 10 }, (_, i) => node('node-' + String(i).padStart(2, '0'), 'nas-' + String(i).padStart(2, '0')))]);
await fire();
assert.equal(findAll(root, n => typeof n.class === 'string' && n.class.split(' ').includes('nc-line')).length, 8);
assert.ok(text(root).includes('11 of 11 servers online') && text(root).includes('+3 more'));

// Not set up yet: one line and the link.
reply = () => ({ ...answer([{ ...local(), node_id: '' }]), ready: false });
await fire();
assert.ok(text(root).includes('Finish setup in MOS NodeControl.'));
assert.ok(!text(root).includes('servers online'));
assert.ok(find(root, n => n.type === 'a'));

// Errors of every kind become one short line; nothing is thrown into MOS.
for (const failure of [new Error('network down'), 'agent answered 503', { nodes: 'not a list' }, null]) {
  reply = () => failure;
  await fire();
  assert.ok(text(root).includes('MOS NodeControl is not answering.'), 'short message for ' + JSON.stringify(String(failure)));
  assert.ok(find(root, n => n.type === 'a'), 'the link stays');
}
assert.equal(pending()[0].ms, 30000, 'repeated failures slow the polling');
reply = () => answer([local()]);
await fire();
assert.ok(text(root).includes('1 of 1 server online'));

// MOS unmounts Dashboard cards on navigation: polling stops with the card.
const before = asked.length;
app.unmount();
assert.equal(pending().length, 0, 'no poll is left scheduled');
assert.equal(doc.listeners.length, 0);
await settle();
assert.equal(asked.length, before);

// With no session at all the card still renders and stays quiet.
globalThis.fetch = async () => ({ ok: false, status: 401 });
({ app, root } = mount(Widget));
await settle();
assert.ok(text(root).includes('MOS NodeControl is not answering.'));
app.unmount();
console.log('PASS Dashboard card: rows, eight-row limit, not-set-up and error states, 15-second polling that stops on unmount');
