// Move a workload (OL-059): automatic mode plans the move, shows what will
// happen and every check, and confirms once; it never fills in a value the
// plan did not work out, and never offers a move that a check refuses.
// Advanced mode starts from the plan's values. The page part runs on the
// whole mounted page with a host double.
import assert from 'node:assert/strict';
import { advancedDefaults, autoFields, canMove, confirmText, destinationChoices, eventText, kindWord, learned, movable, operationWord, planFrom, stateWord, summary, taskWords } from '../src/moveplan.js';
import { find, findAll, text } from './host.mjs';
import { openPage, pin } from './pagehost.mjs';

const okChecks = [{ what: 'Enough free memory on the destination', ok: true, detail: 'needs 256 MiB, 3906 MiB available' }];
const review_id = '22222222-2222-4222-8222-222222222222';
const plan = (over = {}) => ({ kind: 'lxc', name: 'guest', destination: 'id-nas-b', memory_mib: 256, memory_from: 'limit', size_mib: 200, archive_mib: 264, expanded_mib: 264,
  source_pool: 'tank', destination_pool: 'tank', ties: [], checks: okChecks, on_source: ['a start check (hook)'], on_destination: ['an empty container folder'],
  review_id, review_until: '2099-01-01T00:00:00Z', source_state: 'running', stop: 'The workload stops on this server while its data is copied.', ready: true, ...over });

// --- the words and decisions ---
assert.equal(kindWord('lxc'), 'LXC container');
assert.equal(kindWord('compose'), 'Compose project');
// The three workload kinds as words (OL-060); an unknown kind is shown as it is.
assert.equal(kindWord('docker'), 'Docker container');
assert.equal(kindWord('vm'), 'vm');
// Task words on the page; the agent and the JSON report keep the raw words.
assert.equal(operationWord('remove-retained'), 'Permanent deletion of retained source data');
assert.equal(operationWord('auto-move'), 'Automatic move');
assert.equal(operationWord('something-new'), 'something-new');
// A word that names a built-in property of every object stays a word.
assert.equal(operationWord('constructor'), 'constructor');
assert.equal(taskWords({ operation: 'auto-move', workload: 'compose/app', destination: 'id-b' }, id => id === 'id-b' ? 'nas-b' : ''), 'Automatic move · Compose project app to nas-b');
assert.equal(taskWords({ operation: 'plan', workload: 'lxc/web', destination: 'id-c' }), 'Plan move · LXC container web to a linked server');
assert.equal(taskWords({ operation: 'increase-storage' }), 'Increase move limits', 'an older agent, or a task without a workload');
assert.equal(stateWord('queued'), 'Queued');
assert.equal(stateWord('odd'), 'odd');
assert.deepEqual(movable([{ kind: 'lxc', name: 'a' }, { kind: 'docker', name: 'b' }, { kind: 'compose', name: 'c' }]).map(i => i.label), ['a (LXC container)', 'c (Compose project)'],
  'single Docker containers are not moved');

const choices = destinationChoices(['b', 'c', 'd', 'e'], id => id !== 'c', { d: { old: true }, e: { unlocked: false } }, id => 'nas-' + id);
assert.deepEqual(choices.map(c => [c.id, c.disabled]), [['b', false], ['c', true], ['d', true], ['e', true]], 'every server is listed; those that cannot take a move are greyed');
assert.equal(choices[0].label, 'nas-b');
assert.match(choices[1].label, /^nas-c \(not answering\)$/);
assert.match(choices[2].label, /older MOS NodeControl.*advanced mode/);
assert.match(choices[3].label, /workload controls are off on that server/);

const detail = { id: 't1', operation: 'plan', state: 'succeeded', events: [{ detail: 'request accepted' }, { detail: 'plan ' + JSON.stringify(plan()) }, { detail: 'operation completed' }] };
assert.equal(planFrom(detail).name, 'guest', 'the plan is read from its own task event');
assert.equal(planFrom({ ...detail, events: [{ detail: 'plan {broken' }] }), null, 'a damaged plan is no plan');
for (const state of ['running', 'queued', 'failed', 'interrupted', 'cancelled']) {
  assert.equal(planFrom({ ...detail, state }), null, 'wait for a completed planning task');
}
assert.equal(planFrom({ ...detail, operation: 'auto-move' }), null);
for (const bad of [null, [], { ties: {} }, { ties: [null] }, { checks: [null] }, { on_source: [{}] }]) {
  const value = bad === null || Array.isArray(bad) ? bad : plan(bad);
  assert.equal(planFrom({ ...detail, events: [{ detail: 'plan ' + JSON.stringify(value) }] }), null);
}
assert.equal(planFrom({ events: [{ detail: 'request accepted' }] }), null);
assert.equal(eventText('plan {"kind":"lxc"}'), 'Move plan recorded', 'the task list does not show the raw plan');
assert.equal(eventText('worker started'), 'worker started');

let view = summary(plan(), id => id === 'id-nas-b' ? 'nas-b' : id);
assert.equal(view.title, 'Move guest (LXC container) from this server to nas-b');
assert.equal(summary(plan(), id => id === 'id-nas-b' ? 'nas-b' : id, 'nas-a').title, 'Move guest (LXC container) from nas-a to nas-b', 'the plan names its source server');
assert.deepEqual(summary(plan(), id => id === 'id-nas-b' ? 'nas-b' : id, 'nas-a').facts.at(-1), ['Pool', 'tank on nas-a → tank on nas-b']);
assert.deepEqual(view.facts[1], ['Memory to reserve on the destination', "256 MiB (the workload's own limit, unchanged)"]);
assert.deepEqual(view.facts.at(-1), ['Pool', 'tank on this server → tank on nas-b']);
assert.equal(view.checks[0].line, 'Passes: Enough free memory on the destination (needs 256 MiB, 3906 MiB available)');
assert.equal(summary(plan({ memory_mib: 300, memory_from: 'measured' })).facts[1][1], '300 MiB (measured use plus a margin)');
// A check that could not be made yet reads as unknown, and Move is still not offered (LR-015 W-5).
const sizeUnknown = plan({ archive_mib: 264, checks: [...okChecks, { what: 'Enough pool space on the destination for the archive and the unpacked data', ok: false, unknown: true,
  detail: 'the size of the workload\'s data is not known yet, so it cannot be compared; 10240 MiB available' }] });
assert.equal(summary(sizeUnknown).checks[1].line, 'Not known yet: Enough pool space on the destination for the archive and the unpacked data (the size of the workload\'s data is not known yet, so it cannot be compared; 10240 MiB available)');
assert.equal(canMove(sizeUnknown), false);

// Automatic mode sends only what the plan worked out or the operator typed.
assert.deepEqual(autoFields(plan()), { operation: 'auto-move', review_id, kind: 'lxc', name: 'guest', destination: 'id-nas-b', memory_mib: 256, archive_mib: 264, expanded_mib: 264 });
assert.equal(canMove(plan({ review_id: undefined })), false, 'an old plan cannot start an automatic move');
const needs = plan({ host_needs: { network: true, segment: { label: 'office', mtu: 1500, vlan: 42 }, pool: true, required_mib: 528 } });
assert.equal(canMove(needs), false, 'host requirements cannot be covered by a move approval');
assert.equal(summary(needs).preview, false);
assert.match(summary(needs).hostNeeds[0], /office.*VLAN 42.*MTU 1500/);
assert.match(summary(needs).hostNeeds[0], /Keep the VLAN tag/);
const bridgeNeeds = (vlan,mtu) => summary(plan({ host_needs: { network: true, segment: { label: 'office', vlan, mtu } } })).hostNeeds[0];
assert.match(bridgeNeeds(0,9000), /untagged.*9000.*spare port/);
assert.match(bridgeNeeds(0,9001), /exceeds the MOS host preview limit/);
assert.doesNotMatch(bridgeNeeds(4095,1500), /untagged bridge/);
assert.match(summary(needs).hostNeeds[1], /528 MiB free/);
assert.deepEqual(summary(plan()).hostNeeds, []);
assert.doesNotMatch(summary(plan({ host_needs: { network: true, segment: { label: '../private' } } })).hostNeeds.join(' '), /private/);
assert.equal(canMove(plan({ review_until: 'invalid' })), false);
assert.equal(canMove(plan(), null, Date.parse(plan().review_until)), false, 'expired at the deadline');
assert.ok(canMove(plan()));
assert.match(confirmText(plan({ source_state: 'stopped' }), autoFields(plan())), /stopped on this server now.*will stay stopped/);
const unknown = plan({ memory_mib: null, ready: false, memory_from: '', memory_question: 'Enter the memory to reserve on the destination.',
  checks: [...okChecks, { ok: false, unknown: true, memory_available_mib: 1024 }] });
assert.equal(autoFields(unknown), null, 'unknown memory is never guessed');
assert.equal(canMove(unknown), false);
assert.equal(canMove(unknown, 0), false);
assert.equal(canMove(unknown, 512), true, 'the operator\'s answer fills the one open value');
assert.equal(autoFields(unknown, 512).memory_mib, 512);
const manual = { ...unknown, checks: [{ ok: false, unknown: true, memory_available_mib: 256 }] };
assert.equal(canMove(manual, 256), true);
assert.equal(canMove(manual, 257), false);
assert.equal(summary(unknown).preview, true);
assert.equal(autoFields(manual, 257), null);
assert.equal(canMove({ ...unknown, checks: okChecks }, 512), false, 'there must be a destination limit for a manual answer');
assert.equal(canMove({ ...manual, checks: manual.checks.concat(manual.checks) }, 100), false);
for (const incomplete of [
  { ready: false }, { old_destination: true }, { source_state: undefined }, { source_state: 'paused' },
  { source_state: 'stopped', kind: 'compose' }, { kind: 'vm' }, { checks: [] }, { checks: null },
  { checks: [{ ok: true, unknown: true }] }, { ties: [{ refused: true }] }, { expanded_mib: 0 },
]) {
  const p = plan(incomplete);
  assert.equal(summary(p).preview, false);
  assert.equal(canMove(p), false);
  assert.equal(autoFields(p), null, 'an old review alone is insufficient');
}
const stopped = plan({ source_state: 'stopped' });
assert.match(summary(stopped, () => 'nas-b', 'nas-a').stop, /stopped on nas-a now and will stay stopped on nas-b/);
assert.ok(confirmText(stopped, autoFields(stopped), () => 'nas-b', 'nas-a').includes(summary(stopped, () => 'nas-b', 'nas-a').stop));
assert.equal(summary(unknown).question, 'Enter the memory to reserve on the destination.');
assert.equal(canMove(plan({ archive_mib: null, expanded_mib: null })), false, 'unknown size: no automatic move');
assert.equal(canMove(plan({ ties: [{ class: 'networked', what: 'a NFS mount', fix: 'set up the share', refused: true }] })), false, 'a refused tie blocks the move');
assert.equal(canMove(plan({ ties: [{ class: 'local', what: 'published port tcp/80', fix: 'free it', refused: false }] })), true, 'a warning does not block it');
assert.equal(canMove(plan({ checks: [{ what: 'Same processor type', ok: false }] })), false, 'a failed check blocks the move');
assert.equal(canMove(plan({ blocked: 'the destination could not be asked' })), false);
view = summary(plan({ ties: [{ class: 'networked', what: 'a NFS4 mount from 10.0.0.5:/share', fix: 'set up the same share', refused: true }] }));
assert.equal(view.ties[0].heading, 'Networked connection');
assert.match(view.ties[0].line, /refused today: the move cannot start until this is fixed/);
const compose = plan({ kind: 'compose', name: 'app', bind_directory: 'apps/app' });
assert.equal(autoFields(compose).bind_directory, 'apps/app');
assert.deepEqual(summary(compose).facts.at(-1), ['Bind data folder', 'apps/app']);

assert.ok(confirmText(compose, autoFields(compose)).includes('apps/app'));
const text1 = confirmText(plan(), autoFields(plan()), () => 'nas-b', 'nas-a');
assert.match(text1, /^Move guest \(LXC container\) from nas-a to nas-b\?/, 'the confirmation names the source and the destination');
assert.match(text1, /Permanently delete retained source data in Moves/);
assert.match(text1, /Memory 256 MiB · archive limit 264 MiB · unpacked data limit 264 MiB/);
assert.match(text1, /stop at the first refusal/);
assert.match(text1, /do not restore an LXC backup made before preparation on nas-a/);
assert.match(text1, /backup count is unavailable/);
for (const [listed, expected] of [[0, /empty list.*storage/], [1, /MOS lists 1 external backup for/], [3, /MOS lists 3 external backups for/],
  [-1, /count is unavailable/], [1.5, /count is unavailable/], ['private.tar.xz', /count is unavailable/], [1025, /count is unavailable/]]) {
  const current = plan({ listed_backups: listed });
  const warning = confirmText(current, autoFields(current), () => 'nas-b', 'nas-a');
  assert.match(warning, expected);
  assert.match(warning, /could run a second copy/);
  assert.doesNotMatch(warning, /private\.tar/);
  assert.ok(!('listed_backups' in autoFields(current)));
}
assert.doesNotMatch(confirmText(compose, autoFields(compose)), /LXC backup/);
assert.deepEqual(advancedDefaults(unknown, 400), { memory: 400, archive: 264, expanded: 264, bind: '' });
assert.deepEqual(learned(plan({ old_destination: true, blocked: 'older' })), { old: true });
assert.deepEqual(learned(plan({ blocked: 'peer refused: local write authority locked' })), { unlocked: false });
assert.deepEqual(learned(plan()), { unlocked: true });
console.log('PASS moveplan: words, choices and the values automatic mode sends');

// --- the mounted page ---
const peer = (hostname, last, reachable) => ({ peer: { node_id: 'id-' + hostname, fingerprint: pin(hostname.at(-1)), endpoint: `10.0.0.${last}:9443` }, reachable,
  node: { hostname, status: 'ok', mos_version: '0.6.4-stable', resources: {}, workloads: { status: 'ok', items: [] } } });
const world = planned => {
  const w = {
    status: { status: 'ok', hostname: 'nas-a', cluster_address: '10.0.0.5:9443', node_id: 'local-node', public_key_fingerprint: pin('a'), resources: { logical_cpus: 4 }, pool: { name: 'tank', state: 'mounted' } },
    peers: [peer('nas-b', 6, true), peer('nas-c', 7, false)],
    workloads: { status: 'ok', items: [{ kind: 'lxc', name: 'guest', state: 'running' }, { kind: 'docker', name: 'single', state: 'running' }] },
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

async function flow(planned, check, change = () => {}) {
  const w = world(planned);
  change(w);
  let n = 0;
  const host = await openPage({ replies: w, stored: { 'nodecontrol.view': 'manage', 'nodecontrol.manage': 'workloads' }, onAdmin: request => {
    if (request.action !== 'command') return true;
    const c = request.command;
    const id = 'task-' + (++n);
    const events = [{ time: 't', detail: 'request accepted' }];
    if (c.operation === 'plan') events.push({ time: 't', detail: 'plan ' + JSON.stringify(w.planned) });
    w.tasks[id] = { id, operation: c.operation, state: w.testTaskState || 'succeeded', actor: 'fixture-admin', request_id: c.request_id, events };
    w.history.unshift(w.tasks[id]);
    return w.tasks[id];
  } });
  try { await check(host, host.root, w); } finally { host.close(); }
}

async function review(host, root, key = 'lxc/guest', remote = false) {
  if (remote) {
    select(root, 'Source server').onChange({ target: { value: 'id-nas-c' } });
    await host.settle();
  }
  select(root, 'Workload').onChange({ target: { value: key } });
  await host.settle();
  select(root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
  await host.settle();
  await button(root, 'Plan the move').onClick();
  await host.settle();
  return button(root, 'Move ' + key.split('/')[1]);
}

// A previously accepted source state must survive both the refresh and the
// last read before the confirmation. A later recovery cannot revive consent.
for (const remote of [false, true]) for (const refresh of [false, true]) {
  const inventory = state => ({ status: 'ok', items: [{ kind: 'compose', name: 'app', state }] });
  const update = (w, state) => {
    if (!remote) w.workloads = inventory(state);
    else {
      const c = peer('nas-c', 7, true);
      c.node.workloads = inventory(state);
      w.peers = [w.peers[0], c];
    }
  };
  await flow(compose, async (host, root, w) => {
    const move = await review(host, root, 'compose/app', remote);
    assert.equal(move?.disabled, false);
    update(w, 'stopped');
    if (refresh) await host.refresh();
    await move.onClick();
    await host.settle();
    assert.equal(host.confirms.length, 0, 'a stopped project cannot confirm a running review');
    assert.ok(!button(root, 'Move app'));
    assert.match(text(root), /source state changed or could not be verified.*Plan the move again/);
    update(w, 'running');
    await host.refresh();
    assert.ok(!button(root, 'Move app'), 'return to running requires a new review');
    assert.deepEqual(host.sent.filter(r => r.action === 'command').map(r => r.command.operation), ['plan']);
  }, w => update(w, 'running'));
}
console.log('PASS moveplan: a stopped Compose project retires its running review on local and linked dashboards');

await flow(stopped, async (host, root, w) => {
  const move = await review(host, root);
  assert.equal(move.disabled, false);
  w.workloads = { status: 'ok', items: [{ kind: 'lxc', name: 'guest', state: 'RUNNING' }] };
  await host.refresh();
  assert.ok(!button(root, 'Move guest'));
  await move.onClick();
  assert.equal(host.confirms.length, 0);
}, w => { w.workloads.items[0].state = 'STOPPED'; });

for (const change of ['duplicate', 'unknown', 'unavailable', 'partial', 'edited', 'advanced', 'twice']) {
  await flow(plan(), async (host, root, w) => {
    const move = await review(host, root);
    const { items } = w.workloads;
    if (change === 'duplicate') w.workloads = { status: 'ok', items: [...items, items[0]] };
    if (change === 'unknown') w.workloads = { status: 'ok', items: [{ ...items[0], state: 'frozen' }] };
    if (change === 'unavailable') w.workloads = undefined;
    if (change === 'partial') w.workloads = { status: 'partial', items };
    const click = move.onClick();
    if (change === 'edited') select(root, 'Workload').onChange({ target: { value: '' } });
    if (change === 'advanced') button(root, 'Advanced').onClick();
    if (change === 'twice') await move.onClick();
    await click;
    await host.settle();
    assert.equal(host.confirms.length, change === 'twice' ? 1 : 0, change);
    assert.equal(host.sent.filter(r => r.action === 'command').length, change === 'twice' ? 2 : 1, change);
    if (change !== 'twice') assert.ok(!button(root, 'Move guest'), change);
  });
}

await flow(plan(), async (host, root, w) => {
  w.workloads = { status: 'ok', items: [{ kind: 'lxc', name: 'guest', state: 'stopped' }] };
  await host.refresh();
  assert.ok(!await review(host, root), 'a late plan cannot replace a refreshed source state');
  assert.match(text(root), /source state changed or could not be verified/);
});
console.log('PASS moveplan: reviewed LXC state, delayed answers, incomplete reads and concurrent clicks');

await flow(plan(), async (host, root, w) => {
  const move = await review(host, root);
  w.testTaskState = 'queued';
  await move.onClick();
  await host.settle();
  const job = w.history[0];
  assert.match(text(root), /Move guest from nas-a to nas-b · Queued/);
  const update = async (state, detail) => {
    w.tasks[job.id] = w.history[0] = { ...job, state, events: [{ detail }], progress: 100 };
    await host.refresh();
  };
  await update('running', 'request accepted');
  assert.match(text(root), /Move guest from nas-a to nas-b · Running/);
  await update('failed', 'the workload, mapping or available resources changed. No preparation started. Choose Plan the move again');
  assert.match(text(root), /Move guest from nas-a to nas-b · Failed.*No preparation started.*Plan the move again/);
  assert.doesNotMatch(text(root), /Move guest from nas-a to nas-b · Running/);
  await move.onClick();
  assert.equal(host.confirms.length, 1, 'failure never permits replay');
  w.history = [];
  delete w.tasks[job.id];
  await host.refresh();
  assert.match(text(root), /Move guest from nas-a to nas-b · Task recorded.*current status/);
  select(root, 'Source server').onChange({ target: { value: 'id-nas-b' } });
  await host.settle();
  assert.doesNotMatch(text(root), /Move guest from nas-a to nas-b/);
});
console.log('PASS moveplan: recorded, running and failed tasks are distinguished on the correct source');

// A refresh can invalidate a plan even when nobody edited the form.
for (const reason of ['offline', 'missing', 'locked', 'unavailable']) {
  await flow(plan(), async (host, root, w) => {
    select(root, 'Workload').onChange({ target: { value: 'lxc/guest' } });
    select(root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
    await host.settle();
    await button(root, 'Plan the move').onClick();
    await host.settle();
    await host.refresh();
    const move = button(root, 'Move guest');
    assert.equal(move?.disabled, false, 'an unchanged refresh preserves the plan');
    const { peers, workloads, control } = w;
    if (reason === 'offline') w.peers = [{ ...peers[0], reachable: false }, peers[1]];
    if (reason === 'missing') w.workloads = { status: 'ok', items: [] };
    if (reason === 'locked') w.control = args => args[2] === 'status' ? { unlocked: false, profiles: [] } : control(args);
    if (reason === 'unavailable') w.control = args => args[2] === 'status' ? undefined : control(args);
    await host.refresh();
    assert.ok(!button(root, 'Move guest'), reason + ' must hide the old plan');
    await move.onClick();
    assert.equal(host.confirms.length, 0, 'a stale click must not confirm a move');
    Object.assign(w, { peers, workloads, control });
    await host.refresh();
    assert.ok(!button(root, 'Move guest'), reason + ' must require a fresh plan after recovery');
    assert.equal(host.sent.filter(r => r.action === 'command').length, 1);
  });
}

await flow(compose, async (host, root) => {
  select(root, 'Workload').onChange({ target: { value: 'compose/app' } });
  await host.settle();
  select(root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
  await host.settle();
  await button(root, 'Plan the move').onClick();
  await host.settle();
  assert.equal(host.sent.at(-1).command.bind_directory, undefined);
  assert.match(text(root), /apps\/app/);
  host.confirm = false;
  await button(root, 'Move app').onClick();
  assert.match(host.confirms.at(-1), /apps\/app.*\nConfirm only if the entire folder belongs/);
  assert.equal(host.sent.filter(r => r.action === 'command').length, 1);
  host.confirm = true;
  await button(root, 'Move app').onClick();
  await host.settle();
  assert.equal(host.sent.at(-1).command.bind_directory, 'apps/app');
}, w => w.workloads.items.push({ kind: 'compose', name: 'app', state: 'running' }));

await flow(compose, async (host, root) => {
  select(root, 'Workload').onChange({ target: { value: 'compose/app' } });
  await host.settle();
  select(root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
  await host.settle();
  const bind = find(root, n => n.placeholder === 'Leave empty to detect one folder');
  bind['onUpdate:modelValue']('apps/app');
  await host.settle();
  await button(root, 'Plan the move').onClick();
  await host.settle();
  assert.equal(button(root, 'Move app').disabled, false);
  bind['onUpdate:modelValue']('apps/other');
  await host.settle();
  assert.equal(button(root, 'Move app'), undefined, 'editing the bind folder invalidates the plan');
  bind['onUpdate:modelValue']('apps/app');
  await host.settle();
  const planning = button(root, 'Plan the move').onClick();
  select(root, 'Workload').onChange({ target: { value: 'lxc/guest' } });
  await planning;
  await host.settle();
  assert.equal(button(root, 'Move app'), undefined, 'a late plan cannot replace a new selection');
  select(root, 'Workload').onChange({ target: { value: 'compose/other' } });
  await host.settle();
  await button(root, 'Plan the move').onClick();
  await host.settle();
  assert.equal(host.sent.at(-1).command.bind_directory, undefined, 'a different project never inherits a bind folder');
  assert.ok(!button(root, 'Move app'), 'the old project in a mismatched reply cannot be moved');
  assert.match(text(root), /returned plan does not match/);
  await button(root, 'Advanced').onClick();
  await host.settle();
  const project = select(root, 'Project');
  project['onUpdate:modelValue']('app');
  await host.settle();
  select(root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
  find(root, n => n.placeholder === 'Leave empty for named volumes only')['onUpdate:modelValue']('apps/app');
  await host.settle();
  host.confirm = false;
  await button(root, 'Prepare project').onClick();
  assert.match(host.confirms.at(-1), /apps\/app/);
  project['onUpdate:modelValue']('other');
  await host.settle();
  await button(root, 'Prepare project').onClick();
  assert.doesNotMatch(host.confirms.at(-1), /apps\/app/);
}, w => w.workloads.items.push(...['app', 'other'].map(name => ({ kind: 'compose', name, state: 'running' }))));

await flow(plan({ listed_backups: 2 }), async (host, root) => {
  assert.match(text(root), /Move a workload/);
  const workloads = select(root, 'Workload');
  assert.deepEqual(findAll(workloads, n => n.tagName === 'OPTION').map(o => text(o).trim()), ['Select workload', 'guest (LXC container)'], 'only movable workloads are offered');
  const dests = findAll(select(root, 'Destination'), n => n.tagName === 'OPTION').slice(1);
  assert.deepEqual(dests.map(o => [text(o).trim(), !!o.disabled]), [['nas-b', false], ['nas-c (not answering)', true]], 'a server that does not answer is greyed with its reason');
  assert.equal(button(root, 'Plan the move').disabled, true, 'nothing to plan before a choice');
  workloads.onChange({ target: { value: 'lxc/guest' } });
  await host.settle();
  select(root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
  await host.settle();
  await button(root, 'Plan the move').onClick();
  await host.settle();
  const sent = host.sent.filter(r => r.action === 'command').map(r => r.command);
  assert.deepEqual({ ...sent[0], request_id: undefined }, { operation: 'plan', kind: 'lxc', name: 'guest', destination: 'id-nas-b', node: 'local-node', request_id: undefined });
  assert.equal(host.confirms.length, 0, 'planning changes nothing and needs no confirmation');
  const shown = text(root);
  assert.match(shown, /Move guest \(LXC container\) from nas-a to nas-b/);
  assert.match(shown, /Passes: Enough free memory on the destination/);
  assert.match(shown, /Planned changes on nas-a/);
  assert.match(shown, /MOS lists 2 external backups for this container/);
  assert.match(shown, /Planned changes on nas-b/);
  assert.match(shown, /It stops on nas-a while its data is copied and starts on nas-b/);
  assert.doesNotMatch(shown, /Created on nas-|stops on this server/);
  assert.match(shown, /Move plan recorded/, 'the task detail shows the plan as a sentence');
  assert.equal(button(root, 'Move guest').disabled, false);
  host.confirm = false;
  await button(root, 'Move guest').onClick();
  assert.equal(host.sent.filter(r => r.action === 'command').length, 1, 'declining the confirmation sends nothing');
  host.confirm = true;
  await button(root, 'Move guest').onClick();
  await host.settle();
  assert.equal(host.confirms.length, 2, 'one confirmation for the whole move');
  assert.match(host.confirms[1], /MOS lists 2 external backups for this container/);
  assert.match(host.confirms[1], /^Move guest \(LXC container\) from nas-a to nas-b\?\n\nIt stops on nas-a while/);
  const move = host.sent.filter(r => r.action === 'command').at(-1).command;
  assert.equal(button(root, 'Move guest').disabled, true, 'one automatic move per plan');
  assert.match(text(root), /Move guest from nas-a to nas-b.*Succeeded/);
  assert.doesNotMatch(text(root), /The move is running as one task/);
  assert.deepEqual({ ...move, request_id: undefined }, { operation: 'auto-move', review_id, kind: 'lxc', name: 'guest', destination: 'id-nas-b', memory_mib: 256, archive_mib: 264, expanded_mib: 264, node: 'local-node', request_id: undefined });

  // Advanced starts from the plan's values.
  await button(root, 'Use these values in Advanced').onClick();
  await host.settle();
  assert.match(text(root), /Prepare an LXC container for a move/);
  assert.equal(select(root, 'Destination').value, 'id-nas-b');
});
console.log('PASS moveplan: plan, one confirmation, automatic move, and Advanced from the plan');

await flow(plan({ ready: false, ties: [{ class: 'networked', what: 'a NFS4 mount from 10.0.0.5:/media', fix: 'set up the same share on the destination', refused: true }],
  checks: [{ what: 'The name is free on the destination', ok: false, detail: 'guest' }] }), async (host, root) => {
  select(root, 'Workload').onChange({ target: { value: 'lxc/guest' } });
  await host.settle();
  select(root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
  await host.settle();
  await button(root, 'Plan the move').onClick();
  await host.settle();
  const shown = text(root);
  assert.match(shown, /Networked connection: a NFS4 mount from 10\.0\.0\.5:\/media\. Set up the same share/);
  assert.match(shown, /Fails: The name is free on the destination \(guest\)/);
  assert.match(shown, /This move is blocked\. Planning left the workload unchanged/);
  assert.doesNotMatch(shown, /Created on|Planned changes on|an empty container folder|It stops on|Confirm by/);
  assert.equal(button(root, 'Move guest').disabled, true, 'a refused tie or a failed check: no move is offered');
});
console.log('PASS moveplan: ties and failed checks are shown and block the move');

for (const bad of ['failed', 'interrupted', 'corrupt', 'shared', 'ambiguous']) {
  const refused = ['shared', 'ambiguous'].includes(bad);
  const why = bad === 'shared' ? 'another container uses this data folder' : 'the project needs a manual bind folder mapping';
  const p = bad === 'corrupt' ? { ...compose, ties: [null] } : !refused ? compose : {
    ...compose, ready: false, source_state: undefined, review_id: undefined,
    ties: [{ class: 'setting', what: why, fix: 'check the data directory', refused: true }],
    checks: [{ ok: false, unknown: true, what: 'Enough space' }],
  };
  await flow(p, async (host, root) => {
    select(root, 'Workload').onChange({ target: { value: 'compose/app' } });
    await host.settle();
    select(root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
    await host.settle();
    await button(root, 'Plan the move').onClick();
    await host.settle();
    const shown = text(root);
    assert.doesNotMatch(shown, /Created on|Planned changes on|Confirm by|It stops on|review_id|apps\/app.*review_until/);
    if (refused) {
      assert.ok(shown.includes(why));
      assert.match(shown, /Planning left the workload unchanged/);
      const move = button(root, 'Move app');
      assert.equal(move.disabled, true);
      await move.onClick();
    } else {
      assert.match(shown, bad === 'corrupt' ? /no usable plan/ : /Planning failed/);
      assert.ok(!button(root, 'Move app'));
    }
    assert.equal(host.confirms.length, 0);
    assert.deepEqual(host.sent.filter(r => r.action === 'command').map(r => r.command.operation), ['plan']);
  }, w => {
    if (bad === 'failed' || bad === 'interrupted') w.testTaskState = bad;
    w.workloads.items.push({ kind: 'compose', name: 'app', state: 'running' });
  });
}
console.log('PASS incomplete and refused Compose plans never report changes or offer execution');

// A blocked plan names a server by its name, with the ID as hover text
// (test-server finding: the locked-controls refusal showed the node ID).
{
  const B = '00000000-0000-4000-8000-00000000000b';
  const blocked = `the destination could not be asked: peer refused: workload controls are locked on ${B} (open the MOS NodeControl page of that server as an administrator; if it still says locked, choose Enable workload controls there; then try again)`;
  await flow(plan({ ready: false, destination: B, blocked }), async (host, root) => {
    select(root, 'Workload').onChange({ target: { value: 'lxc/guest' } });
    await host.settle();
    select(root, 'Destination').onChange({ target: { value: B } });
    await host.settle();
    await button(root, 'Plan the move').onClick();
    await host.settle();
    const alert = findAll(root, n => n.role === 'alert' && /could not be asked/.test(text(n)))[0];
    assert.ok(alert, 'the blocked line is shown');
    assert.match(text(alert), /workload controls are locked on nas-b \(open the MOS NodeControl page of that server/);
    assert.ok(!text(alert).includes(B), 'the node ID is not shown in the blocked line');
    assert.ok(findAll(alert, n => n.title === B).length === 1, 'the ID stays as hover text');
    assert.doesNotMatch(text(root), /Planned changes on|Created on|It stops on|Confirm by/);
    assert.equal(button(root, 'Plan the move').disabled, true);
    await button(root, 'Recheck destination controls').onClick();
    await host.settle();
    assert.deepEqual(host.sent.filter(r => r.action === 'command').map(r => r.command.operation), ['plan', 'plan']);
    assert.equal(button(root, 'Move guest').disabled, true, 'a second refusal still blocks the move');
  }, w => { w.peers[0].peer.node_id = B; });
  console.log('PASS moveplan: a blocked plan names the server, not its ID');
}

await flow(plan({ ready: false, old_destination: true, blocked: 'the destination runs an older MOS NodeControl that cannot plan moves; update it, or use advanced mode' }), async (host, root) => {
  select(root, 'Workload').onChange({ target: { value: 'lxc/guest' } });
  await host.settle();
  select(root, 'Destination').onChange({ target: { value: 'id-nas-b' } });
  await host.settle();
  await button(root, 'Plan the move').onClick();
  await host.settle();
  assert.match(text(root), /older MOS NodeControl that cannot plan moves/);
  const b = findAll(select(root, 'Destination'), n => n.tagName === 'OPTION').find(o => o.value === 'id-nas-b');
  assert.equal(!!b.disabled, true, 'after the plan, the older server is greyed with its reason');
  assert.match(text(b), /use advanced mode/);
});
console.log('PASS moveplan: an older destination is named and greyed');
