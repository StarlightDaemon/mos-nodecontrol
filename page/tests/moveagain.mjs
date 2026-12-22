// Moving a workload again (lab finding F-3, D-083): when the source already
// holds a move profile for the workload, the plan uses its saved figures and
// says so; a workload that outgrew them, more memory than saved, and a
// destination that keeps the workload for other servers are shown in the
// plan. The page part runs on the whole mounted page with a host double.
import assert from 'node:assert/strict';
import { autoFields, canMove, summary } from '../src/moveplan.js';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

const plan = (over = {}) => ({ kind: 'lxc', name: 'guest', destination: 'id-nas-b', memory_mib: 256, memory_from: 'saved', size_mib: 200, archive_mib: 1024, expanded_mib: 2048,
  review_id: '22222222-2222-4222-8222-222222222222', review_until: '2099-01-01T00:00:00Z',
  source_pool: 'tank', destination_pool: 'tank', ties: [], checks: [{ what: 'Enough free memory on the destination', ok: true, detail: 'needs 256 MiB, 3906 MiB available' }],
  on_source: ['a start check (hook)'], on_destination: ['an empty container folder'], source_state: 'running', stop: 'The workload stops on this server while its data is copied.', ready: true,
  saved: { memory_mib: 256, archive_mib: 1024, expanded_mib: 2048, measured_memory_mib: 80, measured_memory_from: 'limit', measured_archive_mib: 264, measured_expanded_mib: 264 }, ...over });

// --- the words ---
let view = summary(plan(), id => (id === 'id-nas-b' ? 'nas-b' : id), 'nas-a');
assert.deepEqual(view.facts[1], ['Memory to reserve on the destination', '256 MiB (saved when it was first prepared)']);
assert.deepEqual(view.facts[3], ['Archive limit', '1024 MiB']);
assert.equal(view.saved, 'guest was prepared on nas-a before. The move uses the memory and storage limits saved then, because each server\'s administrator approved them.'
  + ' Worked out from what it uses now: memory 80 MiB, archive limit 264 MiB, unpacked data limit 264 MiB.');
assert.equal(summary(plan({ saved: { ...plan().saved, measured_memory_mib: null, measured_archive_mib: null, measured_expanded_mib: null } })).saved,
  'guest was prepared on this server before. The move uses the memory and storage limits saved then, because each server\'s administrator approved them.', 'nothing measured: no figures');
assert.equal(summary(plan({ saved: undefined, memory_from: 'limit' })).saved, '', 'no saved profile: no note');
// Automatic sends the saved figures; the agent uses them anyway.
assert.deepEqual([autoFields(plan()).memory_mib, autoFields(plan()).archive_mib, autoFields(plan()).expanded_mib], [256, 1024, 2048]);
assert.equal(canMove(plan()), true);
console.log('PASS moveagain: the saved figures and the note');

// --- the mounted page ---
const outgrown = { class: 'setting', what: "the workload's data is 1500 MiB now, more than the move storage limits saved for it on this server (1024 MiB archive, 2048 MiB unpacked data)",
  fix: "raise both limits on this server (on that server's own MOS NodeControl page: Manage → Moves → Move memory and storage limits, choose the workload, enter larger figures, Save increased limits), and on the destination too if it already has this workload prepared; then plan again", refused: true };
const memory = { class: 'setting', what: 'the workload needs about 512 MiB of memory now, more than the 256 MiB saved for it when it was first prepared',
  fix: "the destination's free-memory check uses the saved 256 MiB. To check for more, raise the saved memory figure on this server (on that server's own MOS NodeControl page: Manage → Moves → Move memory and storage limits, choose the workload, enter larger figures, Save increased limits), and on the destination too if it already has this workload prepared; then plan again", refused: false };
const other = { what: 'The destination accepts this workload from this server', ok: false,
  detail: 'it keeps an earlier preparation of this workload, made with other servers, and takes it only from those; move it back the way it came, one server at a time, starting with the server it came from' };

const peer = (hostname, last) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable: true,
  node: { hostname, status: 'ok', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [] } } });
const world = planned => {
  const w = {
    status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
    peers: [peer('nas-b', 6)],
    workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'guest', state: 'running' }] },
    discovered: { cluster_address: '10.0.0.5:9443', choices: [], discovery: { state: 'on', peers_seen: 1 }, scan: { running: false, found: 0 }, servers: [], requests: [], outgoing: [], events: [], accept_introductions: true, pairing_locked: false },
    history: [], tasks: {}, alerts: { settings: {}, active: [] },
  };
  w.control = args => {
    if (args[2] === 'history') return w.history;
    if (args[2] === 'detail') return w.tasks[args[3]];
    return { maintenance: false, unlocked: true, profiles: [] };
  };
  w.planned = planned;
  return w;
};
const select = (root, label) => find(root, n => n.tagName === 'SELECT' && n.parent && text(n.parent).trim().startsWith(label));
const button = (root, label) => findAll(root, n => n.tagName === 'BUTTON' && text(n).trim() === label)[0];

async function planned(p, check) {
  const w = world(p);
  let n = 0;
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'workloads' }, onAdmin: request => {
    if (request.action !== 'command') return true;
    const c = request.command;
    const id = 'task-' + (++n);
    const events = [{ time: 't', detail: 'request accepted' }];
    if (c.operation === 'plan') events.push({ time: 't', detail: 'plan ' + JSON.stringify(w.planned) });
    w.tasks[id] = { id, operation: c.operation, state: 'succeeded', actor: 'fixture-admin', request_id: c.request_id, events };
    w.history.unshift(w.tasks[id]);
    return w.tasks[id];
  } });
  try {
    select(host.root, 'Workload').onChange({ target: { value: 'lxc/guest' } });
    await host.settle();
    select(host.root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
    await host.settle();
    await button(host.root, 'Plan the move').onClick();
    await host.settle();
    await check(host, host.root);
  } finally { host.close(); }
}

await planned(plan(), async (host, root) => {
  const shown = text(root);
  assert.match(shown, /Memory to reserve on the destination: 256 MiB \(saved when it was first prepared\)/);
  assert.match(shown, /guest was prepared on nas-a before\. The move uses the memory and storage limits saved then/);
  assert.match(shown, /Worked out from what it uses now: memory 80 MiB, archive limit 264 MiB/);
  assert.equal(button(root, 'Move guest').disabled, false);
  host.confirm = true;
  await button(root, 'Move guest').onClick();
  await host.settle();
  const move = host.sent.filter(r => r.action === 'command').at(-1).command;
  assert.deepEqual([move.operation, move.memory_mib, move.archive_mib, move.expanded_mib], ['auto-move', 256, 1024, 2048]);
});
console.log('PASS moveagain: the plan shows the saved figures and the move sends them');

await planned(plan({ ready: false, ties: [outgrown, memory] }), async (host, root) => {
  const shown = text(root);
  assert.match(shown, /Setting: the workload's data is 1500 MiB now, more than the move storage limits saved for it on this server \(1024 MiB archive, 2048 MiB unpacked data\)\. Raise both limits on this server \(/);
  assert.match(shown, /Manage → Moves → Move memory and storage limits, choose the workload, enter larger figures, Save increased limits\), and on the destination too/);
  assert.match(shown, /refused today: the move cannot start until this is fixed/);
  assert.match(shown, /Setting: the workload needs about 512 MiB of memory now, more than the 256 MiB saved for it when it was first prepared\. The destination's free-memory check uses the saved 256 MiB\. To check for more, raise the saved memory figure on this server/);
  assert.equal(button(root, 'Move guest').disabled, true, 'outgrown storage limits: no move is offered');
  assert.doesNotMatch(shown, /OL-0|D-0/, 'no record numbers on the page');
});
await planned(plan({ ties: [memory] }), async (host, root) => {
  assert.match(text(root), /more than the 256 MiB saved for it/);
  assert.equal(button(root, 'Move guest').disabled, false, 'more memory than saved is said, and does not block the move');
});
console.log('PASS moveagain: outgrown limits block the move with the way out; more memory is said only');

await planned(plan({ ready: false, checks: [...plan().checks, other] }), async (host, root) => {
  assert.match(text(root), /Fails: The destination accepts this workload from this server \(it keeps an earlier preparation of this workload, made with other servers/);
  assert.equal(button(root, 'Move guest').disabled, true, 'a destination that keeps the workload for other servers: no move is offered');
});
console.log('PASS moveagain: a destination that would refuse this source is shown before Move');

// --- the limits card: the saved memory figure is raised beside the storage limits (OL-078, D-084) ---
// v-model inputs keep Vue's own setter on the element; the test calls it as typing would.
const typeInto = (input, value) => Object.getOwnPropertySymbols(input).filter(s => s.description === '_assign').forEach(s => input[s](value));
async function limitsCard(profile, check) {
  const w = world(plan());
  w.control = args => (args[2] === 'history' ? [] : { maintenance: false, unlocked: true, profiles: [profile] });
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'controls' }, onAdmin: request => {
    if (request.action !== 'command') return true;
    return { id: 'task-1', operation: request.command.operation, state: 'queued', request_id: request.command.request_id, events: [] };
  } });
  try {
    const card = find(host.root, n => n.tagName === 'DETAILS' && text(n).includes('Move memory and storage limits'));
    assert.ok(card, 'the card is shown with its new heading');
    select(card, 'Workload').onChange({ target: { value: profile.id } });
    await host.settle();
    await check(host, card);
  } finally { host.close(); }
}
const saved = { id: 'p1', name: 'guest', kind: 'lxc', owner: true, phase: 'owner', peers: ['id-nas-b'], archive_mib: 1024, expanded_mib: 2048, memory_mib: 256 };
const input = (card, label) => find(card, n => n.tagName === 'INPUT' && n.parent && text(n.parent).trim().startsWith(label));
await limitsCard(saved, async (host, card) => {
  assert.match(text(card), /The memory figure sets no limit on the workload/);
  assert.deepEqual([input(card, 'Archive limit').value, input(card, 'Expanded limit').value, input(card, 'Memory').value], [1024, 2048, 256], 'prefilled with the saved figures');
  assert.equal(button(card, 'Save increased limits').disabled, true, 'nothing raised yet');
  typeInto(input(card, 'Memory'), 200); await host.settle();
  assert.equal(button(card, 'Save increased limits').disabled, true, 'a lower memory figure is not offered');
  typeInto(input(card, 'Memory'), 512); await host.settle();
  assert.equal(button(card, 'Save increased limits').disabled, false, 'memory alone may be raised');
  await button(card, 'Save increased limits').onClick(); await host.settle();
  const sent = host.sent.filter(r => r.action === 'command').at(-1).command;
  assert.deepEqual([sent.operation, sent.workload, sent.archive_mib, sent.expanded_mib, sent.memory_mib], ['increase-storage', 'p1', 1024, 2048, 512]);
  assert.equal(host.confirms.at(-1), 'Increase the move limits for guest on nas-a?\n\nApprove archive and expanded limits of 1024 MiB and 2048 MiB and a memory figure of 512 MiB on nas-a.');
});
// An older agent reports no memory figure: no field, and nothing about memory is sent.
await limitsCard({ ...saved, memory_mib: undefined }, async (host, card) => {
  assert.equal(input(card, 'Memory'), undefined);
  typeInto(input(card, 'Archive limit'), 2000); await host.settle();
  await button(card, 'Save increased limits').onClick(); await host.settle();
  const sent = host.sent.filter(r => r.action === 'command').at(-1).command;
  assert.equal(sent.archive_mib, 2000);
  assert.ok(!('memory_mib' in sent), 'no memory field for an older agent');
});
console.log('PASS moveagain: the limits card raises the saved memory figure beside the storage limits');
