// The downloaded cluster report holds the activity timeline (D-060): every
// server's own record merged by time, each entry with its server and the
// page's words, and the notes about servers that did not answer.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { supportReport } from '../src/support.js';
import { click, clicks, load, mount, settle, find } from './host.mjs';

const A = '11111111-1111-4111-8111-111111111111', B = '22222222-2222-4222-8222-222222222222', C = '33333333-3333-4333-8333-333333333333';
const keyB = 'b'.repeat(64);
const messages = JSON.parse(await readFile(new URL('../src/locales/en.json', import.meta.url))).plugin_nodecontrol;
const { component: Page } = await load('Plugin.vue');
globalThis.localStorage = { getItem: key => key === 'authToken' ? 'fixture.token.value' : key === 'nodecontrol.view' ? 'manage' : key === 'nodecontrol.manage' ? 'node' : null, setItem: () => {} };
globalThis.confirm = () => true;
let poll;
globalThis.setInterval = (fn, ms) => { if (ms === 10000) poll = fn; return 1; };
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

// No free text, map keys, untrusted types or stale inventories in the support projection.
const marker = 'private-fixture';
const fixture = { local: { id: A, name: marker, status: marker, inventory_status:'locked', workloads:[{kind:'lxc'}] },
  peers:[{id:B, name:marker, reachable:true, inventory_status:'ok', workloads:[{kind:'__proto__'}, {kind:'lxc', name:marker}]},
    {id:C, reachable:marker, status:'ok', inventory_status:'ok', workloads:[{kind:'vm'}]}],
  task_node:B, plugin_version:marker, mos_version:'0.6.4-stable', migrations:[{phase:marker, name:marker}],
  tasks:[{state:marker, needs_resume:true, transfer:{stage:marker,sent:123456789}}, {state:'failed', error:marker}], activity:{detail:marker} };
const safe = supportReport(fixture);
assert.doesNotMatch(JSON.stringify(safe), /transfer|123456789/);
assert.equal(safe.selected_server,'peer-1');
assert.equal(safe.mos,'0.6.4-stable');
assert.equal(safe.local.workloads,null);
assert.deepEqual(safe.peers[0].workloads, {unknown:1, lxc:1});
assert.equal(safe.peers[1].reachable,null);
assert.equal(safe.peers[1].workloads,null);
assert.equal(safe.needs_resume, 1);
assert.deepEqual(safe.tasks,{unknown:1, failed:1});
assert.doesNotMatch(JSON.stringify(safe), /private-fixture|__proto__|11111111|22222222/);
const unavailable = supportReport({...fixture, control_error:marker, task_error:marker, peer_error:marker});
for (const field of ['tasks','migrations','needs_resume','peers']) assert.equal(unavailable[field],null);
assert.equal(unavailable.selected_server,'unknown');

const { app, root } = mount(Page, { messages });
try {
  await settle();
  asked.length=0;
  await click(root, 'Preview redacted report'); await settle();
  const preview = () => find(root,n=>n['aria-label']==='Redacted support report')?.value;
  const shown = preview();
  assert.equal(saved,undefined);
  assert.equal(JSON.parse(shown).local.status,'ok');
  assert.doesNotMatch(shown,/nas-[abc]|fixture|11111111|22222222|guest|profile|clock|timeline/);
  assert.ok(!asked.includes('activity cluster'), 'no detailed timeline needed for support');
  await click(root, 'Save redacted JSON');
  assert.equal(filename,'mos-nodecontrol-support.json');
  assert.equal(await saved.text(),shown);
  await click(root, 'Close preview'); await settle();
  assert.equal(preview(),undefined);
  saved=undefined;
  globalThis.confirm=()=>false;
  await click(root, 'Download private report (JSON)'); await settle();
  assert.equal(saved,undefined);
  globalThis.confirm=()=>true;
  await click(root, 'Download private report (JSON)'); await settle();
  assert.ok(asked.includes('activity cluster'), 'the timeline is asked for in full, without a cursor');
  const report = JSON.parse(await saved.text());
  assert.match(filename, /^mos-nodecontrol-private-.*\.json$/);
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
  await click(root, 'Download private report (JSON)'); await settle();
  const second = JSON.parse(await saved.text());
  assert.equal(second.local.id, A);
  assert.match(second.activity.error, /agent busy/);
  assert.equal(second.migrations[0].id, 'profile');
  assert.equal(second.tasks[0].id, 'job');
  controlFails = true;
  await click(root, 'Download private report (JSON)'); await settle();
  const partial = JSON.parse(await saved.text());
  assert.match(partial.control_error, /status unavailable/);
  assert.deepEqual(partial.migrations, []);
  assert.equal(partial.tasks[0].id, 'job');
  controlFails = false;
  await click(root, 'Download private report (JSON)'); await settle();
  assert.equal(JSON.parse(await saved.text()).migrations.length, 1);
  statusFails = true;
  await click(root, 'Download private report (JSON)'); await settle();
  const offline = JSON.parse(await saved.text());
  assert.match(offline.task_error, /status unavailable/);
  assert.deepEqual(offline.tasks, []);
  assert.deepEqual(offline.migrations, []);
  // A failed status read still leaves a usable support path, without
  // exposing private diagnostics or any settings that require an identity.
  assert.equal(clicks(root, 'Download private report (JSON)').length, 0);
  assert.equal(clicks(root, 'Connect MOS session').length, 0);
  asked.length = 0;
  saved = undefined;
  await click(root, 'Preview redacted report'); await settle();
  const checkOffline = () => {
    const data = JSON.parse(preview());
    assert.equal(data.local.status, 'unreachable');
    assert.equal(data.local.workloads, null);
    assert.equal(data.selected_server, 'unknown');
    for (const field of ['tasks','migrations','needs_resume','peers']) assert.equal(data[field], null);
    assert.doesNotMatch(preview(), /nas-[abc]|fixture|11111111|22222222|guest|profile|status unavailable|timeline/);
  };
  checkOffline();
  await click(root, 'Save redacted JSON');
  assert.equal(filename, 'mos-nodecontrol-support.json');
  assert.equal(await saved.text(), preview());
  assert.deepEqual(asked, ['status']);
  saved = undefined;
  statusFails = false;
  controlFails = true;
  const updating = poll();
  // Even if an old handler fires while the status and history reads are
  // pending, it must not save the previous sample or a mix of the two.
  await click(root, 'Save redacted JSON');
  assert.equal(saved, undefined);
  await updating; await settle();
  const degraded = JSON.parse(preview());
  assert.equal(degraded.local.status, 'ok');
  assert.equal(degraded.selected_server, 'local');
  assert.equal(degraded.peers.length, 1);
  assert.equal(degraded.migrations, null);
  assert.deepEqual(degraded.tasks, { failed: 1 });
  controlFails = false;
  await poll(); await settle();
  assert.equal(preview(), shown);
  // The agent may return the last known inventory for an unreachable peer.
  replies.peers[0].reachable = false;
  await poll(); await settle();
  assert.deepEqual(JSON.parse(preview()).peers[0], {
    server: 'peer-1', reachable: false, status: 'unreachable', inventory: 'unavailable', workloads: null,
  });
  replies.peers[0].reachable = true;
  statusFails = true;
  await poll(); await settle();
  checkOffline();
  assert.ok(!asked.includes('activity cluster'));
  await click(root, 'Close preview'); await settle();
  statusFails = false;
  await poll(); await settle();
  assert.equal(preview(), undefined, 'a closed preview stays closed across recovery');
  await click(root, 'Preview redacted report'); await settle();
  assert.equal(preview(), shown);
  await click(root, 'Pairing'); await settle();
  assert.equal(preview(), undefined, 'switching sections discards the preview');
  console.log('PASS cluster report with the activity timeline');
} finally { app.unmount(); }
