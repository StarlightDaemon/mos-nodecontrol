// The downloaded cluster report holds the activity timeline (D-060): every
// server's own record merged by time, each entry with its server and the
// page's words, and the notes about servers that did not answer.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { click, load, mount, settle } from './host.mjs';

const A = '11111111-1111-4111-8111-111111111111', B = '22222222-2222-4222-8222-222222222222', C = '33333333-3333-4333-8333-333333333333';
const keyB = 'b'.repeat(64);
const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;
const { component: Page } = await load('Plugin.vue');
globalThis.localStorage = { getItem: key => key === 'authToken' ? 'fixture.token.value' : key === 'nodecontrol.view' ? 'manage' : null, setItem: () => {} };
globalThis.confirm = () => true;
globalThis.setInterval = () => 1;
globalThis.clearInterval = () => {};
const realTimeout = globalThis.setTimeout;
globalThis.setTimeout = (fn, ms) => (ms >= 5000 ? 0 : realTimeout(fn, 0));
globalThis.clearTimeout = () => {};
let saved, filename;
globalThis.URL.createObjectURL = blob => { saved = blob; return 'blob:fixture'; };
globalThis.URL.revokeObjectURL = () => {};
globalThis.document = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {}, createElement: () => ({ click() { filename = this.download; } }) };

const node = (id, hostname, entries, more = {}) => ({ node_id: id, hostname, reachable: true, supported: true, persistent: true, full: true, entries, ...more });
const replies = {
  status: { status: 'ok', hostname: 'nas-a', node_id: A, public_key_fingerprint: 'a'.repeat(64), resources: { logical_cpus: 8 }, pool: { name: 'tank', state: 'mounted' } },
  peers: [{ peer: { node_id: B, fingerprint: keyB }, reachable: true, node: { hostname: 'nas-b', status: 'ok', resources: {}, workloads: { status: 'ok', items: [] } } }],
  workloads: { status: 'ok', items: [] },
  discovered: { choices: [], discovery: { state: 'on' }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [] },
  tasks: [],
  activity: { cursor: 'c1', nodes: [
    node(A, 'nas-a', [{ seq: 4, time: '2026-01-02T10:00:09Z', kind: 'peer-removed', actor: 'console', subject: keyB, detail: 'console' }], { local: true }),
    node(B, 'nas-b', [{ seq: 1, time: '2026-01-02T10:00:08Z', kind: 'pairing-approved', actor: 'administrator', subject: 'a'.repeat(64) }]),
    node(C, 'nas-c', [], { reachable: false, supported: false, full: false }),
  ] },
};
let activityFails = false, controlFails = false, statusFails = false;
const asked = [];
globalThis.fetch = async (_path, opts) => {
  const { args } = JSON.parse(opts.body);
  asked.push(args.join(' '));
  let result = replies[args[0]];
  if ((statusFails && args[0] === 'status') || (controlFails && args[0] === 'control' && args[2] === 'status')) {
    return { ok: true, json: async () => ({ success: false, output: 'status unavailable' }) };
  }
  if (args[0] === 'control') result = args[2] === 'history' ? [{ id: 'job', operation: 'move', state: 'failed' }]
    : { maintenance: false, unlocked: false, profiles: [{ id: 'profile', kind: 'lxc', name: 'guest' }] };
  if (args[0] === 'activity' && activityFails) return { ok: true, json: async () => ({ success: false, output: 'agent busy' }) };
  return { ok: true, json: async () => ({ success: true, output: JSON.stringify(result ?? {}) }) };
};

const { app, root } = mount(Page, { messages });
try {
  await settle();
  await click(root, 'Download cluster report (JSON)'); await settle();
  assert.ok(asked.includes('activity cluster'), 'the timeline is asked for in full, without a cursor');
  const report = JSON.parse(await saved.text());
  assert.match(filename, /^mos-nodecontrol-nas-a-.*\.json$/);
  const { activity } = report;
  assert.deepEqual(activity.entries.map(e => `${e.server}:${e.kind}`), ['nas-a:peer-removed', 'nas-b:pairing-approved'], 'newest first, each with its server');
  assert.equal(activity.entries[0].actor, 'console');
  assert.equal(activity.entries[0].text, 'Link removed: nas-b', 'the page\'s words, with the server named instead of its key');
  assert.equal(activity.entries[0].server_id, A);
  assert.equal(activity.entries[1].subject, 'a'.repeat(64), 'the fixed fields are kept as the server sent them');
  assert.equal(activity.servers.length, 3);
  assert.equal(activity.notes.length, 1);
  assert.match(activity.notes[0], /nas-c is not answering/);
  // Without an answer the report is still made, and says why the timeline is missing.
  activityFails = true;
  await click(root, 'Download cluster report (JSON)'); await settle();
  const second = JSON.parse(await saved.text());
  assert.equal(second.local.id, A);
  assert.match(second.activity.error, /agent busy/);
  assert.equal(second.migrations[0].id, 'profile');
  assert.equal(second.tasks[0].id, 'job');
  controlFails = true;
  await click(root, 'Download cluster report (JSON)'); await settle();
  const partial = JSON.parse(await saved.text());
  assert.match(partial.control_error, /status unavailable/);
  assert.deepEqual(partial.migrations, []);
  assert.equal(partial.tasks[0].id, 'job');
  controlFails = false;
  await click(root, 'Download cluster report (JSON)'); await settle();
  assert.equal(JSON.parse(await saved.text()).migrations.length, 1);
  statusFails = true;
  await click(root, 'Download cluster report (JSON)'); await settle();
  const offline = JSON.parse(await saved.text());
  assert.match(offline.task_error, /status unavailable/);
  assert.deepEqual(offline.tasks, []);
  assert.deepEqual(offline.migrations, []);
  console.log('PASS cluster report with the activity timeline');
} finally { app.unmount(); }
