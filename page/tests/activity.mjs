// The Activity view: how the store merges what each server reports, what the
// reader is told about gaps, the words for each entry, and the view on the
// real page (asked only while it is open, with a cursor after the first answer).
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { GROUPS, actor, createActivityStore, describe, notes, subjectName } from '../src/activity.js';
import { click, find, findAll, load, mount, settle, text } from './host.mjs';

const A = '11111111-1111-4111-8111-111111111111', B = '22222222-2222-4222-8222-222222222222', C = '33333333-3333-4333-8333-333333333333';
const keyB = 'b'.repeat(64), keyX = 'e'.repeat(64);
const node = (id, hostname, entries, more = {}) => ({ node_id: id, hostname, reachable: true, supported: true, persistent: true, full: true, entries, ...more });
const entry = (seq, time, kind, more = {}) => ({ seq, time, kind, actor: 'administrator', ...more });

// --- the store ---
{
  const store = createActivityStore();
  let servers = store.apply({ cursor: 'c1', observed_at: 5, nodes: [
    node(B, 'nas-b', [entry(1, '2026-01-02T10:00:00Z', 'pairing-approved', { subject: keyX, actor: 'administrator' }), entry(2, '2026-01-02T10:00:05Z', 'peer-added', { subject: keyX, detail: 'paired', actor: 'server' })]),
    node(A, 'nas-a', [entry(7, '2026-01-02T10:00:02Z', 'pairing-requested', { subject: keyB }), entry(8, '2026-01-02T10:00:05Z', 'task', { actor: 'administrator', subject: 'task-1', detail: 'start lxc/web running' })], { local: true }),
    node(C, 'nas-c', [], { reachable: false, supported: false, full: false }),
  ] });
  assert.deepEqual(servers.map(s => s.hostname), ['nas-a', 'nas-b', 'nas-c'], 'this server first, then by name');
  assert.equal(store.cursor, 'c1');
  let rows = store.rows();
  assert.deepEqual(rows.map(r => `${r.server}:${r.seq}`), ['nas-a:8', 'nas-b:2', 'nas-a:7', 'nas-b:1'], 'newest first, every row labelled with its server');
  assert.deepEqual(store.rows({ server: B }).map(r => r.seq), [2, 1]);
  assert.deepEqual(store.rows({ group: 'tasks' }).map(r => r.kind), ['task']);
  assert.ok(store.rows({ group: 'security' }).every(r => r.kind !== 'task'));
  assert.deepEqual(Object.keys(GROUPS), ['all', 'security', 'tasks']);

  // A later answer continues the list; a silent server keeps what it said.
  servers = store.apply({ cursor: 'c2', nodes: [
    node(A, 'nas-a', [entry(9, '2026-01-02T10:01:00Z', 'pairing-locked')], { local: true, full: false }),
    node(B, 'nas-b', [], { reachable: false, supported: false, full: false }),
    node(C, 'nas-c', [], { supported: false, full: false }),
  ] });
  assert.deepEqual(store.rows().map(r => `${r.server}:${r.seq}`), ['nas-a:9', 'nas-a:8', 'nas-b:2', 'nas-a:7', 'nas-b:1']);
  const gaps = notes(servers);
  assert.equal(gaps.length, 2);
  assert.match(gaps[0], /nas-b is not answering.*missing.*does not mean nothing happened/);
  assert.match(gaps[1], /nas-c runs a version .* without an activity record/);
  // A restarted agent answers in full: its old entries are replaced, not doubled.
  store.apply({ cursor: 'c3', nodes: [node(A, 'nas-a', [entry(1, '2026-01-02T11:00:00Z', 'pairing-unlocked')], { local: true, persistent: false })] });
  assert.deepEqual(store.rows().map(r => `${r.server}:${r.seq}`), ['nas-a:1'], 'a server that left the cluster leaves the list');
  assert.match(notes(store.servers())[0], /memory only.*lost when the agent restarts/);
  // The list is bounded per server.
  const small = createActivityStore(3);
  small.apply({ nodes: [node(A, 'nas-a', [1, 2, 3, 4, 5].map(i => entry(i, `2026-01-02T10:00:0${i}Z`, 'pairing-locked')))] });
  assert.deepEqual(small.rows().map(r => r.seq), [5, 4, 3]);
  assert.deepEqual(createActivityStore().apply(null), [], 'an empty answer is harmless');
}

// --- words ---
{
  const names = { [keyB]: 'nas-b' };
  assert.equal(subjectName(keyB, names), 'nas-b');
  assert.equal(subjectName(keyX, names), 'key eeeeeeee…eeee', 'an unknown key is shortened');
  assert.equal(subjectName('web'), 'web');
  assert.deepEqual(describe(entry(1, '', 'peer-added', { subject: keyB, detail: 'paired' }), names), { title: 'Server added: nas-b', note: 'paired with a code' });
  assert.deepEqual(describe(entry(1, '', 'task', { detail: 'start lxc/web failed' })), { title: 'Task · Start lxc/web: failed', note: '' });
  // A move names its destination (OL-065), by the name this page knows.
  const dest = '22222222-2222-4222-8222-222222222222';
  assert.deepEqual(describe(entry(1, '', 'task', { detail: `auto-move lxc/web ${dest} succeeded` }), { [dest]: 'nas-b' }), { title: 'Task · Automatic move lxc/web to nas-b: succeeded', note: '' });
  assert.deepEqual(describe(entry(1, '', 'task', { detail: `auto-move lxc/web ${dest} failed` })), { title: 'Task · Automatic move lxc/web to a linked server: failed', note: '' });
  assert.equal(describe(entry(1, '', 'pairing-locked')).title, 'Pairing locked');
  assert.equal(describe(entry(1, '', 'something-new', { detail: 'x' })).title, 'something-new', 'an unknown kind is shown as it is');
  assert.equal(actor({ actor: 'administrator' }, 'nas-a'), 'Administrator on nas-a');
  assert.equal(actor({ actor: 'server' }, 'nas-a'), 'nas-a');
  assert.equal(actor({ actor: 'root' }, 'nas-a'), 'Unknown on nas-a');
}

// --- the view on the real page ---
const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;
const { component: Page } = await load('Plugin.vue');
globalThis.localStorage = { getItem: key => key === 'authToken' ? 'fixture.token.value' : null, setItem: () => {} };
globalThis.confirm = () => true;
globalThis.setInterval = () => 1;
globalThis.clearInterval = () => {};
const realTimeout = globalThis.setTimeout;
let waiting = [];
// The activity poller's 20- and 60-second timers run only when fired here;
// the metrics poller's timers are parked.
globalThis.setTimeout = (fn, ms) => { if (ms >= 5000) { waiting.push({ fn, ms }); return waiting.length + 1000; } return realTimeout(fn, 0); };
globalThis.clearTimeout = id => { if (id > 1000) waiting[id - 1001] = null; };
const due = ms => waiting.filter(w => w && w.ms === ms);
const fire = async ms => { const next = due(ms)[0]; assert.ok(next, `no ${ms} ms poll is scheduled`); waiting[waiting.indexOf(next)] = null; await next.fn(); await settle(); };
globalThis.document = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };

const replies = {
  status: { status: 'ok', hostname: 'nas-a', node_id: A, public_key_fingerprint: 'a'.repeat(64), resources: { logical_cpus: 8 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [{ peer: { node_id: B, fingerprint: keyB }, reachable: true, node: { hostname: 'nas-b', status: 'ok', resources: {}, workloads: { status: 'ok', items: [] } } }],
  workloads: { status: 'ok', items: [] },
  discovered: { choices: [], discovery: { state: 'on' }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [] },
  metrics: { nodes: [] },
};
const asked = [];
let failing = '';
let next = { cursor: 'first', nodes: [
  node(A, 'nas-a', [entry(3, '2026-01-02T10:00:00Z', 'pairing-requested', { subject: keyB }), entry(4, '2026-01-02T10:00:09Z', 'peer-added', { subject: keyB, detail: 'paired', actor: 'server' })], { local: true }),
  node(B, 'nas-b', [entry(1, '2026-01-02T10:00:08Z', 'pairing-approved', { subject: 'a'.repeat(64) }), entry(2, '2026-01-02T10:00:20Z', 'task', { subject: 't1', detail: 'stop docker/cache succeeded' })]),
  node(C, 'nas-c', [], { reachable: false, supported: false, full: false }),
] };
globalThis.fetch = async (path, opts) => {
  const { command, args } = JSON.parse(opts.body);
  assert.equal(command, 'nodecontrol-ctl');
  let result = replies[args[0]];
  if (args[0] === 'control') result = args[2] === 'history' ? [] : { maintenance: false, unlocked: false, profiles: [] };
  if (args[0] === 'activity') {
    asked.push(args);
    if (failing) return { ok: true, json: async () => ({ success: false, output: failing }) };
    result = next;
  }
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result) }) };
};
const tab = (root, label) => find(root, n => n.role === 'tab' && text(n).trim() === label);

const { app, root } = mount(Page, { messages });
try {
  await settle();
  assert.deepEqual(findAll(root, n => n.role === 'tab').map(n => text(n).trim()), ['Cluster', 'Server', 'Activity', 'Manage']);
  assert.equal(asked.length, 0, 'nothing is asked before the view is opened');

  tab(root, 'Activity').onClick(); await settle();
  assert.deepEqual(asked[0], ['activity', 'cluster'], 'the first request asks for everything');
  const page = () => text(root);
  const items = () => findAll(root, n => n.type === 'li').map(n => text(n).replace(/\s+/g, ' ').trim());
  assert.equal(items().length, 4);
  assert.match(items()[0], /nas-b Task · Stop docker\/cache: succeeded Administrator on nas-b/);
  assert.match(items()[1], /nas-a Server added: nas-b nas-a · paired with a code/, 'a known key is shown by name');
  assert.match(items()[2], /nas-b Approved pairing with nas-a Administrator on nas-b/);
  assert.match(items()[3], /nas-a Asked to pair with nas-b Administrator on nas-a/);
  assert.ok(page().includes('nas-c is not answering. Its entries are missing from this list'), 'a silent server is named as missing');
  assert.ok(page().includes('Entries never name a MOS user.'));
  assert.ok(!page().includes(keyB), 'a full key is never printed in the list');

  // Filters.
  await click(root, 'Tasks'); await settle();
  assert.equal(items().length, 1);
  await click(root, 'Pairing and controls'); await settle();
  assert.equal(items().length, 3);
  await click(root, 'Everything'); await settle();
  const select = find(root, n => n.type === 'select');
  select.onChange({ target: { value: A } }); await settle();
  assert.deepEqual(items().length, 2, 'only this server');
  select.onChange({ target: { value: '' } }); await settle();

  // The next poll carries the cursor and adds only what is new.
  next = { cursor: 'second', nodes: [node(A, 'nas-a', [entry(5, '2026-01-02T10:05:00Z', 'pairing-locked')], { local: true, full: false }), node(B, 'nas-b', [], { full: false }), node(C, 'nas-c', [], { reachable: false, supported: false, full: false })] };
  await fire(20000);
  assert.deepEqual(asked[1], ['activity', 'cluster', '--since', 'first']);
  assert.equal(items().length, 5);
  assert.match(items()[0], /nas-a Pairing locked Administrator on nas-a/);

  // A failure is said and keeps the list; three in a row slow the polling.
  failing = 'agent is not running';
  await fire(20000);
  assert.ok(page().includes('Activity is not updating: agent is not running'));
  assert.equal(items().length, 5);
  await fire(20000); await fire(20000);
  assert.equal(due(60000).length, 1, 'after three failures the next try is a minute away');
  failing = '';
  await fire(60000);
  assert.ok(!page().includes('Activity is not updating'));

  // Leaving the view stops the polling.
  const before = asked.length;
  tab(root, 'Manage').onClick(); await settle();
  assert.equal(due(20000).length + due(60000).length, 0, 'no activity poll is left scheduled');
  assert.equal(asked.length, before);
} finally {
  app.unmount();
}
console.log('PASS Activity: merge by time with server labels, missing and memory-only notes, wording, filters, cursor polling, failure and stop');
